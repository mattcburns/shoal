// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

var (
	ErrNotFound   = errors.New("attest: not found")
	ErrValidation = errors.New("attest: validation failed")
)

type Store struct {
	db       *sqlite.DB
	mu       sync.RWMutex
	receipts map[string]Receipt
}

func NewStore() *Store {
	return &Store{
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

func (s *Store) loadSQLite(_ context.Context) error {
	return nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
