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

// A file caught half-written must not be loaded: an empty or truncated file
// is a valid config with fewer targets, and applying it would stop probing.
func TestWatcherWaitsForTheFileToSettle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wisping.yaml")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(cfgWith("192.0.2.1"))
	w := NewWatcher(path)
	if _, err := w.Load(); err != nil {
		t.Fatal(err)
	}
	if w.changed() {
		t.Fatal("an untouched file is reported as changed")
	}

	write("") // the editor has truncated the file
	if w.changed() {
		t.Fatal("a file first seen changed at this check was reported ready to load")
	}
	write(cfgWith("192.0.2.1", "192.0.2.2")) // and now written it
	if w.changed() {
		t.Fatal("a file that changed again since the last check was reported ready to load")
	}
	if !w.changed() {
		t.Fatal("a file that has stopped changing was not reported ready to load")
	}
	snap, err := w.Load()
	if err != nil || len(snap.Targets) != 2 {
		t.Fatalf("Load = %v, %v", snap, err)
	}
	if w.changed() {
		t.Fatal("the file just loaded is reported as changed")
	}
}

// A file that stays broken, or stays missing, is loaded once, not at every
// check, so the error is logged once.
func TestWatcherDoesNotRetryAFileThatHasNotChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wisping.yaml")
	if err := os.WriteFile(path, []byte("targets:\n  a:\n    probe: nonsense\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := NewWatcher(path)
	if _, err := w.Load(); err == nil {
		t.Fatal("a bad file loaded")
	}
	for range 3 {
		if w.changed() {
			t.Fatal("a broken file that has not changed is to be loaded again")
		}
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if w.changed() {
		t.Fatal("a file that has just gone is reported ready at the first check")
	}
	if !w.changed() {
		t.Fatal("a file that stays gone is not reported at the second check")
	}
	if _, err := w.Load(); err == nil {
		t.Fatal("a missing file loaded")
	}
	for range 3 {
		if w.changed() {
			t.Fatal("a file that stays missing is to be loaded again")
		}
	}
}
