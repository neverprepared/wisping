// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// noWriter disables the background flusher so tests control when rows are written.
var noWriter = Options{FlushEvery: -1}

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), noWriter)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenCreatesSchema(t *testing.T) {
	s := openTemp(t)
	rows, err := s.rdb.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	if got := strings.Join(names, " "); got != "raw rollup rollup_dirty rollup_state series" {
		t.Fatalf("tables = %q", got)
	}
}

func TestPragmas(t *testing.T) {
	s := openTemp(t)
	checks := map[string]string{
		"PRAGMA journal_mode": "wal",
		"PRAGMA auto_vacuum":  "2", // INCREMENTAL; only settable before the first table exists
		"PRAGMA synchronous":  "1", // NORMAL
		"PRAGMA user_version": "1",
	}
	for q, want := range checks {
		var got string
		if err := s.wdb.QueryRow(q).Scan(&got); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
}

func TestReadHandleCannotWrite(t *testing.T) {
	s := openTemp(t)
	if _, err := s.rdb.Exec(`INSERT INTO series (target, source) VALUES ('x', 'local')`); err == nil {
		t.Fatal("write through the read handle succeeded")
	}
}

func TestSecondOpenIsRefused(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	_, err = Open(dir, noWriter)
	if err == nil || !strings.Contains(err.Error(), "in use by another wisping process") {
		t.Fatalf("second Open error = %v", err)
	}
}

func TestReopenKeepsData(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.wdb.Exec(`INSERT INTO series (target, source) VALUES ('gw', 'local')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir, noWriter)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	var n int
	if err := s.rdb.QueryRow(`SELECT count(*) FROM series`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("series rows after reopen = %d, err %v", n, err)
	}
}

func TestNewerSchemaIsRefused(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.wdb.ExecContext(context.Background(), `PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	_, err = Open(dir, noWriter)
	if err == nil || !strings.Contains(err.Error(), "newer than this binary supports") {
		t.Fatalf("Open error = %v", err)
	}
}

func TestAwkwardDirectoryName(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "a#b?c d%41")
	s, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.wdb.Exec(`INSERT INTO series (target, source) VALUES ('gw', 'local')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "wisping.db")); err != nil {
		t.Fatalf("wisping.db not inside the data directory: %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "a#b?c d%41" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("parent directory entries = %q, want only the data directory", names)
	}

	s, err = Open(dir, noWriter)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	var n int
	if err := s.rdb.QueryRow(`SELECT count(*) FROM series`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("series rows after reopen = %d, err %v", n, err)
	}
}
