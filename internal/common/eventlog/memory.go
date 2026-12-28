// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"errors"
	"sync"
)

type MemoryStore struct {
	mu        sync.Mutex
	ringCap   int
	ring      []Event
	head      int
	count     int
	pinned    map[string][]Event
	nextSeq   uint64
	notify    chan struct{}
	jobNotify map[string]chan struct{}
	devNotify map[string]chan struct{}
}

func NewMemoryStore(ringCap int) *MemoryStore {
	if ringCap <= 0 {
		ringCap = DefaultRingCapacity
	}
	return &MemoryStore{
		ringCap:   ringCap,
		ring:      make([]Event, ringCap),
		pinned:    make(map[string][]Event),
		nextSeq:   1,
		notify:    make(chan struct{}),
		jobNotify: make(map[string]chan struct{}),
		devNotify: make(map[string]chan struct{}),
	}
}

func (m *MemoryStore) ringAtLocked(i int) Event {
	return m.ring[(m.head+i)%m.ringCap]
}

func (m *MemoryStore) loadInitial(events []Event, nextSeq uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(events) > m.ringCap {
		events = events[len(events)-m.ringCap:]
	}
	m.head = 0
	m.count = 0
	for _, ev := range events {
		m.ring[m.count] = ev
		m.count++
	}
	if nextSeq == 0 {
		if m.count > 0 {
			nextSeq = m.ringAtLocked(m.count-1).Seq + 1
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
	for i := range m.count {
		ev := m.ringAtLocked(i)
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
	chs := m.broadcastLocked(e)
	m.mu.Unlock()
	for _, ch := range chs {
		close(ch)
	}
	return e, nil
}

func (m *MemoryStore) commitPrepared(e Event) {
	m.mu.Lock()
	if e.Seq >= m.nextSeq {
		m.nextSeq = e.Seq + 1
	}
	m.pushLocked(e)
	chs := m.broadcastLocked(e)
	m.mu.Unlock()
	for _, ch := range chs {
		close(ch)
	}
}

func (m *MemoryStore) pushLocked(e Event) {
	if m.count < m.ringCap {
		m.ring[(m.head+m.count)%m.ringCap] = e
		m.count++
	} else {
		m.ring[m.head] = e
		m.head = (m.head + 1) % m.ringCap
	}
	if e.JobID != "" {
		if slice, ok := m.pinned[e.JobID]; ok {
			m.pinned[e.JobID] = append(slice, e)
		}
	}
}

func (m *MemoryStore) waiterChanLocked(jobID, deviceID string) <-chan struct{} {
	if jobID != "" {
		ch := m.jobNotify[jobID]
		if ch == nil {
			ch = make(chan struct{})
			m.jobNotify[jobID] = ch
		}
		return ch
	}
	if deviceID != "" {
		ch := m.devNotify[deviceID]
		if ch == nil {
			ch = make(chan struct{})
			m.devNotify[deviceID] = ch
		}
		return ch
	}
	return m.notify
}

func (m *MemoryStore) broadcastLocked(e Event) []chan struct{} {
	out := make([]chan struct{}, 0, 3)
	out = append(out, m.notify)
	m.notify = make(chan struct{})
	if e.JobID != "" {
		if ch, ok := m.jobNotify[e.JobID]; ok {
			out = append(out, ch)
			delete(m.jobNotify, e.JobID)
		}
	}
	if e.DeviceID != "" {
		if ch, ok := m.devNotify[e.DeviceID]; ok {
			out = append(out, ch)
			delete(m.devNotify, e.DeviceID)
		}
	}
	return out
}

func (m *MemoryStore) forEachCandidateLocked(jobID string, fn func(Event) bool) {
	if jobID != "" {
		if pinned, ok := m.pinned[jobID]; ok {
			for _, ev := range pinned {
				if !fn(ev) {
					return
				}
			}
			return
		}
	}
	for i := range m.count {
		if !fn(m.ringAtLocked(i)) {
			return
		}
	}
}

func (m *MemoryStore) Since(_ context.Context, f SinceFilter) (SinceResult, error) {
	limit := clampLimit(f.Limit)
	m.mu.Lock()
	defer m.mu.Unlock()

	latest := uint64(0)
	if m.nextSeq > 1 {
		latest = m.nextSeq - 1
	}
	out := make([]Event, 0)
	hasMore := false
	m.forEachCandidateLocked(f.JobID, func(ev Event) bool {
		if ev.Seq <= f.AfterSeq {
			return true
		}
		if !matchesScope(ev, f.JobID, f.DeviceID) {
			return true
		}
		if !matchesPatterns(ev, f.Types) {
			return true
		}
		if len(out) >= limit {
			hasMore = true
			return false
		}
		out = append(out, ev)
		return true
	})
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
		var collected []Event
		var trigger *Event
		m.forEachCandidateLocked(f.JobID, func(ev Event) bool {
			if ev.Seq <= f.AfterSeq {
				return true
			}
			if !matchesScope(ev, f.JobID, f.DeviceID) {
				return true
			}
			if matchesPatterns(ev, f.Types) && len(collected) < limit {
				collected = append(collected, ev)
			}
			if trigger == nil && matchesPatterns(ev, until) {
				cp := ev
				trigger = &cp
			}
			return true
		})
		if trigger != nil {
			m.mu.Unlock()
			return WaitResult{
				Matched:   true,
				Trigger:   trigger,
				Events:    collected,
				LatestSeq: latest,
			}, nil
		}
		ch := m.waiterChanLocked(f.JobID, f.DeviceID)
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

	var matched []Event
	m.forEachCandidateLocked(f.JobID, func(ev Event) bool {
		if !f.Since.IsZero() && ev.TS.Before(f.Since) {
			return true
		}
		if !matchesScope(ev, f.JobID, f.DeviceID) {
			return true
		}
		if !matchesPatterns(ev, f.Types) {
			return true
		}
		matched = append(matched, ev)
		return true
	})
	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	return matched, nil
}

func (m *MemoryStore) oldestRingSeqTS() (uint64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.count == 0 {
		return 0, false
	}
	return m.ringAtLocked(0).Seq, true
}

func (m *MemoryStore) Close() error { return nil }

var _ Store = (*MemoryStore)(nil)
