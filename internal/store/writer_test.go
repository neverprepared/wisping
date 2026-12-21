// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"context"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/round"
)

func rnd(target string, slot int64, lost int) round.Round {
	const sent = 4
	timings := make([]time.Duration, sent-lost)
	for i := range timings {
		timings[i] = time.Duration(10+i) * time.Millisecond
	}
	return round.Round{Target: target, Source: "local", Time: slot, Sent: sent, Lost: lost, Timings: timings}
}

type rawRow struct {
	target  string
	time    int64
	sent    int
	lost    int
	timings []uint32
}

func readRaw(t *testing.T, s *Store) []rawRow {
	t.Helper()
	rows, err := s.rdb.Query(`
		SELECT series.target, raw.time, raw.sent, raw.lost, raw.timings
		FROM raw JOIN series ON series.id = raw.series
		ORDER BY series.target, raw.time`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []rawRow
	for rows.Next() {
		var r rawRow
		var blob []byte
		if err := rows.Scan(&r.target, &r.time, &r.sent, &r.lost, &blob); err != nil {
			t.Fatal(err)
		}
		if r.timings, err = DecodeTimings(blob); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestPutThenFlushWritesRows(t *testing.T) {
	s := openTemp(t)
	s.Put(rnd("gw", 1000, 1))
	s.Put(rnd("gw", 1060, 0))
	s.Put(rnd("europe/dns", 1000, 4))

	if got := s.Stats().QueueDepth; got != 3 {
		t.Fatalf("QueueDepth before flush = %d, want 3", got)
	}
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	rows := readRaw(t, s)
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3: %+v", len(rows), rows)
	}
	if r := rows[0]; r.target != "europe/dns" || r.lost != 4 || len(r.timings) != 0 {
		t.Errorf("total-loss row = %+v", r)
	}
	if r := rows[1]; r.target != "gw" || r.time != 1000 || r.sent != 4 || r.lost != 1 ||
		len(r.timings) != 3 || r.timings[0] != 10000 || r.timings[2] != 12000 {
		t.Errorf("gw@1000 = %+v", r)
	}

	st := s.Stats()
	if st.QueueDepth != 0 || st.LastError != "" || st.LastWrite.IsZero() {
		t.Errorf("stats after flush = %+v", st)
	}
}

func TestDuplicateSlotIsIgnored(t *testing.T) {
	s := openTemp(t)
	s.Put(rnd("gw", 1000, 0))
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 1000, 3)) // same target, source and slot
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := readRaw(t, s)
	if len(rows) != 1 || rows[0].lost != 0 {
		t.Fatalf("rows = %+v; want only the first round", rows)
	}
}

func TestSeriesAreReusedAcrossFlushesAndReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 1000, 0))
	s.Flush(context.Background())
	s.Put(rnd("gw", 1060, 0))
	s.Flush(context.Background())
	s.Close()

	s, err = Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Put(rnd("gw", 1120, 0))
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var series, raw int
	s.rdb.QueryRow(`SELECT count(*) FROM series`).Scan(&series)
	s.rdb.QueryRow(`SELECT count(*) FROM raw`).Scan(&raw)
	if series != 1 || raw != 3 {
		t.Fatalf("series = %d, raw = %d; want 1 and 3", series, raw)
	}
}

func TestInvalidRoundsAreRejected(t *testing.T) {
	s := openTemp(t)
	bad := []round.Round{
		{Target: "", Source: "local", Time: 1, Sent: 1, Lost: 1},
		{Target: "gw", Source: "", Time: 1, Sent: 1, Lost: 1},
		{Target: "gw", Source: "local", Time: 1, Sent: 0, Lost: 0},
		{Target: "gw", Source: "local", Time: 1, Sent: 2, Lost: 3},
		{Target: "gw", Source: "local", Time: 1, Sent: 2, Lost: 0, Timings: []time.Duration{time.Millisecond}},
	}
	for _, r := range bad {
		s.Put(r)
	}
	st := s.Stats()
	if st.Rejected != uint64(len(bad)) || st.QueueDepth != 0 {
		t.Fatalf("stats = %+v; want %d rejected and an empty queue", st, len(bad))
	}
}

func TestFullQueueDropsOldest(t *testing.T) {
	s, err := Open(t.TempDir(), Options{FlushEvery: -1, QueueCap: 3, FlushRows: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for slot := int64(1); slot <= 5; slot++ {
		s.Put(rnd("gw", slot*60, 0))
	}
	st := s.Stats()
	if st.QueueDepth != 3 || st.Dropped != 2 {
		t.Fatalf("stats = %+v; want depth 3 and 2 dropped", st)
	}
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := readRaw(t, s)
	if len(rows) != 3 || rows[0].time != 180 || rows[2].time != 300 {
		t.Fatalf("rows = %+v; want the newest three slots 180, 240, 300", rows)
	}
}

func TestFailedFlushKeepsRoundsAndRecovers(t *testing.T) {
	s := openTemp(t)
	if _, err := s.wdb.Exec(`ALTER TABLE raw RENAME TO raw_hidden`); err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 1000, 0))
	if err := s.Flush(context.Background()); err == nil {
		t.Fatal("Flush succeeded although the table is missing")
	}
	st := s.Stats()
	if st.QueueDepth != 1 || st.LastError == "" {
		t.Fatalf("stats after failed flush = %+v; want the round kept and an error recorded", st)
	}

	if _, err := s.wdb.Exec(`ALTER TABLE raw_hidden RENAME TO raw`); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(context.Background()); err != nil {
		t.Fatalf("Flush after repair: %v", err)
	}
	if rows := readRaw(t, s); len(rows) != 1 {
		t.Fatalf("rows = %+v; want the retried round", rows)
	}
	if st := s.Stats(); st.LastError != "" {
		t.Fatalf("LastError not cleared: %q", st.LastError)
	}
}

func TestBackgroundWriterFlushesOnRowCount(t *testing.T) {
	s, err := Open(t.TempDir(), Options{FlushEvery: time.Hour, FlushRows: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Put(rnd("gw", 1000, 0))
	s.Put(rnd("gw", 1060, 0))

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(readRaw(t, s)) == 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("background writer did not flush after FlushRows rounds were queued")
}

func TestCloseFlushesQueuedRounds(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{FlushEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 1000, 0))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if rows := readRaw(t, s); len(rows) != 1 {
		t.Fatalf("rows after reopen = %+v; want the round flushed by Close", rows)
	}
}

func TestFailedWritesAreNotRetriedOnEveryPut(t *testing.T) {
	s, err := Open(t.TempDir(), Options{FlushEvery: time.Hour, FlushRows: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.wdb.Exec(`ALTER TABLE raw RENAME TO raw_hidden`); err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 60, 0))
	s.Put(rnd("gw", 120, 0))

	deadline := time.Now().Add(5 * time.Second)
	for s.Stats().LastError == "" {
		if time.Now().After(deadline) {
			t.Fatal("the writer never attempted the first flush")
		}
		time.Sleep(10 * time.Millisecond)
	}
	attempts := func() uint64 {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.flushAttempts
	}
	before := attempts()

	for slot := int64(3); slot <= 52; slot++ {
		s.Put(rnd("gw", slot*60, 0))
	}
	// A wrongly kicked writer retries asynchronously, so give it a window to show itself.
	settle := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(settle) {
		if got := attempts(); got != before {
			t.Fatalf("flush attempts rose from %d to %d: Put retried a failing write", before, got)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if _, err := s.wdb.Exec(`ALTER TABLE raw_hidden RENAME TO raw`); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(context.Background()); err != nil {
		t.Fatalf("Flush after repair: %v", err)
	}
	if rows := readRaw(t, s); len(rows) != 52 {
		t.Fatalf("got %d rows, want 52", len(rows))
	}
	if st := s.Stats(); st.LastError != "" {
		t.Fatalf("LastError not cleared: %q", st.LastError)
	}
}

func TestUseAfterCloseIsCountedNotFatal(t *testing.T) {
	s := openTemp(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 60, 0))
	if err := s.Flush(context.Background()); err == nil {
		t.Fatal("Flush after Close succeeded, want an error")
	}
	if got := s.Stats().Dropped; got != 1 {
		t.Fatalf("Dropped = %d, want 1", got)
	}
	if got := s.Stats().QueueDepth; got != 0 {
		t.Fatalf("QueueDepth = %d, want 0", got)
	}
}

func TestOpenRejectsNegativeOptions(t *testing.T) {
	for name, opts := range map[string]Options{
		"QueueCap":  {FlushEvery: -1, QueueCap: -1},
		"FlushRows": {FlushEvery: -1, FlushRows: -1},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Open(t.TempDir(), opts)
			if err == nil {
				s.Close()
				t.Fatalf("Open with negative %s succeeded, want an error", name)
			}
		})
	}
}
