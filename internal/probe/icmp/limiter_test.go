// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestLimiterLogsFirstThenOncePerWindow(t *testing.T) {
	var l limiter
	t0 := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	step := func(key string, at time.Duration, wantOK bool, wantSuppressed int) {
		t.Helper()
		ok, n := l.allow(key, t0.Add(at))
		if ok != wantOK || n != wantSuppressed {
			t.Errorf("allow(%q, +%v) = %v, %d; want %v, %d", key, at, ok, n, wantOK, wantSuppressed)
		}
	}
	step("EPERM", 0, true, 0)                // first occurrence logs
	step("EPERM", time.Second, false, 0)     // suppressed
	step("EPERM", 30*time.Second, false, 0)  // suppressed
	step("ENOBUFS", 31*time.Second, true, 0) // another key logs on its own
	step("EPERM", 59*time.Second, false, 0)  // still inside the window
	step("EPERM", 61*time.Second, true, 3)   // window over: logs, with the count
	step("EPERM", 62*time.Second, false, 0)  // a new window starts at the last log
	step("EPERM", 3*time.Minute, true, 1)    // and the count restarts
	step("ENOBUFS", 31*time.Second+time.Minute, true, 0)
}

func TestErrKeyIgnoresTheDestination(t *testing.T) {
	op := func(dst string, errno syscall.Errno) error {
		return &net.OpError{Op: "write", Net: "udp", Addr: &net.UDPAddr{IP: net.ParseIP(dst)},
			Err: os.NewSyscallError("sendto", errno)}
	}
	a, b := op("192.0.2.1", syscall.EPERM), op("192.0.2.2", syscall.EPERM)
	if errKey(a) != errKey(b) {
		t.Errorf("same errno to two destinations gave keys %q and %q", errKey(a), errKey(b))
	}
	if errKey(a) == errKey(op("192.0.2.1", syscall.ENOBUFS)) {
		t.Error("two errnos gave the same key")
	}
	if k := errKey(errors.New("boom")); k != "boom" {
		t.Errorf("errKey of a plain error = %q", k)
	}
}
