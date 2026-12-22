// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package scheduler_test

import (
	"context"
	"errors"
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
	// exceed its median for the path to be quiet enough to judge: half the
	// limit being judged. On a noisier path (Wi-Fi, a busy link) the
	// offsets are jitter, not timestamp error, and the test reports them
	// without a verdict.
	noiseLimit = 250 * time.Microsecond

	// 500 samples make the 99th percentile the fifth largest. With fewer it
	// is one or two outliers, and it moved by 300 µs between runs.
	accuracyPings   = 500
	accuracySpacing = 200 * time.Millisecond
)

var pingTime = regexp.MustCompile(`time=([0-9.]+) ms`)

// systemPing runs the system ping and returns its round-trip times. The
// system ping is the reference because it takes its receive time from the
// kernel (SO_TIMESTAMP), so its figures leave out the time a reply waits for
// the process to be scheduled; ours do not. It runs on its own goroutine in
// compare, so it reports problems as an error instead of failing the test.
func systemPing(target string) ([]time.Duration, error) {
	cmd := exec.Command("ping", "-n", "-c", strconv.Itoa(accuracyPings), "-i", "0.2", target)
	cmd.Env = append(os.Environ(), "LC_ALL=C") // a decimal point, whatever the locale
	out, runErr := cmd.CombinedOutput()        // ping exits non-zero on any loss; what it printed still counts
	var times []time.Duration
	for _, m := range pingTime.FindAllSubmatch(out, -1) {
		ms, err := strconv.ParseFloat(string(m[1]), 64)
		if err != nil {
			return nil, fmt.Errorf("ping printed an unreadable time %q", m[1])
		}
		times = append(times, time.Duration(ms*float64(time.Millisecond)))
	}
	if len(times) == 0 {
		return nil, errors.Join(fmt.Errorf("ping printed no times: %.200s", out), runErr)
	}
	return times, nil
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
	type pinged struct {
		times []time.Duration
		err   error
	}
	sys := make(chan pinged, 1)
	go func() {
		times, err := systemPing(addr.String())
		sys <- pinged{times, err}
	}()
	time.Sleep(100 * time.Millisecond)
	res := e.Round(context.Background(), probe.ResolvedTarget{Addr: addr},
		probe.RoundSettings{Pings: accuracyPings, Spacing: accuracySpacing, Timeout: time.Second})
	got := <-sys
	if got.err != nil {
		t.Fatalf("%s: system ping: %v", label, got.err)
	}
	ours, theirs := res.Timings, got.times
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
// The verdict is taken under load, as the spec asks; the idle figures are
// logged for comparison. One run is one sample of a figure that varies from
// run to run, so judge by several.
//
// It needs a LAN host that answers pings and takes about four minutes, so it
// runs only when WISPING_ACCURACY_TARGET names that host's IP address:
//
//	WISPING_ACCURACY_TARGET=192.168.1.1 go test -run TimingAccuracy -v -timeout 600s ./internal/scheduler/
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
