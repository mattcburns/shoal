// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestSegmentedFileStorePruneOlderThan(t *testing.T) {
	dir := t.TempDir()
	syncOff := false
	st, err := NewFileStore(FileOptions{
		Dir:             dir,
		RingCapacity:    32,
		MaxSegmentBytes: 180, // force frequent rotation (~1-2 events per segment)
		MaxSegments:     64,
		SyncCritical:    &syncOff,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	oldTS := now.Add(-40 * 24 * time.Hour)
	midTS := now.Add(-20 * 24 * time.Hour)
	newTS := now.Add(-1 * time.Hour)

	// Append old, mid, and new events across multiple rotated segments.
	var seqs []uint64
	for i, ts := range []time.Time{oldTS, oldTS.Add(time.Minute), midTS, midTS.Add(time.Minute), newTS} {
		ev, err := st.Append(ctx, Event{
			TS:       ts,
			DeviceID: "dev-1",
			JobID:    "job-1",
			Source:   "lease",
			Type:     "test.ev",
			Summary:  "event payload long enough to trigger rotation cleanly " + string(rune('a'+i)),
		})
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, ev.Seq)
	}

	// 1. minKeepSeq protects old segments when an active job starts at seqs[0].
	removed, err := st.PruneOlderThan(now.Add(-10*24*time.Hour), seqs[0])
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("minKeepSeq should protect all segments, removed=%d", removed)
	}

	// 2. Prune segments older than 30 days with minKeepSeq = MaxUint64.
	removed, err = st.PruneOlderThan(now.Add(-30*24*time.Hour), math.MaxUint64)
	if err != nil {
		t.Fatal(err)
	}
	if removed == 0 {
		t.Fatal("expected at least one old closed segment to be pruned")
	}

	// 3. Active segment is never removed even if cutoff is in the future.
	removed2, err := st.PruneOlderThan(now.Add(24*time.Hour), math.MaxUint64)
	if err != nil {
		t.Fatal(err)
	}
	if removed2 == 0 {
		t.Fatal("expected mid closed segments to be pruned")
	}

	// Querying Since(after_seq=0) and History below oldest retained seq returns remaining events without error.
	sinceRes, err := st.Since(ctx, SinceFilter{AfterSeq: 0, Limit: 50})
	if err != nil {
		t.Fatalf("Since after prune: %v", err)
	}
	if len(sinceRes.Events) == 0 {
		t.Fatal("active segment events should remain after prune")
	}
	if sinceRes.Events[len(sinceRes.Events)-1].Seq != seqs[len(seqs)-1] {
		t.Fatalf("latest retained seq = %d, want %d", sinceRes.Events[len(sinceRes.Events)-1].Seq, seqs[len(seqs)-1])
	}
	for _, ev := range sinceRes.Events {
		if ev.Seq == seqs[0] {
			t.Fatal("pruned oldest event still returned by Since")
		}
	}

	hist, err := st.History(ctx, HistoryFilter{DeviceID: "dev-1", Limit: 50})
	if err != nil {
		t.Fatalf("History after prune: %v", err)
	}
	if len(hist) == 0 {
		t.Fatal("active segment events should remain in History")
	}
	for _, ev := range hist {
		if ev.Seq == seqs[0] {
			t.Fatal("pruned oldest event still returned by History")
		}
	}
}
