// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/hist"
	"github.com/neverprepared/wisping/internal/round"
)

// sample draws a latency in microseconds: log-normal around 20 ms, with one
// attempt in a hundred ten times slower, as a congested link behaves.
func sample(rng *rand.Rand, sigma float64) uint32 {
	v := math.Exp(rng.NormFloat64()*sigma + math.Log(20_000))
	if rng.Intn(100) == 0 {
		v *= 10
	}
	return uint32(v)
}

// TestSizing measures the database size at default retention. It writes
// several hundred thousand rows, so it only runs when asked:
//
//	WISPING_SIZING=1 go test ./internal/store/ -run TestSizing -v -timeout 30m
//
// WISPING_SIZING_SIGMA sets the log-normal sigma (default 0.25).
func TestSizing(t *testing.T) {
	if os.Getenv("WISPING_SIZING") == "" {
		t.Skip("set WISPING_SIZING=1 to run the size measurement")
	}
	sigma := 0.25
	if v := os.Getenv("WISPING_SIZING_SIGMA"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f > 0) {
			t.Fatalf("WISPING_SIZING_SIGMA=%q must be a positive number", v)
		}
		sigma = f
	}
	const (
		targets    = 5
		pings      = 20
		rawRounds  = 30 * 24 * 60 // 30 days at 60 s
		mediumRows = 365 * 24 * 6 // 1 year of 10-minute buckets
		longRows   = 5 * 365 * 12 // 5 years of 2-hour buckets
		perMedium  = 10 * pings   // attempts pooled into a 10-minute bucket
		perLong    = 120 * pings  // attempts pooled into a 2-hour bucket
	)
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir, Options{FlushEvery: -1, QueueCap: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(42))

	// Raw tier, written time-major as the live writer would.
	for slot := 0; slot < rawRounds; slot++ {
		for tg := 0; tg < targets; tg++ {
			timings := make([]time.Duration, pings)
			for i := range timings {
				timings[i] = time.Duration(sample(rng, sigma)) * time.Microsecond
			}
			s.Put(round.Round{
				Target: fmt.Sprintf("region-%d/host", tg), Source: "local",
				Time: int64(slot) * 60, Sent: pings, Timings: timings,
			})
		}
		if slot%500 == 499 {
			if err := s.Flush(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	var rawRows int
	if err := s.wdb.QueryRow(`SELECT count(*) FROM raw`).Scan(&rawRows); err != nil {
		t.Fatal(err)
	}
	if rawRows != targets*rawRounds {
		t.Fatalf("raw rows = %d, want %d", rawRows, targets*rawRounds)
	}
	rawBytes := dbSize(t, s, dir)

	// Rollup tiers, with histograms built from the same distribution.
	fill := func(tier, rows, pooled int, bucket int64) {
		for row := 0; row < rows; row++ {
			tx, err := s.wdb.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			for tg := 1; tg <= targets; tg++ {
				h := hist.New()
				lo, hi := uint32(math.MaxUint32), uint32(0)
				for i := 0; i < pooled; i++ {
					v := sample(rng, sigma)
					h.Add(v)
					lo, hi = min(lo, v), max(hi, v)
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO rollup (series, tier, time, sent, lost, min, max, hist) VALUES (?, ?, ?, ?, 0, ?, ?, ?)`,
					tg, tier, int64(row)*bucket, pooled, lo, hi, h.Encode()); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	fill(1, mediumRows, perMedium, 600)
	mediumBytes := dbSize(t, s, dir) - rawBytes
	fill(2, longRows, perLong, 7200)
	total := dbSize(t, s, dir)
	longBytes := total - rawBytes - mediumBytes

	var avgMedium, avgLong float64
	if err := s.wdb.QueryRow(`SELECT avg(length(hist)) FROM rollup WHERE tier = 1`).Scan(&avgMedium); err != nil {
		t.Fatal(err)
	}
	if err := s.wdb.QueryRow(`SELECT avg(length(hist)) FROM rollup WHERE tier = 2`).Scan(&avgLong); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	mb := func(b int64) float64 { return float64(b) / targets / 1e6 }
	t.Logf("sigma %v: per target: raw %.2f MB, medium %.2f MB, long %.2f MB, total %.2f MB",
		sigma, mb(rawBytes), mb(mediumBytes), mb(longBytes), mb(total))
	t.Logf("100 targets: %.2f GB", float64(total)/targets*100/1e9)
	t.Logf("average histogram blob: medium %.0f bytes, long %.0f bytes (revisit the encoding above 160)",
		avgMedium, avgLong)
}

// dbSize checkpoints the write-ahead log and returns the database file size.
func dbSize(t *testing.T, s *Store, dir string) int64 {
	t.Helper()
	if _, err := s.wdb.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "wisping.db"))
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}
