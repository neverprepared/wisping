# Wisping Plan 2b: Scheduler and `wisping serve` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `wisping serve` probes the configured ICMP targets on schedule, stores every measured round, follows config changes without a restart, and runs under systemd as a non-root user.

**Architecture:** `internal/scheduler` runs one timer loop per target, fires a round at each wall-clock slot, and hands measured rounds to an `internal/sink.Sink`, which in v1 is the store. `config.Watcher` reloads the config file and gives each valid snapshot to the scheduler. `cmd/wisping serve` wires config, the ICMP engine, the scheduler and the store together and shuts them down in order.

**Tech Stack:** Go 1.27 standard library only, including `testing/synctest` for fake-clock tests. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-21-wisping-design.md`. Read sections 2 ("Architecture"), 5 ("Scheduling"), 6 ("Configuration", the last bullet) and 9 ("Operations") before starting. This plan implements the second half of build step 2 in section 14.

## Plan series

1. Foundation (merged)
2. a. ICMP probe (merged)
   **b. Scheduler, Sink, config watching, `wisping serve`, systemd unit (this plan)**
3. Query rules, HTTP API, Host protection, health, logging
4. UI shell and smoke renderer
5. TCP, DNS and HTTP probes
6. Rollup and retention jobs
7. Percentiles renderer and the switcher
8. Backup command, notices, packaging, documentation

## How this plan's code was produced

Every code block below was compiled and run before the plan was written, in a scratch checkout of `main` at `7d9b4ed`:

- macOS (arm64): `go test -race -count=1 ./...` passes, including the end-to-end `serve` test against 127.0.0.1.
- Linux container (kernel 7.2): `go test ./...` passes in datagram mode.
- Ubuntu 24.04 virtual machine with real systemd: `scripts/systemd-smoke.sh` passes. The service ran as the dynamic user `wisping`, opened a datagram socket with `ping_group_range` open and a raw socket (through the ambient capability) with it closed, reloaded on `systemctl reload`, and stored rounds in both modes.
- The scheduler tests were mutation-checked: removing the busy check, the cap, the late limit, the clock-jump rule, the unmeasured rule, the cancel rule, the step-back recomputation or the restart of a changed target each makes exactly the test written for it fail.

So a test that fails for you is far more likely a transcription slip or an environment difference than a wrong design. Compare your file with the plan before changing anything.

## Decisions this plan makes

The spec leaves these open, or this plan departs from it. Each is recorded in the spec by Task 6.

1. **Config watching polls.** The spec said the file's directory is watched. This plan checks the file by path every 2 seconds instead (identity, size, modification time). It needs no dependency, and it works where directory notifications do not: bind-mounted single files, network file systems, and atomically swapped symlinks. The cost is a delay of up to 2 seconds, and that an edit which keeps the size and lands inside the file system's timestamp resolution is not seen until `SIGHUP`.
2. **The cap on concurrent rounds is 512** and is not configurable. 500 targets at 20 pings a second apart every minute run about 185 rounds at once.
3. **A slot reached more than 1 second late is missed**, not run late. This is what happens to every target when a laptop wakes.
4. **`serve` has no `--listen` flag yet.** It arrives with the HTTP API in Plan 3; a flag that does nothing would mislead.
5. **A target whose probe is not built yet** (tcp, dns, http until Plan 5) is accepted by `check-config`, and `serve` logs a warning and does not schedule it.
6. **A name that stops resolving is logged when it starts failing and when it recovers**, not once a minute.
7. **Until the health endpoint exists**, `serve` logs once a minute, at warning level, how many rounds were skipped, discarded or dropped, and nothing when there were none.
8. **The launchd plist** named in spec section 9 is left to Plan 8 with the rest of the packaging.
9. **Kernel receive timestamps are not added in this plan, and the question stays open.** On loopback under load the measurement is inside the spec's limits, but the LAN case the spec asks for could not be measured here; see the spec, section 4.

## Global Constraints

- Module path `github.com/neverprepared/wisping`. Work on a branch named `feat/scheduler` created from `plan/02b-scheduler` (the branch that carries this plan), so one pull request delivers the plan and its code. Commit after every task. Do not push.
- Every `.go`, `.sql`, `.sh`, `.yml`, `.yaml` and `.service` file and the `Makefile` starts with these two lines in its comment syntax: `SPDX-License-Identifier: GPL-2.0-or-later` and `Copyright (C) 2026 The Wisping Authors`. `make lint` enforces both.
- **No new dependency.** `go.mod` and `go.sum` must not change in this plan. Never run `go get`.
- **Never open the upstream SmokePing source**, and never paste any of it into a prompt. Behaviour comes from the spec only.
- The Sink is the only path into storage (spec section 2, rule 1). The scheduler never imports `internal/store`.
- Rounds never queue and never start late. A slot that cannot run is skipped and counted (spec section 5).
- Loss that did not happen on the network is never recorded: a round that was unmeasured, cancelled, or spanned a clock jump is discarded, leaving a gap (spec sections 4 and 5).
- A name that does not resolve is recorded as total loss; this is intended (spec section 4, "Name resolution").
- A bad config reload never stops measurement (spec section 2, rule 3).
- Run `gofmt -w .` after writing or editing any Go file. `make lint` only sees git-tracked files, so `git add -A` before linting.
- Commit messages: imperative mood, say why.

## File Structure

| File | Responsibility |
|---|---|
| `internal/sink/sink.go` | `Sink`: the one path by which a round reaches storage; `Func` adapter |
| `internal/scheduler/slot.go` | `Offset`, `NextSlot`: where a target's slots fall on the wall clock |
| `internal/scheduler/scheduler.go` | `Scheduler`: `New`, `Apply`, `Stop`, `Stats`; one timer loop per target; skip, discard and store rules |
| `internal/scheduler/accuracy_test.go` | Opt-in measurement of timing accuracy against the system `ping` under load |
| `internal/config/config.go` (modify) | `Target.SameProbing`: whether a reload changed how a target is probed |
| `internal/config/watch.go` | `Watcher`: load, detect change, reload, keep the last valid snapshot |
| `cmd/wisping/serve.go` | The `serve` command: wiring, signals, periodic loss report, ordered shutdown |
| `cmd/wisping/main.go` (modify) | Dispatch `serve`; usage text |
| `packaging/systemd/wisping.service` | The unit: dynamic user, state directory, ambient `CAP_NET_RAW`, hardening |
| `scripts/systemd-smoke.sh` | Runs the unit in both ICMP socket modes and checks the outcome; used by CI |

---

### Task 1: Sink, slot arithmetic and `SameProbing`

Three small, independent pieces the scheduler is built from. One commit each.

**Files:**
- Create: `internal/sink/sink.go`, `internal/sink/sink_test.go`
- Create: `internal/scheduler/slot.go`, `internal/scheduler/slot_test.go`
- Modify: `internal/config/config.go` (add one method after the `Target` type)
- Modify: `internal/config/config_test.go` (add one import and one test)

**Interfaces:**
- Consumes: `round.Round` (`internal/round`); `(*store.Store).Put(r round.Round)`; `config.Target`, `config.Settings`.
- Produces:
  - `sink.Sink` interface with `Put(r round.Round)`; `sink.Func` adapter.
  - `scheduler.Offset(id string, interval time.Duration) time.Duration`
  - `scheduler.NextSlot(now time.Time, interval, offset time.Duration) time.Time`: the first slot strictly after `now`.
  - `(*config.Target).SameProbing(o *config.Target) bool`

- [ ] **Step 1: Write the sink test**

Create `internal/sink/sink_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package sink_test

import (
	"testing"

	"github.com/neverprepared/wisping/internal/round"
	"github.com/neverprepared/wisping/internal/sink"
	"github.com/neverprepared/wisping/internal/store"
)

// The store is the v1 sink; this fails to compile if it stops being one.
var _ sink.Sink = (*store.Store)(nil)

func TestFuncPassesTheRoundThrough(t *testing.T) {
	var got []round.Round
	var s sink.Sink = sink.Func(func(r round.Round) { got = append(got, r) })
	s.Put(round.Round{Target: "a", Source: "local", Time: 7, Sent: 1, Lost: 1})
	if len(got) != 1 || got[0].Target != "a" || got[0].Time != 7 {
		t.Fatalf("got %+v", got)
	}
}
```

- [ ] **Step 2: Run it and see it fail**

Run: `go test ./internal/sink/`
Expected: FAIL, the package `internal/sink` has no non-test Go files (or `undefined: sink.Sink`).

- [ ] **Step 3: Write the sink**

Create `internal/sink/sink.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package sink defines the one path by which a finished round reaches
// storage. In v1 the store is the sink. In v2 an agent's sink sends rounds
// over the network and the server feeds what it receives to the same store.
package sink

import "github.com/neverprepared/wisping/internal/round"

// Sink accepts a finished round. Put does not block on storage and reports
// no error: a sink that cannot keep a round counts the loss itself.
// Implementations are safe for concurrent use.
type Sink interface {
	Put(r round.Round)
}

// Func adapts a function to a Sink.
type Func func(r round.Round)

// Put calls f.
func (f Func) Put(r round.Round) { f(r) }
```

- [ ] **Step 4: Run it and see it pass, then commit**

Run: `gofmt -l . ; go test -race ./internal/sink/`
Expected: no file names printed, then `ok`.

```bash
git add -A
git commit -m "Add the Sink interface, the single path by which a round reaches storage"
```

- [ ] **Step 5: Write the slot tests**

Create `internal/scheduler/slot_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package scheduler

import (
	"fmt"
	"testing"
	"time"
)

func TestOffsetIsStableAndInsideTheInterval(t *testing.T) {
	const interval = 60 * time.Second
	seen := map[time.Duration]bool{}
	for i := range 200 {
		id := fmt.Sprintf("group/target-%d", i)
		o := Offset(id, interval)
		if o != Offset(id, interval) {
			t.Fatalf("%s: offset is not stable", id)
		}
		if o < 0 || o >= interval {
			t.Fatalf("%s: offset %s is outside [0, %s)", id, o, interval)
		}
		if o%time.Millisecond != 0 {
			t.Fatalf("%s: offset %s is not whole milliseconds", id, o)
		}
		seen[o] = true
	}
	if len(seen) < 190 {
		t.Fatalf("200 targets share only %d offsets; they are not spread", len(seen))
	}
}

func TestOffsetIsAKnownValue(t *testing.T) {
	// The hash is FNV-1a 64. Changing it would move every target's phase on
	// upgrade, so one value is pinned.
	if got, want := Offset("gateway", 60*time.Second), 31673*time.Millisecond; got != want {
		t.Fatalf("Offset = %s, want %s", got, want)
	}
}

func TestOffsetIsRecomputedForANewInterval(t *testing.T) {
	// hash mod 300000 equals hash mod 60000 for one hash in five, so about
	// 40 of 50 offsets move; far fewer would mean the interval is ignored.
	changed := 0
	for i := range 50 {
		id := fmt.Sprintf("t%d", i)
		if Offset(id, 60*time.Second) != Offset(id, 300*time.Second) {
			changed++
		}
	}
	if changed < 25 {
		t.Fatalf("only %d of 50 offsets changed with the interval", changed)
	}
}

func TestNextSlot(t *testing.T) {
	const interval, offset = 60 * time.Second, 12345 * time.Millisecond
	at := func(ms int64) time.Time { return time.UnixMilli(ms) }
	cases := []struct {
		name      string
		now, want int64
	}{
		{"before the first slot", 0, 12345},
		{"just before a slot", 12344, 12345},
		{"exactly on a slot moves to the next", 12345, 72345},
		{"just after a slot", 12346, 72345},
		{"far along", 1_000_000_000_000, 1_000_000_032_345},
		{"before the epoch", -100_000, -47_655},
	}
	for _, c := range cases {
		got := NextSlot(at(c.now), interval, offset)
		if got.UnixMilli() != c.want {
			t.Errorf("%s: NextSlot(%d) = %d, want %d", c.name, c.now, got.UnixMilli(), c.want)
		}
		if !got.After(at(c.now)) {
			t.Errorf("%s: slot is not after now", c.name)
		}
		if m := (got.UnixMilli() - offset.Milliseconds()) % interval.Milliseconds(); m != 0 {
			t.Errorf("%s: slot is off phase by %d ms", c.name, m)
		}
	}
}
```

- [ ] **Step 6: Run them and see them fail**

Run: `go test ./internal/scheduler/`
Expected: FAIL to build, `undefined: Offset` and `undefined: NextSlot`.

- [ ] **Step 7: Write the slot arithmetic**

Create `internal/scheduler/slot.go`:

```go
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
```

- [ ] **Step 8: Run them and see them pass, then commit**

Run: `gofmt -l . ; go test -race ./internal/scheduler/`
Expected: no file names printed, then `ok`.

```bash
git add -A
git commit -m "Compute each target's wall-clock slots so its phase survives restarts and sleep"
```

- [ ] **Step 9: Write the `SameProbing` test**

In `internal/config/config_test.go`, add `"reflect"` to the import block (keep it sorted: it goes before `"strings"`), and append this test at the end of the file:

```go
// TestSameProbing changes each exported field of a Target in turn. It walks
// the struct by reflection so a field added later cannot be forgotten: it
// must either change the answer or be listed as display-only here.
func TestSameProbing(t *testing.T) {
	base := Target{
		ID: "a/b", Title: "B", Probe: "icmp", Host: "192.0.2.1", Port: 80,
		Resolver: "192.0.2.53", Query: "example.com", QueryType: "A", ExpectRcode: "NOERROR",
		URL: "https://example.com/",
		Settings: Settings{
			Interval: time.Minute, Spacing: time.Second, Timeout: 3 * time.Second,
			ConnectTimeout: 900 * time.Millisecond, Pings: 20, Family: "auto", Renderer: "smoke",
		},
	}
	same := base
	if !base.SameProbing(&same) {
		t.Fatal("a target is not the same as its copy")
	}
	displayOnly := map[string]bool{"Title": true, "Settings.Renderer": true}

	var walk func(prefix string, v reflect.Value, changed *Target)
	walk = func(prefix string, v reflect.Value, changed *Target) {
		for i := range v.NumField() {
			f, name := v.Field(i), prefix+v.Type().Field(i).Name
			if !v.Type().Field(i).IsExported() {
				continue
			}
			if f.Kind() == reflect.Struct {
				walk(name+".", f, changed)
				continue
			}
			old := reflect.New(f.Type()).Elem()
			old.Set(f)
			switch f.Kind() {
			case reflect.String:
				f.SetString(f.String() + "x")
			case reflect.Int, reflect.Int64:
				f.SetInt(f.Int() + 1)
			default:
				t.Fatalf("%s: field kind %s is not handled by this test", name, f.Kind())
			}
			if got, want := base.SameProbing(changed), displayOnly[name]; got != want {
				t.Errorf("after changing %s: SameProbing = %v, want %v", name, got, want)
			}
			f.Set(old)
		}
	}
	changed := base
	walk("", reflect.ValueOf(&changed).Elem(), &changed)
}
```

- [ ] **Step 10: Run it and see it fail**

Run: `go test ./internal/config/`
Expected: FAIL to build, `base.SameProbing undefined`.

- [ ] **Step 11: Write `SameProbing`**

In `internal/config/config.go`, insert this method between the end of the `Target` struct and the comment that begins `// Group is`:

```go
// SameProbing reports whether t and o are probed identically: every field
// but the title and the renderer is equal. The scheduler uses it to leave a
// target undisturbed across a reload that changed only how it is displayed.
func (t *Target) SameProbing(o *Target) bool {
	a, b := t.Settings, o.Settings
	a.Renderer, b.Renderer = "", ""
	return a == b &&
		t.ID == o.ID && t.Probe == o.Probe &&
		t.Host == o.Host && t.Port == o.Port &&
		t.Resolver == o.Resolver && t.Query == o.Query &&
		t.QueryType == o.QueryType && t.ExpectRcode == o.ExpectRcode &&
		t.URL == o.URL
}
```

`Target` cannot be compared with `==` because it holds an unexported map, which is why the fields are listed.

- [ ] **Step 12: Run it and see it pass, then commit**

Run: `gofmt -l . ; go test -race ./internal/config/`
Expected: no file names printed, then `ok`.

```bash
git add -A
git commit -m "Tell a reload that changes how a target is probed from one that only changes its display"
```

---

### Task 2: The scheduler

**Files:**
- Create: `internal/scheduler/scheduler.go`
- Create: `internal/scheduler/scheduler_test.go`

**Interfaces:**
- Consumes:
  - `scheduler.Offset`, `scheduler.NextSlot`, `sink.Sink`, `(*config.Target).SameProbing` from Task 1.
  - `probe.Probe` (`Round(ctx, probe.ResolvedTarget, probe.RoundSettings) probe.Result`), `probe.Resolver`, `probe.Resolve(ctx, r, host, family) (netip.Addr, error)` (it applies the 2 second limit itself and needs no resolver for an IP literal), `probe.SettingsFor(*config.Target)`, `probe.AllLost(pings)`, `probe.Unmeasured(pings)`, `probe.Result{Sent, Lost, Timings, Unmeasured}`.
  - `config.Snapshot{Targets []*config.Target}`, `(*config.Target).WorstCaseRound() time.Duration`.
  - `round.Round{Target, Source, Time, Sent, Lost, Timings}`.
- Produces:
  - `scheduler.Options{Probes map[string]probe.Probe; Resolver probe.Resolver; Sink sink.Sink; MaxRounds int}`
  - `scheduler.New(Options) *Scheduler`
  - `(*Scheduler).Apply(*config.Snapshot)`, `(*Scheduler).Stop()`, `(*Scheduler).Stats() Stats`
  - `scheduler.Stats{Targets, Running int; Stored, SkippedBusy, SkippedCap, Missed, Unmeasured, ClockJumps, Cancelled, ResolveFailed uint64}`
  - `scheduler.DefaultMaxRounds = 512`, `scheduler.Source = "local"`

**How the tests work.** They run inside `testing/synctest` bubbles. Inside a bubble `time.Now`, timers and `time.Sleep` use a fake clock that starts at 2000-01-01 00:00:00 UTC and jumps forward only when every goroutine in the bubble is blocked. The tests are therefore exact and take no real time. A bubble must end with no goroutine left running, so every test calls `Stop`. The scheduler reads the wall clock through its `now` field so that a test can make the wall clock disagree with the monotonic clock, which is what sleep and clock steps do.

**One mutant survives on purpose.** Restarting an unchanged target's timer loop on reload would not change any stored round, because slots are recomputed from the wall clock and a round in flight is never cancelled by a reload. `SameProbing` still matters: it closes a window of a few microseconds in which a reload arriving exactly at a slot would lose that slot.

- [ ] **Step 1: Write the tests**

Create `internal/scheduler/scheduler_test.go`:

```go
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
		if st := s.Stats(); st.Stored != 5 || st.SkippedBusy+st.SkippedCap+st.Missed+st.ClockJumps+st.Unmeasured != 0 {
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
		time.Sleep(60*time.Second + odd)
		s.Stop()

		// Rounds start at slots 0, 2 and 4; slots 1, 3 and 5 find one running.
		// The round of slot 4 ends at most 55 s in, so it is stored.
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

func TestMissesASlotItWokeTooLateFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		var skew atomic.Int64
		p, c := &fakeProbe{dur: time.Second}, &collector{}
		s := newSched(p, c)
		s.now = func() time.Time { return time.Now().Round(0).Add(time.Duration(skew.Load())) }
		first := slotsFrom(time.Now(), "a", interval, 1)[0]

		s.Apply(snap(tgt("a", interval)))
		synctest.Wait() // the runner is asleep, waiting for its first slot
		// The wall clock steps 3.5 s forward: the runner will wake 3.5 s
		// after its slot, which is too late to start the round.
		skew.Store(int64(3500 * time.Millisecond))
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
		if st := s.Stats(); st.ResolveFailed != st.Stored {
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
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/scheduler/`
Expected: FAIL to build, `undefined: Scheduler`, `undefined: New`, `undefined: Options` and others.

- [ ] **Step 3: Write the scheduler**

Create `internal/scheduler/scheduler.go`:

```go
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
	SkippedBusy   uint64 // slots skipped: the target's previous round was still running
	SkippedCap    uint64 // slots skipped: MaxRounds rounds were already running
	Missed        uint64 // slots that had already passed when the scheduler woke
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

// run is one target's loop: sleep until the next slot, fire, repeat. The
// slot is recomputed from the wall clock after every wake, so the phase
// survives sleep and clock steps in either direction.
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
			timer := time.NewTimer(d)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			// The timer ran on the monotonic clock. If the wall clock was
			// stepped back meanwhile, an earlier slot may now be next.
			if next := NextSlot(s.now(), interval, offset); next.Before(slot) {
				slot = next
			}
		}
		if ctx.Err() != nil {
			return
		}
		if late := s.now().Sub(slot); late > lateLimit {
			s.count(func(st *Stats) { st.Missed++ })
			slog.Debug("slot missed", "target", t.ID, "slot", slot, "late", late)
			continue
		}
		s.fire(t, p, slot)
	}
}

// fire starts the round for a slot, or skips the slot. Rounds never queue.
func (s *Scheduler) fire(t *config.Target, p probe.Probe, slot time.Time) {
	s.mu.Lock()
	switch {
	case s.busy[t.ID]:
		s.stats.SkippedBusy++
		s.mu.Unlock()
		slog.Debug("slot skipped: previous round still running", "target", t.ID, "slot", slot)
		return
	case s.running >= s.max:
		s.stats.SkippedCap++
		s.mu.Unlock()
		slog.Debug("slot skipped: too many rounds running", "target", t.ID, "slot", slot)
		return
	}
	s.busy[t.ID] = true
	s.running++
	s.wg.Add(1)
	s.mu.Unlock()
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
```

- [ ] **Step 4: Run the tests and see them pass**

Run: `gofmt -l . ; go vet ./internal/scheduler/ && go test -race -count=3 ./internal/scheduler/`
Expected: no file names printed, then `ok`. The run takes about a second: the clock is fake.

- [ ] **Step 5: Confirm the scheduler does not reach storage directly**

Run: `go list -deps ./internal/scheduler/ | grep -c 'wisping/internal/store' || true`
Expected: `0`. The scheduler knows only the Sink.

- [ ] **Step 6: Commit**

```bash
git add -A
git commit -m "Add the scheduler: one round per target per slot, skipped or discarded when it cannot be an honest measurement"
```

---

### Task 3: Config watcher

**Files:**
- Create: `internal/config/watch.go`
- Create: `internal/config/watch_test.go`

**Interfaces:**
- Consumes: `config.Load(path string) (*Snapshot, error)`.
- Produces:
  - `config.NewWatcher(path string) *Watcher`
  - `(*Watcher).Load() (*Snapshot, error)`: read now, record the outcome.
  - `(*Watcher).Run(ctx context.Context, every time.Duration, reload <-chan struct{}, apply func(*Snapshot))`: blocks until `ctx` ends.
  - `(*Watcher).Status() WatchStatus`; `config.WatchStatus{LastLoad time.Time; LastError string}`
  - `config.DefaultWatchEvery = 2 * time.Second`

These tests use the real clock and real files, with a 5 millisecond check interval.

- [ ] **Step 1: Write the tests**

Create `internal/config/watch_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func cfgWith(hosts ...string) string {
	var b strings.Builder
	b.WriteString("targets:\n")
	for i, h := range hosts {
		fmt.Fprintf(&b, "  t%d:\n    probe: icmp\n    host: %s\n", i, h)
	}
	return b.String()
}

// watch starts a Watcher on a fresh file and returns the file's path, the
// channel that forces a reload, and the channel that receives each applied
// snapshot's target count.
func watch(t *testing.T, content string) (w *Watcher, path string, reload chan struct{}, applied chan int) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "wisping.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	w = NewWatcher(path)
	if _, err := w.Load(); err != nil {
		t.Fatal(err)
	}
	reload, applied = make(chan struct{}), make(chan int, 16)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx, 5*time.Millisecond, reload, func(s *Snapshot) { applied <- len(s.Targets) })
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return w, path, reload, applied
}

func expectApplied(t *testing.T, applied chan int, want int) {
	t.Helper()
	select {
	case got := <-applied:
		if got != want {
			t.Fatalf("applied a snapshot with %d targets, want %d", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no snapshot was applied")
	}
}

func expectQuiet(t *testing.T, applied chan int) {
	t.Helper()
	select {
	case got := <-applied:
		t.Fatalf("applied a snapshot with %d targets; expected none", got)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestWatcherLoadReportsStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wisping.yaml")
	w := NewWatcher(path)
	if _, err := w.Load(); err == nil {
		t.Fatal("loading a missing file succeeded")
	}
	if st := w.Status(); st.LastError == "" || !st.LastLoad.IsZero() {
		t.Fatalf("status %+v after a failed first load", st)
	}
	if err := os.WriteFile(path, []byte(cfgWith("192.0.2.1")), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := w.Load()
	if err != nil || len(snap.Targets) != 1 {
		t.Fatalf("Load = %v, %v", snap, err)
	}
	if st := w.Status(); st.LastError != "" || st.LastLoad.IsZero() {
		t.Fatalf("status %+v after a good load", st)
	}
}

func TestWatcherIsQuietWhileTheFileIsUnchanged(t *testing.T) {
	_, _, _, applied := watch(t, cfgWith("192.0.2.1"))
	expectQuiet(t, applied)
}

func TestWatcherSeesAnEditInPlace(t *testing.T) {
	_, path, _, applied := watch(t, cfgWith("192.0.2.1"))
	if err := os.WriteFile(path, []byte(cfgWith("192.0.2.1", "192.0.2.2")), 0o644); err != nil {
		t.Fatal(err)
	}
	expectApplied(t, applied, 2)
	expectQuiet(t, applied)
}

func TestWatcherSeesAReplacementByRename(t *testing.T) {
	_, path, _, applied := watch(t, cfgWith("192.0.2.1"))
	// Same size as the original and, with the times copied over, the same
	// modification time: only the file's identity differs.
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(cfgWith("192.0.2.9")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, old.ModTime(), old.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	expectApplied(t, applied, 1)
}

func TestWatcherKeepsTheOldSnapshotWhenTheNewFileIsInvalid(t *testing.T) {
	w, path, _, applied := watch(t, cfgWith("192.0.2.1"))
	if err := os.WriteFile(path, []byte("targets:\n  a:\n    probe: nonsense\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	expectQuiet(t, applied)
	st := w.Status()
	if st.LastError == "" || st.LastLoad.IsZero() {
		t.Fatalf("status %+v: want the error and the time of the earlier good load", st)
	}

	if err := os.WriteFile(path, []byte(cfgWith("192.0.2.1", "192.0.2.2", "192.0.2.3")), 0o644); err != nil {
		t.Fatal(err)
	}
	expectApplied(t, applied, 3)
	if st := w.Status(); st.LastError != "" {
		t.Fatalf("status %+v after recovery", st)
	}
}

func TestWatcherSurvivesTheFileGoingMissing(t *testing.T) {
	w, path, _, applied := watch(t, cfgWith("192.0.2.1"))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	expectQuiet(t, applied)
	if st := w.Status(); st.LastError == "" {
		t.Fatal("a missing file was not reported")
	}
	if err := os.WriteFile(path, []byte(cfgWith("192.0.2.1", "192.0.2.2")), 0o644); err != nil {
		t.Fatal(err)
	}
	expectApplied(t, applied, 2)
}

func TestWatcherReloadsOnRequestEvenIfUnchanged(t *testing.T) {
	_, _, reload, applied := watch(t, cfgWith("192.0.2.1"))
	reload <- struct{}{}
	expectApplied(t, applied, 1)
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/config/`
Expected: FAIL to build, `undefined: Watcher` and `undefined: NewWatcher`.

- [ ] **Step 3: Write the watcher**

Create `internal/config/watch.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"
)

// DefaultWatchEvery is how often a Watcher looks at the config file.
const DefaultWatchEvery = 2 * time.Second

// Watcher loads a config file and reloads it when it changes. The file is
// looked up by path on every check, so replacing it by rename, as editors
// and deployment tools do, is seen like an edit in place. A file that fails
// to load never replaces the snapshot in use.
type Watcher struct {
	path string

	mu       sync.Mutex
	seen     os.FileInfo // the file as it was when last read; nil if it was missing
	lastLoad time.Time
	lastErr  string
}

// WatchStatus is the outcome of the most recent load, for health reporting.
type WatchStatus struct {
	LastLoad  time.Time // the last successful load
	LastError string    // why the most recent load failed; empty if it succeeded
}

// NewWatcher returns a Watcher for the file at path. Nothing is read until
// Load is called.
func NewWatcher(path string) *Watcher {
	return &Watcher{path: path}
}

// Load reads and validates the file now and records the outcome.
func (w *Watcher) Load() (*Snapshot, error) {
	// Stat before reading: if the file changes in between, the next check
	// sees a newer file than the one recorded and loads again.
	info, _ := os.Stat(w.path)
	snap, err := Load(w.path)

	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = info
	if err != nil {
		w.lastErr = err.Error()
		return nil, err
	}
	w.lastLoad, w.lastErr = time.Now(), ""
	return snap, nil
}

// Status reports the outcome of the most recent load.
func (w *Watcher) Status() WatchStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WatchStatus{LastLoad: w.lastLoad, LastError: w.lastErr}
}

// changed reports whether the file differs from the one last read: another
// file at the same path, another size or another modification time. An edit
// that changes none of these within the timestamp resolution of the file
// system is not seen; the reload channel of Run covers that case.
func (w *Watcher) changed() bool {
	info, err := os.Stat(w.path)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		return w.seen != nil // it has just disappeared
	}
	return w.seen == nil || !os.SameFile(w.seen, info) ||
		w.seen.Size() != info.Size() || !w.seen.ModTime().Equal(info.ModTime())
}

// Run checks the file every interval, and at once on each value received
// from reload (wired to SIGHUP), until ctx ends. Each successful load is
// passed to apply. A failed load is logged and the snapshot in use stays in
// use. Run expects Load to have been called once already.
func (w *Watcher) Run(ctx context.Context, every time.Duration, reload <-chan struct{}, apply func(*Snapshot)) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !w.changed() {
				continue
			}
		case <-reload:
		}
		snap, err := w.Load()
		if err != nil {
			slog.Error("config reload failed; the previous configuration stays in use", "path", w.path, "err", err)
			continue
		}
		slog.Info("config reloaded", "path", w.path, "targets", len(snap.Targets))
		apply(snap)
	}
}
```

- [ ] **Step 4: Run the tests and see them pass**

Run: `gofmt -l . ; go vet ./internal/config/ && go test -race -count=3 ./internal/config/`
Expected: no file names printed, then `ok`.

- [ ] **Step 5: Commit**

```bash
git add -A
git commit -m "Reload the config when its file changes, keeping the last valid one when the new one is wrong"
```

---

### Task 4: `wisping serve`

**Files:**
- Create: `cmd/wisping/serve.go`
- Create: `cmd/wisping/serve_test.go`
- Modify: `cmd/wisping/main.go`

**Interfaces:**
- Consumes:
  - `config.NewWatcher`, `(*Watcher).Load`, `(*Watcher).Run`, `config.DefaultWatchEvery` from Task 3.
  - `scheduler.New`, `scheduler.Options`, `(*Scheduler).Apply`, `Stop`, `Stats`, `scheduler.Stats`, `scheduler.NextSlot`, `scheduler.Offset` from Tasks 1 and 2.
  - `store.Open(dir string, opts store.Options) (*store.Store, error)`, `(*Store).Close() error`, `(*Store).Stats() store.Stats` with fields `Dropped` and `Rejected`; `*store.Store` is a `sink.Sink`. The database file is `<dir>/wisping.db`.
  - `icmp.New() (*icmp.Engine, error)`, `(*Engine).Close()`, `(*Engine).Round`.
  - In `main.go`: `run(args []string, stdout, stderr io.Writer) int`, the `usage` constant, and the test helper `writeConfig(t, body) string` in `main_test.go`.
- Produces: `serve(ctx context.Context, args []string, stderr io.Writer) int`; `lossAttrs`; `report`.

**Shutdown order, and why.** Stop the background goroutines; `sched.Stop()` cancels the rounds and waits for them to return; only then `engine.Close()`, because a round that runs after `Close` would reopen a socket nobody closes; last `st.Close()`, which writes what is queued.

**The end-to-end test** sends `SIGHUP` to the test process itself. `serve` takes the signal over before it logs "wisping started", and the test waits for that line, so the signal cannot arrive while its default action (kill the process) still applies. The test needs to ping 127.0.0.1: it skips where no ICMP socket can be opened and fails instead when `WISPING_REQUIRE_ICMP` is set, as in CI. It takes up to 5 seconds of real time.

- [ ] **Step 1: Write the tests**

Create `cmd/wisping/serve_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package main

import (
	"bytes"
	"context"
	"database/sql"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/neverprepared/wisping/internal/probe"
	"github.com/neverprepared/wisping/internal/probe/icmp"
	"github.com/neverprepared/wisping/internal/scheduler"
	"github.com/neverprepared/wisping/internal/store"
)

// syncBuffer is a bytes.Buffer that the logger can write to while the test
// reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitForLog(t *testing.T, log *syncBuffer, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(log.String(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("log never contained %q:\n%s", text, log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestServeNeedsItsFlags(t *testing.T) {
	cfg := writeConfig(t, "targets:\n  a:\n    probe: icmp\n    host: 127.0.0.1\n")
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no flags", nil, "--config and --data are required"},
		{"no data", []string{"--config", cfg}, "--config and --data are required"},
		{"no config", []string{"--data", t.TempDir()}, "--config and --data are required"},
		{"bad level", []string{"--config", cfg, "--data", t.TempDir(), "--log-level", "loud"}, `"loud" is not debug, info, warn or error`},
	}
	for _, c := range cases {
		var errOut bytes.Buffer
		if code := serve(context.Background(), c.args, &errOut); code != 2 {
			t.Errorf("%s: exit code = %d, want 2", c.name, code)
		}
		if !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%s: stderr = %q, want it to contain %q", c.name, errOut.String(), c.want)
		}
	}
}

func TestServeRefusesABadConfig(t *testing.T) {
	cfg := writeConfig(t, "targets:\n  a:\n    probe: nonsense\n")
	var errOut bytes.Buffer
	if code := serve(context.Background(), []string{"--config", cfg, "--data", t.TempDir()}, &errOut); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "nonsense") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func TestServeRefusesAnUnusableDataDirectory(t *testing.T) {
	cfg := writeConfig(t, "targets:\n  a:\n    probe: icmp\n    host: 127.0.0.1\n")
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var errOut bytes.Buffer
	if code := serve(context.Background(), []string{"--config", cfg, "--data", notADir}, &errOut); code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr %q", code, errOut.String())
	}
}

// requireICMP skips the test when this machine cannot ping 127.0.0.1, or
// fails it when WISPING_REQUIRE_ICMP is set, as in CI.
func requireICMP(t *testing.T) {
	t.Helper()
	e, err := icmp.New()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	res := e.Round(context.Background(),
		probe.ResolvedTarget{Addr: netip.MustParseAddr("127.0.0.1")},
		probe.RoundSettings{Pings: 1, Timeout: time.Second})
	if res.Unmeasured {
		if os.Getenv("WISPING_REQUIRE_ICMP") != "" {
			t.Fatal("WISPING_REQUIRE_ICMP is set but no ICMP socket can be opened")
		}
		t.Skip("cannot open an ICMP socket here")
	}
}

const serveTarget = `
    probe: icmp
    host: 127.0.0.1
    interval: 3s
    pings: 2
    spacing: 100ms
    timeout: 500ms
`

// TestServeProbesStoresAndReloads runs the whole service: it starts with one
// target, gains a second by SIGHUP, and after both have had a slot it is
// stopped and the database must hold a round for each.
func TestServeProbesStoresAndReloads(t *testing.T) {
	requireICMP(t)
	cfg := writeConfig(t, "targets:\n  first:"+serveTarget)
	data := t.TempDir()
	log := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := make(chan int, 1)
	go func() { exit <- serve(ctx, []string{"--config", cfg, "--data", data, "--log-level", "debug"}, log) }()

	waitForLog(t, log, "wisping started")
	if err := os.WriteFile(cfg, []byte("targets:\n  first:"+serveTarget+"  second:"+serveTarget), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitForLog(t, log, "config reloaded")

	// Wait until each target's next slot has passed and its round is over.
	now := time.Now()
	wait := time.Duration(0)
	for _, id := range []string{"first", "second"} {
		slot := scheduler.NextSlot(now, 3*time.Second, scheduler.Offset(id, 3*time.Second))
		wait = max(wait, slot.Sub(now))
	}
	time.Sleep(wait + time.Second)
	cancel()

	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit code = %d\n%s", code, log.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("serve did not stop\n%s", log.String())
	}
	if !strings.Contains(log.String(), "wisping stopped") {
		t.Fatalf("no closing log line:\n%s", log.String())
	}

	db, err := sql.Open("sqlite", filepath.Join(data, "wisping.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range []string{"first", "second"} {
		var rounds, sent, lost sql.NullInt64
		err := db.QueryRow(`SELECT count(*), sum(r.sent), sum(r.lost) FROM raw r
			JOIN series s ON s.id = r.series WHERE s.target = ? AND s.source = 'local'`, id).Scan(&rounds, &sent, &lost)
		if err != nil {
			t.Fatal(err)
		}
		if rounds.Int64 < 1 || sent.Int64 != 2*rounds.Int64 || lost.Int64 != 0 {
			t.Errorf("%s: %d rounds, %d sent, %d lost; want at least one round of 2 pings, none lost\n%s",
				id, rounds.Int64, sent.Int64, lost.Int64, log.String())
		}
	}
}

func TestLossAttrs(t *testing.T) {
	prev := scheduler.Stats{SkippedBusy: 1, Missed: 4, Stored: 10}
	cur := scheduler.Stats{SkippedBusy: 3, Missed: 4, ClockJumps: 2, Stored: 50}
	got := lossAttrs(prev, cur, store.Stats{Dropped: 5}, store.Stats{Dropped: 6})
	want := []any{"skipped_previous_still_running", uint64(2), "discarded_clock_jump", uint64(2), "dropped_by_store", uint64(1)}
	if len(got) != len(want) {
		t.Fatalf("lossAttrs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("lossAttrs = %v, want %v", got, want)
		}
	}
	if quiet := lossAttrs(cur, cur, store.Stats{}, store.Stats{}); len(quiet) != 0 {
		t.Fatalf("lossAttrs with nothing new = %v", quiet)
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./cmd/wisping/`
Expected: FAIL to build, `undefined: serve` and `undefined: lossAttrs`.

- [ ] **Step 3: Write the command**

Create `cmd/wisping/serve.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/neverprepared/wisping/internal/config"
	"github.com/neverprepared/wisping/internal/probe"
	"github.com/neverprepared/wisping/internal/probe/icmp"
	"github.com/neverprepared/wisping/internal/scheduler"
	"github.com/neverprepared/wisping/internal/store"
)

// reportEvery is how often serve logs rounds that were skipped, discarded
// or dropped since the last report.
const reportEvery = time.Minute

// serve probes the configured targets and stores the results until ctx
// ends. It returns the process exit code.
func serve(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "path to the config file")
	dataDir := fs.String("data", "", "directory for the database")
	logLevel := fs.String("log-level", "info", "debug, info, warn or error")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *cfgPath == "" || *dataDir == "" {
		fmt.Fprintln(stderr, "serve: --config and --data are required")
		return 2
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		fmt.Fprintf(stderr, "serve: --log-level: %q is not debug, info, warn or error\n", *logLevel)
		return 2
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level})))

	watcher := config.NewWatcher(*cfgPath)
	snap, err := watcher.Load()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	st, err := store.Open(*dataDir, store.Options{})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	engine, err := icmp.New()
	if err != nil {
		fmt.Fprintln(stderr, err)
		st.Close()
		return 1
	}
	sched := scheduler.New(scheduler.Options{
		Probes: map[string]probe.Probe{"icmp": engine},
		Sink:   st,
	})
	// SIGHUP is taken over before anything is logged, so that a supervisor
	// which waits for the first log line cannot send it too early.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	sched.Apply(snap)
	slog.Info("wisping started", "version", version, "config", *cfgPath, "data", *dataDir, "targets", len(snap.Targets))

	reload := make(chan struct{})
	bg, stopBg := context.WithCancel(ctx)
	done := make(chan struct{}, 3)
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			select {
			case <-bg.Done():
				return
			case <-hup:
				select {
				case reload <- struct{}{}:
				case <-bg.Done():
					return
				}
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		watcher.Run(bg, config.DefaultWatchEvery, reload, sched.Apply)
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		report(bg, sched, st, reportEvery)
	}()

	<-ctx.Done()
	slog.Info("wisping stopping")
	stopBg()
	for range 3 {
		<-done
	}
	// Order matters: rounds must have returned before the probe's sockets
	// close, and the last rounds must be queued before the store flushes.
	sched.Stop()
	engine.Close()
	code := 0
	if err := st.Close(); err != nil {
		slog.Error("closing the store failed", "err", err)
		code = 1
	}
	ss := sched.Stats()
	slog.Info("wisping stopped", "stored", ss.Stored, "skipped", ss.SkippedBusy+ss.SkippedCap+ss.Missed,
		"discarded", ss.Unmeasured+ss.ClockJumps+ss.Cancelled, "dropped", st.Stats().Dropped)
	return code
}

// report logs, every interval, how many rounds did not reach the database
// since the last report, and says nothing when there were none. It stands in
// for the health endpoint until that exists, and stays useful after.
func report(ctx context.Context, sched *scheduler.Scheduler, st *store.Store, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	prev, prevStore := sched.Stats(), st.Stats()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		cur, curStore := sched.Stats(), st.Stats()
		if attrs := lossAttrs(prev, cur, prevStore, curStore); len(attrs) > 0 {
			slog.Warn("rounds were not recorded", attrs...)
		}
		prev, prevStore = cur, curStore
	}
}

// lossAttrs lists the counters of unrecorded rounds that rose between two
// readings, as log attributes.
func lossAttrs(prev, cur scheduler.Stats, prevStore, curStore store.Stats) []any {
	var attrs []any
	add := func(name string, before, after uint64) {
		if after > before {
			attrs = append(attrs, name, after-before)
		}
	}
	add("skipped_previous_still_running", prev.SkippedBusy, cur.SkippedBusy)
	add("skipped_too_many_running", prev.SkippedCap, cur.SkippedCap)
	add("missed_slot", prev.Missed, cur.Missed)
	add("discarded_clock_jump", prev.ClockJumps, cur.ClockJumps)
	add("discarded_unmeasured", prev.Unmeasured, cur.Unmeasured)
	add("dropped_by_store", prevStore.Dropped, curStore.Dropped)
	add("rejected_by_store", prevStore.Rejected, curStore.Rejected)
	return attrs
}
```

- [ ] **Step 4: Dispatch it from `main.go`**

Replace the whole of `cmd/wisping/main.go` with:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Command wisping is a latency and packet-loss monitor inspired by SmokePing.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/neverprepared/wisping/internal/config"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: wisping <command> [flags]

commands:
  serve          probe the configured targets and store the results
                 --config <file> --data <dir> [--log-level info]
  check-config   validate a config file
                 --config <file>
  version        print the version`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, "wisping", version)
		return 0
	case "serve":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return serve(ctx, args[1:], stderr)
	case "check-config":
		return checkConfig(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s\n", args[0], usage)
		return 2
	}
}

func checkConfig(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "path to the config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *path == "" {
		fmt.Fprintln(stderr, "check-config: --config is required")
		return 2
	}
	snap, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	noun := "targets"
	if len(snap.Targets) == 1 {
		noun = "target"
	}
	fmt.Fprintf(stdout, "config ok: %d %s\n", len(snap.Targets), noun)
	return 0
}
```

The only changes are three new imports (`context`, `os/signal`, `syscall`), the usage text, and the `serve` case.

- [ ] **Step 5: Run the tests and see them pass**

Run: `gofmt -l . ; go vet ./cmd/... && go test -race -count=1 -v -run Serve ./cmd/wisping/`
Expected: no file names printed; `TestServeNeedsItsFlags`, `TestServeRefusesABadConfig`, `TestServeRefusesAnUnusableDataDirectory` and `TestServeProbesStoresAndReloads` all `PASS`. On a machine that cannot open an ICMP socket the last one reports `SKIP`; say so in your report if that happens.

Then the whole package: `go test -race -count=1 ./cmd/wisping/`
Expected: `ok` (the existing `version` and `check-config` tests still pass).

- [ ] **Step 6: Run the real binary once**

```bash
make build
dir=$(mktemp -d)
printf 'targets:\n  loopback:\n    probe: icmp\n    host: 127.0.0.1\n    interval: 3s\n    pings: 2\n    spacing: 100ms\n    timeout: 500ms\n' > "$dir/wisping.yaml"
./bin/wisping serve --config "$dir/wisping.yaml" --data "$dir/data" & pid=$!
sleep 7; kill -TERM $pid; wait $pid; echo "exit=$?"
```

Expected: log lines `wisping started`, `opened ICMP socket ... mode=datagram` (on macOS; `datagram` or `raw` on Linux), `wisping stopping`, then `wisping stopped stored=2` (or 3) `skipped=0`, and `exit=0`.

- [ ] **Step 7: Commit**

```bash
git add -A
git commit -m "Add wisping serve: probe on schedule, store the rounds, follow config changes, stop cleanly"
```

---

### Task 5: systemd unit, its smoke test, CI and README

**Files:**
- Create: `packaging/systemd/wisping.service`
- Create: `scripts/systemd-smoke.sh` (executable)
- Modify: `scripts/check-headers.sh` (cover `.service` files)
- Modify: `.github/workflows/ci.yml` (one new step)
- Modify: `README.md` ("Status" section; new "Running" section)

**Interfaces:**
- Consumes: the `serve` command and its log lines from Task 4. The smoke test greps for three of them: `opened ICMP socket ... mode=<datagram|raw>` (logged by the ICMP engine), `config reloaded`, and `wisping stopped ... stored=<n>`. If you change those strings, change the script.
- Produces: nothing later tasks call.

**What cannot be run locally.** `scripts/systemd-smoke.sh` needs Linux with systemd and sudo. It was run on an Ubuntu 24.04 virtual machine when this plan was written and passed in both modes. On macOS, do not try to run it: check it with `bash -n`, and CI will run it for real on the pull request. Say in your report that it was not run locally.

**Why the unit is written this way.** `DynamicUser=yes` gives the service a user of its own that exists only while it runs. `AmbientCapabilities=CAP_NET_RAW` is what lets a non-root process open a raw ICMP socket where `net.ipv4.ping_group_range` forbids ping sockets; a capability that is only in the bounding set is not enough (verified in Plan 2a). `CapabilityBoundingSet=CAP_NET_RAW` removes every other capability. Do not add `PrivateUsers=`: it would make the capability apply to a private user namespace and the raw socket would fail.

- [ ] **Step 1: Write the unit**

Create `packaging/systemd/wisping.service`:

```ini
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors
#
# Install:
#   install -m 0755 wisping /usr/local/bin/wisping
#   install -D -m 0644 wisping.yaml /etc/wisping/wisping.yaml
#   install -m 0644 wisping.service /etc/systemd/system/wisping.service
#   systemctl daemon-reload && systemctl enable --now wisping
#
# The service runs as a user that systemd creates for it, never as root. The
# config file must therefore be readable by everyone, and must hold no
# secrets. The database lives in /var/lib/wisping.
#
# ICMP: Wisping pings through an unprivileged socket when the kernel setting
# net.ipv4.ping_group_range allows it, which most systemd distributions do by
# default. Where it does not, the CAP_NET_RAW capability granted below lets
# Wisping fall back to a raw socket. It is the only capability the service
# has.
#
# After editing the config: systemctl reload wisping (Wisping also notices
# the change by itself within a few seconds).

[Unit]
Description=Wisping latency and packet-loss monitor
Documentation=https://github.com/neverprepared/wisping
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/wisping serve --config /etc/wisping/wisping.yaml --data /var/lib/wisping
ExecReload=/bin/kill -HUP $MAINPID
Restart=on-failure
RestartSec=5

DynamicUser=yes
StateDirectory=wisping
StateDirectoryMode=0700

AmbientCapabilities=CAP_NET_RAW
CapabilityBoundingSet=CAP_NET_RAW
NoNewPrivileges=yes

ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native

[Install]
WantedBy=multi-user.target
```

- [ ] **Step 2: Write the smoke test**

Create `scripts/systemd-smoke.sh`:

```bash
#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors
#
# Runs the built binary under the packaged systemd unit, once in each ICMP
# socket mode, and fails unless the service ran as a non-root user, opened
# the expected kind of socket, reloaded its config and stored rounds.
#
# For CI and throwaway machines only. It uses sudo, overwrites
# /usr/local/bin/wisping, /etc/wisping and the wisping unit, changes
# net.ipv4.ping_group_range for the duration, and removes all of it again.
set -euo pipefail
cd "$(dirname "$0")/.."

if [ ! -x bin/wisping ]; then
  echo "bin/wisping is missing: run 'make build' first" >&2
  exit 1
fi

saved_range=$(sysctl -n net.ipv4.ping_group_range | tr '\t' ' ')
cleanup() {
  sudo systemctl stop wisping 2>/dev/null || true
  sudo rm -f /etc/systemd/system/wisping.service /usr/local/bin/wisping
  sudo rm -rf /etc/wisping
  sudo systemctl daemon-reload
  sudo sysctl -q -w net.ipv4.ping_group_range="$saved_range"
}
trap cleanup EXIT

sudo install -m 0755 bin/wisping /usr/local/bin/wisping
sudo install -d -m 0755 /etc/wisping
sudo tee /etc/wisping/wisping.yaml >/dev/null <<'YAML'
targets:
  loopback:
    probe: icmp
    host: 127.0.0.1
    interval: 3s
    pings: 2
    spacing: 100ms
    timeout: 500ms
YAML
sudo chmod 0644 /etc/wisping/wisping.yaml
sudo install -m 0644 packaging/systemd/wisping.service /etc/systemd/system/wisping.service
sudo systemctl daemon-reload

# check <ping_group_range> <expected socket mode>
check() {
  local range=$1 mode=$2 run pid user log
  echo "== ping_group_range \"$range\": expecting a $mode socket"
  sudo sysctl -q -w net.ipv4.ping_group_range="$range"
  sudo systemctl start wisping
  # The invocation ID selects this run's log lines and no earlier run's.
  run=$(systemctl show -p InvocationID --value wisping)
  sleep 8 # two or three 3-second slots

  if ! systemctl is-active --quiet wisping; then
    sudo journalctl _SYSTEMD_INVOCATION_ID="$run" --no-pager -o cat
    echo "FAIL: the service is not running" >&2
    return 1
  fi
  pid=$(systemctl show -p MainPID --value wisping)
  user=$(ps -o user= -p "$pid")
  sudo systemctl reload wisping
  sleep 1
  sudo systemctl stop wisping

  log=$(sudo journalctl _SYSTEMD_INVOCATION_ID="$run" --no-pager -o cat)
  echo "$log"
  if [ "$user" = root ]; then
    echo "FAIL: the service ran as root" >&2
    return 1
  fi
  grep -q "opened ICMP socket.*mode=$mode" <<<"$log" || { echo "FAIL: no $mode socket was opened" >&2; return 1; }
  grep -q "config reloaded" <<<"$log" || { echo "FAIL: reload did nothing" >&2; return 1; }
  grep -Eq "wisping stopped.* stored=[1-9]" <<<"$log" || { echo "FAIL: no rounds were stored" >&2; return 1; }
  echo "ok: ran as $user with a $mode socket"
}

check "0 2147483647" datagram
check "1 0" raw
```

Then: `chmod +x scripts/systemd-smoke.sh`

- [ ] **Step 3: Make the header check cover unit files**

In `scripts/check-headers.sh`, replace the line

```bash
done < <(git ls-files '*.go' '*.sql' '*.sh' '*.yml' '*.yaml' 'Makefile')
```

with

```bash
done < <(git ls-files '*.go' '*.sql' '*.sh' '*.yml' '*.yaml' '*.service' 'Makefile')
```

- [ ] **Step 4: Add the CI step**

In `.github/workflows/ci.yml`, replace the line `      - run: make build` with:

```yaml
      - run: make build
      - name: Run under systemd as an unprivileged user, in both ICMP socket modes
        run: ./scripts/systemd-smoke.sh
```

It must come after `make build` (it installs `bin/wisping`) and it sets `net.ipv4.ping_group_range` itself, so it does not depend on what earlier steps left behind.

- [ ] **Step 5: Update the README**

In `README.md`, replace the section

```markdown
## Status

Early development. Nothing here is usable yet.
```

with

```markdown
## Status

Early development. Wisping can probe ICMP targets on a schedule and store the
results, but there is no web interface yet, so there is nothing to look at.

## Running

    wisping check-config --config wisping.yaml
    wisping serve --config wisping.yaml --data ./data

A minimal `wisping.yaml`:

    targets:
      gateway:
        probe: icmp
        host: 192.168.1.1

`serve` never needs root. It rereads the config file when it changes, and on
`SIGHUP`; a file with a mistake in it is reported and the previous
configuration stays in use. `SIGTERM` or Ctrl-C writes what is pending and
exits.

On Linux, [packaging/systemd/wisping.service](packaging/systemd/wisping.service)
runs it as a service; installation steps are at the top of that file.
```

- [ ] **Step 6: Check what can be checked locally**

```bash
git add -A
bash -n scripts/systemd-smoke.sh && echo syntax-ok
test -x scripts/systemd-smoke.sh && echo executable
make lint
```

Expected: `syntax-ok`, `executable`, and `make lint` exits 0 (it now checks the header of `wisping.service` too).

To see the header check really covers the unit: `sed -i.bak '1d' packaging/systemd/wisping.service && git add -A && ./scripts/check-headers.sh; mv packaging/systemd/wisping.service.bak packaging/systemd/wisping.service && git add -A`
Expected: `missing SPDX header: packaging/systemd/wisping.service` and a non-zero exit, then the file is restored. Run `make lint` again; it must pass.

- [ ] **Step 7: Commit**

```bash
git add -A
git commit -m "Ship a systemd unit that runs Wisping as a non-root user, and test it in both ICMP socket modes in CI"
```

---

### Task 6: Timing-accuracy measurement and spec updates

The spec (section 4, ICMP) takes timestamps in user space and asks for a comparison against the system `ping` to a LAN target under load, with kernel receive timestamps added only if the median is more than 50 µs worse or the 99th percentile more than 500 µs worse. This task adds that comparison as an opt-in test, and records the results and this plan's decisions in the spec.

**Files:**
- Create: `internal/scheduler/accuracy_test.go`
- Modify: `docs/superpowers/specs/2026-12-21-wisping-design.md` (sections 4, 5 and 6)

**Interfaces:**
- Consumes: `icmp.New`, `(*Engine).Round`, `(*Engine).Close`; `scheduler.New`, `Options`, `Apply`, `Stop`, `Stats`; `store.Open`, `store.Options{FlushEvery}`, `(*Store).Stats().QueueDepth`; `config.Target`, `config.Settings`, `config.Snapshot`; `probe.ResolvedTarget`, `probe.RoundSettings`.
- Produces: nothing later tasks call.

The test is skipped unless `WISPING_ACCURACY_TARGET` is set, so it never runs in `make test` or CI. It takes about 90 seconds when it does run.

- [ ] **Step 1: Write the measurement**

Create `internal/scheduler/accuracy_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package scheduler_test

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/config"
	"github.com/neverprepared/wisping/internal/probe"
	"github.com/neverprepared/wisping/internal/probe/icmp"
	"github.com/neverprepared/wisping/internal/scheduler"
	"github.com/neverprepared/wisping/internal/store"
)

// The spec ("The four probes", ICMP) takes timestamps in user space and
// asks for kernel receive timestamps only if, against the system ping to a
// LAN target under load, the median is more than 50 µs worse or the 99th
// percentile more than 500 µs worse.
const (
	medianLimit = 50 * time.Microsecond
	p99Limit    = 500 * time.Microsecond

	// noiseLimit is the most the system ping's own 99th percentile may
	// exceed its median for the path to be quiet enough to judge. On a path
	// noisier than this (Wi-Fi, a busy link) the offsets are jitter, not
	// timestamp error, and the test reports them without a verdict.
	noiseLimit = time.Millisecond

	accuracyPings   = 150
	accuracySpacing = 200 * time.Millisecond
)

var pingTime = regexp.MustCompile(`time=([0-9.]+) ms`)

// systemPing runs the system ping and returns its round-trip times.
func systemPing(t *testing.T, target string) []time.Duration {
	t.Helper()
	out, err := exec.Command("ping", "-n", "-c", strconv.Itoa(accuracyPings), "-i", "0.2", target).CombinedOutput()
	if err != nil {
		t.Logf("ping: %v (continuing with what it printed)", err)
	}
	var times []time.Duration
	for _, m := range pingTime.FindAllSubmatch(out, -1) {
		ms, err := strconv.ParseFloat(string(m[1]), 64)
		if err != nil {
			t.Fatalf("ping printed an unreadable time %q", m[1])
		}
		times = append(times, time.Duration(ms*float64(time.Millisecond)))
	}
	return times
}

// quantile returns the q-quantile of a sorted, non-empty slice by nearest rank.
func quantile(sorted []time.Duration, q float64) time.Duration {
	return sorted[min(len(sorted)-1, int(q*float64(len(sorted))))]
}

// compare pings the target with the system ping and with the engine at the
// same time, the two interleaved 100 ms apart. It returns how much worse the
// engine's median and 99th percentile are, and the spread of the system
// ping's own times (99th percentile minus median) as a measure of path noise.
func compare(t *testing.T, label string, e *icmp.Engine, addr netip.Addr) (median, p99, noise time.Duration) {
	t.Helper()
	sys := make(chan []time.Duration, 1)
	go func() { sys <- systemPing(t, addr.String()) }()
	time.Sleep(100 * time.Millisecond)
	res := e.Round(context.Background(), probe.ResolvedTarget{Addr: addr},
		probe.RoundSettings{Pings: accuracyPings, Spacing: accuracySpacing, Timeout: time.Second})
	ours, theirs := res.Timings, <-sys
	if len(ours) < accuracyPings*9/10 || len(theirs) < accuracyPings*9/10 {
		t.Fatalf("%s: too few replies to compare: %d of ours, %d of ping's, of %d", label, len(ours), len(theirs), accuracyPings)
	}
	slices.Sort(ours)
	slices.Sort(theirs)
	median = quantile(ours, 0.5) - quantile(theirs, 0.5)
	p99 = quantile(ours, 0.99) - quantile(theirs, 0.99)
	t.Logf("%s: median ours %v, ping %v, offset %v; p99 ours %v, ping %v, offset %v; lost ours %d, ping %d",
		label, quantile(ours, 0.5), quantile(theirs, 0.5), median,
		quantile(ours, 0.99), quantile(theirs, 0.99), p99,
		res.Lost, accuracyPings-len(theirs))
	return median, p99, quantile(theirs, 0.99) - quantile(theirs, 0.5)
}

// TestTimingAccuracyUnderLoad measures how far the engine's round-trip
// times are from the system ping's, idle and then under load: 300 loopback
// targets scheduled as in production, the store writing their rounds, and a
// goroutine producing garbage so the collector runs often.
//
// It needs a LAN host that answers pings and takes about two minutes, so it
// runs only when WISPING_ACCURACY_TARGET names that host's IP address:
//
//	WISPING_ACCURACY_TARGET=192.168.1.1 go test -run TimingAccuracy -v ./internal/scheduler/
func TestTimingAccuracyUnderLoad(t *testing.T) {
	target := os.Getenv("WISPING_ACCURACY_TARGET")
	if target == "" {
		t.Skip("set WISPING_ACCURACY_TARGET to the IP address of a LAN host to run this measurement")
	}
	addr, err := netip.ParseAddr(target)
	if err != nil {
		t.Fatalf("WISPING_ACCURACY_TARGET: %v", err)
	}
	e, err := icmp.New()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	compare(t, "idle", e, addr)

	st, err := store.Open(t.TempDir(), store.Options{FlushEvery: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const interval = 30 * time.Second
	var targets []*config.Target
	for i := range 300 {
		targets = append(targets, &config.Target{
			ID: fmt.Sprintf("load/%03d", i), Probe: "icmp", Host: "127.0.0.1",
			Settings: config.Settings{Interval: interval, Pings: 20, Spacing: time.Second, Timeout: 3 * time.Second, Family: "ipv4"},
		})
	}
	sched := scheduler.New(scheduler.Options{Probes: map[string]probe.Probe{"icmp": e}, Sink: st})
	sched.Apply(&config.Snapshot{Targets: targets})
	defer sched.Stop()

	stopGarbage := make(chan struct{})
	defer close(stopGarbage)
	go func() {
		var keep [][]byte
		for {
			select {
			case <-stopGarbage:
				return
			default:
			}
			keep = append(keep, make([]byte, 64<<10))
			if len(keep) > 256 {
				keep = keep[:0]
			}
			time.Sleep(500 * time.Microsecond)
		}
	}()

	time.Sleep(interval + time.Second) // every target has started a round
	if running := sched.Stats().Running; running < 150 {
		t.Fatalf("only %d rounds are running; the load is not what this test claims", running)
	}
	median, p99, noise := compare(t, "under load", e, addr)

	ss := sched.Stats()
	t.Logf("load: %d rounds in flight, %d stored, %d skipped, store queue %d", ss.Running, ss.Stored,
		ss.SkippedBusy+ss.SkippedCap+ss.Missed, st.Stats().QueueDepth)
	if noise > noiseLimit {
		t.Logf("no verdict: the path is too noisy to judge (ping's own p99 is %v above its median, limit %v); use a wired LAN host or 127.0.0.1", noise, noiseLimit)
		return
	}
	if median > medianLimit {
		t.Errorf("median offset %v exceeds %v: the spec calls for kernel receive timestamps", median, medianLimit)
	}
	if p99 > p99Limit {
		t.Errorf("99th percentile offset %v exceeds %v: the spec calls for kernel receive timestamps", p99, p99Limit)
	}
}
```

- [ ] **Step 2: See that it is skipped by default and the package still passes**

Run: `gofmt -l . ; go vet ./internal/scheduler/ && go test -race -count=1 -v -run TimingAccuracy ./internal/scheduler/`
Expected: `--- SKIP: TestTimingAccuracyUnderLoad` with the message naming `WISPING_ACCURACY_TARGET`.

- [ ] **Step 3: Run it once against loopback**

Run: `WISPING_ACCURACY_TARGET=127.0.0.1 go test -count=1 -v -run TimingAccuracy -timeout 300s ./internal/scheduler/`
Expected: two log lines, `idle:` and `under load:`, each with medians, 99th percentiles and offsets, a `load:` line showing well over 150 rounds in flight, and `PASS`. It needs the system `ping` and an ICMP socket; if either is missing, say so in your report and go on. Put the two log lines in your report. If it fails because an offset is over the limit, do not change the code or the limits: report the numbers. The values recorded in the spec in step 4 are the ones measured when this plan was written, not yours.

- [ ] **Step 4: Record the results in the spec**

In `docs/superpowers/specs/2026-12-21-wisping-design.md`, section 4, find this bullet:

```markdown
- Timestamps are taken in user space. A test compares against the system
  `ping` to a LAN target **under load** (300 targets, writer active); kernel
  receive timestamps are added if the median offset exceeds 50 µs or the 99th
  percentile exceeds 500 µs.
```

Leave it as it is and insert the following directly after it, before the blank line that precedes `**TCP.**`:

```markdown
  Measured on 2026-12-21 with `internal/scheduler/accuracy_test.go`: 150 pings
  200 ms apart from Wisping and from the system `ping` at the same time, while
  300 loopback targets were being probed and their rounds stored. An offset is
  Wisping's figure minus `ping`'s.

  | Path | Platform | Median offset | 99th percentile offset |
  |---|---|---|---|
  | Loopback | macOS (Darwin 27.2), arm64 | +39 µs | +232 µs |
  | Loopback | Linux 7.2, arm64, in a container | +15 µs | +153 µs |

  Both are inside the limits, so kernel receive timestamps are not added.
  Two caveats. Idle, the macOS median offset was 59 µs, because a sleeping
  CPU wakes the reader later than a busy one. And the comparison to a LAN
  target, which is what this bullet asks for, could not be judged: the only
  LAN host available was behind Wi-Fi, with a 3.5 ms median and a 70 ms 99th
  percentile, and across four runs the median offset there ranged from
  −211 µs to +367 µs, which is jitter and not timestamp error. The test
  withholds its verdict on such a path. It should be repeated against a wired
  host.
```

- [ ] **Step 5: Record the scheduling decisions in the spec**

In section 5, replace this bullet:

```markdown
- A global cap limits concurrently running rounds. A round that cannot get a
  slot at its fire time, or whose predecessor for the same target is still
  running, is **skipped and counted**. Rounds never queue or start late.
```

with these three:

```markdown
- A global cap of 512 limits concurrently running rounds. A round that cannot
  get a slot at its fire time, or whose predecessor for the same target is
  still running, is **skipped and counted**. Rounds never queue or start late.
- A slot the scheduler reaches more than 1 second late, because the machine
  slept or the clock was stepped forward, is **missed and counted**, not run
  late. After a backward step, slots that lie ahead again are run again; the
  store ignores a second round for a slot it already holds.
- On shutdown, rounds in flight are cancelled and discarded.
```

- [ ] **Step 6: Record the config-watching decision in the spec**

In section 6, replace this bullet:

```markdown
- The file's directory is watched, so editors and tools that replace the file
  by rename are handled. `SIGHUP` also reloads.
```

with:

```markdown
- The file is checked by path every 2 seconds for a change of identity, size
  or modification time, so editors and tools that replace the file by rename
  are handled, on any file system and without a file-notification dependency.
  `SIGHUP` also reloads, and forces a reload the check did not see.
```

- [ ] **Step 7: Check the edits landed once each**

```bash
spec=docs/superpowers/specs/2026-12-21-wisping-design.md
grep -c 'A global cap of 512' $spec
grep -c 'missed and counted' $spec
grep -c 'checked by path every 2 seconds' $spec
grep -c "file's directory is watched" $spec
grep -c 'Measured on 2026-12-21' $spec
```

Expected: `1`, `1`, `1`, `0`, `1`.

- [ ] **Step 8: Run everything**

```bash
git add -A
make lint && make test && make build && make licenses
git diff --stat main -- go.mod go.sum
```

Expected: all four `make` targets exit 0, and the last command prints nothing: this plan adds no dependency.

- [ ] **Step 9: Commit**

```bash
git add -A
git commit -m "Measure ICMP timing against the system ping under load, and record this plan's decisions in the spec"
```

---

## Done when

- `make lint`, `make test`, `make build` and `make licenses` pass on macOS, and in CI on a GitHub-hosted Linux runner.
- CI's systemd step passes: the service ran as a non-root user with a datagram socket and with a raw socket, reloaded, and stored rounds.
- `wisping serve` run by hand against a real target logs `wisping started`, stores rounds, and exits 0 on `SIGTERM`.
- `go.mod` and `go.sum` are unchanged.

## Deferred to later plans

- **Plan 3:** the health endpoint reports `Scheduler.Stats`, `Watcher.Status`, `Engine.Mode` and `Store.Stats`; `serve` gains `--listen`.
- **Plan 5:** tcp, dns and http probes are registered in `serve`; until then such targets are skipped with a warning. `scheduler.host` already knows which name each of them resolves.
- **Plan 8:** the launchd plist; user documentation of the config-reload and ICMP-permission behaviour.
- **Open, no plan yet:** kernel receive timestamps. Decide from several runs of the accuracy measurement against a wired LAN host on Linux and macOS.

## Changed during execution

Review found defects in this plan's own code, and they were fixed on the branch after the tasks above were implemented. The code blocks above are therefore the first version, not the final one. The fixes: the scheduler rechecks the wall clock every 5 seconds and counts every missed slot; a target starved by the cap is named in the log; the clock-jump and late-start limits are pinned by tests; the config watcher loads a changed file only once it has stopped changing; `serve` takes `SIGHUP` over before it can log; the systemd smoke test requires answered pings; the accuracy test takes 500 samples and its conclusion in the spec was rewritten as an open question.
