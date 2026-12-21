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
