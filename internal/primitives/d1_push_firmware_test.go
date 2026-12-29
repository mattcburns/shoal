// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"errors"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestD1RedfishPushFirmwareGatesAndFlashLock(t *testing.T) {
	dir := directory.NewMemory()
	_, _ = dir.UpsertDevice(t.Context(), models.DeviceIdentity{ID: "pf-1", BMCIP: "http://fake", LifecycleState: models.StateActive})
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	fakeBMC := redfish.NewFake()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Blobs:     blobs,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{DeviceID: "pf-1", Intent: "fw push", AllowDisruptive: false})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	meta, err := kern.BlobPut(t.Context(), started.Job.ID, "fw.fwpkg", []byte("DUMMY-FW-PACKAGE"), false)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := kern.RedfishPushFirmware(t.Context(), started.Job.ID, primitives.RedfishPushFirmwareRequest{
		BlobID:  meta.ID,
		Targets: []string{"/redfish/v1/Systems/1"},
	}); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected Systems target blocked without allow_disruptive, got %v", err)
	}

	res, err := kern.RedfishPushFirmware(t.Context(), started.Job.ID, primitives.RedfishPushFirmwareRequest{
		BlobID:    meta.ID,
		Targets:   []string{"/redfish/v1/Managers/1"},
		ApplyTime: "Immediate",
	})
	if err != nil {
		t.Fatalf("BMC-only push failed: %v", err)
	}
	if !res.FlashLock || res.TaskURI != "/redfish/v1/TaskService/Tasks/1" || !res.Multipart {
		t.Fatalf("unexpected push result: %+v", res)
	}
	if fakeBMC.LastPushFilename != "fw.fwpkg" || fakeBMC.LastPushBytes != int64(len("DUMMY-FW-PACKAGE")) || !fakeBMC.LastPushMultipart {
		t.Fatalf("unexpected fake push recording: file=%q bytes=%d mp=%t", fakeBMC.LastPushFilename, fakeBMC.LastPushBytes, fakeBMC.LastPushMultipart)
	}
	job, _ := kern.GetJob(started.Job.ID)
	if !job.FlashLock || job.FlashTaskURI != "/redfish/v1/TaskService/Tasks/1" {
		t.Fatalf("expected flash_lock & FlashTaskURI persisted, got lock=%t uri=%q", job.FlashLock, job.FlashTaskURI)
	}
}
