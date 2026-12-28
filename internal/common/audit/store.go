// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

var errInvalidCursor = errors.New("audit: invalid cursor")

var secretValueRe = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|authorization|psid)\s*[:=]\s*\S+|shoal_ak_[A-Za-z0-9_-]+|gtok_[A-Za-z0-9_-]+|gsess_[A-Za-z0-9_-]+`)

func scrubText(s string) string {
	return secretValueRe.ReplaceAllString(s, "[REDACTED]")
}

const (
	defaultQueryLimit = 100
	maxQueryLimit     = 1000
)

type MemoryStore struct {
	mu         sync.RWMutex
	records    []Record
	forwarders []Forwarder
	maxRecords int
}

func NewMemoryStore(maxRecords int) *MemoryStore {
	if maxRecords <= 0 {
		maxRecords = 4096
	}
	return &MemoryStore{maxRecords: maxRecords}
}

func (m *MemoryStore) SetForwarders(fwds ...Forwarder) {
	m.mu.Lock()
	m.forwarders = slices.Clone(fwds)
	m.mu.Unlock()
}

func (m *MemoryStore) Append(_ context.Context, rec Record) (Record, error) {
	rec = normalizeRecord(rec)
	m.mu.Lock()
	m.records = append(m.records, rec)
	if len(m.records) > m.maxRecords {
		m.records = m.records[len(m.records)-m.maxRecords:]
	}
	fwds := slices.Clone(m.forwarders)
	m.mu.Unlock()
	for _, f := range fwds {
		if f != nil {
			f.Enqueue(rec)
		}
	}
	return rec, nil
}

func (m *MemoryStore) Query(ctx context.Context, f QueryFilter) ([]Record, error) {
	page, err := m.QueryPage(ctx, f)
	if err != nil {
		return nil, err
	}
	return page.Records, nil
}

func (m *MemoryStore) QueryPage(_ context.Context, f QueryFilter) (QueryPage, error) {
	limit := clampLimit(f.Limit)
	afterTS, afterID := "", ""
	if strings.TrimSpace(f.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(f.Cursor)
		if err != nil {
			return QueryPage{}, err
		}
		if len(cur.Keys) != 2 {
			return QueryPage{}, errInvalidCursor
		}
		afterTS, afterID = cur.Keys[0], cur.Keys[1]
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	matched := make([]Record, 0)
	for _, r := range slices.Backward(m.records) {
		if matchesFilter(r, f) {
			matched = append(matched, r)
		}
	}
	slices.SortFunc(matched, func(a, b Record) int {
		if a.TS.Equal(b.TS) {
			return strings.Compare(b.AuditID, a.AuditID)
		}
		if a.TS.After(b.TS) {
			return -1
		}
		return 1
	})
	if afterTS != "" {
		cut, err := sqlite.ParseTimestamp(afterTS)
		if err != nil {
			return QueryPage{}, errInvalidCursor
		}
		kept := matched[:0]
		for _, r := range matched {
			ts := r.TS.UTC()
			if ts.Before(cut) || (ts.Equal(cut) && r.AuditID < afterID) {
				kept = append(kept, r)
			}
		}
		matched = kept
	}
	page := QueryPage{Records: matched}
	if len(matched) > limit {
		page.Records = matched[:limit]
		last := page.Records[len(page.Records)-1]
		next, err := sqlite.NextCursor(true, sqlite.FormatTimestamp(last.TS), last.AuditID)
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

func (m *MemoryStore) PruneOlderThan(_ context.Context, cutoff time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := make([]Record, 0, len(m.records))
	pruned := 0
	for _, r := range m.records {
		if !r.TS.IsZero() && r.TS.Before(cutoff) {
			pruned++
			continue
		}
		kept = append(kept, r)
	}
	m.records = kept
	return pruned, nil
}

func (m *MemoryStore) Close() error {
	m.mu.Lock()
	fwds := m.forwarders
	m.forwarders = nil
	m.mu.Unlock()
	for _, f := range fwds {
		if f != nil {
			f.Close()
		}
	}
	return nil
}

func normalizeRecord(rec Record) Record {
	if rec.TS.IsZero() {
		rec.TS = time.Now().UTC()
	} else {
		rec.TS = rec.TS.UTC()
	}
	if rec.AuditID == "" {
		rec.AuditID = newAuditID()
	}
	if rec.Decision == "" {
		rec.Decision = DecisionAllow
	}
	if rec.Resource != "" {
		rec.Resource = scrubText(rec.Resource)
	}
	if rec.Reason != "" {
		rec.Reason = scrubText(rec.Reason)
	}
	rec.Roles = slices.Clone(rec.Roles)
	rec.Warnings = slices.Clone(rec.Warnings)
	return rec
}

func matchesFilter(rec Record, f QueryFilter) bool {
	if f.Principal != "" && !strings.EqualFold(rec.PrincipalID, f.Principal) {
		return false
	}
	if f.DeviceID != "" && !strings.EqualFold(rec.DeviceID, f.DeviceID) {
		return false
	}
	if f.JobID != "" && !strings.EqualFold(rec.JobID, f.JobID) {
		return false
	}
	if f.Action != "" && !strings.Contains(strings.ToLower(rec.Action), strings.ToLower(f.Action)) {
		return false
	}
	if f.Decision != "" && !strings.EqualFold(rec.Decision, f.Decision) {
		return false
	}
	if !f.Since.IsZero() && rec.TS.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && rec.TS.After(f.Until) {
		return false
	}
	return true
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultQueryLimit
	}
	if limit > maxQueryLimit {
		return maxQueryLimit
	}
	return limit
}

func newAuditID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "aud_" + hex.EncodeToString(b[:])
}

var _ Store = (*MemoryStore)(nil)
