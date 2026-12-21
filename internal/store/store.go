// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package store owns the SQLite database: schema, writes, and (in later
// plans) queries, rollups and retention.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/neverprepared/wisping/internal/round"
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Options tune the writer. Zero values select the defaults.
type Options struct {
	// QueueCap is the most rounds held in memory awaiting a write. When it
	// is full the oldest are dropped. Default 10000.
	QueueCap int
	// FlushEvery is how often queued rounds are written. Default 5s. A
	// negative value disables the background writer; callers then call Flush.
	FlushEvery time.Duration
	// FlushRows triggers an early write when this many rounds are queued.
	// Default 100.
	FlushRows int
}

// Store is a handle on one data directory. It is safe for concurrent use.
type Store struct {
	wdb  *sql.DB // single connection; all writes
	rdb  *sql.DB // read-only pool
	lock *os.File
	opts Options

	flushMu sync.Mutex // serialises Flush

	mu        sync.Mutex // guards the fields below
	queue     []round.Round
	seriesIDs map[string]int64 // "target\x00source" -> series.id
	dropped   uint64
	rejected  uint64
	lastWrite time.Time
	lastErr   string
	closed    bool // set by Close; later rounds are dropped

	flushAttempts uint64 // non-empty batches attempted; for tests

	kick chan struct{} // asks the writer to flush now
	done chan struct{} // closed to stop the writer; never reassigned
	stop sync.Once     // closes done exactly once
	wg   sync.WaitGroup
}

// Open locks dir (creating it if needed), opens the database inside it and
// brings its schema up to date.
func Open(dir string, opts Options) (*Store, error) {
	if opts.QueueCap < 0 || opts.FlushRows < 0 {
		return nil, errors.New("store: QueueCap and FlushRows must not be negative")
	}
	if opts.QueueCap == 0 {
		opts.QueueCap = 10000
	}
	if opts.FlushEvery == 0 {
		opts.FlushEvery = 5 * time.Second
	}
	if opts.FlushRows == 0 {
		opts.FlushRows = 100
	}

	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "wisping.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("store: data directory %s is in use by another wisping process: %w", dir, err)
	}

	s := &Store{
		lock:      lock,
		opts:      opts,
		seriesIDs: map[string]int64{},
		kick:      make(chan struct{}, 1),
		done:      make(chan struct{}),
	}
	dbPath := filepath.Join(dir, "wisping.db")

	// Create the database file private before SQLite opens it: MkdirAll does
	// not tighten a directory that already exists, and SQLite gives the -wal
	// and -shm files the database file's mode.
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	if err := f.Close(); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}

	if s.wdb, err = sql.Open("sqlite", dsn(dbPath, false)); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	s.wdb.SetMaxOpenConns(1)
	if err := migrate(context.Background(), s.wdb); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}

	if s.rdb, err = sql.Open("sqlite", dsn(dbPath, true)); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	s.rdb.SetMaxOpenConns(4)
	if err := s.rdb.Ping(); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	if opts.FlushEvery > 0 {
		s.wg.Add(1)
		go s.loop(s.done)
	}
	return s, nil
}

// dsn builds the connection string. auto_vacuum comes first because SQLite
// only honours it before the first table is created. dbPath must be absolute.
func dsn(dbPath string, readOnly bool) string {
	q := url.Values{}
	q.Add("_pragma", "auto_vacuum(INCREMENTAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "journal_size_limit(67108864)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	}
	// The path goes through url.URL so characters such as # ? and % are
	// percent-encoded rather than read as URI syntax.
	return (&url.URL{Scheme: "file", Path: dbPath, RawQuery: q.Encode()}).String()
}

// migrate applies every embedded migration newer than the database's
// user_version, each in its own transaction.
func migrate(ctx context.Context, db *sql.DB) error {
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)

	var current int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	if current > len(names) {
		return fmt.Errorf("database schema version %d is newer than this binary supports (%d); upgrade wisping", current, len(names))
	}
	for i := current; i < len(names); i++ {
		body, err := migrationFS.ReadFile(names[i])
		if err != nil {
			return err
		}
		slog.Info("applying database migration", "file", path.Base(names[i]), "version", i+1)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", path.Base(names[i]), err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", path.Base(names[i]), err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %s: %w", path.Base(names[i]), err)
		}
	}
	return nil
}

// Close stops the writer, writes anything still queued, and releases the
// database and the directory lock. It is safe to call on a partly opened
// Store, and safe to call twice.
func (s *Store) Close() error {
	var first error
	s.stop.Do(func() { close(s.done) })
	s.wg.Wait()
	if s.wdb != nil {
		if err := s.flush(context.Background(), true); err != nil && !errors.Is(err, errClosed) {
			first = err
		}
	}
	s.mu.Lock()
	s.closed = true // already set by the final flush unless the open was partial
	s.mu.Unlock()
	for _, db := range []*sql.DB{s.rdb, s.wdb} {
		if db != nil {
			if err := db.Close(); err != nil && first == nil {
				first = err
			}
		}
	}
	if s.lock != nil {
		if err := s.lock.Close(); err != nil && first == nil {
			first = err
		}
		s.lock = nil
	}
	s.rdb, s.wdb = nil, nil
	return first
}
