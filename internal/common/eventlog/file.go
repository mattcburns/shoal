// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FileOptions configures SegmentedFileStore.
type FileOptions struct {
	Dir             string
	RingCapacity    int
	MaxSegmentBytes int64
	MaxSegments     int
	SyncCritical    *bool // defaults to true when nil
}

type segmentMeta struct {
	index  int
	path   string
	size   int64
	minSeq uint64
	maxSeq uint64
	minTS  time.Time
	maxTS  time.Time
}

// SegmentedFileStore persists causal events across rotating seg-XXXXXX.jsonl files
// while serving hot Since/Wait queries from an embedded MemoryStore.
type SegmentedFileStore struct {
	dir          string
	maxSegBytes  int64
	maxSegments  int
	syncCritical bool

	writeMu    sync.Mutex
	segments   []segmentMeta
	activeFile *os.File
	activeIdx  int
	nextSeq    uint64

	mem *MemoryStore
}

// NewFileStore opens or initializes a segmented JSONL event store in dir.
func NewFileStore(opts FileOptions) (*SegmentedFileStore, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return nil, fmt.Errorf("eventlog: empty directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("eventlog: mkdir: %w", err)
	}
	ringCap := opts.RingCapacity
	if ringCap <= 0 {
		ringCap = DefaultRingCapacity
	}
	maxBytes := opts.MaxSegmentBytes
	if maxBytes <= 0 {
		maxBytes = DefaultSegmentBytes
	}
	maxSegs := opts.MaxSegments
	if maxSegs <= 0 {
		maxSegs = DefaultMaxSegments
	}
	syncCrit := true
	if opts.SyncCritical != nil {
		syncCrit = *opts.SyncCritical
	}

	s := &SegmentedFileStore{
		dir:          dir,
		maxSegBytes:  maxBytes,
		maxSegments:  maxSegs,
		syncCritical: syncCrit,
		nextSeq:      1,
		mem:          NewMemoryStore(ringCap),
	}
	if err := s.recover(ringCap); err != nil {
		return nil, err
	}
	return s, nil
}

func parseSegmentIndex(name string) (int, bool) {
	if !strings.HasPrefix(name, "seg-") || !strings.HasSuffix(name, ".jsonl") {
		return 0, false
	}
	num := strings.TrimSuffix(strings.TrimPrefix(name, "seg-"), ".jsonl")
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func segmentPath(dir string, idx int) string {
	return filepath.Join(dir, fmt.Sprintf("seg-%06d.jsonl", idx))
}

func (s *SegmentedFileStore) recover(ringCap int) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("eventlog: readdir: %w", err)
	}
	type diskSeg struct {
		idx  int
		path string
	}
	var found []diskSeg
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		if idx, ok := parseSegmentIndex(ent.Name()); ok {
			found = append(found, diskSeg{idx: idx, path: filepath.Join(s.dir, ent.Name())})
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].idx < found[j].idx })

	var tailRing []Event
	var maxSeq uint64
	for i, ds := range found {
		isLast := i == len(found)-1
		meta, evs, err := scanSegment(ds.idx, ds.path, isLast)
		if err != nil {
			return err
		}
		s.segments = append(s.segments, meta)
		if meta.maxSeq > maxSeq {
			maxSeq = meta.maxSeq
		}
		if len(evs) > 0 {
			tailRing = append(tailRing, evs...)
			if len(tailRing) > ringCap*2 {
				tailRing = tailRing[len(tailRing)-ringCap:]
			}
		}
	}
	s.nextSeq = maxSeq + 1
	s.mem.loadInitial(tailRing, s.nextSeq)

	// Open the latest segment if under maxSegBytes, otherwise open segment 1 (or last+1).
	targetIdx := 1
	if len(s.segments) > 0 {
		last := s.segments[len(s.segments)-1]
		if last.size < s.maxSegBytes {
			targetIdx = last.index
		} else {
			targetIdx = last.index + 1
		}
	}
	return s.openActiveSegmentLocked(targetIdx)
}

// scanSegment reads a JSONL segment. When repairTail is true, a torn/corrupt final line
// (caused by SIGKILL or power cut) is truncated back to the last valid newline.
func scanSegment(idx int, path string, repairTail bool) (segmentMeta, []Event, error) {
	meta := segmentMeta{index: idx, path: path}
	fh, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return meta, nil, fmt.Errorf("eventlog: open segment %s: %w", path, err)
	}
	defer fh.Close()

	raw, err := io.ReadAll(fh)
	if err != nil {
		return meta, nil, fmt.Errorf("eventlog: read segment %s: %w", path, err)
	}

	var events []Event
	var validBytes int64
	offset := 0
	for offset < len(raw) {
		nl := bytes.IndexByte(raw[offset:], '\n')
		if nl < 0 {
			// Unterminated trailing bytes at EOF.
			if repairTail {
				if err := fh.Truncate(validBytes); err == nil {
					_ = fh.Sync()
				}
				break
			}
			return meta, nil, fmt.Errorf("eventlog: unterminated line in sealed segment %s", path)
		}
		line := bytes.TrimSpace(raw[offset : offset+nl])
		nextOffset := offset + nl + 1
		if len(line) == 0 {
			validBytes = int64(nextOffset)
			offset = nextOffset
			continue
		}
		var ev Event
		if uerr := json.Unmarshal(line, &ev); uerr != nil {
			if repairTail && nextOffset == len(raw) {
				// Corrupt final line only: truncate safely.
				if err := fh.Truncate(validBytes); err == nil {
					_ = fh.Sync()
				}
				break
			}
			return meta, nil, fmt.Errorf("eventlog: corrupt line in %s at byte %d: %w", path, offset, uerr)
		}
		validBytes = int64(nextOffset)
		offset = nextOffset
		if meta.minSeq == 0 || ev.Seq < meta.minSeq {
			meta.minSeq = ev.Seq
		}
		if ev.Seq > meta.maxSeq {
			meta.maxSeq = ev.Seq
		}
		if meta.minTS.IsZero() || ev.TS.Before(meta.minTS) {
			meta.minTS = ev.TS
		}
		if ev.TS.After(meta.maxTS) {
			meta.maxTS = ev.TS
		}
		events = append(events, ev)
	}
	meta.size = validBytes
	return meta, events, nil
}

func (s *SegmentedFileStore) openActiveSegmentLocked(idx int) error {
	if s.activeFile != nil {
		_ = s.activeFile.Close()
		s.activeFile = nil
	}
	p := segmentPath(s.dir, idx)
	fh, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("eventlog: open active segment %s: %w", p, err)
	}
	st, err := fh.Stat()
	if err != nil {
		_ = fh.Close()
		return err
	}
	s.activeFile = fh
	s.activeIdx = idx
	if len(s.segments) == 0 || s.segments[len(s.segments)-1].index != idx {
		s.segments = append(s.segments, segmentMeta{
			index: idx,
			path:  p,
			size:  st.Size(),
		})
	}
	s.enforceRetentionLocked()
	return nil
}

func (s *SegmentedFileStore) enforceRetentionLocked() {
	for len(s.segments) > s.maxSegments && len(s.segments) > 1 {
		oldest := s.segments[0]
		if oldest.index == s.activeIdx {
			break
		}
		_ = os.Remove(oldest.path)
		s.segments = s.segments[1:]
	}
}

// PruneOlderThan deletes closed segment files whose newest event timestamp is
// strictly before cutoff AND whose maxSeq is strictly less than minKeepSeq.
// The active segment is never removed, and count-based retention is preserved.
func (s *SegmentedFileStore) PruneOlderThan(cutoff time.Time, minKeepSeq uint64) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if cutoff.IsZero() || len(s.segments) <= 1 {
		return 0, nil
	}

	var kept []segmentMeta
	var firstErr error
	removed := 0
	var maxPrunedSeq uint64

	for _, seg := range s.segments {
		if seg.index == s.activeIdx || seg.maxTS.IsZero() || !seg.maxTS.Before(cutoff) || seg.maxSeq >= minKeepSeq {
			kept = append(kept, seg)
			continue
		}
		if err := os.Remove(seg.path); err != nil && !os.IsNotExist(err) {
			if firstErr == nil {
				firstErr = fmt.Errorf("eventlog: prune segment %s: %w", seg.path, err)
			}
			kept = append(kept, seg)
			continue
		}
		removed++
		if seg.maxSeq > maxPrunedSeq {
			maxPrunedSeq = seg.maxSeq
		}
	}
	s.segments = kept
	if maxPrunedSeq > 0 {
		s.mem.dropAtOrBefore(maxPrunedSeq)
	}
	return removed, firstErr
}

// Append writes an event durably to the active JSONL segment and broadcasts it in memory.
func (s *SegmentedFileStore) Append(_ context.Context, e Event) (Event, error) {
	e = normalize(e)

	s.writeMu.Lock()
	if s.activeFile == nil {
		s.writeMu.Unlock()
		return Event{}, fmt.Errorf("eventlog: store closed")
	}
	e.Seq = s.nextSeq
	line, err := json.Marshal(e)
	if err != nil {
		s.writeMu.Unlock()
		return Event{}, fmt.Errorf("eventlog: marshal: %w", err)
	}
	line = append(line, '\n')

	lastMeta := &s.segments[len(s.segments)-1]
	if lastMeta.size > 0 && lastMeta.size+int64(len(line)) > s.maxSegBytes {
		if err := s.openActiveSegmentLocked(s.activeIdx + 1); err != nil {
			s.writeMu.Unlock()
			return Event{}, err
		}
		lastMeta = &s.segments[len(s.segments)-1]
	}

	if _, err := s.activeFile.Write(line); err != nil {
		s.writeMu.Unlock()
		return Event{}, fmt.Errorf("eventlog: write: %w", err)
	}
	if s.syncCritical && isCriticalSyncEvent(e) {
		_ = s.activeFile.Sync()
	}

	s.nextSeq++
	lastMeta.size += int64(len(line))
	if lastMeta.minSeq == 0 || e.Seq < lastMeta.minSeq {
		lastMeta.minSeq = e.Seq
	}
	lastMeta.maxSeq = e.Seq
	if lastMeta.minTS.IsZero() || e.TS.Before(lastMeta.minTS) {
		lastMeta.minTS = e.TS
	}
	if e.TS.After(lastMeta.maxTS) {
		lastMeta.maxTS = e.TS
	}

	// Commit to memory under writeMu so ring ordering strictly matches Seq order.
	s.mem.commitPrepared(e)
	s.writeMu.Unlock()
	return e, nil
}

// Since delegates hot incremental reads to the embedded MemoryStore, falling back
// to segment scan only when AfterSeq predates the in-memory ring window.
func (s *SegmentedFileStore) Since(ctx context.Context, f SinceFilter) (SinceResult, error) {
	oldestSeq, hasRing := s.mem.oldestRingSeqTS()
	if !hasRing || f.AfterSeq+1 >= oldestSeq {
		return s.mem.Since(ctx, f)
	}

	// Cold catch-up across older sealed segments.
	limit := clampLimit(f.Limit)
	s.writeMu.Lock()
	segs := make([]segmentMeta, len(s.segments))
	copy(segs, s.segments)
	latest := s.nextSeq - 1
	s.writeMu.Unlock()

	var out []Event
	hasMore := false
	for _, seg := range segs {
		if seg.maxSeq != 0 && seg.maxSeq <= f.AfterSeq {
			continue
		}
		stop, err := readSegmentEvents(seg.path, func(ev Event) bool {
			if ev.Seq <= f.AfterSeq {
				return true
			}
			if !matchesScope(ev, f.JobID, f.DeviceID) || !matchesPatterns(ev, f.Types) {
				return true
			}
			if len(out) >= limit {
				hasMore = true
				return false
			}
			out = append(out, ev)
			return true
		})
		if err != nil {
			return SinceResult{}, err
		}
		if !stop {
			break
		}
	}
	return SinceResult{Events: out, LatestSeq: latest, HasMore: hasMore}, nil
}

// Wait delegates reactive blocking waits to the embedded MemoryStore.
func (s *SegmentedFileStore) Wait(ctx context.Context, f WaitFilter) (WaitResult, error) {
	return s.mem.Wait(ctx, f)
}

// History queries recent events across memory or sealed disk segments.
func (s *SegmentedFileStore) History(ctx context.Context, f HistoryFilter) ([]Event, error) {
	s.writeMu.Lock()
	segs := make([]segmentMeta, len(s.segments))
	copy(segs, s.segments)
	s.writeMu.Unlock()

	oldestSeq, hasRing := s.mem.oldestRingSeqTS()
	if !hasRing || len(segs) == 0 || (segs[0].minSeq >= oldestSeq && oldestSeq > 0) {
		return s.mem.History(ctx, f)
	}

	limit := clampLimit(f.Limit)
	var matched []Event
	for _, seg := range segs {
		if !f.Since.IsZero() && !seg.maxTS.IsZero() && seg.maxTS.Before(f.Since) {
			continue
		}
		_, err := readSegmentEvents(seg.path, func(ev Event) bool {
			if !f.Since.IsZero() && ev.TS.Before(f.Since) {
				return true
			}
			if !matchesScope(ev, f.JobID, f.DeviceID) || !matchesPatterns(ev, f.Types) {
				return true
			}
			matched = append(matched, ev)
			return true
		})
		if err != nil {
			return nil, err
		}
	}
	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	return matched, nil
}

func readSegmentEvents(path string, fn func(Event) bool) (bool, error) {
	fh, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, err
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if !fn(ev) {
			return false, nil
		}
	}
	return true, sc.Err()
}

// LatestSeq returns the highest committed sequence number.
func (s *SegmentedFileStore) LatestSeq() uint64 { return s.mem.LatestSeq() }

// PinJob pins all events for an active job in RAM.
func (s *SegmentedFileStore) PinJob(jobID string) { s.mem.PinJob(jobID) }

// UnpinJob releases pinned RAM for a completed job.
func (s *SegmentedFileStore) UnpinJob(jobID string) { s.mem.UnpinJob(jobID) }

// Close flushes and closes the active segment file.
func (s *SegmentedFileStore) Close() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.activeFile == nil {
		return nil
	}
	_ = s.activeFile.Sync()
	err := s.activeFile.Close()
	s.activeFile = nil
	return err
}

var _ Store = (*SegmentedFileStore)(nil)
