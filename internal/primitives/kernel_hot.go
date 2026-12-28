// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"fmt"
	"strings"
)

func (k *Kernel) lookupJob(jobID string) (AgentJob, error) {
	jobID = strings.TrimSpace(jobID)
	k.mu.Lock()
	if j, ok := k.jobs[jobID]; ok {
		k.touchHotLocked(jobID)
		snap := cloneJob(j)
		k.mu.Unlock()
		return snap, nil
	}
	store := k.jobStore
	k.mu.Unlock()
	if store == nil {
		return AgentJob{}, fmt.Errorf("%w: job %q not found", ErrNotFound, jobID)
	}
	loaded, err := store.GetJob(jobID)
	if err != nil {
		return AgentJob{}, err
	}
	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		k.touchHotLocked(jobID)
		snap := cloneJob(live)
		k.mu.Unlock()
		return snap, nil
	}
	cp := loaded
	k.jobs[cp.ID] = &cp
	k.touchHotLocked(cp.ID)
	k.evictColdLocked()
	snap := cloneJob(&cp)
	k.mu.Unlock()
	return snap, nil
}

func (k *Kernel) findIdempotentJob(deviceID, key string) (AgentJob, bool) {
	k.mu.Lock()
	for _, existing := range k.jobs {
		if existing.IdempotencyKey == key && existing.DeviceID == deviceID {
			k.foldMountStatsLocked(existing)
			snap := cloneJob(existing)
			k.mu.Unlock()
			return snap, true
		}
	}
	store := k.jobStore
	k.mu.Unlock()
	if store == nil {
		return AgentJob{}, false
	}
	loaded, ok, err := store.GetJobByIdempotency(deviceID, key)
	if err != nil || !ok {
		return AgentJob{}, false
	}
	return loaded, true
}

func (k *Kernel) touchHotLocked(jobID string) {
	if k.hotAccess == nil {
		k.hotAccess = make(map[string]uint64)
	}
	k.hotSeq++
	k.hotAccess[jobID] = k.hotSeq
}

func (k *Kernel) evictColdLocked() {
	if k.jobStore == nil {
		return
	}
	limit := k.hotTerminalJobs
	if limit <= 0 {
		limit = defaultHotTerminalJobs
	}
	terminal := make([]string, 0)
	for id, j := range k.jobs {
		if j == nil || isLeaseHoldingState(j.State) {
			continue
		}
		terminal = append(terminal, id)
	}
	if len(terminal) <= limit {
		return
	}
	for len(terminal) > limit {
		oldest := terminal[0]
		oldestSeq := k.hotAccess[oldest]
		oldestIdx := 0
		for i, id := range terminal[1:] {
			seq := k.hotAccess[id]
			if seq < oldestSeq || (seq == oldestSeq && id < oldest) {
				oldest = id
				oldestSeq = seq
				oldestIdx = i + 1
			}
		}
		delete(k.jobs, oldest)
		delete(k.hotAccess, oldest)
		terminal = append(terminal[:oldestIdx], terminal[oldestIdx+1:]...)
	}
}

func (k *Kernel) activeBootCountLocked() int {
	n := 0
	for _, j := range k.jobs {
		if j == nil || !isLeaseHoldingState(j.State) {
			continue
		}
		if len(j.Mounts) > 0 || strings.TrimSpace(j.GuestTransport) != "" {
			n++
		}
	}
	return n
}

func (k *Kernel) HotJobCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.jobs)
}
