// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"errors"
	"sync"
)

// MemoryStore is an in-memory bounded ring + active-job pin + pub/sub Store.
type MemoryStore struct {
	mu      sync.Mutex
	ringCap int
	ring    []Event // chronological slice capped at ringCap
	pinned  map[string][]Event
	nextSeq uint64
	notify  chan struct{}
}

// NewMemoryStore creates an in-memory Store with the given ring buffer capacity.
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

// loadInitial seeds the ring buffer and nextSeq during disk recovery.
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

// LatestSeq returns the highest committed sequence number (0 if empty).
func (m *MemoryStore) LatestSeq() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.nextSeq <= 1 {
		return 0
	}
	return m.nextSeq - 1
}

// PinJob retains all events for jobID in memory until UnpinJob is called.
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

// UnpinJob releases pinned memory for jobID (recent events remain in the ring).
func (m *MemoryStore) UnpinJob(jobID string) {
	if jobID == "" {
		return
	}
	m.mu.Lock()
	delete(m.pinned, jobID)
	m.mu.Unlock()
}

// Append assigns the next monotonic Seq, caches the event, and wakes subscribers.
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

// commitPrepared inserts an already-sequenced event and wakes subscribers (used by SegmentedFileStore).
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
		// Shift by half or drop oldest while avoiding per-append allocations when steady.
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

// Since returns matching events strictly after f.AfterSeq.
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

// Wait blocks until an event > f.AfterSeq matches f.Until (or ctx is canceled/deadline exceeded).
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
				// Return intermediate events collected up to timeout rather than failing hard.
				snap, _ := m.Since(context.Background(), SinceFilter{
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

// History returns up to Limit most recent matching events in chronological order.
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

// dropAtOrBefore trims ring events with Seq <= maxSeq so the in-memory ring
// stays consistent after closed disk segments are pruned.
func (m *MemoryStore) dropAtOrBefore(maxSeq uint64) {
	if maxSeq == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cut := 0
	for cut < len(m.ring) && m.ring[cut].Seq <= maxSeq {
		cut++
	}
	if cut > 0 {
		m.ring = append(m.ring[:0], m.ring[cut:]...)
	}
}

// oldestInRing returns whether the ring is empty or its oldest timestamp + seq.
func (m *MemoryStore) oldestRingSeqTS() (uint64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.ring) == 0 {
		return 0, false
	}
	return m.ring[0].Seq, true
}

// Close is a no-op for MemoryStore.
func (m *MemoryStore) Close() error { return nil }

var _ Store = (*MemoryStore)(nil)
