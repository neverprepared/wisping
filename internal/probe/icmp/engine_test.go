// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/probe"
)

func target(addr string) probe.ResolvedTarget {
	return probe.ResolvedTarget{Addr: netip.MustParseAddr(addr)}
}

// engine returns an Engine whose socket for the family is open, or skips the
// test when this machine cannot open one (no permission, or no IPv6). With
// WISPING_REQUIRE_ICMP set, as in CI, a missing IPv4 socket fails the test
// instead, so the suite cannot pass by skipping everything.
func engine(t *testing.T, v6 bool) *Engine {
	t.Helper()
	e, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	if _, err := e.conn(v6); err != nil {
		if !v6 && os.Getenv("WISPING_REQUIRE_ICMP") != "" {
			t.Fatalf("WISPING_REQUIRE_ICMP is set but no ICMP socket can be opened: %v", err)
		}
		t.Skipf("cannot open an ICMP socket here: %v", err)
	}
	return e
}

func checkAllAnswered(t *testing.T, res probe.Result, pings int) {
	t.Helper()
	if res.Unmeasured {
		t.Fatalf("result = %+v: a completed round is marked unmeasured", res)
	}
	if res.Sent != pings || res.Lost != 0 || len(res.Timings) != pings {
		t.Fatalf("result = %+v; want %d sent, none lost", res, pings)
	}
	for _, d := range res.Timings {
		if d <= 0 || d > time.Second {
			t.Errorf("implausible loopback round trip: %v", d)
		}
	}
}

func TestRoundLoopbackIPv4(t *testing.T) {
	e := engine(t, false)
	res := e.Round(context.Background(), target("127.0.0.1"),
		probe.RoundSettings{Pings: 5, Spacing: 20 * time.Millisecond, Timeout: time.Second})
	checkAllAnswered(t, res, 5)
	m := e.Mode(false)
	if m != ModeDatagram && m != ModeRaw {
		t.Errorf("Mode = %q", m)
	}
	t.Logf("mode=%s", m)
	// CI runs this once with unprivileged sockets permitted and once with
	// them closed, as root, so that both ways of opening are exercised.
	if want := os.Getenv("WISPING_EXPECT_MODE"); want != "" && string(m) != want {
		t.Errorf("WISPING_EXPECT_MODE is %q but the IPv4 socket was opened in mode %q", want, m)
	}
}

func TestRoundLoopbackIPv6(t *testing.T) {
	e := engine(t, true)
	res := e.Round(context.Background(), target("::1"),
		probe.RoundSettings{Pings: 5, Spacing: 20 * time.Millisecond, Timeout: time.Second})
	checkAllAnswered(t, res, 5)
}

func TestRoundIsOpenLoop(t *testing.T) {
	e := engine(t, false)
	start := time.Now()
	res := e.Round(context.Background(), target("127.0.0.1"),
		probe.RoundSettings{Pings: 4, Spacing: 100 * time.Millisecond, Timeout: time.Second})
	elapsed := time.Since(start)
	checkAllAnswered(t, res, 4)
	// Three gaps of 100ms; answered attempts do not wait out their timeout.
	if elapsed < 300*time.Millisecond || elapsed > 700*time.Millisecond {
		t.Fatalf("round took %v, want a little over 300ms", elapsed)
	}
}

func TestRoundCountsSilenceAsLoss(t *testing.T) {
	e := engine(t, false)
	start := time.Now()
	// 192.0.2.0/24 is reserved for documentation and answers nothing.
	res := e.Round(context.Background(), target("192.0.2.1"),
		probe.RoundSettings{Pings: 3, Spacing: 50 * time.Millisecond, Timeout: 300 * time.Millisecond})
	elapsed := time.Since(start)
	if res.Sent != 3 || res.Lost != 3 || len(res.Timings) != 0 || res.Unmeasured {
		t.Fatalf("result = %+v; want 3 sent, 3 lost, measured", res)
	}
	// Open loop: 2 gaps plus one timeout, about 400ms.
	if elapsed > 800*time.Millisecond {
		t.Fatalf("round took %v; attempts must time out independently (a closed-loop round would take about 1s)", elapsed)
	}
	if elapsed < 300*time.Millisecond {
		msg := "round took %v: no attempt waited out its timeout, so this machine has no route to 192.0.2.1 and a timeout cannot be observed"
		if os.Getenv("WISPING_REQUIRE_ICMP") != "" {
			t.Fatalf(msg, elapsed)
		}
		t.Skipf(msg, elapsed)
	}
}

func TestRoundStopsWhenContextEnds(t *testing.T) {
	e := engine(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	res := e.Round(ctx, target("192.0.2.1"),
		probe.RoundSettings{Pings: 10, Spacing: 100 * time.Millisecond, Timeout: 5 * time.Second})
	elapsed := time.Since(start)
	if elapsed < 100*time.Millisecond {
		t.Fatalf("round took %v: it returned before its context ended at 150ms", elapsed)
	}
	if elapsed > time.Second {
		t.Fatalf("round took %v after its context ended at 150ms", elapsed)
	}
	if res.Sent != 10 || res.Lost != 10 {
		t.Fatalf("result = %+v; want every attempt lost", res)
	}
	if !res.Unmeasured {
		t.Fatalf("result = %+v; a round cut short by its context must be marked unmeasured", res)
	}
}

// With no socket the probe cannot send, so the round says nothing about the
// target: it must not look like a target losing every packet.
func TestRoundWithoutSocketIsUnmeasured(t *testing.T) {
	e, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	opens := 0
	e.openFn = func(v6 bool, token uint64) (*conn, error) {
		opens++
		return nil, errors.New("no socket for this test")
	}
	s := probe.RoundSettings{Pings: 4, Spacing: time.Millisecond, Timeout: time.Second}
	for range 2 {
		res := e.Round(context.Background(), target("127.0.0.1"), s)
		if !res.Unmeasured || res.Sent != 4 || res.Lost != 4 || len(res.Timings) != 0 {
			t.Fatalf("result = %+v; want 4 sent, 4 lost, unmeasured", res)
		}
	}
	if opens != 2 {
		t.Errorf("socket opened %d times over two rounds; each round must retry", opens)
	}
	e.mu.Lock()
	warned := e.warned[0]
	e.mu.Unlock()
	if !warned {
		t.Error("the open failure was not recorded as logged")
	}
	if m := e.Mode(false); m != "" {
		t.Errorf("Mode = %q with no socket, want empty", m)
	}
}

// Two engines model two processes pinging the same host at once. This is a
// smoke test that neither loses replies when both are busy on the same
// address. That a reply for another process is rejected is proven at the
// matcher level, in TestDeliverMatchesOnAddressSequenceAndCounter.
func TestConcurrentEnginesBothGetAllReplies(t *testing.T) {
	a, b := engine(t, false), engine(t, false)
	s := probe.RoundSettings{Pings: 20, Spacing: 5 * time.Millisecond, Timeout: time.Second}
	var wg sync.WaitGroup
	results := make([]probe.Result, 2)
	for i, e := range []*Engine{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = e.Round(context.Background(), target("127.0.0.1"), s)
		}()
	}
	wg.Wait()
	checkAllAnswered(t, results[0], 20)
	checkAllAnswered(t, results[1], 20)
	for i, e := range []*Engine{a, b} {
		c, _ := e.conn(false)
		c.mu.Lock()
		waiting := len(c.waiters)
		c.mu.Unlock()
		if waiting != 0 {
			t.Errorf("engine %d: %d waiters left registered after its round finished", i, waiting)
		}
	}
}

func TestSequenceNumbersRunOnAcrossRounds(t *testing.T) {
	e := engine(t, false)
	s := probe.RoundSettings{Pings: 3, Spacing: time.Millisecond, Timeout: time.Second}
	e.Round(context.Background(), target("127.0.0.1"), s)
	e.Round(context.Background(), target("127.0.0.1"), s)
	c, _ := e.conn(false)
	c.mu.Lock()
	seq, waiting := c.seq, len(c.waiters)
	c.mu.Unlock()
	if seq != 6 {
		t.Errorf("sequence counter = %d after two rounds of 3, want 6", seq)
	}
	if waiting != 0 {
		t.Errorf("%d waiters left registered after their rounds finished", waiting)
	}
}

func TestRoundAfterCloseReopens(t *testing.T) {
	e := engine(t, false)
	e.Close()
	if m := e.Mode(false); m != "" {
		t.Fatalf("Mode after Close = %q, want empty", m)
	}
	res := e.Round(context.Background(), target("127.0.0.1"),
		probe.RoundSettings{Pings: 2, Spacing: time.Millisecond, Timeout: time.Second})
	checkAllAnswered(t, res, 2)
}

// Resolve always unmaps, but Round is the public contract: a 4-in-6 target
// must go to the IPv4 socket, where its replies can match.
func TestRoundUnmapsTheTarget(t *testing.T) {
	e := engine(t, false)
	res := e.Round(context.Background(), target("::ffff:127.0.0.1"),
		probe.RoundSettings{Pings: 3, Spacing: 10 * time.Millisecond, Timeout: time.Second})
	checkAllAnswered(t, res, 3)
	if m := e.Mode(true); m != "" {
		t.Errorf("an IPv4-mapped target opened the IPv6 socket (Mode(true) = %q)", m)
	}
}

func TestRoundWithInvalidAddressIsUnmeasured(t *testing.T) {
	e, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	e.openFn = func(v6 bool, token uint64) (*conn, error) {
		t.Error("a round with no address opened a socket")
		return nil, errors.New("unexpected")
	}
	res := e.Round(context.Background(), probe.ResolvedTarget{},
		probe.RoundSettings{Pings: 3, Spacing: time.Millisecond, Timeout: time.Second})
	if !res.Unmeasured || res.Sent != 3 || res.Lost != 3 {
		t.Fatalf("result = %+v; want 3 sent, 3 lost, unmeasured", res)
	}
}
