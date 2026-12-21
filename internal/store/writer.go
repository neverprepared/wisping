// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/neverprepared/wisping/internal/round"
)

// Stats describes the writer, for the health endpoint.
type Stats struct {
	QueueDepth int       // rounds waiting to be written
	Dropped    uint64    // rounds discarded because the queue was full
	Rejected   uint64    // rounds discarded because they were malformed
	LastWrite  time.Time // last successful write; zero if none yet
	LastError  string    // last write error; empty once a write succeeds
}

// Put queues a round for writing. It never blocks and never fails: a storage
// problem must not stop probing. A malformed round is counted and discarded;
// when the queue is full the oldest rounds are discarded to make room. After
// Close, rounds are counted as dropped. Put takes ownership of r.Timings: the
// caller must not modify that slice afterwards.
func (s *Store) Put(r round.Round) {
	valid := r.Target != "" && r.Source != "" && r.Sent > 0 &&
		r.Lost >= 0 && r.Lost <= r.Sent && len(r.Timings) == r.Sent-r.Lost

	s.mu.Lock()
	if s.closed {
		s.dropped++
		s.mu.Unlock()
		return
	}
	if !valid {
		s.rejected++
		s.mu.Unlock()
		return
	}
	if over := len(s.queue) + 1 - s.opts.QueueCap; over > 0 {
		s.queue = s.queue[over:]
		s.dropped += uint64(over)
	}
	s.queue = append(s.queue, r)
	// While writes are failing, retries belong to the ticker alone; kicking
	// on every Put would hammer a broken disk and flood the log.
	kick := len(s.queue) >= s.opts.FlushRows && s.lastErr == ""
	s.mu.Unlock()

	if kick {
		select {
		case s.kick <- struct{}{}:
		default: // a flush is already requested
		}
	}
}

// Stats returns a snapshot of the writer's state.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{
		QueueDepth: len(s.queue),
		Dropped:    s.dropped,
		Rejected:   s.rejected,
		LastWrite:  s.lastWrite,
		LastError:  s.lastErr,
	}
}

var errClosed = errors.New("store: closed")

// Flush writes every queued round in one transaction. If the write fails the
// rounds go back on the queue to be retried, subject to the queue's capacity.
// After Close it returns an error.
func (s *Store) Flush(ctx context.Context) error {
	return s.flush(ctx, false)
}

// flush is Flush. With final set it also marks the store closed, in the same
// critical section that takes the last batch, so every round is either in
// that batch or counted as dropped by Put.
func (s *Store) flush(ctx context.Context, final bool) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errClosed
	}
	s.closed = final
	batch := s.queue
	s.queue = nil
	if len(batch) > 0 {
		s.flushAttempts++
	}
	s.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}

	added, err := s.writeBatch(ctx, batch)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.lastErr = err.Error()
		merged := append(batch, s.queue...) // failed rounds are older, so they go first
		if over := len(merged) - s.opts.QueueCap; over > 0 {
			merged = merged[over:]
			s.dropped += uint64(over)
		}
		s.queue = merged
		return err
	}
	for key, id := range added {
		s.seriesIDs[key] = id
	}
	s.lastErr = ""
	s.lastWrite = time.Now()
	return nil
}

// writeBatch inserts the rounds and returns the series IDs it had to look up,
// which the caller caches only once the transaction has committed.
func (s *Store) writeBatch(ctx context.Context, batch []round.Round) (map[string]int64, error) {
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() // no effect after Commit

	insert, err := tx.PrepareContext(ctx, `
		INSERT INTO raw (series, time, sent, lost, timings) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`)
	if err != nil {
		return nil, err
	}
	defer insert.Close()

	added := map[string]int64{}
	for _, r := range batch {
		key := r.Target + "\x00" + r.Source
		s.mu.Lock()
		id, ok := s.seriesIDs[key]
		s.mu.Unlock()
		if !ok {
			id, ok = added[key]
		}
		if !ok {
			if id, err = seriesID(ctx, tx, r.Target, r.Source); err != nil {
				return nil, err
			}
			added[key] = id
		}
		if _, err := insert.ExecContext(ctx, id, r.Time, r.Sent, r.Lost, EncodeTimings(r.Timings)); err != nil {
			return nil, err
		}
	}
	return added, tx.Commit()
}

func seriesID(ctx context.Context, tx *sql.Tx, target, source string) (int64, error) {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO series (target, source) VALUES (?, ?) ON CONFLICT DO NOTHING`, target, source); err != nil {
		return 0, err
	}
	var id int64
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM series WHERE target = ? AND source = ?`, target, source).Scan(&id)
	return id, err
}

// loop is the background writer: it flushes on a timer and when Put signals
// that enough rounds are queued.
func (s *Store) loop(done <-chan struct{}) {
	defer s.wg.Done()
	ticker := time.NewTicker(s.opts.FlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		case <-s.kick:
		}
		wasFailing := s.Stats().LastError != ""
		if err := s.Flush(context.Background()); err != nil {
			if !wasFailing {
				slog.Error("writing rounds failed; will retry every "+s.opts.FlushEvery.String(), "err", err)
			}
		} else if wasFailing {
			slog.Info("writing rounds recovered")
		}
	}
}
