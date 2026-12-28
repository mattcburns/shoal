// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMemoryStoreSinceWaitAndRedaction(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore(16)
	st.PinJob("job-1")

	ev1, err := st.Append(ctx, Event{
		DeviceID: "node-1",
		JobID:    "job-1",
		Type:     "lease.acquired",
		Summary:  "lease acquired",
		Data:     map[string]any{"bmc_password": "s3cr3t", "allow_destructive": true},
	})
	if err != nil {
		t.Fatalf("append 1: %v", err)
	}
	if ev1.Seq != 1 {
		t.Fatalf("seq = %d, want 1", ev1.Seq)
	}
	if ev1.Data["bmc_password"] != "[REDACTED]" {
		t.Fatalf("expected password redacted, got %v", ev1.Data["bmc_password"])
	}

	doneCh := make(chan WaitResult, 1)
	go func() {
		wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		res, werr := st.Wait(wctx, WaitFilter{
			JobID:    "job-1",
			AfterSeq: 1,
			Until:    []string{"media.first_byte_read", "guest.ready"},
		})
		if werr != nil {
			t.Errorf("wait err: %v", werr)
		}
		doneCh <- res
	}()

	time.Sleep(20 * time.Millisecond)
	_, _ = st.Append(ctx, Event{
		DeviceID: "node-1",
		JobID:    "job-1",
		Type:     "media.inserted",
		Summary:  "virtual media inserted",
	})
	_, _ = st.Append(ctx, Event{
		DeviceID: "node-1",
		JobID:    "job-1",
		Type:     "media.first_byte_read",
		Summary:  "BMC read sector 16",
	})

	res := <-doneCh
	if !res.Matched || res.Trigger == nil || res.Trigger.Type != "media.first_byte_read" {
		t.Fatalf("unexpected wait result: %+v", res)
	}
	if len(res.Events) != 2 {
		t.Fatalf("expected 2 intermediate events (seq 2..3), got %d", len(res.Events))
	}

	tctx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	tres, err := st.Wait(tctx, WaitFilter{
		JobID:    "job-1",
		AfterSeq: res.LatestSeq,
		Until:    []string{"guest.ready"},
	})
	if err != nil {
		t.Fatalf("timeout wait returned err: %v", err)
	}
	if !tres.TimedOut || tres.Matched {
		t.Fatalf("expected TimedOut=true Matched=false, got %+v", tres)
	}
}

func TestMemoryStoreCircularRingAndScopedWait(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore(4)
	for i := range 6 {
		if _, err := st.Append(ctx, Event{
			DeviceID: "node-a",
			JobID:    "job-a",
			Type:     "job.tick",
			Summary:  "tick",
		}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	since, err := st.Since(ctx, SinceFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(since.Events) != 4 || since.Events[0].Seq != 3 || since.Events[3].Seq != 6 {
		t.Fatalf("unexpected ring window: %+v", since.Events)
	}

	done := make(chan WaitResult, 1)
	go func() {
		wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		res, werr := st.Wait(wctx, WaitFilter{
			JobID:    "job-wait",
			AfterSeq: st.LatestSeq(),
			Until:    []string{"guest.ready"},
		})
		if werr != nil {
			t.Errorf("wait: %v", werr)
		}
		done <- res
	}()
	time.Sleep(20 * time.Millisecond)
	if _, err := st.Append(ctx, Event{DeviceID: "node-b", JobID: "job-other", Type: "guest.ready", Summary: "other"}); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		t.Fatalf("scoped wait woke on unrelated job: %+v", res)
	case <-time.After(40 * time.Millisecond):
	}
	if _, err := st.Append(ctx, Event{DeviceID: "node-a", JobID: "job-wait", Type: "guest.ready", Summary: "ready"}); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if !res.Matched || res.Trigger == nil || res.Trigger.JobID != "job-wait" {
		t.Fatalf("expected scoped match, got %+v", res)
	}
}

func TestSegmentedFileStoreRotationCrashTailAndHistory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	st, err := NewFileStore(FileOptions{
		Dir:             dir,
		RingCapacity:    4,
		MaxSegmentBytes: 450,
		MaxSegments:     10,
	})
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	for i := range 8 {
		_, err := st.Append(ctx, Event{
			DeviceID: "node-a",
			JobID:    "job-a",
			Type:     "redfish.mutated",
			Summary:  "patched boot override",
		})
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	if got := st.LatestSeq(); got != 8 {
		t.Fatalf("LatestSeq = %d, want 8", got)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	entries, _ := os.ReadDir(dir)
	if len(entries) < 2 {
		t.Fatalf("expected multiple rotated segments, got %d", len(entries))
	}
	lastSeg := filepath.Join(dir, entries[len(entries)-1].Name())
	fh, err := os.OpenFile(lastSeg, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fh.WriteString(`{"seq":999,"type":"corrupt_half_line`)
	_ = fh.Close()

	st2, err := NewFileStore(FileOptions{
		Dir:             dir,
		RingCapacity:    4,
		MaxSegmentBytes: 450,
		MaxSegments:     10,
	})
	if err != nil {
		t.Fatalf("reopen after torn tail: %v", err)
	}
	defer st2.Close()

	if got := st2.LatestSeq(); got != 8 {
		t.Fatalf("recovered LatestSeq = %d, want 8", got)
	}
	ev9, err := st2.Append(ctx, Event{
		DeviceID: "node-a",
		JobID:    "job-b",
		Type:     "bmc.sel_entry",
		Severity: SeverityCritical,
		Summary:  "PSU redundancy lost",
	})
	if err != nil {
		t.Fatalf("append 9: %v", err)
	}
	if ev9.Seq != 9 {
		t.Fatalf("ev9.Seq = %d, want 9", ev9.Seq)
	}

	sinceRes, err := st2.Since(ctx, SinceFilter{DeviceID: "node-a", AfterSeq: 0, Limit: 20})
	if err != nil {
		t.Fatalf("cold Since: %v", err)
	}
	if len(sinceRes.Events) != 9 {
		t.Fatalf("cold Since len = %d, want 9", len(sinceRes.Events))
	}

	crit, err := st2.History(ctx, HistoryFilter{
		DeviceID: "node-a",
		Types:    []string{"bmc.sel_entry:critical"},
		Limit:    10,
	})
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(crit) != 1 || crit[0].Seq != 9 {
		t.Fatalf("expected 1 critical event (seq 9), got %+v", crit)
	}
}

func TestSegmentedFileStorePruneOlderThan(t *testing.T) {
	dir := t.TempDir()
	syncOff := false
	st, err := NewFileStore(FileOptions{
		Dir:             dir,
		MaxSegmentBytes: 220,
		MaxSegments:     20,
		SyncCritical:    &syncOff,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	oldTS := time.Now().UTC().Add(-40 * 24 * time.Hour)
	newTS := time.Now().UTC().Add(-1 * time.Hour)
	for i := range 6 {
		ts := oldTS
		if i >= 4 {
			ts = newTS
		}
		if _, err := st.Append(ctx, Event{
			TS:       ts,
			DeviceID: "node-p",
			Type:     "test.ev",
			Summary:  "padding summary payload to force segment rotation cleanly",
		}); err != nil {
			t.Fatal(err)
		}
	}

	cutoff := time.Now().UTC().Add(-7 * 24 * time.Hour)
	kept, err := st.PruneOlderThan(cutoff, 1)
	if err != nil {
		t.Fatal(err)
	}
	if kept != 0 {
		t.Fatalf("expected active job minKeepSeq=1 to prevent pruning, pruned %d", kept)
	}

	pruned, err := st.PruneOlderThan(cutoff, 0)
	if err != nil {
		t.Fatal(err)
	}
	if pruned == 0 {
		t.Fatal("expected at least one old closed segment to be pruned")
	}
}
