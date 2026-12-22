// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package main

import (
	"bytes"
	"context"
	"database/sql"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/neverprepared/wisping/internal/config"
	"github.com/neverprepared/wisping/internal/probe"
	"github.com/neverprepared/wisping/internal/probe/icmp"
	"github.com/neverprepared/wisping/internal/scheduler"
	"github.com/neverprepared/wisping/internal/store"
)

// syncBuffer is a bytes.Buffer that the logger can write to while the test
// reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitForLog(t *testing.T, log *syncBuffer, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(log.String(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("log never contained %q:\n%s", text, log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestServeNeedsItsFlags(t *testing.T) {
	cfg := writeConfig(t, "targets:\n  a:\n    probe: icmp\n    host: 127.0.0.1\n")
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no flags", nil, "--config and --data are required"},
		{"no data", []string{"--config", cfg}, "--config and --data are required"},
		{"no config", []string{"--data", t.TempDir()}, "--config and --data are required"},
		{"bad level", []string{"--config", cfg, "--data", t.TempDir(), "--log-level", "loud"}, `"loud" is not debug, info, warn or error`},
	}
	for _, c := range cases {
		var errOut bytes.Buffer
		if code := serve(context.Background(), c.args, &errOut); code != 2 {
			t.Errorf("%s: exit code = %d, want 2", c.name, code)
		}
		if !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%s: stderr = %q, want it to contain %q", c.name, errOut.String(), c.want)
		}
	}
}

func TestServeRefusesABadConfig(t *testing.T) {
	cfg := writeConfig(t, "targets:\n  a:\n    probe: nonsense\n")
	var errOut bytes.Buffer
	if code := serve(context.Background(), []string{"--config", cfg, "--data", t.TempDir()}, &errOut); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "nonsense") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func TestServeRefusesAnUnusableDataDirectory(t *testing.T) {
	cfg := writeConfig(t, "targets:\n  a:\n    probe: icmp\n    host: 127.0.0.1\n")
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var errOut bytes.Buffer
	if code := serve(context.Background(), []string{"--config", cfg, "--data", notADir}, &errOut); code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr %q", code, errOut.String())
	}
}

// requireICMP skips the test when this machine cannot ping 127.0.0.1, or
// fails it when WISPING_REQUIRE_ICMP is set, as in CI.
func requireICMP(t *testing.T) {
	t.Helper()
	e, err := icmp.New()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	res := e.Round(context.Background(),
		probe.ResolvedTarget{Addr: netip.MustParseAddr("127.0.0.1")},
		probe.RoundSettings{Pings: 1, Timeout: time.Second})
	if res.Unmeasured {
		if os.Getenv("WISPING_REQUIRE_ICMP") != "" {
			t.Fatal("WISPING_REQUIRE_ICMP is set but no ICMP socket can be opened")
		}
		t.Skip("cannot open an ICMP socket here")
	}
}

const serveTarget = `
    probe: icmp
    host: 127.0.0.1
    interval: 3s
    pings: 2
    spacing: 100ms
    timeout: 500ms
`

// TestServeProbesStoresAndReloads runs the whole service: it starts with one
// target, gains a second by SIGHUP, and after both have had a slot it is
// stopped and the database must hold a round for each.
func TestServeProbesStoresAndReloads(t *testing.T) {
	requireICMP(t)
	// With the file check out of the way, only SIGHUP can cause the reload.
	watchEvery = time.Hour
	t.Cleanup(func() { watchEvery = config.DefaultWatchEvery })
	cfg := writeConfig(t, "targets:\n  first:"+serveTarget)
	data := t.TempDir()
	log := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := make(chan int, 1)
	go func() { exit <- serve(ctx, []string{"--config", cfg, "--data", data, "--log-level", "debug"}, log) }()

	waitForLog(t, log, "wisping started")
	if err := os.WriteFile(cfg, []byte("targets:\n  first:"+serveTarget+"  second:"+serveTarget), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitForLog(t, log, "config reloaded")

	// Wait until each target's next slot has passed and its round is over.
	now := time.Now()
	wait := time.Duration(0)
	for _, id := range []string{"first", "second"} {
		slot := scheduler.NextSlot(now, 3*time.Second, scheduler.Offset(id, 3*time.Second))
		wait = max(wait, slot.Sub(now))
	}
	time.Sleep(wait + time.Second)
	cancel()

	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit code = %d\n%s", code, log.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("serve did not stop\n%s", log.String())
	}
	if !strings.Contains(log.String(), "wisping stopped") {
		t.Fatalf("no closing log line:\n%s", log.String())
	}

	db, err := sql.Open("sqlite", filepath.Join(data, "wisping.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range []string{"first", "second"} {
		var rounds, sent, lost sql.NullInt64
		err := db.QueryRow(`SELECT count(*), sum(r.sent), sum(r.lost) FROM raw r
			JOIN series s ON s.id = r.series WHERE s.target = ? AND s.source = 'local'`, id).Scan(&rounds, &sent, &lost)
		if err != nil {
			t.Fatal(err)
		}
		if rounds.Int64 < 1 || sent.Int64 != 2*rounds.Int64 || lost.Int64 != 0 {
			t.Errorf("%s: %d rounds, %d sent, %d lost; want at least one round of 2 pings, none lost\n%s",
				id, rounds.Int64, sent.Int64, lost.Int64, log.String())
		}
	}
}

func TestLossAttrs(t *testing.T) {
	prev := scheduler.Stats{SkippedBusy: 1, Missed: 4, Stored: 10}
	cur := scheduler.Stats{SkippedBusy: 3, Missed: 4, ClockJumps: 2, Stored: 50}
	got := lossAttrs(prev, cur, store.Stats{Dropped: 5}, store.Stats{Dropped: 6})
	want := []any{"skipped_previous_still_running", uint64(2), "discarded_clock_jump", uint64(2), "dropped_by_store", uint64(1)}
	if len(got) != len(want) {
		t.Fatalf("lossAttrs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("lossAttrs = %v, want %v", got, want)
		}
	}
	if quiet := lossAttrs(cur, cur, store.Stats{}, store.Stats{}); len(quiet) != 0 {
		t.Fatalf("lossAttrs with nothing new = %v", quiet)
	}
}

// hupOnFirstWrite sends SIGHUP to this process from inside the logger's
// first write, so the signal arrives at the earliest moment a supervisor
// watching the log could send it.
type hupOnFirstWrite struct {
	syncBuffer
	once sync.Once
	err  error
}

func (h *hupOnFirstWrite) Write(p []byte) (int, error) {
	h.once.Do(func() { h.err = syscall.Kill(os.Getpid(), syscall.SIGHUP) })
	return h.syncBuffer.Write(p)
}

// TestServeTakesSIGHUPBeforeItLogs sends SIGHUP at serve's first log line,
// which on a fresh data directory comes from the database migration, before
// "wisping started". If serve had not taken the signal over by then, its
// default action would kill this test process, and the run would fail.
func TestServeTakesSIGHUPBeforeItLogs(t *testing.T) {
	watchEvery = time.Hour
	t.Cleanup(func() { watchEvery = config.DefaultWatchEvery })
	cfg := writeConfig(t, "targets:\n  first:"+serveTarget)
	log := &hupOnFirstWrite{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := make(chan int, 1)
	go func() { exit <- serve(ctx, []string{"--config", cfg, "--data", t.TempDir()}, log) }()

	waitForLog(t, &log.syncBuffer, "config reloaded")
	if log.err != nil {
		t.Fatal(log.err)
	}
	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit code = %d\n%s", code, log.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("serve did not stop\n%s", log.String())
	}
	if strings.Contains(log.String(), "discarded=1") {
		t.Fatalf("a round cut short by the shutdown was reported as discarded:\n%s", log.String())
	}
}
