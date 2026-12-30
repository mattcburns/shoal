// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

type RotationRunListQuery struct {
	State  string
	Kind   string
	Mode   string
	Limit  int
	Cursor string
}

type RotationRunPage struct {
	Runs       []RotationRun `json:"runs"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

type RotationItemListQuery struct {
	RunID  string
	State  string
	Limit  int
	Cursor string
}

type RotationItemPage struct {
	Items      []RotationItem `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

type RotationStore interface {
	SaveRun(ctx context.Context, run RotationRun) error
	GetRun(ctx context.Context, id string) (RotationRun, error)
	GetRunByIdempotency(ctx context.Context, key string) (RotationRun, bool, error)
	ListRunsPage(ctx context.Context, q RotationRunListQuery) (RotationRunPage, error)
	ListActiveRuns(ctx context.Context) ([]RotationRun, error)
	DeleteRun(ctx context.Context, id string) error

	SaveItem(ctx context.Context, item RotationItem) error
	GetItem(ctx context.Context, runID, deviceID string) (RotationItem, error)
	ListItems(ctx context.Context, runID string) ([]RotationItem, error)
	ListItemsPage(ctx context.Context, q RotationItemListQuery) (RotationItemPage, error)
	ListInFlightItems(ctx context.Context) ([]RotationItem, error)
}

type MemoryRotationStore struct {
	mu    sync.Mutex
	runs  map[string]RotationRun
	items map[string]map[string]RotationItem
}

func NewMemoryRotationStore() *MemoryRotationStore {
	return &MemoryRotationStore{
		runs:  make(map[string]RotationRun),
		items: make(map[string]map[string]RotationItem),
	}
}

func cloneRotationRun(r RotationRun) RotationRun {
	r.DeviceIDs = slices.Clone(r.DeviceIDs)
	if r.Selector != nil {
		m := make(map[string]string, len(r.Selector))
		maps.Copy(m, r.Selector)
		r.Selector = m
	}
	r.CertSANs = slices.Clone(r.CertSANs)
	r.RevokedAPIKeyIDs = slices.Clone(r.RevokedAPIKeyIDs)
	r.RemediationChecklist = slices.Clone(r.RemediationChecklist)
	return r
}

func cloneRotationItem(it RotationItem) RotationItem {
	return it
}

func (s *MemoryRotationStore) SaveRun(_ context.Context, run RotationRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[run.ID] = cloneRotationRun(run)
	if _, ok := s.items[run.ID]; !ok {
		s.items[run.ID] = make(map[string]RotationItem)
	}
	return nil
}

func (s *MemoryRotationStore) GetRun(_ context.Context, id string) (RotationRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[id]
	if !ok {
		return RotationRun{}, fmt.Errorf("%w: rotation run %q not found", ErrNotFound, id)
	}
	return cloneRotationRun(r), nil
}

func (s *MemoryRotationStore) GetRunByIdempotency(_ context.Context, key string) (RotationRun, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key = strings.TrimSpace(key)
	if key == "" {
		return RotationRun{}, false, nil
	}
	for _, r := range s.runs {
		if r.IdempotencyKey == key {
			return cloneRotationRun(r), true, nil
		}
	}
	return RotationRun{}, false, nil
}

func (s *MemoryRotationStore) ListRunsPage(_ context.Context, q RotationRunListQuery) (RotationRunPage, error) {
	s.mu.Lock()
	all := make([]RotationRun, 0, len(s.runs))
	for _, r := range s.runs {
		if q.State != "" && !strings.EqualFold(r.State, q.State) {
			continue
		}
		if q.Kind != "" && !strings.EqualFold(r.Kind, q.Kind) {
			continue
		}
		if q.Mode != "" && !strings.EqualFold(r.Mode, q.Mode) {
			continue
		}
		all = append(all, cloneRotationRun(r))
	}
	s.mu.Unlock()

	slices.SortFunc(all, func(a, b RotationRun) int {
		at := a.CreatedAt.UTC().Format(time.RFC3339Nano)
		bt := b.CreatedAt.UTC().Format(time.RFC3339Nano)
		if at != bt {
			if at > bt {
				return -1
			}
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})

	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	curTS, curID := "", ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return RotationRunPage{}, fmt.Errorf("primitives: %w", err)
		}
		if len(cur.Keys) != 2 {
			return RotationRunPage{}, fmt.Errorf("primitives: %w", sqlite.ErrInvalidCursor)
		}
		curTS, curID = cur.Keys[0], cur.Keys[1]
	}

	filtered := make([]RotationRun, 0, len(all))
	for _, r := range all {
		ts := r.CreatedAt.UTC().Format(time.RFC3339Nano)
		if curTS != "" && (ts > curTS || (ts == curTS && r.ID >= curID)) {
			continue
		}
		filtered = append(filtered, r)
	}
	next := ""
	if len(filtered) > limit {
		last := filtered[limit-1]
		filtered = filtered[:limit]
		enc, err := sqlite.EncodeCursor(sqlite.FormatTimestamp(last.CreatedAt), last.ID)
		if err != nil {
			return RotationRunPage{}, err
		}
		next = enc
	}
	return RotationRunPage{Runs: filtered, NextCursor: next}, nil
}

func (s *MemoryRotationStore) ListActiveRuns(_ context.Context) ([]RotationRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []RotationRun
	for _, r := range s.runs {
		if isActiveRotationRunState(r.State) {
			out = append(out, cloneRotationRun(r))
		}
	}
	return out, nil
}

func (s *MemoryRotationStore) DeleteRun(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.runs[id]; !ok {
		return fmt.Errorf("%w: rotation run %q not found", ErrNotFound, id)
	}
	delete(s.runs, id)
	delete(s.items, id)
	return nil
}

func (s *MemoryRotationStore) SaveItem(_ context.Context, item RotationItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	byDev, ok := s.items[item.RunID]
	if !ok {
		byDev = make(map[string]RotationItem)
		s.items[item.RunID] = byDev
	}
	byDev[item.DeviceID] = cloneRotationItem(item)
	return nil
}

func (s *MemoryRotationStore) GetItem(_ context.Context, runID, deviceID string) (RotationItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	byDev, ok := s.items[runID]
	if !ok {
		return RotationItem{}, fmt.Errorf("%w: rotation item %s/%s not found", ErrNotFound, runID, deviceID)
	}
	it, ok := byDev[deviceID]
	if !ok {
		return RotationItem{}, fmt.Errorf("%w: rotation item %s/%s not found", ErrNotFound, runID, deviceID)
	}
	return cloneRotationItem(it), nil
}

func (s *MemoryRotationStore) ListItems(_ context.Context, runID string) ([]RotationItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	byDev := s.items[runID]
	out := make([]RotationItem, 0, len(byDev))
	for _, it := range byDev {
		out = append(out, cloneRotationItem(it))
	}
	slices.SortFunc(out, func(a, b RotationItem) int {
		if a.Order != b.Order {
			if a.Order < b.Order {
				return -1
			}
			return 1
		}
		return strings.Compare(a.DeviceID, b.DeviceID)
	})
	return out, nil
}

func (s *MemoryRotationStore) ListItemsPage(ctx context.Context, q RotationItemListQuery) (RotationItemPage, error) {
	all, err := s.ListItems(ctx, q.RunID)
	if err != nil {
		return RotationItemPage{}, err
	}
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	curDev := ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return RotationItemPage{}, fmt.Errorf("primitives: %w", err)
		}
		if len(cur.Keys) != 1 {
			return RotationItemPage{}, fmt.Errorf("primitives: %w", sqlite.ErrInvalidCursor)
		}
		curDev = cur.Keys[0]
	}
	slices.SortFunc(all, func(a, b RotationItem) int {
		return strings.Compare(a.DeviceID, b.DeviceID)
	})
	filtered := make([]RotationItem, 0, len(all))
	for _, it := range all {
		if q.State != "" && !strings.EqualFold(it.State, q.State) {
			continue
		}
		if curDev != "" && it.DeviceID <= curDev {
			continue
		}
		filtered = append(filtered, it)
	}
	next := ""
	if len(filtered) > limit {
		last := filtered[limit-1]
		filtered = filtered[:limit]
		enc, err := sqlite.EncodeCursor(last.DeviceID)
		if err != nil {
			return RotationItemPage{}, err
		}
		next = enc
	}
	return RotationItemPage{Items: filtered, NextCursor: next}, nil
}

func (s *MemoryRotationStore) ListInFlightItems(_ context.Context) ([]RotationItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []RotationItem
	for _, byDev := range s.items {
		for _, it := range byDev {
			if isInFlightRotationItemState(it.State) {
				out = append(out, cloneRotationItem(it))
			}
		}
	}
	return out, nil
}

type SQLiteRotationStore struct {
	db *sqlite.DB
}

func NewSQLiteRotationStore(db *sqlite.DB) (*SQLiteRotationStore, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("primitives: sqlite database is required")
	}
	return &SQLiteRotationStore{db: db}, nil
}

func (s *SQLiteRotationStore) SaveRun(ctx context.Context, run RotationRun) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("primitives: marshal rotation run: %w", err)
	}
	createdAt := sqlite.FormatTimestamp(run.CreatedAt)
	updatedAt := sqlite.FormatTimestamp(run.UpdatedAt)
	_, err = s.db.Writer().ExecContext(ctx,
		`INSERT INTO rotation_runs(id, kind, mode, state, created_at, updated_at, data_json)
		 VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET kind=excluded.kind, mode=excluded.mode, state=excluded.state, updated_at=excluded.updated_at, data_json=excluded.data_json`,
		run.ID, run.Kind, run.Mode, run.State, createdAt, updatedAt, string(raw),
	)
	if err != nil {
		return fmt.Errorf("primitives: save rotation run: %w", err)
	}
	return nil
}

func (s *SQLiteRotationStore) GetRun(ctx context.Context, id string) (RotationRun, error) {
	var raw string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT data_json FROM rotation_runs WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return RotationRun{}, fmt.Errorf("%w: rotation run %q not found", ErrNotFound, id)
	}
	if err != nil {
		return RotationRun{}, fmt.Errorf("primitives: get rotation run: %w", err)
	}
	var run RotationRun
	if err := json.Unmarshal([]byte(raw), &run); err != nil {
		return RotationRun{}, fmt.Errorf("primitives: decode rotation run: %w", err)
	}
	return run, nil
}

func (s *SQLiteRotationStore) GetRunByIdempotency(ctx context.Context, key string) (RotationRun, bool, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return RotationRun{}, false, nil
	}
	var raw string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT data_json FROM rotation_runs WHERE json_extract(data_json, '$.idempotency_key') = ? LIMIT 1`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return RotationRun{}, false, nil
	}
	if err != nil {
		return RotationRun{}, false, fmt.Errorf("primitives: get rotation run by idempotency: %w", err)
	}
	var run RotationRun
	if err := json.Unmarshal([]byte(raw), &run); err != nil {
		return RotationRun{}, false, fmt.Errorf("primitives: decode rotation run: %w", err)
	}
	return run, true, nil
}

func (s *SQLiteRotationStore) ListRunsPage(ctx context.Context, q RotationRunListQuery) (RotationRunPage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	curTS, curID := "", ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return RotationRunPage{}, fmt.Errorf("primitives: %w", err)
		}
		if len(cur.Keys) != 2 {
			return RotationRunPage{}, fmt.Errorf("primitives: %w", sqlite.ErrInvalidCursor)
		}
		curTS, curID = cur.Keys[0], cur.Keys[1]
	}
	query := `SELECT created_at, id, data_json FROM rotation_runs WHERE 1=1`
	args := make([]any, 0, 8)
	if state := strings.TrimSpace(q.State); state != "" {
		query += ` AND LOWER(state) = LOWER(?)`
		args = append(args, state)
	}
	if kind := strings.TrimSpace(q.Kind); kind != "" {
		query += ` AND LOWER(kind) = LOWER(?)`
		args = append(args, kind)
	}
	if mode := strings.TrimSpace(q.Mode); mode != "" {
		query += ` AND LOWER(mode) = LOWER(?)`
		args = append(args, mode)
	}
	if curTS != "" {
		pred, err := sqlite.KeysetPredicate([]string{"created_at", "id"}, true)
		if err != nil {
			return RotationRunPage{}, err
		}
		query += ` AND ` + pred
		args = append(args, curTS, curTS, curID)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return RotationRunPage{}, fmt.Errorf("primitives: list rotation runs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	runs := make([]RotationRun, 0)
	keys := make([][]string, 0)
	for rows.Next() {
		var ts, id, raw string
		if err := rows.Scan(&ts, &id, &raw); err != nil {
			return RotationRunPage{}, fmt.Errorf("primitives: scan rotation run: %w", err)
		}
		var run RotationRun
		if err := json.Unmarshal([]byte(raw), &run); err != nil {
			return RotationRunPage{}, fmt.Errorf("primitives: decode rotation run: %w", err)
		}
		runs = append(runs, run)
		keys = append(keys, []string{ts, id})
	}
	if err := rows.Err(); err != nil {
		return RotationRunPage{}, fmt.Errorf("primitives: list rotation runs rows: %w", err)
	}
	next := ""
	if len(runs) > limit {
		runs = runs[:limit]
		enc, err := sqlite.EncodeCursor(keys[limit-1]...)
		if err != nil {
			return RotationRunPage{}, err
		}
		next = enc
	}
	return RotationRunPage{Runs: runs, NextCursor: next}, nil
}

func (s *SQLiteRotationStore) ListActiveRuns(ctx context.Context) ([]RotationRun, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM rotation_runs WHERE state IN (?, ?, ?)`, RotationRunPending, RotationRunCanary, RotationRunRunning)
	if err != nil {
		return nil, fmt.Errorf("primitives: list active rotation runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []RotationRun
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("primitives: scan active rotation run: %w", err)
		}
		var run RotationRun
		if err := json.Unmarshal([]byte(raw), &run); err != nil {
			return nil, fmt.Errorf("primitives: decode active rotation run: %w", err)
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

func (s *SQLiteRotationStore) DeleteRun(ctx context.Context, id string) error {
	res, err := s.db.Writer().ExecContext(ctx, `DELETE FROM rotation_runs WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("primitives: delete rotation run: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("primitives: delete rotation run rows: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: rotation run %q not found", ErrNotFound, id)
	}
	return nil
}

func (s *SQLiteRotationStore) SaveItem(ctx context.Context, item RotationItem) error {
	raw, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("primitives: marshal rotation item: %w", err)
	}
	updatedAt := sqlite.FormatTimestamp(item.UpdatedAt)
	_, err = s.db.Writer().ExecContext(ctx,
		`INSERT INTO rotation_items(run_id, device_id, state, attempt_count, updated_at, data_json)
		 VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(run_id, device_id) DO UPDATE SET state=excluded.state, attempt_count=excluded.attempt_count, updated_at=excluded.updated_at, data_json=excluded.data_json`,
		item.RunID, item.DeviceID, item.State, item.AttemptCount, updatedAt, string(raw),
	)
	if err != nil {
		return fmt.Errorf("primitives: save rotation item: %w", err)
	}
	return nil
}

func (s *SQLiteRotationStore) GetItem(ctx context.Context, runID, deviceID string) (RotationItem, error) {
	var raw string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT data_json FROM rotation_items WHERE run_id = ? AND device_id = ?`, runID, deviceID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return RotationItem{}, fmt.Errorf("%w: rotation item %s/%s not found", ErrNotFound, runID, deviceID)
	}
	if err != nil {
		return RotationItem{}, fmt.Errorf("primitives: get rotation item: %w", err)
	}
	var item RotationItem
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		return RotationItem{}, fmt.Errorf("primitives: decode rotation item: %w", err)
	}
	return item, nil
}

func (s *SQLiteRotationStore) ListItems(ctx context.Context, runID string) ([]RotationItem, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM rotation_items WHERE run_id = ? ORDER BY device_id ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("primitives: list rotation items: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]RotationItem, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("primitives: scan rotation item: %w", err)
		}
		var item RotationItem
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, fmt.Errorf("primitives: decode rotation item: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b RotationItem) int {
		if a.Order != b.Order {
			if a.Order < b.Order {
				return -1
			}
			return 1
		}
		return strings.Compare(a.DeviceID, b.DeviceID)
	})
	return out, nil
}

func (s *SQLiteRotationStore) ListItemsPage(ctx context.Context, q RotationItemListQuery) (RotationItemPage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	curDev := ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return RotationItemPage{}, fmt.Errorf("primitives: %w", err)
		}
		if len(cur.Keys) != 1 {
			return RotationItemPage{}, fmt.Errorf("primitives: %w", sqlite.ErrInvalidCursor)
		}
		curDev = cur.Keys[0]
	}
	query := `SELECT device_id, data_json FROM rotation_items WHERE run_id = ?`
	args := make([]any, 0, 5)
	args = append(args, q.RunID)
	if state := strings.TrimSpace(q.State); state != "" {
		query += ` AND LOWER(state) = LOWER(?)`
		args = append(args, state)
	}
	if curDev != "" {
		query += ` AND device_id > ?`
		args = append(args, curDev)
	}
	query += ` ORDER BY device_id ASC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return RotationItemPage{}, fmt.Errorf("primitives: list rotation items page: %w", err)
	}
	defer func() { _ = rows.Close() }()
	items := make([]RotationItem, 0)
	keys := make([]string, 0)
	for rows.Next() {
		var devID, raw string
		if err := rows.Scan(&devID, &raw); err != nil {
			return RotationItemPage{}, fmt.Errorf("primitives: scan rotation item page: %w", err)
		}
		var item RotationItem
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return RotationItemPage{}, fmt.Errorf("primitives: decode rotation item page: %w", err)
		}
		items = append(items, item)
		keys = append(keys, devID)
	}
	if err := rows.Err(); err != nil {
		return RotationItemPage{}, err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		enc, err := sqlite.EncodeCursor(keys[limit-1])
		if err != nil {
			return RotationItemPage{}, err
		}
		next = enc
	}
	return RotationItemPage{Items: items, NextCursor: next}, nil
}

func (s *SQLiteRotationStore) ListInFlightItems(ctx context.Context) ([]RotationItem, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM rotation_items WHERE state IN (?, ?, ?)`, RotationItemStaging, RotationItemMutating, RotationItemVerifying)
	if err != nil {
		return nil, fmt.Errorf("primitives: list inflight rotation items: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []RotationItem
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("primitives: scan inflight rotation item: %w", err)
		}
		var item RotationItem
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, fmt.Errorf("primitives: decode inflight rotation item: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
