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

// watchEvery is how often the config file is checked. Tests change it.
var watchEvery = config.DefaultWatchEvery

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
	// SIGHUP is taken over before anything slow happens and before anything
	// is logged. Until it is, the signal kills the process, and a supervisor
	// may send it as soon as it sees the process or its first log line.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	prevLogger := slog.Default()
	defer slog.SetDefault(prevLogger)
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
	sched.Apply(snap)
	slog.Info("wisping started", "version", version, "config", *cfgPath, "data", *dataDir,
		"targets", len(snap.Targets), "probed", sched.Stats().Targets)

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
		watcher.Run(bg, watchEvery, reload, sched.Apply)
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
	// Rounds cut short by this shutdown are not counted as discarded: they
	// are how every stop looks, not a fault.
	ss, sts := sched.Stats(), st.Stats()
	slog.Info("wisping stopped", "stored", ss.Stored, "answered", ss.Answered, "skipped", ss.SkippedBusy+ss.SkippedCap+ss.Missed,
		"discarded", ss.Unmeasured+ss.ClockJumps, "dropped", sts.Dropped+sts.Rejected)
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
