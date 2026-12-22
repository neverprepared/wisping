// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package scheduler

import (
	"hash/fnv"
	"time"
)

// Offset is a target's fixed position within its interval: a hash of its ID
// modulo the interval, in whole milliseconds. It spreads targets across the
// interval, is the same after a restart, and changes when the interval does.
func Offset(id string, interval time.Duration) time.Duration {
	h := fnv.New64a()
	h.Write([]byte(id))
	return time.Duration(h.Sum64()%uint64(interval.Milliseconds())) * time.Millisecond
}

// NextSlot returns the first slot strictly after now. A slot is a wall-clock
// instant t with (t - offset) mod interval == 0, counted in milliseconds
// since the Unix epoch, so a target's phase survives restarts and sleep.
func NextSlot(now time.Time, interval, offset time.Duration) time.Time {
	i, o := interval.Milliseconds(), offset.Milliseconds()
	n := now.UnixMilli() - o
	k := n / i
	if n%i < 0 {
		k-- // floor, not truncation, for instants before the epoch
	}
	return time.UnixMilli((k+1)*i + o)
}
