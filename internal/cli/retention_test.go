// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/primitives"
)

type spyEventPruner struct {
	mu    sync.Mutex
	calls []eventPruneCall
}

type eventPruneCall struct {
	cutoff     time.Time
	minKeepSeq uint64
}

func (s *spyEventPruner) PruneOlderThan(cutoff time.Time, minKeepSeq uint64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, eventPruneCall{cutoff: cutoff, minKeepSeq: minKeepSeq})
	return 1, nil
}

func (s *spyEventPruner) snapshot() []eventPruneCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]eventPruneCall, len(s.calls))
	copy(out, s.calls)
	return out
}

type spyTelemetryPruner struct {
	mu    sync.Mutex
	calls []time.Time
}

func (s *spyTelemetryPruner) PruneOlderThan(cutoff time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, cutoff)
	return nil
}

func (s *spyTelemetryPruner) snapshot() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]time.Time, len(s.calls))
	copy(out, s.calls)
	return out
}

func TestRetentionPrunerActiveJobProtectsEvents(t *testing.T) {
	ctx := context.Background()
	evDir := t.TempDir()
	syncOff := false
	evStore, err := eventlog.NewFileStore(eventlog.FileOptions{
		Dir:             evDir,
		RingCapacity:    64,
		MaxSegmentBytes: 256,
		MaxSegments:     64,
		SyncCritical:    &syncOff,
	})
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	defer func() { _ = evStore.Close() }()

	telemStore, err := telemetry.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore telemetry: %v", err)
	}

	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  evStore,
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	oldTS := now.Add(-60 * 24 * time.Hour)

	// Write enough old events to roll into closed segments, then start an active job.
	for i := 0; i < 6; i++ {
		if _, err := evStore.Append(ctx, eventlog.Event{
			DeviceID: "dev-1",
			Source:   "lease",
			Type:     "old.before",
			TS:       oldTS,
			Summary:  "padding event to force segment rotation cleanly",
		}); err != nil {
			t.Fatalf("Append pre: %v", err)
		}
	}

	res, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:    "dev-1",
		BMCEndpoint: "http://127.0.0.1:1",
		Intent:      "long-running-job",
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	job := res.Job

	// Write an old telemetry event that should be pruned.
	if err := telemStore.WriteEvent(ctx, models.NormalizedEvent{
		DeviceID: "dev-1", EventType: "sel", Component: "system", Severity: "info", Message: "old-sel", Timestamp: oldTS,
	}); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	// Run one pruning pass with active job -> job.StartSeq must be preserved.
	runRetentionOnce(ctx, retentionPrunerOptions{
		EventStore:             evStore,
		TelemetryStore:         telemStore,
		EventRetentionDays:     30,
		TelemetryRetentionDays: 14,
		MinActiveSeq:           k.MinActiveEventSeq,
		Now:                    func() time.Time { return now },
	})

	if minSeq := k.MinActiveEventSeq(ctx); minSeq != job.StartSeq {
		t.Fatalf("MinActiveEventSeq = %d, want job.StartSeq=%d", minSeq, job.StartSeq)
	}

	// Active job's start event must still be present in eventlog.
	evs, err := evStore.History(ctx, eventlog.HistoryFilter{JobID: job.ID})
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(evs) == 0 {
		t.Fatalf("expected active job events to survive retention prune")
	}

	// Telemetry old event was pruned.
	tevs, err := telemStore.ListEvents(ctx, "dev-1", time.Time{}, 10)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if len(tevs) != 0 {
		t.Fatalf("expected old telemetry event to be pruned, got %+v", tevs)
	}

	// Finish the job -> MinActiveEventSeq returns math.MaxUint64.
	if _, err := k.CancelJob(ctx, job.ID, "done"); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	if minSeq := k.MinActiveEventSeq(ctx); minSeq != math.MaxUint64 {
		t.Fatalf("MinActiveEventSeq after complete = %d, want MaxUint64", minSeq)
	}
}

func TestRetentionPrunerZeroDisablesAndStopsOnDrain(t *testing.T) {
	evSpy := &spyEventPruner{}
	tSpy := &spyTelemetryPruner{}

	// Both 0 -> returns immediately without calling either pruner.
	runRetentionPruner(context.Background(), retentionPrunerOptions{
		EventStore:             evSpy,
		TelemetryStore:         tSpy,
		EventRetentionDays:     0,
		TelemetryRetentionDays: 0,
	})
	if len(evSpy.snapshot()) != 0 || len(tSpy.snapshot()) != 0 {
		t.Fatalf("expected 0 calls when both retention days are 0")
	}

	// EventRetentionDays=0 disables only eventlog; telemetry still runs on startup + tick, then stops on drain.
	ticks := make(chan time.Time, 2)
	var draining atomic.Bool
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		defer close(done)
		runRetentionPruner(ctx, retentionPrunerOptions{
			EventStore:             evSpy,
			TelemetryStore:         tSpy,
			EventRetentionDays:     0,
			TelemetryRetentionDays: 14,
			IsDraining:             draining.Load,
			Ticks:                  ticks,
		})
	}()

	// Send one tick (should trigger a second telemetry prune).
	ticks <- time.Now()
	// Wait briefly until 2 calls observed.
	deadline := time.Now().Add(2 * time.Second)
	for len(tSpy.snapshot()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := len(tSpy.snapshot()); got != 2 {
		t.Fatalf("telemetry prune calls = %d, want 2", got)
	}
	if got := len(evSpy.snapshot()); got != 0 {
		t.Fatalf("eventlog prune calls = %d, want 0", got)
	}

	// Mark draining and send another tick -> pruner must stop without running a 3rd pass.
	draining.Store(true)
	ticks <- time.Now()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pruner did not stop on drain")
	}
	if got := len(tSpy.snapshot()); got != 2 {
		t.Fatalf("telemetry prune calls after drain = %d, want 2", got)
	}
}
