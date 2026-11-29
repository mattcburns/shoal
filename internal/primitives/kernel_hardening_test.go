// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"errors"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
)

func TestStartJobMaintenanceModeGate(t *testing.T) {
	ctx := context.Background()
	dir := directory.NewMemory()
	_, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "prod-1",
		BMCIP:          "http://fake-bmc",
		LifecycleState: models.StateActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	fakeBMC := redfish.NewFake()
	k, err := NewKernel(KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    eventlog.NewMemoryStore(128),
		Blobs:     mustBlobStore(t),
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Disruptive lease on active host without maintenance_mode must be blocked.
	_, err = k.StartJob(ctx, StartJobInput{
		DeviceID:        "prod-1",
		Intent:          "reprovision",
		AllowDisruptive: true,
	})
	if !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked for active host without maintenance_mode, got %v", err)
	}

	// Read-only inspection lease on active host should be allowed.
	res, err := k.StartJob(ctx, StartJobInput{
		DeviceID: "prod-1",
		Intent:   "inspect sensors",
	})
	if err != nil {
		t.Fatalf("read-only lease on active host failed: %v", err)
	}
	if res.Job.TraceID == "" || res.Job.RootSpanID == "" {
		t.Fatalf("expected TraceID and RootSpanID to be minted on StartJob")
	}
	if _, err := k.CancelJob(ctx, res.Job.ID, "done inspecting"); err != nil {
		t.Fatal(err)
	}

	// MaintenanceOverride bypasses the maintenance_mode gate.
	res2, err := k.StartJob(ctx, StartJobInput{
		DeviceID:            "prod-1",
		Intent:              "emergency reprovision",
		AllowDisruptive:     true,
		MaintenanceOverride: true,
	})
	if err != nil {
		t.Fatalf("maintenance_override failed: %v", err)
	}
	_, _ = k.CancelJob(ctx, res2.Job.ID, "done")

	// Enabling maintenance_mode on the device also allows disruptive leases.
	dev, _ := dir.GetDevice(ctx, "prod-1")
	dev.MaintenanceMode = true
	dev.MaintenanceReason = "scheduled window"
	_, _ = dir.UpsertDevice(ctx, dev)
	res3, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "prod-1",
		Intent:          "scheduled reprovision",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("maintenance_mode lease failed: %v", err)
	}
	_, _ = k.CancelJob(ctx, res3.Job.ID, "done")
}

func TestStartJobIdempotencyAndDrainAndTrace(t *testing.T) {
	ctx := context.Background()
	fakeBMC := redfish.NewFake()
	k, err := NewKernel(KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(128),
		Blobs:   mustBlobStore(t),
		NewBMC:  func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	res1, err := k.StartJob(ctx, StartJobInput{
		DeviceID:       "node-idem",
		BMCEndpoint:    "http://fake",
		Intent:         "test idempotency",
		IdempotencyKey: "req-abc-123",
	})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := k.StartJob(ctx, StartJobInput{
		DeviceID:       "node-idem",
		BMCEndpoint:    "http://fake",
		Intent:         "test idempotency",
		IdempotencyKey: "req-abc-123",
	})
	if err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	if res1.Job.ID != res2.Job.ID {
		t.Fatalf("expected same job ID on idempotent retry, got %q vs %q", res1.Job.ID, res2.Job.ID)
	}

	// Drain mode rejects new leases.
	k.SetDraining(true)
	if !k.IsDraining() {
		t.Fatalf("expected IsDraining() == true")
	}
	if k.ActiveJobCount() != 1 {
		t.Fatalf("ActiveJobCount = %d, want 1", k.ActiveJobCount())
	}
	_, err = k.StartJob(ctx, StartJobInput{
		DeviceID:    "node-other",
		BMCEndpoint: "http://fake",
		Intent:      "blocked by drain",
	})
	if !errors.Is(err, ErrDraining) {
		t.Fatalf("expected ErrDraining, got %v", err)
	}

	_, _ = k.CancelJob(ctx, res1.Job.ID, "cleanup")
	if k.ActiveJobCount() != 0 {
		t.Fatalf("ActiveJobCount after cancel = %d, want 0", k.ActiveJobCount())
	}

	traceID, spans, err := k.JobTrace(res1.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if traceID == "" || len(spans) < 2 {
		t.Fatalf("expected traceID and >=2 spans (job.start + job.cancel), got traceID=%q spans=%d", traceID, len(spans))
	}
}

func TestReconcileOrphansAndCleanupSweeper(t *testing.T) {
	ctx := context.Background()
	jobsDir := t.TempDir()
	dir := directory.NewMemory()
	_, _ = dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "orphan-1",
		BMCIP:          "http://fake-1",
		LifecycleState: models.StateAvailable,
	})
	_, _ = dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "flash-1",
		BMCIP:          "http://fake-2",
		LifecycleState: models.StateAvailable,
	})

	fakeBMC := redfish.NewFake()
	k1, err := NewKernel(KernelOptions{
		JobsDir:   jobsDir,
		Events:    eventlog.NewMemoryStore(128),
		Blobs:     mustBlobStore(t),
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	r1, err := k1.StartJob(ctx, StartJobInput{DeviceID: "orphan-1", Intent: "provisioning"})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := k1.StartJob(ctx, StartJobInput{DeviceID: "flash-1", Intent: "firmware flash"})
	if err != nil {
		t.Fatal(err)
	}
	// Mark flash-1 as flash_locked and persist it.
	k1.mu.Lock()
	k1.jobs[r2.Job.ID].FlashLock = true
	k1.jobs[r2.Job.ID].FlashTaskURI = "/redfish/v1/TaskService/Tasks/99"
	_ = k1.persistJobLocked(k1.jobs[r2.Job.ID])
	k1.mu.Unlock()

	// Simulate daemon restart with BMC temporarily unreachable -> orphan-1 gets cleanup_pending=true.
	bmcDown := true
	k2, err := NewKernel(KernelOptions{
		JobsDir:   jobsDir,
		Events:    eventlog.NewMemoryStore(128),
		Blobs:     mustBlobStore(t),
		Directory: dir,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			if bmcDown {
				return nil, errors.New("bmc unreachable")
			}
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciled := k2.ReconcileOrphans(ctx)
	if reconciled != 2 {
		t.Fatalf("reconciled=%d, want 2", reconciled)
	}
	j1, _ := k2.GetJob(r1.Job.ID)
	if j1.State != JobStateFailed {
		t.Fatalf("orphan-1 state=%q, want failed", j1.State)
	}
	j2, _ := k2.GetJob(r2.Job.ID)
	if j2.State != JobStateFailed {
		t.Fatalf("flash-1 state=%q, want failed", j2.State)
	}
	dev2, _ := dir.GetDevice(ctx, "flash-1")
	if dev2.LifecycleState != models.StateFailed || dev2.CleanupPending {
		t.Fatalf("expected flash-1 device state=failed and CleanupPending=false (BMC untouched), got state=%q pending=%v", dev2.LifecycleState, dev2.CleanupPending)
	}
	dev1, _ := dir.GetDevice(ctx, "orphan-1")
	if !dev1.CleanupPending {
		t.Fatalf("expected orphan-1 CleanupPending=true when BMC was unreachable")
	}

	// Bring BMC back online and run sweeper -> CleanupPending clears.
	bmcDown = false
	cleared := k2.SweepPendingCleanups(ctx)
	if cleared != 1 {
		t.Fatalf("cleared=%d, want 1", cleared)
	}
	dev1, _ = dir.GetDevice(ctx, "orphan-1")
	if dev1.CleanupPending {
		t.Fatalf("expected orphan-1 CleanupPending=false after sweeper")
	}
}

func mustBlobStore(t *testing.T) *blobstore.Store {
	t.Helper()
	b, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
