// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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
	`, rec.AuditID, sqlite.FormatTimestamp(rec.TS), nullIfEmpty(rec.DeviceID), nullIfEmpty(rec.PrincipalID), rec.Action, string(raw))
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
	page, err := s.QueryPage(ctx, f)
	if err != nil {
		return nil, err
	}
	return page.Records, nil
}

func (s *SQLiteStore) QueryPage(ctx context.Context, f QueryFilter) (QueryPage, error) {
	limit := clampLimit(f.Limit)
	q := `SELECT ts, id, data_json FROM audit_log WHERE 1=1`
	args := make([]any, 0, 12)
	if f.Principal != "" {
		q += ` AND LOWER(principal_id) = LOWER(?)`
		args = append(args, f.Principal)
	}
	if f.DeviceID != "" {
		q += ` AND LOWER(device_id) = LOWER(?)`
		args = append(args, f.DeviceID)
	}
	if f.Action != "" {
		q += ` AND LOWER(action) LIKE LOWER(?) ESCAPE '\'`
		args = append(args, "%"+escapeLike(f.Action)+"%")
	}
	if f.JobID != "" {
		q += ` AND LOWER(json_extract(data_json, '$.job_id')) = LOWER(?)`
		args = append(args, f.JobID)
	}
	if f.Decision != "" {
		q += ` AND LOWER(json_extract(data_json, '$.decision')) = LOWER(?)`
		args = append(args, f.Decision)
	}
	if !f.Since.IsZero() {
		q += ` AND ts >= ?`
		args = append(args, sqlite.FormatTimestamp(f.Since))
	}
	if !f.Until.IsZero() {
		q += ` AND ts <= ?`
		args = append(args, sqlite.FormatTimestamp(f.Until))
	}
	if strings.TrimSpace(f.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(f.Cursor)
		if err != nil {
			return QueryPage{}, fmt.Errorf("audit: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 2 {
			return QueryPage{}, fmt.Errorf("audit: %w", sqlite.ErrInvalidCursor)
		}
		pred, err := sqlite.KeysetPredicate([]string{"ts", "id"}, true)
		if err != nil {
			return QueryPage{}, err
		}
		q += ` AND ` + pred
		args = append(args, sqlite.KeysetArgs(cur.Keys)...)
	}
	q += ` ORDER BY ts DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return QueryPage{}, fmt.Errorf("audit: query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]Record, 0, limit+1)
	keys := make([][2]string, 0, limit+1)
	for rows.Next() {
		var ts, id, raw string
		if err := rows.Scan(&ts, &id, &raw); err != nil {
			return QueryPage{}, err
		}
		var rec Record
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return QueryPage{}, fmt.Errorf("audit: decode: %w", err)
		}
		out = append(out, rec)
		keys = append(keys, [2]string{ts, id})
	}
	if err := rows.Err(); err != nil {
		return QueryPage{}, err
	}
	page := QueryPage{Records: out}
	if len(out) > limit {
		page.Records = out[:limit]
		next, err := sqlite.NextCursor(true, keys[limit-1][0], keys[limit-1][1])
		if err != nil {
			return QueryPage{}, err
		}
		page.NextCursor = next
	}
	if page.Records == nil {
		page.Records = []Record{}
	}
	return page, nil
}

func (s *SQLiteStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int, error) {
	ts := sqlite.FormatTimestamp(cutoff)
	total := 0
	for {
		res, err := s.db.Writer().ExecContext(ctx, `DELETE FROM audit_log WHERE rowid IN (SELECT rowid FROM audit_log WHERE ts < ? LIMIT 5000)`, ts)
		if err != nil {
			return total, fmt.Errorf("audit: prune: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("audit: prune rows: %w", err)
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

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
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
