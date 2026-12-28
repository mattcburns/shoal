// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

type SQLiteStore struct {
	db         *sqlite.DB
	mu         sync.Mutex
	forwarders []Forwarder
}

func NewSQLiteStore(db *sqlite.DB) (*SQLiteStore, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("audit: sqlite database is required")
	}
	return &SQLiteStore{db: db}, nil
}

func (s *SQLiteStore) SetForwarders(fwds ...Forwarder) {
	s.mu.Lock()
	s.forwarders = slices.Clone(fwds)
	s.mu.Unlock()
}

func (s *SQLiteStore) Append(ctx context.Context, rec Record) (Record, error) {
	rec = normalizeRecord(rec)
	raw, err := json.Marshal(rec)
	if err != nil {
		return Record{}, err
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO audit_log (id, ts, device_id, principal_id, action, data_json)
		VALUES (?, ?, ?, ?, ?, ?)
	`, rec.AuditID, rec.TS.UTC().Format(time.RFC3339Nano), nullIfEmpty(rec.DeviceID), nullIfEmpty(rec.PrincipalID), rec.Action, string(raw))
	if err != nil {
		return Record{}, fmt.Errorf("audit: insert: %w", err)
	}
	s.mu.Lock()
	fwds := slices.Clone(s.forwarders)
	s.mu.Unlock()
	for _, f := range fwds {
		if f != nil {
			f.Enqueue(rec)
		}
	}
	return rec, nil
}

func (s *SQLiteStore) Query(ctx context.Context, f QueryFilter) ([]Record, error) {
	limit := clampLimit(f.Limit)
	q := `SELECT data_json FROM audit_log WHERE 1=1`
	args := make([]any, 0, 8)
	if f.Principal != "" {
		q += ` AND principal_id = ?`
		args = append(args, f.Principal)
	}
	if f.DeviceID != "" {
		q += ` AND device_id = ?`
		args = append(args, f.DeviceID)
	}
	if f.Action != "" {
		q += ` AND action LIKE ?`
		args = append(args, "%"+f.Action+"%")
	}
	if !f.Since.IsZero() {
		q += ` AND ts >= ?`
		args = append(args, f.Since.UTC().Format(time.RFC3339Nano))
	}
	if !f.Until.IsZero() {
		q += ` AND ts <= ?`
		args = append(args, f.Until.UTC().Format(time.RFC3339Nano))
	}
	q += ` ORDER BY ts DESC, id DESC`
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("audit: query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Record
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var rec Record
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return nil, fmt.Errorf("audit: decode: %w", err)
		}
		if matchesFilter(rec, f) {
			out = append(out, rec)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, rows.Err()
}

func (s *SQLiteStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int, error) {
	res, err := s.db.Writer().ExecContext(ctx, `DELETE FROM audit_log WHERE ts < ?`, cutoff.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("audit: prune: %w", err)
	}
	n, _ := res.RowsAffected()
	if err := s.db.Compact(ctx); err != nil {
		return int(n), err
	}
	return int(n), nil
}

func (s *SQLiteStore) Close() error {
	s.mu.Lock()
	fwds := s.forwarders
	s.forwarders = nil
	s.mu.Unlock()
	for _, f := range fwds {
		if f != nil {
			f.Close()
		}
	}
	return nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

var _ Store = (*SQLiteStore)(nil)
