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
// and deployment tools do, is seen like an edit in place. A changed file is
// loaded only once two checks in a row find it the same, so a file that is
// still being written is left alone: a truncated file would otherwise load
// as a valid config with fewer targets, or none. A file that fails to load
// never replaces the snapshot in use.
type Watcher struct {
	path string

	mu       sync.Mutex
	seen     os.FileInfo // the file as it was when last read; nil if it was missing
	pending  os.FileInfo // a changed file seen at the last check, not yet loaded
	waiting  bool        // pending is set (it may be nil: the file is missing)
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
	w.seen, w.pending, w.waiting = info, nil, false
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

// sameFile reports whether two checks saw the same file: the same file at
// the path, the same size and the same modification time. nil stands for a
// missing file.
func sameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// changed reports whether the file should be loaded now: it differs from
// the one last read, and it is the same as at the previous check, so it has
// stopped changing. An edit that keeps the file's identity, size and
// modification time, within the timestamp resolution of the file system, is
// not seen; the reload channel of Run covers that case.
func (w *Watcher) changed() bool {
	info, err := os.Stat(w.path)
	if err != nil {
		info = nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if sameFile(w.seen, info) {
		w.pending, w.waiting = nil, false
		return false
	}
	if w.waiting && sameFile(w.pending, info) {
		return true
	}
	w.pending, w.waiting = info, true
	return false
}

// Run checks the file every interval and loads it once it has changed and
// then stayed the same for one interval. A value received from reload
// (wired to SIGHUP) loads it at once. Run returns when ctx ends. Each successful load is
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
