// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"context"
	"errors"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func setupPowerBootKernel(t *testing.T) (*primitives.Kernel, *redfish.Fake, *eventlog.MemoryStore) {
	t.Helper()
	fake := redfish.NewFake()
	ev := eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	t.Cleanup(func() { _ = ev.Close() })
	dir := directory.NewMemory()
	if _, err := dir.UpsertDevice(context.Background(), models.DeviceIdentity{
		ID:    "node-pb-1",
		BMCIP: "10.0.0.77",
	}); err != nil {
		t.Fatal(err)
	}
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Blobs:     blobs,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fake, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return k, fake, ev
}

func TestRedfishPowerAndBootOverridePrimitives(t *testing.T) {
	ctx := context.Background()
	k, fake, _ := setupPowerBootKernel(t)

	roJob, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID: "node-pb-1",
	})
	if err != nil {
		t.Fatalf("StartJob with empty intent should succeed: %v", err)
	}
	if _, err := k.RedfishPower(ctx, roJob.Job.ID, primitives.RedfishPowerRequest{ResetType: "ForceRestart"}); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked without allow_disruptive, got %v", err)
	}
	if _, err := k.RedfishBootOverride(ctx, roJob.Job.ID, primitives.RedfishBootOverrideRequest{Target: "cd"}); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked without allow_disruptive, got %v", err)
	}
	doneRO, err := k.CompleteJob(ctx, roJob.Job.ID, "read-only complete without hygiene", false)
	if err != nil {
		t.Fatalf("read-only CompleteJob without hygiene should succeed: %v", err)
	}
	if doneRO.State != primitives.JobStateCompleted {
		t.Fatalf("expected completed, got %s", doneRO.State)
	}

	jobRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:            "node-pb-1",
		AllowDisruptive:     true,
		MaintenanceOverride: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.RedfishPower(ctx, jobRes.Job.ID, primitives.RedfishPowerRequest{ResetType: "Explode"}); !errors.Is(err, primitives.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid reset_type, got %v", err)
	}
	pRes, err := k.RedfishPower(ctx, jobRes.Job.ID, primitives.RedfishPowerRequest{ResetType: "On"})
	if err != nil {
		t.Fatalf("RedfishPower: %v", err)
	}
	if pRes.PowerState != "On" || len(fake.PowerCalls) != 1 {
		t.Fatalf("unexpected power result: %+v calls=%v", pRes, fake.PowerCalls)
	}
	donePower, err := k.CompleteJob(ctx, jobRes.Job.ID, "power-only complete", false)
	if err != nil {
		t.Fatalf("power-only CompleteJob without hygiene should succeed: %v", err)
	}
	if donePower.State != primitives.JobStateCompleted {
		t.Fatalf("expected completed, got %s", donePower.State)
	}

	bootJob, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:            "node-pb-1",
		AllowDisruptive:     true,
		MaintenanceOverride: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.RedfishBootOverride(ctx, bootJob.Job.ID, primitives.RedfishBootOverrideRequest{Target: "floppy"}); !errors.Is(err, primitives.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid target, got %v", err)
	}
	bRes, err := k.RedfishBootOverride(ctx, bootJob.Job.ID, primitives.RedfishBootOverrideRequest{Target: "pxe"})
	if err != nil {
		t.Fatalf("RedfishBootOverride pxe: %v", err)
	}
	if bRes.Target != "Pxe" || bRes.Enabled != "Once" {
		t.Fatalf("unexpected boot override result: %+v", bRes)
	}
	if _, err := k.CompleteJob(ctx, bootJob.Job.ID, "premature after boot override", false); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked after boot override without hygiene, got %v", err)
	}
	if _, err := k.RedfishBootOverride(ctx, bootJob.Job.ID, primitives.RedfishBootOverrideRequest{Target: "none"}); err != nil {
		t.Fatalf("RedfishBootOverride clear: %v", err)
	}
	if _, err := k.VerifyBMCHygiene(ctx, bootJob.Job.ID); err != nil {
		t.Fatalf("VerifyBMCHygiene: %v", err)
	}
	if _, err := k.CompleteJob(ctx, bootJob.Job.ID, "boot override cleaned", false); err != nil {
		t.Fatalf("CompleteJob after hygiene: %v", err)
	}
}
