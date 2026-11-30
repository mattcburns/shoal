// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mattcburns/shoal/internal/common/state"
	bolt "go.etcd.io/bbolt"
)

// BoltStore persists causal events in the shared state database and serves
// hot Since/Wait queries from an embedded MemoryStore.
type BoltStore struct {
	db  *state.DB
	mem *MemoryStore
}

// NewBolt opens a durable event log on db. ringCap bounds the in-memory window.
func NewBolt(db *state.DB, ringCap int) (*BoltStore, error) {
	if db == nil {
		return nil, fmt.Errorf("eventlog: nil state db")
	}
	if ringCap <= 0 {
		ringCap = DefaultRingCapacity
	}
	s := &BoltStore{db: db, mem: NewMemoryStore(ringCap)}
	if err := s.recover(ringCap); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *BoltStore) recover(ringCap int) error {
	var tail []Event
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte(state.BucketEvents)).Cursor()
		for k, v := c.Last(); k != nil && len(tail) < ringCap; k, v = c.Prev() {
			var ev Event
			if jsonErr := json.Unmarshal(v, &ev); jsonErr != nil {
				return fmt.Errorf("eventlog: decode: %w", jsonErr)
			}
			tail = append(tail, ev)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Cursor walked newest-first. The ring wants chronological order.
	for i, j := 0, len(tail)-1; i < j; i, j = i+1, j-1 {
		tail[i], tail[j] = tail[j], tail[i]
	}
	next := uint64(1)
	if len(tail) > 0 {
		next = tail[len(tail)-1].Seq + 1
	}
	s.mem.loadInitial(tail, next)
	return nil
}

// Append writes an event durably, then broadcasts it on the in-memory ring.
func (s *BoltStore) Append(_ context.Context, e Event) (Event, error) {
	e = normalize(e)
	if e.SiteID == "" {
		e.SiteID = s.db.SiteID()
	}
	if e.TenantID == "" {
		e.TenantID = s.db.TenantID()
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		seq, err := s.db.AllocEventSeq(tx)
		if err != nil {
			return err
		}
		e.Seq = seq
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		key := state.U64Key(seq)
		if err := tx.Bucket([]byte(state.BucketEvents)).Put(key, raw); err != nil {
			return err
		}
		if e.JobID != "" {
			idx := append([]byte(e.JobID), 0)
			idx = append(idx, key...)
			if err := tx.Bucket([]byte(state.BucketEventsByJob)).Put(idx, key); err != nil {
				return err
			}
		}
		if e.DeviceID != "" {
			idx := append([]byte(e.DeviceID), 0)
			idx = append(idx, key...)
			if err := tx.Bucket([]byte(state.BucketEventsByDevice)).Put(idx, key); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Event{}, err
	}
	s.mem.commitPrepared(e)
	return e, nil
}

// Since serves the in-memory window and falls back to the database when
// AfterSeq is older than the ring.
func (s *BoltStore) Since(ctx context.Context, f SinceFilter) (SinceResult, error) {
	oldest, hasRing := s.mem.oldestRingSeqTS()
	if !hasRing || f.AfterSeq+1 >= oldest {
		return s.mem.Since(ctx, f)
	}
	limit := clampLimit(f.Limit)
	var out []Event
	var latest uint64
	var hasMore bool
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(state.BucketEvents))
		c := b.Cursor()
		start := state.U64Key(f.AfterSeq + 1)
		for k, v := c.Seek(start); k != nil; k, v = c.Next() {
			var ev Event
			if err := json.Unmarshal(v, &ev); err != nil {
				continue
			}
			if ev.Seq > latest {
				latest = ev.Seq
			}
			if !matchesScope(ev, f.JobID, f.DeviceID) || !matchesPatterns(ev, f.Types) {
				continue
			}
			if len(out) >= limit {
				hasMore = true
				break
			}
			out = append(out, ev)
		}
		if lastK, _ := c.Last(); lastK != nil {
			if n := state.ParseU64Key(lastK); n > latest {
				latest = n
			}
		}
		return nil
	})
	if err != nil {
		return SinceResult{}, err
	}
	if memLatest := s.mem.LatestSeq(); memLatest > latest {
		latest = memLatest
	}
	return SinceResult{Events: out, LatestSeq: latest, HasMore: hasMore}, nil
}

// Wait delegates to the in-memory ring.
func (s *BoltStore) Wait(ctx context.Context, f WaitFilter) (WaitResult, error) {
	return s.mem.Wait(ctx, f)
}

// History returns up to Limit matching events in chronological order.
func (s *BoltStore) History(ctx context.Context, f HistoryFilter) ([]Event, error) {
	oldest, hasRing := s.mem.oldestRingSeqTS()
	if hasRing && oldest <= 1 {
		return s.mem.History(ctx, f)
	}
	limit := clampLimit(f.Limit)
	var matched []Event
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte(state.BucketEvents)).Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var ev Event
			if err := json.Unmarshal(v, &ev); err != nil {
				continue
			}
			if !f.Since.IsZero() && ev.TS.Before(f.Since) {
				continue
			}
			if !matchesScope(ev, f.JobID, f.DeviceID) || !matchesPatterns(ev, f.Types) {
				continue
			}
			matched = append(matched, ev)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	return matched, nil
}

// LatestSeq returns the highest committed sequence number.
func (s *BoltStore) LatestSeq() uint64 { return s.mem.LatestSeq() }

// PinJob pins events for an active job in RAM.
func (s *BoltStore) PinJob(jobID string) { s.mem.PinJob(jobID) }

// UnpinJob releases the pin.
func (s *BoltStore) UnpinJob(jobID string) { s.mem.UnpinJob(jobID) }

// Close is a no-op. The shared state.DB owner closes the file.
func (s *BoltStore) Close() error { return nil }

// Prune deletes events older than olderThan whose seq is at or below every
// registered export cursor and whose job is not in activeJobs.
// With no cursor registered, only the time and active-job rules apply.
func (s *BoltStore) Prune(olderThan time.Time, activeJobs map[string]struct{}) (int, error) {
	floor, hasCursor := s.db.MinCursor()
	var removed int
	err := s.db.Update(func(tx *bolt.Tx) error {
		events := tx.Bucket([]byte(state.BucketEvents))
		byJob := tx.Bucket([]byte(state.BucketEventsByJob))
		byDev := tx.Bucket([]byte(state.BucketEventsByDevice))
		var drop []Event
		c := events.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var ev Event
			if err := json.Unmarshal(v, &ev); err != nil {
				continue
			}
			if !ev.TS.Before(olderThan) {
				continue
			}
			if ev.JobID != "" {
				if _, live := activeJobs[ev.JobID]; live {
					continue
				}
			}
			if hasCursor && ev.Seq > floor {
				continue
			}
			drop = append(drop, ev)
		}
		for _, ev := range drop {
			key := state.U64Key(ev.Seq)
			if err := events.Delete(key); err != nil {
				return err
			}
			if ev.JobID != "" {
				idx := append([]byte(ev.JobID), 0)
				idx = append(idx, key...)
				_ = byJob.Delete(idx)
			}
			if ev.DeviceID != "" {
				idx := append([]byte(ev.DeviceID), 0)
				idx = append(idx, key...)
				_ = byDev.Delete(idx)
			}
			removed++
		}
		return nil
	})
	return removed, err
}

var _ Store = (*BoltStore)(nil)
