// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// matcher returns a conn with no socket, for exercising deliver directly.
func matcher(checkID bool) *conn {
	return &conn{token: 0xfeed, id: 0x1111, checkID: checkID, waiters: map[waitKey]chan time.Time{}}
}

func (c *conn) wait(addr string, seq uint16, counter uint64) chan time.Time {
	ch := make(chan time.Time, 1)
	c.waiters[waitKey{netip.MustParseAddr(addr), seq, counter}] = ch
	return ch
}

func TestDeliverMatchesOnAddressSequenceAndCounter(t *testing.T) {
	c := matcher(false)
	ch := c.wait("192.0.2.1", 5, 100)
	src := netip.MustParseAddr("192.0.2.1")
	good := reply{id: 0x9999, seq: 5, token: 0xfeed, counter: 100}
	at := time.Now()

	wrong := map[string]struct {
		src netip.Addr
		r   reply
	}{
		"another source address":  {netip.MustParseAddr("192.0.2.2"), good},
		"another sequence":        {src, reply{id: 0x9999, seq: 6, token: 0xfeed, counter: 100}},
		"another counter":         {src, reply{id: 0x9999, seq: 5, token: 0xfeed, counter: 101}},
		"another process's token": {src, reply{id: 0x9999, seq: 5, token: 0xbeef, counter: 100}},
	}
	for name, w := range wrong {
		if c.deliver(w.src, w.r, at) {
			t.Errorf("deliver accepted a reply with %s", name)
		}
	}
	if len(ch) != 0 {
		t.Fatal("a non-matching reply reached the waiter")
	}

	if !c.deliver(src, good, at) {
		t.Fatal("deliver rejected the matching reply")
	}
	if got := <-ch; !got.Equal(at) {
		t.Fatalf("waiter got %v, want %v", got, at)
	}
}

func TestDeliverDropsDuplicatesAndLateReplies(t *testing.T) {
	c := matcher(false)
	c.wait("192.0.2.1", 5, 100)
	src := netip.MustParseAddr("192.0.2.1")
	r := reply{seq: 5, token: 0xfeed, counter: 100}

	if !c.deliver(src, r, time.Now()) {
		t.Fatal("first reply rejected")
	}
	if c.deliver(src, r, time.Now()) {
		t.Fatal("a duplicate reply was accepted")
	}
	// A reply for an attempt nobody is waiting on any more (it timed out
	// and removed itself) is the same case: no waiter.
	if c.deliver(src, reply{seq: 9, token: 0xfeed, counter: 999}, time.Now()) {
		t.Fatal("a late reply was accepted")
	}
}

func TestDeliverChecksIdentifierOnlyWhenAsked(t *testing.T) {
	src := netip.MustParseAddr("192.0.2.1")
	foreignID := reply{id: 0x2222, seq: 1, token: 0xfeed, counter: 1}

	strict := matcher(true) // raw sockets and macOS
	strict.wait("192.0.2.1", 1, 1)
	if strict.deliver(src, foreignID, time.Now()) {
		t.Error("with checkID, a reply carrying another identifier was accepted")
	}

	lax := matcher(false) // Linux datagram sockets: the kernel rewrites the identifier
	lax.wait("192.0.2.1", 1, 1)
	if !lax.deliver(src, foreignID, time.Now()) {
		t.Error("without checkID, a reply was rejected for its identifier")
	}
}

func TestPeerAddr(t *testing.T) {
	cases := []struct {
		in   net.Addr
		want string
	}{
		{&net.UDPAddr{IP: net.ParseIP("192.0.2.1")}, "192.0.2.1"},
		{&net.IPAddr{IP: net.ParseIP("2001:db8::1")}, "2001:db8::1"},
		{&net.IPAddr{IP: net.ParseIP("::ffff:192.0.2.1")}, "192.0.2.1"},
	}
	for _, c := range cases {
		got, ok := peerAddr(c.in)
		if !ok || got.String() != c.want {
			t.Errorf("peerAddr(%v) = %v, %v; want %s", c.in, got, ok, c.want)
		}
	}
	if _, ok := peerAddr(&net.TCPAddr{}); ok {
		t.Error("peerAddr accepted an address type no ICMP socket returns")
	}
}

// openOrSkip opens a socket for the family, or skips (fails, for IPv4 with
// WISPING_REQUIRE_ICMP set) as engine does.
func openOrSkip(t *testing.T, v6 bool) *conn {
	t.Helper()
	c, err := open(v6, 0xfeed)
	if err != nil {
		if !v6 && os.Getenv("WISPING_REQUIRE_ICMP") != "" {
			t.Fatalf("WISPING_REQUIRE_ICMP is set but no ICMP socket can be opened: %v", err)
		}
		t.Skipf("cannot open an ICMP socket here: %v", err)
	}
	t.Cleanup(c.close)
	return c
}

// The OS default (8 KiB on macOS) holds a few dozen replies, so a short
// reader stall would record loss that did not happen on the network.
func TestOpenRaisesReceiveBuffer(t *testing.T) {
	for _, v6 := range []bool{false, true} {
		t.Run(map[bool]string{false: "ipv4", true: "ipv6"}[v6], func(t *testing.T) {
			testReceiveBuffer(t, v6)
		})
	}
}

func testReceiveBuffer(t *testing.T, v6 bool) {
	c := openOrSkip(t, v6)
	sc, ok := c.socket().(syscall.Conn)
	if !ok {
		t.Fatalf("socket %T has no SyscallConn", c.socket())
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var size int
	var serr error
	if err := raw.Control(func(fd uintptr) {
		size, serr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	}); err != nil {
		t.Fatal(err)
	}
	if serr != nil {
		t.Fatal(serr)
	}
	if size < 64<<10 {
		t.Errorf("SO_RCVBUF = %d, want at least 64 KiB", size)
	}
}

// When the timer (or ctx) and a reply are ready together, select picks at
// random; a reply that arrived within the timeout must still count.
func TestSettleJudgesByArrivalTime(t *testing.T) {
	src := netip.MustParseAddr("192.0.2.1")
	key := waitKey{src, 7, 70}
	sent := time.Now()
	timeout := time.Second

	t.Run("no reply", func(t *testing.T) {
		c := matcher(false)
		ch := c.wait("192.0.2.1", 7, 70)
		if _, ok := c.settle(key, ch, sent, timeout); ok {
			t.Fatal("an attempt with no reply was counted as answered")
		}
		if len(c.waiters) != 0 {
			t.Fatal("settle left the waiter registered")
		}
		// A reply after settling is late and matches nothing.
		if c.deliver(src, reply{seq: 7, token: 0xfeed, counter: 70}, time.Now()) {
			t.Fatal("a reply after settle was delivered")
		}
	})
	t.Run("reply in time, claimed by deliver", func(t *testing.T) {
		c := matcher(false)
		ch := c.wait("192.0.2.1", 7, 70)
		at := sent.Add(timeout - time.Millisecond)
		if !c.deliver(src, reply{seq: 7, token: 0xfeed, counter: 70}, at) {
			t.Fatal("deliver rejected the reply")
		}
		rtt, ok := c.settle(key, ch, sent, timeout)
		if !ok || rtt != at.Sub(sent) {
			t.Fatalf("settle = %v, %v; want %v, true", rtt, ok, at.Sub(sent))
		}
	})
	t.Run("reply after the timeout, claimed by deliver", func(t *testing.T) {
		c := matcher(false)
		ch := c.wait("192.0.2.1", 7, 70)
		at := sent.Add(timeout + time.Millisecond)
		c.deliver(src, reply{seq: 7, token: 0xfeed, counter: 70}, at)
		if _, ok := c.settle(key, ch, sent, timeout); ok {
			t.Fatal("a reply that arrived after the timeout was counted")
		}
	})
}

func TestNextBackoff(t *testing.T) {
	var got []time.Duration
	d := time.Duration(0)
	for range 9 {
		d = nextBackoff(d)
		got = append(got, d)
	}
	ms := time.Millisecond
	want := []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 320 * ms, 640 * ms, time.Second, time.Second}
	if !slices.Equal(got, want) {
		t.Errorf("backoff sequence = %v, want %v", got, want)
	}
}

func TestOpenErrorAdvisesOnlyOnPermissionFailure(t *testing.T) {
	sockErr := func(errno syscall.Errno) error {
		return &net.OpError{Op: "listen", Net: "udp4", Err: os.NewSyscallError("socket", errno)}
	}
	const advice = "ping_group_range"
	cases := []struct {
		name         string
		v6           bool
		dgram, raw   syscall.Errno
		advise, noV6 bool
	}{
		{"EACCES", false, syscall.EACCES, syscall.EACCES, true, false},
		{"EPERM", false, syscall.EACCES, syscall.EPERM, true, false},
		{"permission on the raw socket only", true, syscall.EAFNOSUPPORT, syscall.EPERM, true, false},
		{"no IPv6 on this host", true, syscall.EAFNOSUPPORT, syscall.EAFNOSUPPORT, false, true},
		{"no such family for IPv4", false, syscall.EAFNOSUPPORT, syscall.EAFNOSUPPORT, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := openError(c.v6, sockErr(c.dgram), sockErr(c.raw))
			msg := err.Error()
			if got := strings.Contains(msg, advice); got != c.advise {
				t.Errorf("advises a permission change = %v, want %v: %s", got, c.advise, msg)
			}
			if got := strings.Contains(msg, "IPv6 may be unavailable"); got != c.noV6 {
				t.Errorf("says IPv6 may be unavailable = %v, want %v: %s", got, c.noV6, msg)
			}
			if !strings.Contains(msg, c.dgram.Error()) || !strings.Contains(msg, c.raw.Error()) {
				t.Errorf("message does not report both errors: %s", msg)
			}
		})
	}
}
