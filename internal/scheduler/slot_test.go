// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package scheduler

import (
	"fmt"
	"testing"
	"time"
)

func TestOffsetIsStableAndInsideTheInterval(t *testing.T) {
	const interval = 60 * time.Second
	seen := map[time.Duration]bool{}
	for i := range 200 {
		id := fmt.Sprintf("group/target-%d", i)
		o := Offset(id, interval)
		if o != Offset(id, interval) {
			t.Fatalf("%s: offset is not stable", id)
		}
		if o < 0 || o >= interval {
			t.Fatalf("%s: offset %s is outside [0, %s)", id, o, interval)
		}
		if o%time.Millisecond != 0 {
			t.Fatalf("%s: offset %s is not whole milliseconds", id, o)
		}
		seen[o] = true
	}
	if len(seen) < 190 {
		t.Fatalf("200 targets share only %d offsets; they are not spread", len(seen))
	}
}

func TestOffsetIsAKnownValue(t *testing.T) {
	// The hash is FNV-1a 64. Changing it would move every target's phase on
	// upgrade, so one value is pinned.
	if got, want := Offset("gateway", 60*time.Second), 31673*time.Millisecond; got != want {
		t.Fatalf("Offset = %s, want %s", got, want)
	}
}

func TestOffsetIsRecomputedForANewInterval(t *testing.T) {
	// hash mod 300000 equals hash mod 60000 for one hash in five, so about
	// 40 of 50 offsets move; far fewer would mean the interval is ignored.
	changed := 0
	for i := range 50 {
		id := fmt.Sprintf("t%d", i)
		if Offset(id, 60*time.Second) != Offset(id, 300*time.Second) {
			changed++
		}
	}
	if changed < 25 {
		t.Fatalf("only %d of 50 offsets changed with the interval", changed)
	}
}

func TestNextSlot(t *testing.T) {
	const interval, offset = 60 * time.Second, 12345 * time.Millisecond
	at := func(ms int64) time.Time { return time.UnixMilli(ms) }
	cases := []struct {
		name      string
		now, want int64
	}{
		{"before the first slot", 0, 12345},
		{"just before a slot", 12344, 12345},
		{"exactly on a slot moves to the next", 12345, 72345},
		{"just after a slot", 12346, 72345},
		{"far along", 1_000_000_000_000, 1_000_000_032_345},
		{"before the epoch", -100_000, -47_655},
	}
	for _, c := range cases {
		got := NextSlot(at(c.now), interval, offset)
		if got.UnixMilli() != c.want {
			t.Errorf("%s: NextSlot(%d) = %d, want %d", c.name, c.now, got.UnixMilli(), c.want)
		}
		if !got.After(at(c.now)) {
			t.Errorf("%s: slot is not after now", c.name)
		}
		if m := (got.UnixMilli() - offset.Milliseconds()) % interval.Milliseconds(); m != 0 {
			t.Errorf("%s: slot is off phase by %d ms", c.name, m)
		}
	}
}
