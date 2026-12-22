// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package scheduler

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/neverprepared/wisping/internal/config"
	"github.com/neverprepared/wisping/internal/probe"
	"github.com/neverprepared/wisping/internal/round"
	"github.com/neverprepared/wisping/internal/sink"
)

// These tests run inside synctest bubbles: time.Now, timers and time.Sleep
// use a fake clock that starts at 2000-01-01 00:00:00 UTC and advances only
// when every goroutine is blocked, so they are exact and take no real time.

// fakeProbe takes dur per round and answers every attempt in 1 ms, unless
// result says otherwise.
type fakeProbe struct {
	dur    time.Duration
	result func(s probe.RoundSettings) probe.Result
	during func(call int) // runs in the middle of each round

	mu      sync.Mutex
	calls   int
	running int
	maxRun  int
}

func (f *fakeProbe) Round(ctx context.Context, t probe.ResolvedTarget, s probe.RoundSettings) probe.Result {
	f.mu.Lock()
	f.calls++
	call := f.calls
	f.running++
	f.maxRun = max(f.maxRun, f.running)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.running--
		f.mu.Unlock()
	}()

	select {
	case <-ctx.Done():
		return probe.Unmeasured(s.Pings)
	case <-time.After(f.dur):
	}
	if f.during != nil {
		f.during(call)
	}
	if f.result != nil {
		return f.result(s)
	}
	res := probe.Result{Sent: s.Pings}
	for range s.Pings {
		res.Timings = append(res.Timings, time.Millisecond)
	}
	return res
}

func (f *fakeProbe) stats() (calls, maxRun int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.maxRun
}

// collector is a sink that keeps what it is given.
type collector struct {
	mu     sync.Mutex
	rounds []round.Round
}

func (c *collector) Put(r round.Round) {
	c.mu.Lock()
	c.rounds = append(c.rounds, r)
	c.mu.Unlock()
}

// times returns the slot times stored for one target, in arrival order.
func (c *collector) times(target string) []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []int64
	for _, r := range c.rounds {
		if r.Target == target {
			out = append(out, r.Time)
		}
	}
	return out
}

var _ sink.Sink = (*collector)(nil)

func tgt(id string, interval time.Duration) *config.Target {
	return &config.Target{
		ID: id, Probe: "fake", Host: "192.0.2.1",
		Settings: config.Settings{
			Interval: interval, Pings: 3, Spacing: time.Second, Timeout: time.Second, Family: "auto",
		},
	}
}

func snap(ts ...*config.Target) *config.Snapshot {
	return &config.Snapshot{Targets: ts}
}

func newSched(p probe.Probe, c *collector) *Scheduler {
	return New(Options{Probes: map[string]probe.Probe{"fake": p}, Sink: c})
}

// slotsFrom lists the Unix-second slot times of a target from now on.
func slotsFrom(now time.Time, id string, interval time.Duration, n int) []int64 {
	var out []int64
	for range n {
		now = NextSlot(now, interval, Offset(id, interval))
		out = append(out, now.Unix())
	}
	return out
}

func equal(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// odd is added to sleeps so that no test instant coincides with a slot,
// which is always on a whole millisecond.
const odd = 500 * time.Microsecond

func TestFiresOncePerSlotAndStampsTheSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		p, c := &fakeProbe{dur: time.Second}, &collector{}
		s := newSched(p, c)
		want := slotsFrom(time.Now(), "a", interval, 5)

		s.Apply(snap(tgt("a", interval)))
		// Five slots have passed after 50 s, and the fifth round (1 s long)
		// has finished after 51 s.
		time.Sleep(51*time.Second + odd)
		s.Stop()

		if got := c.times("a"); !equal(got, want) {
			t.Fatalf("stored slots %v, want %v", got, want)
		}
		r := c.rounds[0]
		if r.Source != "local" || r.Sent != 3 || r.Lost != 0 || len(r.Timings) != 3 {
			t.Fatalf("stored round %+v", r)
		}
		if st := s.Stats(); st.Stored != 5 || st.Answered != 15 || st.SkippedBusy+st.SkippedCap+st.Missed+st.ClockJumps+st.Unmeasured != 0 {
			t.Fatalf("stats %+v", st)
		}
	})
}

func TestSkipsASlotWhileThePreviousRoundRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		p, c := &fakeProbe{dur: 15 * time.Second}, &collector{}
		s := newSched(p, c)
		all := slotsFrom(time.Now(), "a", interval, 6)

		s.Apply(snap(tgt("a", interval)))
		// Wherever the first slot falls in the first 10 s: rounds start at
		// slots 0, 2, 4 and 6, and slots 1, 3 and 5 find one running. The
		// round of slot 4 ends at most 65 s in, so it is stored; the round
		// of slot 6 is still running at 70 s and is cancelled; slot 7 is
		// later than 70 s.
		time.Sleep(70*time.Second + odd)
		s.Stop()

		want := []int64{all[0], all[2], all[4]}
		if got := c.times("a"); !equal(got, want) {
			t.Fatalf("stored slots %v, want %v", got, want)
		}
		if st := s.Stats(); st.SkippedBusy != 3 {
			t.Fatalf("SkippedBusy = %d, want 3 (stats %+v)", st.SkippedBusy, st)
		}
	})
}

func TestCapLimitsRoundsRunningAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		p, c := &fakeProbe{dur: 9 * time.Second}, &collector{}
		s := New(Options{Probes: map[string]probe.Probe{"fake": p}, Sink: c, MaxRounds: 1})

		s.Apply(snap(tgt("a", interval), tgt("b", interval), tgt("c", interval)))
		time.Sleep(60*time.Second + odd)
		s.Stop()

		calls, maxRun := p.stats()
		st := s.Stats()
		if maxRun != 1 {
			t.Fatalf("%d rounds ran at once with a cap of 1", maxRun)
		}
		// 18 slots passed; 9 s rounds leave room for at most one per 10 s.
		if calls < 5 || calls > 6 {
			t.Fatalf("%d rounds ran, want 5 or 6", calls)
		}
		if st.SkippedCap != uint64(18-calls) || st.SkippedBusy != 0 {
			t.Fatalf("stats %+v with %d rounds run", st, calls)
		}
	})
}

func TestDiscardsARoundAcrossAClockJump(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		var skew atomic.Int64
		p, c := &fakeProbe{dur: time.Second}, &collector{}
		// The wall clock leaps a minute during the first round, as it does
		// when the machine sleeps; the monotonic clock does not.
		p.during = func(call int) {
			if call == 1 {
				skew.Store(int64(time.Minute))
			}
		}
		s := newSched(p, c)
		s.now = func() time.Time { return time.Now().Round(0).Add(time.Duration(skew.Load())) }
		first := slotsFrom(time.Now(), "a", interval, 1)[0]

		s.Apply(snap(tgt("a", interval)))
		time.Sleep(45*time.Second + odd)
		s.Stop()

		st := s.Stats()
		if st.ClockJumps != 1 {
			t.Fatalf("ClockJumps = %d, want 1 (stats %+v)", st.ClockJumps, st)
		}
		got := c.times("a")
		if len(got) < 2 {
			t.Fatalf("only %d rounds stored after the jump", len(got))
		}
		off := int64(Offset("a", interval) / time.Second)
		for _, ts := range got {
			if ts == first {
				t.Fatalf("the round that spanned the jump was stored")
			}
			if (ts-off)%10 != 0 {
				t.Fatalf("slot %d is off phase after the jump", ts)
			}
		}
	})
}

// TestClockJumpLimit moves the wall clock during a round and stops as soon
// as the round is over, so the only question is whether it was stored.
func TestClockJumpLimit(t *testing.T) {
	cases := []struct {
		name   string
		jump   time.Duration
		stored bool
	}{
		{"2.5 s forward is a jump", 2500 * time.Millisecond, false},
		{"2.5 s back is a jump", -2500 * time.Millisecond, false},
		{"1.5 s forward is not", 1500 * time.Millisecond, true},
		{"1.5 s back is not", -1500 * time.Millisecond, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const interval = 10 * time.Second
				var skew atomic.Int64
				p, col := &fakeProbe{dur: time.Second}, &collector{}
				p.during = func(int) { skew.Store(int64(c.jump)) }
				s := newSched(p, col)
				s.now = func() time.Time { return time.Now().Round(0).Add(time.Duration(skew.Load())) }
				first := NextSlot(time.Now(), interval, Offset("a", interval))

				s.Apply(snap(tgt("a", interval)))
				time.Sleep(time.Until(first) + time.Second + 100*time.Millisecond)
				s.Stop()

				st := s.Stats()
				if c.stored && (st.Stored != 1 || st.ClockJumps != 0 || len(col.times("a")) != 1) {
					t.Fatalf("stats %+v: the round should have been stored", st)
				}
				if !c.stored && (st.Stored != 0 || st.ClockJumps != 1) {
					t.Fatalf("stats %+v: the round should have been discarded as a clock jump", st)
				}
			})
		})
	}
}

// TestNoticesASleepWithinMaxWait puts the machine to sleep for 65 minutes
// while a target with a 5 minute interval waits for its slot. The timer the
// runner was sleeping on does not advance during the sleep, so without the
// maxWait recheck it would fire up to a whole interval after the wake, and
// the slot that came up meanwhile would be lost and uncounted.
func TestNoticesASleepWithinMaxWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 5 * time.Minute
		const asleep = 13 * interval
		var skew atomic.Int64
		p, c := &fakeProbe{dur: time.Second}, &collector{}
		s := newSched(p, c)
		s.now = func() time.Time { return time.Now().Round(0).Add(time.Duration(skew.Load())) }
		first := NextSlot(time.Now(), interval, Offset("a", interval))
		if time.Until(first) <= 2*maxWait {
			t.Fatalf("the first slot is only %v away; this test needs a target whose slot is further off", time.Until(first))
		}

		s.Apply(snap(tgt("a", interval)))
		synctest.Wait() // the runner is asleep, waiting for first
		skew.Store(int64(asleep))
		// On waking, 13 slots have passed: first and the 12 after it. The
		// next one, first+asleep, is still ahead and must be run on time.
		time.Sleep(time.Until(first) + time.Second + odd)
		s.Stop()

		if got, want := c.times("a"), []int64{first.Add(asleep).Unix()}; !equal(got, want) {
			t.Fatalf("stored slots %v, want %v: the first slot after waking was not run", got, want)
		}
		if st := s.Stats(); st.Missed != 13 || st.ClockJumps != 0 {
			t.Fatalf("stats %+v, want 13 missed slots", st)
		}
	})
}

func TestStartsAHalfSecondLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		var skew atomic.Int64
		p, c := &fakeProbe{dur: time.Second}, &collector{}
		s := newSched(p, c)
		s.now = func() time.Time { return time.Now().Round(0).Add(time.Duration(skew.Load())) }
		// The second slot, so that there is always room before it.
		slot := NextSlot(time.Now(), interval, Offset("a", interval)).Add(interval)
		if last := time.Until(slot) % maxWait; last != 0 && last <= time.Second {
			t.Fatalf("the runner's last wait before the slot is only %v; this test needs it longer than 1 s, so the step lands inside it", last)
		}

		s.Apply(snap(tgt("a", interval)))
		// During the runner's last wait before the slot, the wall clock
		// steps half a second forward: it wakes 0.5 s late, inside the limit.
		time.Sleep(time.Until(slot) - time.Second)
		skew.Store(int64(500 * time.Millisecond))
		time.Sleep(3 * time.Second)
		s.Stop()

		got := c.times("a")
		if len(got) != 2 || got[1] != slot.Unix() {
			t.Fatalf("stored slots %v, want two, the second being %d started half a second late", got, slot.Unix())
		}
		if st := s.Stats(); st.Missed != 0 || st.ClockJumps != 0 {
			t.Fatalf("stats %+v", st)
		}
	})
}

func TestMissesASlotItWokeTooLateFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		var skew atomic.Int64
		p, c := &fakeProbe{dur: time.Second}, &collector{}
		s := newSched(p, c)
		s.now = func() time.Time { return time.Now().Round(0).Add(time.Duration(skew.Load())) }
		first := slotsFrom(time.Now(), "a", interval, 1)[0]
		if d := time.Until(NextSlot(time.Now(), interval, Offset("a", interval))); d > maxWait {
			t.Fatalf("the first slot is %v away; this test needs it within one wait of %v, so the runner sleeps straight through to it", d, maxWait)
		}

		s.Apply(snap(tgt("a", interval)))
		synctest.Wait() // the runner is asleep, waiting for its first slot
		// The wall clock steps 1.5 s forward: the runner will wake 1.5 s
		// after its slot, just over the limit, too late to start the round.
		skew.Store(int64(1500 * time.Millisecond))
		time.Sleep(45*time.Second + odd)
		s.Stop()

		st := s.Stats()
		if st.Missed != 1 || st.ClockJumps != 0 {
			t.Fatalf("stats %+v, want one missed slot", st)
		}
		got := c.times("a")
		if len(got) < 3 {
			t.Fatalf("only %d rounds stored", len(got))
		}
		for i, ts := range got {
			if ts == first {
				t.Fatal("the missed slot was run late")
			}
			if i > 0 && ts-got[i-1] != 10 {
				t.Fatalf("slots %v are not one interval apart", got)
			}
		}
	})
}

func TestClockSteppedBackPicksUpTheEarlierSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		var skew atomic.Int64
		p, c := &fakeProbe{dur: time.Second}, &collector{}
		s := newSched(p, c)
		s.now = func() time.Time { return time.Now().Round(0).Add(time.Duration(skew.Load())) }
		first := NextSlot(time.Now(), interval, Offset("a", interval))

		s.Apply(snap(tgt("a", interval)))
		synctest.Wait() // the runner is asleep, waiting for first
		// The wall clock steps back 25 s. When the runner wakes, first is
		// 25 s away again and two earlier slots lie before it. It must run
		// those, not sleep through them.
		skew.Store(-int64(25 * time.Second))
		time.Sleep(time.Until(first) + 25*time.Second + time.Second + odd)
		s.Stop()

		want := []int64{first.Unix() - 20, first.Unix() - 10, first.Unix()}
		if got := c.times("a"); !equal(got, want) {
			t.Fatalf("stored slots %v, want %v", got, want)
		}
		if st := s.Stats(); st.Missed != 0 || st.ClockJumps != 0 {
			t.Fatalf("stats %+v", st)
		}
	})
}

func TestUnmeasuredRoundIsNotStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, c := &fakeProbe{dur: time.Millisecond}, &collector{}
		p.result = func(s probe.RoundSettings) probe.Result { return probe.Unmeasured(s.Pings) }
		s := newSched(p, c)

		s.Apply(snap(tgt("a", 10*time.Second)))
		time.Sleep(25*time.Second + odd)
		s.Stop()

		if len(c.rounds) != 0 {
			t.Fatalf("stored %+v", c.rounds)
		}
		if st := s.Stats(); st.Unmeasured < 2 || st.Stored != 0 {
			t.Fatalf("stats %+v", st)
		}
	})
}

type failingResolver struct{ err error }

func (r failingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, r.err
}

func TestUnresolvedNameIsStoredAsTotalLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, c := &fakeProbe{dur: time.Millisecond}, &collector{}
		s := New(Options{
			Probes:   map[string]probe.Probe{"fake": p},
			Resolver: failingResolver{errors.New("no such host")},
			Sink:     c,
		})
		target := tgt("a", 10*time.Second)
		target.Host = "name.invalid"

		s.Apply(snap(target))
		time.Sleep(25*time.Second + odd)
		s.Stop()

		if calls, _ := p.stats(); calls != 0 {
			t.Fatalf("the probe ran %d times without an address", calls)
		}
		if len(c.rounds) < 2 {
			t.Fatalf("stored %d rounds", len(c.rounds))
		}
		for _, r := range c.rounds {
			if r.Sent != 3 || r.Lost != 3 || len(r.Timings) != 0 {
				t.Fatalf("stored %+v, want 3 sent and 3 lost", r)
			}
		}
		if st := s.Stats(); st.ResolveFailed != st.Stored || st.Answered != 0 {
			t.Fatalf("stats %+v", st)
		}
	})
}

func TestReloadLeavesUnchangedTargetsUndisturbed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ten, twenty = 10 * time.Second, 20 * time.Second
		p, c := &fakeProbe{dur: 2 * time.Second}, &collector{}
		s := newSched(p, c)
		start := time.Now()
		wantA := slotsFrom(start, "a", ten, 9)

		s.Apply(snap(tgt("a", ten), tgt("b", ten)))
		time.Sleep(25*time.Second + odd)

		// a is unchanged but for its title; b changes interval; c is new.
		a2 := tgt("a", ten)
		a2.Title = "renamed"
		a2.Settings.Renderer = "percentiles"
		reload := time.Now()
		s.Apply(snap(a2, tgt("b", twenty), tgt("c", ten)))
		if st := s.Stats(); st.Targets != 3 {
			t.Fatalf("Targets = %d, want 3", st.Targets)
		}
		time.Sleep(45*time.Second + odd)

		// b and c are removed.
		removed := time.Now()
		s.Apply(snap(a2))
		if st := s.Stats(); st.Targets != 1 {
			t.Fatalf("Targets = %d, want 1", st.Targets)
		}
		time.Sleep(22*time.Second + odd)
		s.Stop()

		if got := c.times("a"); !equal(got, wantA) {
			t.Fatalf("a: stored slots %v, want %v: a reload disturbed it", got, wantA)
		}

		// b: its 10 s slots up to the reload, then its 20 s slots.
		var wantB []int64
		for _, ts := range slotsFrom(start, "b", ten, 3) {
			if ts < reload.Unix() {
				wantB = append(wantB, ts)
			}
		}
		for _, ts := range slotsFrom(reload, "b", twenty, 3) {
			if ts < removed.Unix() {
				wantB = append(wantB, ts)
			}
		}
		if got := c.times("b"); !equal(got, wantB) {
			t.Fatalf("b: stored slots %v, want %v", got, wantB)
		}

		var wantC []int64
		for _, ts := range slotsFrom(reload, "c", ten, 6) {
			if ts < removed.Unix() {
				wantC = append(wantC, ts)
			}
		}
		if got := c.times("c"); !equal(got, wantC) || len(wantC) < 4 {
			t.Fatalf("c: stored slots %v, want %v", got, wantC)
		}
	})
}

func TestRemovedTargetFinishesItsRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		p, c := &fakeProbe{dur: 5 * time.Second}, &collector{}
		s := newSched(p, c)
		slot := NextSlot(time.Now(), interval, Offset("a", interval))

		s.Apply(snap(tgt("a", interval)))
		time.Sleep(time.Until(slot) + time.Second) // one second into its round
		s.Apply(snap())
		if st := s.Stats(); st.Targets != 0 || st.Running != 1 {
			t.Fatalf("stats %+v, want no targets and one round still running", st)
		}
		time.Sleep(30 * time.Second)
		s.Stop()

		if got := c.times("a"); !equal(got, []int64{slot.Unix()}) {
			t.Fatalf("stored slots %v, want only the round that was running", got)
		}
	})
}

func TestStopDiscardsRoundsInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		p, c := &fakeProbe{dur: 5 * time.Second}, &collector{}
		s := newSched(p, c)
		slot := NextSlot(time.Now(), interval, Offset("a", interval))

		s.Apply(snap(tgt("a", interval)))
		time.Sleep(time.Until(slot) + time.Second)
		s.Stop()
		s.Stop() // harmless
		s.Apply(snap(tgt("b", interval)))

		if len(c.rounds) != 0 {
			t.Fatalf("stored %+v", c.rounds)
		}
		if st := s.Stats(); st.Cancelled != 1 || st.Running != 0 || st.Targets != 0 {
			t.Fatalf("stats %+v", st)
		}
	})
}

func TestTargetWithUnknownProbeIsNotScheduled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, c := &fakeProbe{dur: time.Millisecond}, &collector{}
		s := newSched(p, c)
		other := tgt("b", 10*time.Second)
		other.Probe = "tcp"

		s.Apply(snap(tgt("a", 10*time.Second), other))
		if st := s.Stats(); st.Targets != 1 {
			t.Fatalf("Targets = %d, want 1", st.Targets)
		}
		time.Sleep(15 * time.Second)
		s.Stop()
		if len(c.times("b")) != 0 {
			t.Fatal("a target with no probe was run")
		}
	})
}

func TestExpectedRounds(t *testing.T) {
	// Worst case is 2 s resolution + 2 x 1 s spacing + 1 s timeout = 5 s.
	got := expectedRounds([]*config.Target{tgt("a", 10*time.Second), tgt("b", 20*time.Second)})
	if got != 0.75 {
		t.Fatalf("expectedRounds = %v, want 0.75", got)
	}
}

func TestHost(t *testing.T) {
	cases := []struct {
		t    config.Target
		want string
	}{
		{config.Target{Probe: "icmp", Host: "example.com"}, "example.com"},
		{config.Target{Probe: "tcp", Host: "192.0.2.1", Port: 443}, "192.0.2.1"},
		{config.Target{Probe: "dns", Resolver: "192.0.2.53"}, "192.0.2.53"},
		{config.Target{Probe: "dns", Resolver: "192.0.2.53:5353"}, "192.0.2.53"},
		{config.Target{Probe: "dns", Resolver: "2001:db8::53"}, "2001:db8::53"},
		{config.Target{Probe: "dns", Resolver: "[2001:db8::53]:5353"}, "2001:db8::53"},
		{config.Target{Probe: "dns", Resolver: "ns.example.com"}, "ns.example.com"},
		{config.Target{Probe: "dns", Resolver: "ns.example.com:53"}, "ns.example.com"},
		{config.Target{Probe: "http", URL: "https://example.com:8443/x"}, "example.com"},
		{config.Target{Probe: "http", URL: "http://[2001:db8::1]/"}, "2001:db8::1"},
	}
	for _, c := range cases {
		if got := host(&c.t); got != c.want {
			t.Errorf("host(%+v) = %q, want %q", c.t, got, c.want)
		}
	}
}
