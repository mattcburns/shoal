// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

type SQLiteStore struct {
	db  *sqlite.DB
	mem *MemoryStore
	mu  sync.Mutex
}

func NewSQLiteStore(db *sqlite.DB, ringCap int) (*SQLiteStore, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("eventlog: sqlite database is required")
	}
	if ringCap <= 0 {
		ringCap = DefaultRingCapacity
	}
	s := &SQLiteStore{
		db:  db,
		mem: NewMemoryStore(ringCap),
	}
	if err := s.recover(ringCap); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *SQLiteStore) recover(ringCap int) error {
	ctx := context.Background()
	var maxSeq uint64
	if err := s.db.Reader().QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&maxSeq); err != nil {
		return fmt.Errorf("eventlog: max seq: %w", err)
	}
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM events ORDER BY seq DESC LIMIT ?`, ringCap)
	if err != nil {
		return fmt.Errorf("eventlog: load ring: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var rev []Event
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return fmt.Errorf("eventlog: scan: %w", err)
		}
		var ev Event
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			return fmt.Errorf("eventlog: decode: %w", err)
		}
		rev = append(rev, ev)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	events := make([]Event, len(rev))
	for i := range rev {
		events[len(rev)-1-i] = rev[i]
	}
	s.mem.loadInitial(events, maxSeq+1)
	return nil
}

func (s *SQLiteStore) Append(ctx context.Context, e Event) (Event, error) {
	e = normalize(e)
	s.mu.Lock()
	defer s.mu.Unlock()
	e.Seq = s.mem.LatestSeq() + 1
	raw, err := json.Marshal(e)
	if err != nil {
		observability.IncPersistenceError("event_append")
		slog.Warn("eventlog marshal failed", "type", e.Type, "err", err)
		return Event{}, fmt.Errorf("eventlog: marshal: %w", err)
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO events (seq, job_id, device_id, ts, data_json) VALUES (?, ?, ?, ?, ?)
	`, e.Seq, nullIfEmpty(e.JobID), nullIfEmpty(e.DeviceID), sqlite.FormatTimestamp(e.TS), string(raw))
	if err != nil {
		observability.IncPersistenceError("event_append")
		slog.Warn("eventlog insert failed", "type", e.Type, "err", err)
		return Event{}, fmt.Errorf("eventlog: insert: %w", err)
	}
	s.mem.commitPrepared(e)
	return e, nil
}

func (s *SQLiteStore) Since(ctx context.Context, f SinceFilter) (SinceResult, error) {
	f.JobID = strings.TrimSpace(f.JobID)
	f.DeviceID = strings.TrimSpace(f.DeviceID)
	limit := clampLimit(f.Limit)
	q := `SELECT data_json FROM events WHERE seq > ?`
	args := make([]any, 0, 4)
	args = append(args, f.AfterSeq)
	if f.JobID != "" {
		q += ` AND job_id = ?`
		args = append(args, f.JobID)
	}
	if f.DeviceID != "" {
		q += ` AND device_id = ?`
		args = append(args, f.DeviceID)
	}
	q += ` ORDER BY seq ASC`
	if len(f.Types) == 0 {
		q += ` LIMIT ?`
		args = append(args, limit+1)
	}
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return SinceResult{}, fmt.Errorf("eventlog: since: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]Event, 0)
	hasMore := false
	var maxReturned uint64
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return SinceResult{}, err
		}
		if !matchesScope(ev, f.JobID, f.DeviceID) || !matchesPatterns(ev, f.Types) {
			continue
		}
		if len(out) >= limit {
			hasMore = true
			break
		}
		if ev.Seq > maxReturned {
			maxReturned = ev.Seq
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return SinceResult{}, err
	}
	latest := max(s.LatestSeq(), maxReturned)
	return SinceResult{Events: out, LatestSeq: latest, HasMore: hasMore}, nil
}

func (s *SQLiteStore) Wait(ctx context.Context, f WaitFilter) (WaitResult, error) {
	return s.mem.Wait(ctx, f)
}

func (s *SQLiteStore) History(ctx context.Context, f HistoryFilter) ([]Event, error) {
	f.JobID = strings.TrimSpace(f.JobID)
	f.DeviceID = strings.TrimSpace(f.DeviceID)
	limit := clampLimit(f.Limit)
	q := `SELECT data_json FROM events WHERE 1=1`
	args := make([]any, 0, 4)
	if f.JobID != "" {
		q += ` AND job_id = ?`
		args = append(args, f.JobID)
	}
	if f.DeviceID != "" {
		q += ` AND device_id = ?`
		args = append(args, f.DeviceID)
	}
	if !f.Since.IsZero() {
		q += ` AND ts >= ?`
		args = append(args, sqlite.FormatTimestamp(f.Since))
	}
	q += ` ORDER BY seq DESC`
	if len(f.Types) == 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("eventlog: history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	matched := make([]Event, 0, min(limit, 64))
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		if !matchesPatterns(ev, f.Types) {
			continue
		}
		matched = append(matched, ev)
		if len(matched) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(matched)
	return matched, nil
}

func (s *SQLiteStore) LatestSeq() uint64 { return s.mem.LatestSeq() }

func (s *SQLiteStore) PinJob(jobID string) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mem.mu.Lock()
	if _, exists := s.mem.pinned[jobID]; exists {
		s.mem.mu.Unlock()
		return
	}
	s.mem.mu.Unlock()

	rows, err := s.db.Reader().QueryContext(context.Background(), `SELECT data_json FROM events WHERE job_id = ? ORDER BY seq ASC`, jobID)
	if err != nil {
		s.mem.PinJob(jobID)
		return
	}
	defer func() { _ = rows.Close() }()
	var existing []Event
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			continue
		}
		existing = append(existing, ev)
	}
	if rows.Err() != nil {
		s.mem.PinJob(jobID)
		return
	}
	s.mem.mu.Lock()
	if _, exists := s.mem.pinned[jobID]; !exists {
		s.mem.pinned[jobID] = existing
	}
	s.mem.mu.Unlock()
}

func (s *SQLiteStore) UnpinJob(jobID string) { s.mem.UnpinJob(jobID) }

func (s *SQLiteStore) PruneOlderThan(ctx context.Context, cutoff time.Time, minKeepSeq uint64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `DELETE FROM events WHERE rowid IN (SELECT rowid FROM events WHERE ts < ?`
	args := []any{sqlite.FormatTimestamp(cutoff)}
	if minKeepSeq > 0 {
		q += ` AND seq < ?`
		args = append(args, minKeepSeq)
	}
	q += ` LIMIT 5000)`
	total := 0
	for {
		res, err := s.db.Writer().ExecContext(ctx, q, args...)
		if err != nil {
			return total, fmt.Errorf("eventlog: prune: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("eventlog: prune rows: %w", err)
		}
		total += int(n)
		if n < 5000 {
			break
		}
	}
	if err := s.db.Compact(ctx); err != nil {
		return total, err
	}
	return total, nil
}

func (s *SQLiteStore) Close() error { return nil }

func scanEvent(sc interface{ Scan(dest ...any) error }) (Event, error) {
	var raw string
	if err := sc.Scan(&raw); err != nil {
		return Event{}, err
	}
	var ev Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return Event{}, fmt.Errorf("eventlog: decode: %w", err)
	}
	return ev, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

var _ Store = (*SQLiteStore)(nil)
