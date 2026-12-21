// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neverprepared/wisping/internal/probe"
)

// Engine is the ICMP probe. One Engine serves every ICMP target: it owns one
// socket per address family, opened the first time a target of that family
// is probed. It is safe for concurrent use.
type Engine struct {
	token   uint64                                     // random per process; marks our packets
	counter atomic.Uint64                              // one per attempt, never reused
	openFn  func(v6 bool, token uint64) (*conn, error) // open; replaced in tests

	mu     sync.Mutex
	conns  [2]*conn // index 0 is IPv4, 1 is IPv6
	warned [2]bool  // an open failure has been logged for this family
}

var _ probe.Probe = (*Engine)(nil)

// New returns an Engine. No socket is opened until the first round.
func New() (*Engine, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	return &Engine{token: binary.BigEndian.Uint64(b[:]), openFn: open}, nil
}

func family(v6 bool) int {
	if v6 {
		return 1
	}
	return 0
}

// conn returns the socket for a family, opening it on first use. A failure
// is logged once and retried on the next round, so granting the permission
// later takes effect without a restart.
func (e *Engine) conn(v6 bool) (*conn, error) {
	i := family(v6)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.conns[i] != nil {
		return e.conns[i], nil
	}
	c, err := e.openFn(v6, e.token)
	if err != nil {
		if !e.warned[i] {
			e.warned[i] = true
			slog.Error("ICMP probing is unavailable", "ipv6", v6, "err", err)
		}
		return nil, err
	}
	if e.warned[i] {
		slog.Info("ICMP probing is available again", "ipv6", v6)
	}
	e.warned[i] = false
	e.conns[i] = c
	slog.Info("opened ICMP socket", "ipv6", v6, "mode", string(c.mode))
	return c, nil
}

// Mode reports how the socket for a family was opened, or "" if it has not
// been opened (no target of that family probed yet, or opening failed).
func (e *Engine) Mode(v6 bool) Mode {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c := e.conns[family(v6)]; c != nil {
		return c.mode
	}
	return ""
}

// Close closes the sockets. Rounds in flight finish with their remaining
// attempts lost.
func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, c := range e.conns {
		if c != nil {
			c.close()
			e.conns[i] = nil
		}
	}
}

// Round implements probe.Probe.
func (e *Engine) Round(ctx context.Context, t probe.ResolvedTarget, s probe.RoundSettings) probe.Result {
	// A 4-in-6 address goes to the IPv4 socket, where replies (whose source
	// peerAddr unmaps) can match it.
	addr := t.Addr.Unmap()
	if !addr.IsValid() {
		return probe.Unmeasured(s.Pings)
	}
	c, err := e.conn(addr.Is6())
	if err != nil {
		// Our own fault, already logged: the target was not measured.
		return probe.Unmeasured(s.Pings)
	}

	type outcome struct {
		rtt time.Duration
		ok  bool
	}
	outcomes := make([]outcome, s.Pings)
	start := time.Now()
	var wg sync.WaitGroup
	for k := 0; k < s.Pings; k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !sleepUntil(ctx, start.Add(time.Duration(k)*s.Spacing)) {
				return
			}
			rtt, ok := c.ping(ctx, addr, e.counter.Add(1), s.Timeout)
			outcomes[k] = outcome{rtt, ok}
		}()
	}
	wg.Wait()

	res := probe.Result{Sent: s.Pings}
	for _, o := range outcomes {
		if o.ok {
			res.Timings = append(res.Timings, o.rtt)
		} else {
			res.Lost++
		}
	}
	// Attempts cut short by ctx were not lost on the network.
	res.Unmeasured = ctx.Err() != nil
	return res
}

// sleepUntil waits for the given moment and reports whether it arrived
// before ctx ended.
func sleepUntil(ctx context.Context, at time.Time) bool {
	d := time.Until(at)
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
