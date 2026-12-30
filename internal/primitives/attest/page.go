// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func pageReceipts(all []Receipt, q ReceiptListQuery) (ReceiptPage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	issuedAt, id := "", ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return ReceiptPage{}, fmt.Errorf("attest: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 2 {
			return ReceiptPage{}, fmt.Errorf("attest: %w", sqlite.ErrInvalidCursor)
		}
		issuedAt, id = cur.Keys[0], cur.Keys[1]
	}
	filtered := all
	if issuedAt != "" {
		cut, err := sqlite.ParseTimestamp(issuedAt)
		if err != nil {
			return ReceiptPage{}, fmt.Errorf("attest: %w", sqlite.ErrInvalidCursor)
		}
		kept := make([]Receipt, 0, len(all))
		for _, r := range all {
			ts := r.IssuedAt.UTC()
			if ts.Before(cut) || (ts.Equal(cut) && r.ReceiptID < id) {
				kept = append(kept, r)
			}
		}
		filtered = kept
	}
	page := ReceiptPage{Receipts: filtered}
	if len(filtered) > limit {
		page.Receipts = filtered[:limit]
		last := page.Receipts[len(page.Receipts)-1]
		next, err := sqlite.NextCursor(true, sqlite.FormatTimestamp(last.IssuedAt), last.ReceiptID)
		if err != nil {
			return ReceiptPage{}, err
		}
		page.NextCursor = next
	}
	if page.Receipts == nil {
		page.Receipts = []Receipt{}
	}
	return page, nil
}

func (s *Store) listReceiptsPageSQL(ctx context.Context, q ReceiptListQuery) (ReceiptPage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	query := `SELECT issued_at, receipt_id, data_json FROM attest_receipts WHERE 1=1`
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
			return ReceiptPage{}, fmt.Errorf("attest: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 2 {
			return ReceiptPage{}, fmt.Errorf("attest: %w", sqlite.ErrInvalidCursor)
		}
		pred, err := sqlite.KeysetPredicate([]string{"issued_at", "receipt_id"}, true)
		if err != nil {
			return ReceiptPage{}, err
		}
		query += ` AND ` + pred
		args = append(args, sqlite.KeysetArgs(cur.Keys)...)
	}
	query += ` ORDER BY issued_at DESC, receipt_id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return ReceiptPage{}, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Receipt, 0, limit+1)
	keys := make([][2]string, 0, limit+1)
	for rows.Next() {
		var issued, id, raw string
		if err := rows.Scan(&issued, &id, &raw); err != nil {
			return ReceiptPage{}, err
		}
		var r Receipt
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return ReceiptPage{}, err
		}
		out = append(out, r)
		keys = append(keys, [2]string{issued, id})
	}
	if err := rows.Err(); err != nil {
		return ReceiptPage{}, err
	}
	page := ReceiptPage{Receipts: out}
	if len(out) > limit {
		page.Receipts = out[:limit]
		next, err := sqlite.NextCursor(true, keys[limit-1][0], keys[limit-1][1])
		if err != nil {
			return ReceiptPage{}, err
		}
		page.NextCursor = next
	}
	if page.Receipts == nil {
		page.Receipts = []Receipt{}
	}
	return page, nil
}

func (s *Store) getReceiptSQL(ctx context.Context, id string) (Receipt, error) {
	row := s.db.Reader().QueryRowContext(ctx, `SELECT data_json FROM attest_receipts WHERE receipt_id = ?`, id)
	var raw string
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Receipt{}, fmt.Errorf("%w: receipt %q", ErrNotFound, id)
		}
		return Receipt{}, err
	}
	var r Receipt
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return Receipt{}, err
	}
	return r, nil
}
