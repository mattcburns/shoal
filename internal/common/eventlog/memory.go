// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"errors"
	"sync"
)

type MemoryStore struct {
	mu      sync.Mutex
	ringCap int
	ring    []Event
	pinned  map[string][]Event
	nextSeq uint64
	notify  chan struct{}
}

func NewMemoryStore(ringCap int) *MemoryStore {
	if ringCap <= 0 {
		ringCap = DefaultRingCapacity
	}
	return &MemoryStore{
		ringCap: ringCap,
		ring:    make([]Event, 0, minInt(ringCap, 256)),
		pinned:  make(map[string][]Event),
		nextSeq: 1,
		notify:  make(chan struct{}),
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (m *MemoryStore) loadInitial(events []Event, nextSeq uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(events) > m.ringCap {
		events = events[len(events)-m.ringCap:]
	}
	m.ring = append(m.ring[:0], events...)
	if nextSeq == 0 {
		if len(m.ring) > 0 {
			nextSeq = m.ring[len(m.ring)-1].Seq + 1
		} else {
			nextSeq = 1
		}
	}
	m.nextSeq = nextSeq
}

func (m *MemoryStore) LatestSeq() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.nextSeq <= 1 {
		return 0
	}
	return m.nextSeq - 1
}

func (m *MemoryStore) PinJob(jobID string) {
	if jobID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.pinned[jobID]; exists {
		return
	}
	var existing []Event
	for _, ev := range m.ring {
		if ev.JobID == jobID {
			existing = append(existing, ev)
		}
	}
	m.pinned[jobID] = existing
}

func (m *MemoryStore) UnpinJob(jobID string) {
	if jobID == "" {
		return
	}
	m.mu.Lock()
	delete(m.pinned, jobID)
	m.mu.Unlock()
}

func (m *MemoryStore) Append(_ context.Context, e Event) (Event, error) {
	e = normalize(e)
	m.mu.Lock()
	e.Seq = m.nextSeq
	m.nextSeq++
	m.pushLocked(e)
	ch := m.notify
	m.notify = make(chan struct{})
	m.mu.Unlock()
	close(ch)
	return e, nil
}

func (m *MemoryStore) commitPrepared(e Event) {
	m.mu.Lock()
	if e.Seq >= m.nextSeq {
		m.nextSeq = e.Seq + 1
	}
	m.pushLocked(e)
	ch := m.notify
	m.notify = make(chan struct{})
	m.mu.Unlock()
	close(ch)
}

func (m *MemoryStore) pushLocked(e Event) {
	if len(m.ring) >= m.ringCap {
		copy(m.ring, m.ring[1:])
		m.ring[len(m.ring)-1] = e
	} else {
		m.ring = append(m.ring, e)
	}
	if e.JobID != "" {
		if slice, ok := m.pinned[e.JobID]; ok {
			m.pinned[e.JobID] = append(slice, e)
		}
	}
}

func (m *MemoryStore) candidateSliceLocked(jobID string) []Event {
	if jobID != "" {
		if pinned, ok := m.pinned[jobID]; ok {
			return pinned
		}
	}
	return m.ring
}

func (m *MemoryStore) Since(_ context.Context, f SinceFilter) (SinceResult, error) {
	limit := clampLimit(f.Limit)
	m.mu.Lock()
	defer m.mu.Unlock()

	latest := uint64(0)
	if m.nextSeq > 1 {
		latest = m.nextSeq - 1
	}
	src := m.candidateSliceLocked(f.JobID)
	out := make([]Event, 0)
	hasMore := false
	for _, ev := range src {
		if ev.Seq <= f.AfterSeq {
			continue
		}
		if !matchesScope(ev, f.JobID, f.DeviceID) {
			continue
		}
		if !matchesPatterns(ev, f.Types) {
			continue
		}
		if len(out) >= limit {
			hasMore = true
			break
		}
		out = append(out, ev)
	}
	return SinceResult{
		Events:    out,
		LatestSeq: latest,
		HasMore:   hasMore,
	}, nil
}

func (m *MemoryStore) Wait(ctx context.Context, f WaitFilter) (WaitResult, error) {
	limit := clampLimit(f.Limit)
	until := f.Until
	if len(until) == 0 {
		until = f.Types
	}

	for {
		m.mu.Lock()
		latest := uint64(0)
		if m.nextSeq > 1 {
			latest = m.nextSeq - 1
		}
		src := m.candidateSliceLocked(f.JobID)
		var collected []Event
		var trigger *Event
		for i := range src {
			ev := src[i]
			if ev.Seq <= f.AfterSeq {
				continue
			}
			if !matchesScope(ev, f.JobID, f.DeviceID) {
				continue
			}
			if matchesPatterns(ev, f.Types) && len(collected) < limit {
				collected = append(collected, ev)
			}
			if trigger == nil && matchesPatterns(ev, until) {
				cp := ev
				trigger = &cp
			}
		}
		if trigger != nil {
			m.mu.Unlock()
			return WaitResult{
				Matched:   true,
				Trigger:   trigger,
				Events:    collected,
				LatestSeq: latest,
			}, nil
		}
		ch := m.notify
		m.mu.Unlock()

		select {
		case <-ctx.Done():
			err := ctx.Err()
			if errors.Is(err, context.DeadlineExceeded) {
				snap, _ := m.Since(context.WithoutCancel(ctx), SinceFilter{
					JobID:    f.JobID,
					DeviceID: f.DeviceID,
					AfterSeq: f.AfterSeq,
					Types:    f.Types,
					Limit:    limit,
				})
				return WaitResult{
					Matched:   false,
					TimedOut:  true,
					Events:    snap.Events,
					LatestSeq: snap.LatestSeq,
				}, nil
			}
			return WaitResult{}, err
		case <-ch:
		}
	}
}

func (m *MemoryStore) History(_ context.Context, f HistoryFilter) ([]Event, error) {
	limit := clampLimit(f.Limit)
	m.mu.Lock()
	defer m.mu.Unlock()

	src := m.candidateSliceLocked(f.JobID)
	var matched []Event
	for _, ev := range src {
		if !f.Since.IsZero() && ev.TS.Before(f.Since) {
			continue
		}
		if !matchesScope(ev, f.JobID, f.DeviceID) {
			continue
		}
		if !matchesPatterns(ev, f.Types) {
			continue
		}
		matched = append(matched, ev)
	}
	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	return matched, nil
}

func (m *MemoryStore) oldestRingSeqTS() (uint64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.ring) == 0 {
		return 0, false
	}
	return m.ring[0].Seq, true
}

func (m *MemoryStore) Close() error { return nil }

var _ Store = (*MemoryStore)(nil)
