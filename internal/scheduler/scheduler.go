// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package scheduler fires one round per target per interval and hands each
// measured round to the sink.
package scheduler

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/neverprepared/wisping/internal/config"
	"github.com/neverprepared/wisping/internal/probe"
	"github.com/neverprepared/wisping/internal/round"
	"github.com/neverprepared/wisping/internal/sink"
)

const (
	// DefaultMaxRounds is the cap on rounds running at once.
	DefaultMaxRounds = 512

	// Source tags every round measured by this process.
	Source = "local"

	// lateLimit is how far past its slot a round may still start. A slot
	// reached later than this (the machine slept, or the clock was stepped)
	// is missed: rounds never start late.
	lateLimit = time.Second

	// maxWait caps one timer wait. Timers run on the monotonic clock, which
	// stops while the machine sleeps, so a runner that slept through a
	// suspend would otherwise wait out what was left of its old timer, up to
	// a whole interval, before looking at the wall clock again.
	maxWait = 5 * time.Second

	// jumpLimit is how far wall-clock and monotonic elapsed time may differ
	// over a round before the round is discarded.
	jumpLimit = 2 * time.Second
)

// Options configure a Scheduler.
type Options struct {
	// Probes maps a config probe name ("icmp") to its implementation. A
	// target whose probe is missing is not scheduled.
	Probes map[string]probe.Probe
	// Resolver looks names up. Nil selects net.DefaultResolver.
	Resolver probe.Resolver
	// Sink receives every measured round.
	Sink sink.Sink
	// MaxRounds caps the rounds running at once. Zero selects
	// DefaultMaxRounds.
	MaxRounds int
}

// Stats are counters since the Scheduler was created, plus two gauges.
type Stats struct {
	Targets int // targets being scheduled now
	Running int // rounds in flight now

	Stored        uint64 // rounds handed to the sink
	Answered      uint64 // attempts in stored rounds that got an answer
	SkippedBusy   uint64 // slots skipped: the target's previous round was still running
	SkippedCap    uint64 // slots skipped: MaxRounds rounds were already running
	Missed        uint64 // slots that passed while the machine slept or the clock was stepped
	Unmeasured    uint64 // rounds discarded: the probe could not measure
	ClockJumps    uint64 // rounds discarded: the clock jumped or the machine slept
	Cancelled     uint64 // rounds discarded: cut short by Stop
	ResolveFailed uint64 // rounds stored as total loss: the name did not resolve
}

// Scheduler runs rounds. Create one with New, give it targets with Apply and
// end it with Stop. It is safe for concurrent use.
type Scheduler struct {
	opts Options
	max  int
	now  func() time.Time     // wall clock, without a monotonic reading
	mono func() time.Duration // monotonic clock

	ctx    context.Context // ends at Stop; every round runs under it
	cancel context.CancelFunc
	wg     sync.WaitGroup // runners and rounds

	mu         sync.Mutex
	stopped    bool
	runners    map[string]*runner
	busy       map[string]bool // target ID -> a round is in flight
	unresolved map[string]bool // target ID -> its last resolution failed
	capped     map[string]bool // target ID -> its last slot was skipped for the cap
	stats      Stats           // counters only; the gauges are computed
	running    int
}

// runner is one target's timer loop.
type runner struct {
	target *config.Target // what it was started with
	cancel context.CancelFunc
}

// New returns a Scheduler with no targets.
func New(opts Options) *Scheduler {
	if opts.Resolver == nil {
		opts.Resolver = net.DefaultResolver
	}
	max := opts.MaxRounds
	if max <= 0 {
		max = DefaultMaxRounds
	}
	base := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		opts:       opts,
		max:        max,
		now:        func() time.Time { return time.Now().Round(0) },
		mono:       func() time.Duration { return time.Since(base) },
		ctx:        ctx,
		cancel:     cancel,
		runners:    map[string]*runner{},
		busy:       map[string]bool{},
		unresolved: map[string]bool{},
		capped:     map[string]bool{},
	}
}

// expectedRounds is how many rounds are expected to be running at once if
// every round takes its worst case.
func expectedRounds(targets []*config.Target) float64 {
	var sum float64
	for _, t := range targets {
		sum += float64(t.WorstCaseRound()) / float64(t.Settings.Interval)
	}
	return sum
}

// Apply makes snap the set of targets being scheduled. A target that is
// unchanged (config.Target.SameProbing) keeps its timer and its phase. A removed target stops after the
// round it is running, and that round is still stored. A new or changed
// target starts at its next slot. Apply after Stop does nothing.
func (s *Scheduler) Apply(snap *config.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}

	want := make(map[string]*config.Target, len(snap.Targets))
	for _, t := range snap.Targets {
		want[t.ID] = t
	}
	for id, r := range s.runners {
		if t, ok := want[id]; !ok || !t.SameProbing(r.target) {
			r.cancel()
			delete(s.runners, id)
		}
	}
	for id := range s.unresolved {
		if _, ok := want[id]; !ok {
			delete(s.unresolved, id)
		}
	}
	for id := range s.capped {
		if _, ok := want[id]; !ok {
			delete(s.capped, id)
		}
	}

	var scheduled []*config.Target
	for _, t := range snap.Targets {
		p, ok := s.opts.Probes[t.Probe]
		if !ok {
			slog.Warn("target is not probed: this build has no such probe", "target", t.ID, "probe", t.Probe)
			continue
		}
		scheduled = append(scheduled, t)
		if _, ok := s.runners[t.ID]; ok {
			continue
		}
		ctx, cancel := context.WithCancel(s.ctx)
		s.runners[t.ID] = &runner{target: t, cancel: cancel}
		s.wg.Add(1)
		go s.run(ctx, t, p)
	}

	if exp := expectedRounds(scheduled); exp > float64(s.max) {
		slog.Warn("more rounds are expected to run at once than the cap allows; some will be skipped",
			"expected", int(exp+0.5), "cap", s.max)
	}
}

// Stop cancels every round in flight, discards their results and waits for
// them to return. It may be called more than once.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	s.stopped = true
	for id, r := range s.runners {
		r.cancel()
		delete(s.runners, id)
	}
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
}

// Stats returns the current counters.
func (s *Scheduler) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.Targets = len(s.runners)
	st.Running = s.running
	return st
}

func (s *Scheduler) count(f func(*Stats)) {
	s.mu.Lock()
	f(&s.stats)
	s.mu.Unlock()
}

// run is one target's loop: sleep until the next slot, fire, repeat. It
// sleeps in steps of at most maxWait and looks at the wall clock after each,
// so it notices within maxWait that the machine slept or the clock was
// stepped, in either direction.
func (s *Scheduler) run(ctx context.Context, t *config.Target, p probe.Probe) {
	defer s.wg.Done()
	interval := t.Settings.Interval
	offset := Offset(t.ID, interval)
	for {
		slot := NextSlot(s.now(), interval, offset)
		for {
			d := slot.Sub(s.now())
			if d <= 0 {
				break
			}
			timer := time.NewTimer(min(d, maxWait))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			// If the wall clock was stepped back meanwhile, an earlier slot
			// may now be next. If it went forward past the slot, the loop
			// ends and the slot is found to be late below.
			if next := NextSlot(s.now(), interval, offset); next.Before(slot) {
				slot = next
			}
		}
		if ctx.Err() != nil {
			return
		}
		if late := s.now().Sub(slot); late > lateLimit {
			// This slot, and every later one that has also passed.
			missed := 1 + uint64(late/interval)
			s.count(func(st *Stats) { st.Missed += missed })
			slog.Debug("slots missed", "target", t.ID, "first", slot, "late", late, "missed", missed)
			continue
		}
		s.fire(ctx, t, p, slot)
	}
}

// fire starts the round for a slot, or skips the slot. Rounds never queue.
// ctx is the runner's: Apply and Stop cancel it while holding s.mu, so
// checking it under the same lock means a runner that has been told to stop
// never starts one more round.
func (s *Scheduler) fire(ctx context.Context, t *config.Target, p probe.Probe, slot time.Time) {
	s.mu.Lock()
	if ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	switch {
	case s.busy[t.ID]:
		s.stats.SkippedBusy++
		s.mu.Unlock()
		slog.Debug("slot skipped: previous round still running", "target", t.ID, "slot", slot)
		return
	case s.running >= s.max:
		s.stats.SkippedCap++
		first := !s.capped[t.ID]
		s.capped[t.ID] = true
		s.mu.Unlock()
		if first {
			// Offsets are fixed and rounds take much the same time, so the
			// target that finds the cap full at one slot tends to find it
			// full at every slot. Say which target it is, once.
			slog.Warn("target is being skipped: the cap on rounds running at once is reached; it may stay skipped while the load lasts",
				"target", t.ID, "cap", s.max)
		}
		return
	}
	recovered := s.capped[t.ID]
	delete(s.capped, t.ID)
	s.busy[t.ID] = true
	s.running++
	s.wg.Add(1)
	s.mu.Unlock()
	if recovered {
		slog.Info("target is no longer skipped for the cap", "target", t.ID)
	}
	go s.round(t, p, slot)
}

// round runs one round and stores it unless it must be discarded.
func (s *Scheduler) round(t *config.Target, p probe.Probe, slot time.Time) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.busy, t.ID)
		s.running--
		s.mu.Unlock()
	}()

	startWall, startMono := s.now(), s.mono()
	res, resolved := s.measure(t, p)
	jump := s.now().Sub(startWall) - (s.mono() - startMono)

	switch {
	case s.ctx.Err() != nil:
		s.count(func(st *Stats) { st.Cancelled++ })
	case jump > jumpLimit || jump < -jumpLimit:
		// Timeouts that ran across a sleep are not loss on the network.
		s.count(func(st *Stats) { st.ClockJumps++ })
		slog.Debug("round discarded: the clock jumped or the machine slept", "target", t.ID, "slot", slot, "jump", jump)
	case res.Unmeasured:
		s.count(func(st *Stats) { st.Unmeasured++ })
	default:
		s.opts.Sink.Put(round.Round{
			Target:  t.ID,
			Source:  Source,
			Time:    slot.Unix(),
			Sent:    res.Sent,
			Lost:    res.Lost,
			Timings: res.Timings,
		})
		s.count(func(st *Stats) {
			st.Stored++
			st.Answered += uint64(res.Sent - res.Lost)
			if !resolved {
				st.ResolveFailed++
			}
		})
	}
}

// measure resolves the target and runs the probe. A name that does not
// resolve is total loss, by design: see the spec, "Name resolution".
func (s *Scheduler) measure(t *config.Target, p probe.Probe) (res probe.Result, resolved bool) {
	addr, err := probe.Resolve(s.ctx, s.opts.Resolver, host(t), t.Settings.Family)
	s.noteResolve(t.ID, err)
	if err != nil {
		return probe.AllLost(t.Settings.Pings), false
	}
	return p.Round(s.ctx, probe.ResolvedTarget{Target: t, Addr: addr}, probe.SettingsFor(t)), true
}

// noteResolve logs when a target's resolution starts failing and when it
// recovers, not on every round.
func (s *Scheduler) noteResolve(id string, err error) {
	if err != nil && s.ctx.Err() != nil {
		return // cut short by Stop; says nothing about the name
	}
	s.mu.Lock()
	was := s.unresolved[id]
	if err != nil {
		s.unresolved[id] = true
	} else {
		delete(s.unresolved, id)
	}
	s.mu.Unlock()
	switch {
	case err != nil && !was:
		slog.Warn("name resolution failed; rounds are recorded as total loss until it recovers", "target", id, "err", err)
	case err == nil && was:
		slog.Info("name resolution recovered", "target", id)
	}
}

// host is the name or address a target's round resolves: the host for icmp
// and tcp, the resolver's own host for dns, the URL's host for http.
func host(t *config.Target) string {
	switch t.Probe {
	case "dns":
		if _, err := netip.ParseAddr(t.Resolver); err == nil {
			return t.Resolver
		}
		if h, _, err := net.SplitHostPort(t.Resolver); err == nil {
			return h
		}
		return t.Resolver
	case "http":
		u, err := url.Parse(t.URL)
		if err != nil {
			return ""
		}
		return u.Hostname()
	default:
		return t.Host
	}
}
