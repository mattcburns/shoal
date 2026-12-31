// SPDX-License-Identifier: AGPL-3.0-or-later

package sanitize

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func pageCerts(all []Certificate, q CertListQuery) (CertPage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	completedAt, id := "", ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return CertPage{}, fmt.Errorf("sanitize: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 2 {
			return CertPage{}, fmt.Errorf("sanitize: %w", sqlite.ErrInvalidCursor)
		}
		completedAt, id = cur.Keys[0], cur.Keys[1]
	}
	filtered := all
	if completedAt != "" {
		cut, err := sqlite.ParseTimestamp(completedAt)
		if err != nil {
			return CertPage{}, fmt.Errorf("sanitize: %w", sqlite.ErrInvalidCursor)
		}
		kept := make([]Certificate, 0, len(all))
		for _, c := range all {
			ts := c.CompletedAt.UTC()
			if ts.Before(cut) || (ts.Equal(cut) && c.CertID < id) {
				kept = append(kept, c)
			}
		}
		filtered = kept
	}
	page := CertPage{Certificates: filtered}
	if len(filtered) > limit {
		page.Certificates = filtered[:limit]
		last := page.Certificates[len(page.Certificates)-1]
		next, err := sqlite.NextCursor(true, sqlite.FormatTimestamp(last.CompletedAt), last.CertID)
		if err != nil {
			return CertPage{}, err
		}
		page.NextCursor = next
	}
	if page.Certificates == nil {
		page.Certificates = []Certificate{}
	}
	return page, nil
}

func (s *Store) listPageSQL(ctx context.Context, q CertListQuery) (CertPage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	query := `SELECT completed_at, cert_id, data_json FROM sanitization_certs WHERE 1=1`
	args := make([]any, 0, 8)
	if deviceID := strings.TrimSpace(q.DeviceID); deviceID != "" {
		query += ` AND device_id = ?`
		args = append(args, deviceID)
	}
	if jobID := strings.TrimSpace(q.JobID); jobID != "" {
		query += ` AND job_id = ?`
		args = append(args, jobID)
	}
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return CertPage{}, fmt.Errorf("sanitize: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 2 {
			return CertPage{}, fmt.Errorf("sanitize: %w", sqlite.ErrInvalidCursor)
		}
		pred, err := sqlite.KeysetPredicate([]string{"completed_at", "cert_id"}, true)
		if err != nil {
			return CertPage{}, err
		}
		query += ` AND ` + pred
		args = append(args, sqlite.KeysetArgs(cur.Keys)...)
	}
	query += ` ORDER BY completed_at DESC, cert_id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return CertPage{}, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Certificate, 0, limit+1)
	keys := make([][2]string, 0, limit+1)
	for rows.Next() {
		var completed, id, raw string
		if err := rows.Scan(&completed, &id, &raw); err != nil {
			return CertPage{}, err
		}
		var c Certificate
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return CertPage{}, err
		}
		out = append(out, c)
		keys = append(keys, [2]string{completed, id})
	}
	if err := rows.Err(); err != nil {
		return CertPage{}, err
	}
	page := CertPage{Certificates: out}
	if len(out) > limit {
		page.Certificates = out[:limit]
		next, err := sqlite.NextCursor(true, keys[limit-1][0], keys[limit-1][1])
		if err != nil {
			return CertPage{}, err
		}
		page.NextCursor = next
	}
	if page.Certificates == nil {
		page.Certificates = []Certificate{}
	}
	return page, nil
}

func (s *Store) getSQL(ctx context.Context, id string) (Certificate, error) {
	row := s.db.Reader().QueryRowContext(ctx, `SELECT data_json FROM sanitization_certs WHERE cert_id = ?`, id)
	var raw string
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Certificate{}, fmt.Errorf("%w: %q", ErrNotFound, id)
		}
		return Certificate{}, err
	}
	var c Certificate
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return Certificate{}, err
	}
	return c, nil
}
