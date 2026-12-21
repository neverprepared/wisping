// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"net"
	"net/netip"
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
