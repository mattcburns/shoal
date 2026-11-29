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

	// Reactive Wait wakes immediately when matching event is appended concurrently.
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

	// Timeout returns TimedOut=true without error.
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

func TestSegmentedFileStoreRotationCrashTailAndHistory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	st, err := NewFileStore(FileOptions{
		Dir:             dir,
		RingCapacity:    4,   // tiny ring to exercise disk fallback
		MaxSegmentBytes: 450, // force segment rotation
		MaxSegments:     10,
	})
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	for i := 0; i < 8; i++ {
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

	// Simulate an unclean SIGKILL leaving a half-written JSON line at the end of the latest segment.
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

	// Reopen and verify torn tail is truncated and sequence resumes cleanly at 9.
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

	// Cold Since from seq 0 (predating ringCap=4) reads across all rotated disk segments.
	sinceRes, err := st2.Since(ctx, SinceFilter{DeviceID: "node-a", AfterSeq: 0, Limit: 20})
	if err != nil {
		t.Fatalf("cold Since: %v", err)
	}
	if len(sinceRes.Events) != 9 {
		t.Fatalf("cold Since len = %d, want 9", len(sinceRes.Events))
	}

	// Severity pattern filter in History.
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
