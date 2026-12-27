// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var secretValueRe = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|authorization|psid)\s*[:=]\s*\S+|shoal_ak_[A-Za-z0-9_-]+|gtok_[A-Za-z0-9_-]+|gsess_[A-Za-z0-9_-]+`)

func scrubText(s string) string {
	return secretValueRe.ReplaceAllString(s, "[REDACTED]")
}

const (
	defaultMaxSegmentBytes = 32 << 20
	defaultQueryLimit      = 100
	maxQueryLimit          = 1000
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

func (m *MemoryStore) PruneOlderThan(cutoff time.Time) (int, error) {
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

type FileOptions struct {
	Dir             string
	MaxSegmentBytes int64
}

type segmentMeta struct {
	index int
	name  string
	size  int64
	maxTS time.Time
}

type SegmentedFileStore struct {
	dir         string
	maxSegBytes int64

	mu         sync.Mutex
	segments   []segmentMeta
	activeFile *os.File
	activeIdx  int
	forwarders []Forwarder
}

func NewFileStore(opts FileOptions) (*SegmentedFileStore, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return nil, fmt.Errorf("audit: empty directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("audit: mkdir: %w", err)
	}
	maxBytes := opts.MaxSegmentBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxSegmentBytes
	}
	s := &SegmentedFileStore{
		dir:         dir,
		maxSegBytes: maxBytes,
	}
	if err := s.recover(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *SegmentedFileStore) SetForwarders(fwds ...Forwarder) {
	s.mu.Lock()
	s.forwarders = slices.Clone(fwds)
	s.mu.Unlock()
}

func parseSegmentIndex(name string) (idx int, ok bool) {
	if !strings.HasPrefix(name, "audit-") || !strings.HasSuffix(name, ".jsonl") {
		return 0, false
	}
	num := strings.TrimSuffix(strings.TrimPrefix(name, "audit-"), ".jsonl")
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func segmentName(idx int) string {
	return fmt.Sprintf("audit-%06d.jsonl", idx)
}

func (s *SegmentedFileStore) recover() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("audit: readdir: %w", err)
	}
	var found []segmentMeta
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		if idx, ok := parseSegmentIndex(ent.Name()); ok {
			found = append(found, segmentMeta{index: idx, name: ent.Name()})
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].index < found[j].index })

	for i := range found {
		isLast := i == len(found)-1
		meta, err := scanAuditSegment(filepath.Join(s.dir, found[i].name), found[i].index, found[i].name, isLast)
		if err != nil {
			return err
		}
		s.segments = append(s.segments, meta)
	}
	targetIdx := 1
	if len(s.segments) > 0 {
		last := s.segments[len(s.segments)-1]
		if last.size < s.maxSegBytes {
			targetIdx = last.index
		} else {
			targetIdx = last.index + 1
		}
	}
	return s.openActiveLocked(targetIdx)
}

func scanAuditSegment(fullPath string, idx int, name string, repairTail bool) (segmentMeta, error) {
	meta := segmentMeta{index: idx, name: name}
	f, err := os.OpenFile(fullPath, os.O_RDWR, 0o600)
	if err != nil {
		return meta, err
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return meta, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return meta, err
	}
	var validLen int64
	var offset int64
	for offset < int64(len(data)) {
		nl := bytes.IndexByte(data[offset:], '\n')
		if nl < 0 {
			break
		}
		line := bytes.TrimSpace(data[offset : offset+int64(nl)])
		offset += int64(nl) + 1
		if len(line) == 0 {
			validLen = offset
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			break
		}
		validLen = offset
		if rec.TS.After(meta.maxTS) {
			meta.maxTS = rec.TS
		}
	}
	if repairTail && validLen < st.Size() {
		if err := f.Truncate(validLen); err != nil {
			return meta, err
		}
		meta.size = validLen
	} else {
		meta.size = st.Size()
	}
	return meta, nil
}

func (s *SegmentedFileStore) openActiveLocked(idx int) error {
	if s.activeFile != nil {
		_ = s.activeFile.Close()
		s.activeFile = nil
	}
	name := segmentName(idx)
	fullPath := filepath.Join(s.dir, name)
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("audit: open %s: %w", name, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	s.activeFile = f
	s.activeIdx = idx
	if len(s.segments) == 0 || s.segments[len(s.segments)-1].index != idx {
		s.segments = append(s.segments, segmentMeta{index: idx, name: name, size: st.Size()})
	}
	return nil
}

func (s *SegmentedFileStore) Append(_ context.Context, rec Record) (Record, error) {
	rec = normalizeRecord(rec)
	line, err := json.Marshal(rec)
	if err != nil {
		return Record{}, err
	}
	line = append(line, '\n')

	s.mu.Lock()
	if s.activeFile == nil {
		s.mu.Unlock()
		return Record{}, fmt.Errorf("audit: store closed")
	}
	last := &s.segments[len(s.segments)-1]
	if last.size > 0 && last.size+int64(len(line)) > s.maxSegBytes {
		if err := s.openActiveLocked(s.activeIdx + 1); err != nil {
			s.mu.Unlock()
			return Record{}, err
		}
		last = &s.segments[len(s.segments)-1]
	}
	if _, err := s.activeFile.Write(line); err != nil {
		s.mu.Unlock()
		return Record{}, err
	}
	if err := s.activeFile.Sync(); err != nil {
		s.mu.Unlock()
		return Record{}, err
	}
	last.size += int64(len(line))
	if rec.TS.After(last.maxTS) {
		last.maxTS = rec.TS
	}
	fwds := slices.Clone(s.forwarders)
	s.mu.Unlock()

	for _, f := range fwds {
		if f != nil {
			f.Enqueue(rec)
		}
	}
	return rec, nil
}

func (s *SegmentedFileStore) Query(_ context.Context, f QueryFilter) ([]Record, error) {
	limit := clampLimit(f.Limit)
	s.mu.Lock()
	segs := slices.Clone(s.segments)
	s.mu.Unlock()

	var out []Record
	for i := len(segs) - 1; i >= 0 && len(out) < limit; i-- {
		records, err := readSegmentRecords(filepath.Join(s.dir, segs[i].name))
		if err != nil {
			continue
		}
		for j := len(records) - 1; j >= 0 && len(out) < limit; j-- {
			if matchesFilter(records[j], f) {
				out = append(out, records[j])
			}
		}
	}
	return out, nil
}

func readSegmentRecords(fullPath string) ([]Record, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec Record
		if json.Unmarshal(line, &rec) == nil {
			out = append(out, rec)
		}
	}
	return out, sc.Err()
}

func (s *SegmentedFileStore) PruneOlderThan(cutoff time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.segments) <= 1 {
		return 0, nil
	}
	var kept []segmentMeta
	pruned := 0
	for i, seg := range s.segments {
		isActive := i == len(s.segments)-1 || seg.index == s.activeIdx
		if !isActive && !seg.maxTS.IsZero() && seg.maxTS.Before(cutoff) {
			if err := os.Remove(filepath.Join(s.dir, seg.name)); err == nil || os.IsNotExist(err) {
				pruned++
				continue
			}
		}
		kept = append(kept, seg)
	}
	s.segments = kept
	return pruned, nil
}

func (s *SegmentedFileStore) Close() error {
	s.mu.Lock()
	af := s.activeFile
	s.activeFile = nil
	fwds := s.forwarders
	s.forwarders = nil
	s.mu.Unlock()
	for _, f := range fwds {
		if f != nil {
			f.Close()
		}
	}
	if af != nil {
		return af.Close()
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

var (
	_ Store = (*MemoryStore)(nil)
	_ Store = (*SegmentedFileStore)(nil)
)
