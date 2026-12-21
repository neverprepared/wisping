// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"runtime"
	"sync"
	"time"

	xicmp "golang.org/x/net/icmp"
)

// Mode is how an ICMP socket was opened.
type Mode string

const (
	// ModeDatagram is the unprivileged ICMP socket: always available on
	// macOS, and on Linux when net.ipv4.ping_group_range admits the
	// process's group (the one sysctl governs IPv6 as well).
	ModeDatagram Mode = "datagram"
	// ModeRaw is a raw socket, which on Linux needs CAP_NET_RAW.
	ModeRaw Mode = "raw"
)

// receiveBuffer is the socket receive buffer size requested on open.
const receiveBuffer = 1 << 20

// waitKey identifies one outstanding echo request. A reply must match all
// three fields: where it came from, the sequence number, and the attempt
// counter carried in the payload.
type waitKey struct {
	addr    netip.Addr
	seq     uint16
	counter uint64
}

// conn is one ICMP socket for one address family, shared by every round.
// A single goroutine reads it and hands each reply to the attempt waiting
// for it.
type conn struct {
	pc    *xicmp.PacketConn
	v6    bool
	mode  Mode
	token uint64 // identifies this process's packets

	// id is the echo identifier we send. checkID says whether replies must
	// carry it back: true on raw sockets and on macOS, where a socket sees
	// every reply on the host; false on Linux datagram sockets, where the
	// kernel overwrites the identifier and already delivers only our own
	// replies.
	id      int
	checkID bool

	mu      sync.Mutex
	seq     uint16 // last sequence number used; runs on across rounds
	waiters map[waitKey]chan time.Time

	sendLog limiter // send errors, per errno
	readLog limiter // read errors, per errno
}

// Read errors back off from readBackoffMin, doubling up to readBackoffMax.
const (
	readBackoffMin = 10 * time.Millisecond
	readBackoffMax = time.Second
)

// nextBackoff is the pause after a read error, given the previous pause (0
// after a successful read).
func nextBackoff(prev time.Duration) time.Duration {
	if prev < readBackoffMin {
		return readBackoffMin
	}
	return min(2*prev, readBackoffMax)
}

// open opens the socket for one family, unprivileged if possible, raw if not.
func open(v6 bool, token uint64) (*conn, error) {
	dgram, raw, addr := "udp4", "ip4:icmp", "0.0.0.0"
	if v6 {
		dgram, raw, addr = "udp6", "ip6:ipv6-icmp", "::"
	}

	mode := ModeDatagram
	pc, dgramErr := xicmp.ListenPacket(dgram, addr)
	if dgramErr != nil {
		var rawErr error
		mode = ModeRaw
		pc, rawErr = xicmp.ListenPacket(raw, addr)
		if rawErr != nil {
			return nil, openError(v6, dgramErr, rawErr)
		}
	}

	var idBytes [2]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		pc.Close()
		return nil, fmt.Errorf("icmp: %w", err)
	}
	c := &conn{
		pc:      pc,
		v6:      v6,
		mode:    mode,
		token:   token,
		id:      int(binary.BigEndian.Uint16(idBytes[:])),
		checkID: mode == ModeRaw || runtime.GOOS != "linux",
		waiters: map[waitKey]chan time.Time{},
	}
	// The default buffer (8 KiB on macOS, where every ICMP socket also sees
	// every echo reply on the host) holds a few dozen replies; a short stall
	// of the reader would then record loss that did not happen. Linux caps
	// the request at net.core.rmem_max, which is acceptable.
	if s, ok := c.socket().(interface{ SetReadBuffer(int) error }); ok {
		if err := s.SetReadBuffer(receiveBuffer); err != nil {
			slog.Warn("cannot enlarge the ICMP receive buffer", "ipv6", v6, "err", err)
		}
	}
	go c.readLoop()
	return c, nil
}

// openError explains why neither kind of socket could be opened. It is the
// one diagnostic an operator gets, so it must not mislead.
func openError(v6 bool, dgramErr, rawErr error) error {
	if errors.Is(dgramErr, os.ErrPermission) || errors.Is(rawErr, os.ErrPermission) {
		return fmt.Errorf("icmp: cannot open a socket (unprivileged: %w; raw: %w); "+
			"on Linux either widen the net.ipv4.ping_group_range sysctl to include this process's group, "+
			"or grant it the CAP_NET_RAW capability", dgramErr, rawErr)
	}
	if v6 {
		return fmt.Errorf("icmp: cannot open an IPv6 socket (unprivileged: %w; raw: %w); "+
			"IPv6 may be unavailable on this host", dgramErr, rawErr)
	}
	return fmt.Errorf("icmp: cannot open a socket (unprivileged: %w; raw: %w)", dgramErr, rawErr)
}

// readLoop runs until the socket is closed.
func (c *conn) readLoop() {
	buf := make([]byte, 1500)
	var backoff time.Duration
	for {
		n, peer, err := c.pc.ReadFrom(buf)
		at := time.Now() // as close to arrival as user space can get
		if err != nil {
			if isClosed(err) {
				return
			}
			// An error that repeats must not spin a core for the life of
			// the process.
			if ok, suppressed := c.readLog.allow(errKey(err), at); ok {
				slog.Warn("ICMP read failed", "ipv6", c.v6, "err", err, "suppressed", suppressed)
			}
			backoff = nextBackoff(backoff)
			time.Sleep(backoff)
			continue
		}
		backoff = 0
		src, ok := peerAddr(peer)
		if !ok {
			continue
		}
		if r, ok := parseReply(c.v6, buf[:n]); ok {
			c.deliver(src, r, at)
		}
	}
}

func isClosed(err error) bool {
	return errors.Is(err, net.ErrClosed)
}

// peerAddr extracts the IP from the address types the two socket kinds use.
func peerAddr(a net.Addr) (netip.Addr, bool) {
	var ip net.IP
	switch a := a.(type) {
	case *net.UDPAddr:
		ip = a.IP
	case *net.IPAddr:
		ip = a.IP
	default:
		return netip.Addr{}, false
	}
	addr, ok := netip.AddrFromSlice(ip)
	return addr.Unmap(), ok
}

// deliver hands a reply to the attempt waiting for it and reports whether
// there was one. A reply for another process, for an attempt that has
// already timed out, or a duplicate of one already delivered matches nothing
// and is dropped.
func (c *conn) deliver(src netip.Addr, r reply, at time.Time) bool {
	if r.token != c.token || (c.checkID && r.id != c.id) {
		return false
	}
	key := waitKey{addr: src, seq: r.seq, counter: r.counter}
	c.mu.Lock()
	ch, ok := c.waiters[key]
	delete(c.waiters, key)
	c.mu.Unlock()
	if ok {
		ch <- at // buffered, never blocks
	}
	return ok
}

// ping sends one echo request and waits for its reply. It reports the round
// trip time, or false if no matching reply arrived within timeout of the
// send, the send failed, or ctx ended.
func (c *conn) ping(ctx context.Context, dst netip.Addr, counter uint64, timeout time.Duration) (time.Duration, bool) {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	c.seq++
	seq := c.seq
	key := waitKey{addr: dst.WithZone(""), seq: seq, counter: counter}
	c.waiters[key] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiters, key)
		c.mu.Unlock()
	}()

	packet, err := buildEcho(c.v6, c.id, seq, c.token, counter)
	if err != nil {
		return 0, false
	}
	var to net.Addr = &net.UDPAddr{IP: dst.AsSlice(), Zone: dst.Zone()}
	if c.mode == ModeRaw {
		to = &net.IPAddr{IP: dst.AsSlice(), Zone: dst.Zone()}
	}

	sent := time.Now() // immediately before the send syscall
	if _, err := c.pc.WriteTo(packet, to); err != nil {
		// Still a lost attempt, but logged, so a local fault (a firewall
		// rule, IPv6 gone from the host) can be told from a dead target.
		if ok, n := c.sendLog.allow(errKey(err), time.Now()); ok {
			slog.Warn("ICMP send failed", "dst", dst, "ipv6", c.v6, "err", err, "suppressed", n)
		}
		return 0, false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case at := <-ch:
		rtt := at.Sub(sent)
		return rtt, rtt <= timeout
	case <-timer.C:
	case <-ctx.Done():
	}
	return c.settle(key, ch, sent, timeout)
}

// settle decides an attempt whose timer fired or whose ctx ended. select
// picks at random among ready cases, so a reply may be ready too: if deliver
// has already removed the waiter, it has claimed a reply and sends its
// arrival time on ch without blocking (ch is buffered), and that time decides
// the attempt. Otherwise the waiter is removed here, so any later reply finds
// nothing.
func (c *conn) settle(key waitKey, ch chan time.Time, sent time.Time, timeout time.Duration) (time.Duration, bool) {
	c.mu.Lock()
	_, waiting := c.waiters[key]
	delete(c.waiters, key)
	c.mu.Unlock()
	if waiting {
		return 0, false
	}
	rtt := (<-ch).Sub(sent)
	return rtt, rtt <= timeout
}

// socket is the operating-system socket under the ICMP wrapper.
func (c *conn) socket() net.PacketConn {
	if c.v6 {
		return c.pc.IPv6PacketConn().PacketConn
	}
	return c.pc.IPv4PacketConn().PacketConn
}

func (c *conn) close() {
	c.pc.Close()
}
