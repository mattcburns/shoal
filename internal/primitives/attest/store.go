// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

var (
	ErrNotFound   = errors.New("attest: not found")
	ErrValidation = errors.New("attest: validation failed")
	policyIDRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)
)

type Store struct {
	db       *sqlite.DB
	mu       sync.RWMutex
	policies map[string]Policy
	receipts map[string]Receipt
}

func NewStore() *Store {
	return &Store{
		policies: make(map[string]Policy),
		receipts: make(map[string]Receipt),
	}
}

func NewSQLiteStore(db *sqlite.DB) (*Store, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("attest store: sqlite database is required")
	}
	st := NewStore()
	st.db = db
	if err := st.loadSQLite(context.Background()); err != nil {
		return nil, err
	}
	return st, nil
}

type ReceiptListQuery struct {
	DeviceID string
	JobID    string
	Limit    int
	Cursor   string
}

type ReceiptPage struct {
	Receipts   []Receipt
	NextCursor string
}

func (s *Store) ListPolicies() []Policy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Policy, 0, len(s.policies))
	for _, p := range s.policies {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Store) GetPolicy(id string) (Policy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.policies[strings.TrimSpace(id)]
	if !ok {
		return Policy{}, fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	return p, nil
}

func (s *Store) PutPolicy(ctx context.Context, p Policy) (Policy, error) {
	p.ID = strings.TrimSpace(p.ID)
	if !policyIDRe.MatchString(p.ID) {
		return Policy{}, fmt.Errorf("%w: policy id %q must match %s", ErrValidation, p.ID, policyIDRe.String())
	}
	p.UpdatedAt = time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.persistPolicy(ctx, p); err != nil {
		return Policy{}, err
	}
	s.policies[p.ID] = p
	return p, nil
}

func (s *Store) DeletePolicy(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if !policyIDRe.MatchString(id) {
		return fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.policies[id]; !ok {
		return fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	if s.db != nil {
		if _, err := s.db.Writer().ExecContext(ctx, `DELETE FROM attest_policies WHERE id = ?`, id); err != nil {
			return err
		}
	}
	delete(s.policies, id)
	return nil
}

func (s *Store) SaveReceipt(ctx context.Context, r Receipt) (Receipt, error) {
	if strings.TrimSpace(r.ReceiptID) == "" {
		var buf [8]byte
		_, _ = rand.Read(buf[:])
		r.ReceiptID = "att_" + hex.EncodeToString(buf[:])
	}
	if r.IssuedAt.IsZero() {
		r.IssuedAt = time.Now().UTC()
	}
	if err := s.persistReceipt(ctx, r); err != nil {
		return Receipt{}, err
	}
	if s.db == nil {
		s.mu.Lock()
		s.receipts[r.ReceiptID] = r
		s.mu.Unlock()
	}
	return r, nil
}

func (s *Store) ListReceipts(ctx context.Context, deviceID, jobID string) []Receipt {
	page, err := s.ListReceiptsPage(ctx, ReceiptListQuery{DeviceID: deviceID, JobID: jobID, Limit: sqlite.MaxPageLimit})
	if err != nil {
		return nil
	}
	out := page.Receipts
	for page.NextCursor != "" {
		page, err = s.ListReceiptsPage(ctx, ReceiptListQuery{DeviceID: deviceID, JobID: jobID, Limit: sqlite.MaxPageLimit, Cursor: page.NextCursor})
		if err != nil {
			break
		}
		out = append(out, page.Receipts...)
	}
	return out
}

func (s *Store) ListReceiptsPage(ctx context.Context, q ReceiptListQuery) (ReceiptPage, error) {
	if s.db != nil {
		return s.listReceiptsPageSQL(ctx, q)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Receipt
	for _, r := range s.receipts {
		if q.DeviceID != "" && r.DeviceID != q.DeviceID {
			continue
		}
		if q.JobID != "" && r.JobID != q.JobID {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IssuedAt.Equal(out[j].IssuedAt) {
			return out[i].ReceiptID > out[j].ReceiptID
		}
		return out[i].IssuedAt.After(out[j].IssuedAt)
	})
	return pageReceipts(out, q)
}

func (s *Store) GetReceipt(ctx context.Context, id string) (Receipt, error) {
	id = strings.TrimSpace(id)
	if s.db != nil {
		return s.getReceiptSQL(ctx, id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.receipts[id]
	if !ok {
		return Receipt{}, fmt.Errorf("%w: receipt %q", ErrNotFound, id)
	}
	return r, nil
}

func (s *Store) persistPolicy(ctx context.Context, p Policy) error {
	if s.db == nil {
		return nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO attest_policies (id, updated_at, data_json) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET updated_at = excluded.updated_at, data_json = excluded.data_json
	`, p.ID, sqlite.FormatTimestamp(p.UpdatedAt), string(raw))
	return err
}

func (s *Store) persistReceipt(ctx context.Context, r Receipt) error {
	if s.db == nil {
		return nil
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO attest_receipts (receipt_id, device_id, job_id, issued_at, data_json) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(receipt_id) DO UPDATE SET device_id = excluded.device_id, job_id = excluded.job_id, issued_at = excluded.issued_at, data_json = excluded.data_json
	`, r.ReceiptID, nullIfEmpty(r.DeviceID), nullIfEmpty(r.JobID), sqlite.FormatTimestamp(r.IssuedAt), string(raw))
	return err
}

func (s *Store) loadSQLite(ctx context.Context) error {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM attest_policies`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			_ = rows.Close()
			return err
		}
		var p Policy
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			_ = rows.Close()
			return fmt.Errorf("attest store: decode policy: %w", err)
		}
		if p.ID != "" {
			s.policies[p.ID] = p
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	return nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
