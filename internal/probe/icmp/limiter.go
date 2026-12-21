// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"errors"
	"sync"
	"syscall"
	"time"
)

// logWindow is how often a repeating error is logged again.
const logWindow = time.Minute

// limiter rate-limits a log line per key: the first occurrence is logged,
// later ones at most once per logWindow, carrying the number suppressed in
// between. The zero value is ready to use and safe for concurrent use. It
// takes the time as an argument so tests need no clock.
type limiter struct {
	mu   sync.Mutex
	keys map[string]*limitState
}

type limitState struct {
	logged     time.Time // when this key was last logged
	suppressed int       // occurrences since then that were not logged
}

// allow reports whether an occurrence of key at now should be logged, and
// if so how many occurrences were suppressed since it was last logged.
func (l *limiter) allow(key string, now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.keys == nil {
		l.keys = map[string]*limitState{}
	}
	st, seen := l.keys[key]
	if !seen {
		l.keys[key] = &limitState{logged: now}
		return true, 0
	}
	if now.Sub(st.logged) < logWindow {
		st.suppressed++
		return false, 0
	}
	n := st.suppressed
	st.logged, st.suppressed = now, 0
	return true, n
}

// errKey is the limiter key for a socket error: the errno when there is one,
// so the same fault to many destinations is one key and the map stays small.
func errKey(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return err.Error()
}
