// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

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

func (m *MemoryStore) Query(_ context.Context, f QueryFilter) ([]Record, error) {
	limit := clampLimit(f.Limit)
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Record
	for _, r := range slices.Backward(m.records) {
		if matchesFilter(r, f) {
			out = append(out, r)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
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
