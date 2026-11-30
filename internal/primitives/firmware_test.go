// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

func TestPowerCycleFallbackRespectsFlashLock(t *testing.T) {
	ctx := context.Background()
	fake := redfish.NewFake()
	fake.RejectPowerCycle = true
	fake.Systems[0].PowerState = "On"
	ev := eventlog.NewMemoryStore(64)
	kern, err := NewKernel(KernelOptions{
		Events:          ev,
		Blobs:           mustBlobs(t),
		NewBMC:          func(redfish.Config) (redfish.BMC, error) { return fake, nil },
		PowerCycleDrain: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	start, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:        "node-1",
		BMCEndpoint:     "https://bmc",
		Intent:          "cold cycle",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := kern.RedfishRequest(ctx, start.Job.ID, redfish.RawHTTPRequest{
		Method: "POST",
		Path:   "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		Body:   []byte(`{"ResetType":"PowerCycle"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(fake.PowerCalls, ",") != "PowerCycle,ForceOff,On" {
		t.Fatalf("power calls %v", fake.PowerCalls)
	}
	if !strings.EqualFold(fake.Systems[0].PowerState, "On") {
		t.Fatalf("power state %s", fake.Systems[0].PowerState)
	}

	if _, _, err := kern.RedfishRequest(ctx, start.Job.ID, redfish.RawHTTPRequest{
		Method: "POST",
		Path:   "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
		Body:   []byte(`{"ImageURI":"http://shoal/fw.bin"}`),
	}); err != nil {
		t.Fatal(err)
	}
	fake.PowerCalls = nil
	if _, _, err := kern.RedfishRequest(ctx, start.Job.ID, redfish.RawHTTPRequest{
		Method: "POST",
		Path:   "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		Body:   []byte(`{"ResetType":"PowerCycle"}`),
	}); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("flash_lock: %v", err)
	}
	if len(fake.PowerCalls) != 0 {
		t.Fatalf("flash_lock issued resets %v", fake.PowerCalls)
	}
}

func TestPushFirmwareEngagesFlashLock(t *testing.T) {
	ctx := context.Background()
	fake := redfish.NewFake()
	blobs := mustBlobs(t)
	kern, err := NewKernel(KernelOptions{
		Events: eventlog.NewMemoryStore(64),
		Blobs:  blobs,
		NewBMC: func(redfish.Config) (redfish.BMC, error) { return fake, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	start, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:        "node-2",
		BMCEndpoint:     "https://bmc",
		Intent:          "push firmware",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := kern.BlobPut(ctx, start.Job.ID, "fw.bin", []byte("FIRMWARE-BYTES"), false)
	if err != nil {
		t.Fatal(err)
	}
	res, err := kern.PushFirmware(ctx, start.Job.ID, meta.ID, []string{
		"/redfish/v1/UpdateService/FirmwareInventory/BMC",
		"http://nope",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.TaskURI != "/redfish/v1/TaskService/Tasks/1" {
		t.Fatalf("task %s", res.TaskURI)
	}
	if string(fake.PushedData) != "FIRMWARE-BYTES" || fake.PushedName != "fw.bin" {
		t.Fatal("pushed payload mismatch")
	}
	if len(fake.PushedTargets) != 1 || fake.PushedTargets[0] != "/redfish/v1/UpdateService/FirmwareInventory/BMC" {
		t.Fatalf("targets %v", fake.PushedTargets)
	}
	job, err := kern.GetJob(start.Job.ID)
	if err != nil || !job.FlashLock {
		t.Fatalf("flash_lock %+v %v", job.FlashLock, err)
	}
	if _, _, err := kern.RedfishRequest(ctx, start.Job.ID, redfish.RawHTTPRequest{
		Method: "POST",
		Path:   "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		Body:   []byte(`{"ResetType":"ForceOff"}`),
	}); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected flash_lock block, got %v", err)
	}
}

func TestRotatePasswordCommitAndRollback(t *testing.T) {
	ctx := context.Background()
	const oldPass = "old-pass-7f3a"
	const newPass = "new-pass-9c2e"
	sec := &recordingSecrets{Backend: secrets.NewMemory()}
	if err := sec.Put(ctx, "bmc-SN1", secrets.Credential{Username: "root", Password: oldPass}); err != nil {
		t.Fatal(err)
	}
	dir := directory.NewMemory()
	devID, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		Serial: "SN1", Name: "n1", CredentialRef: "bmc-SN1", BMCIP: "10.0.0.8",
		LifecycleState: models.StateManageable,
	})
	if err != nil {
		t.Fatal(err)
	}
	fake := redfish.NewFake()
	kern, err := NewKernel(KernelOptions{
		Events:    eventlog.NewMemoryStore(64),
		Blobs:     mustBlobs(t),
		Secrets:   sec,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fake, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := kern.StartJob(ctx, StartJobInput{
		DeviceID: devID, BMCEndpoint: "https://bmc", Intent: "no mutation",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kern.RotatePassword(ctx, blocked.Job.ID, RotatePasswordInput{Generate: true}); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("policy: %v", err)
	}
	if fake.AccountCalls != 0 {
		t.Fatalf("bmc called without allow_credential_mutation")
	}
	if _, err := kern.CancelJob(ctx, blocked.Job.ID, "done"); err != nil {
		t.Fatal(err)
	}

	start, err := kern.StartJob(ctx, StartJobInput{
		DeviceID: devID, BMCEndpoint: "https://bmc", Intent: "rotate",
		AllowDisruptive: true, AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := kern.BlobPut(ctx, start.Job.ID, "pw.txt", []byte(newPass), true)
	if err != nil {
		t.Fatal(err)
	}
	res, err := kern.RotatePassword(ctx, start.Job.ID, RotatePasswordInput{FromSecret: meta.ID, AccountID: "3"})
	if err != nil {
		t.Fatal(err)
	}
	if fake.AccountPass != newPass || fake.AccountUser != "root" || fake.AccountID != "3" {
		t.Fatal("bmc account does not match the stored credential")
	}
	got, err := sec.Get(ctx, res.CredentialRef)
	if err != nil || got.Password != newPass || got.Username != "root" {
		t.Fatal("pending credential mismatch")
	}
	if _, err := sec.Get(ctx, "bmc-SN1"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal("old credential ref remains")
	}
	dev, err := dir.GetDevice(ctx, devID)
	if err != nil || dev.CredentialRef != res.CredentialRef {
		t.Fatal("device credential_ref was not committed")
	}
	job, err := kern.GetJob(start.Job.ID)
	if err != nil || job.CredentialRef != res.CredentialRef {
		t.Fatal("job credential_ref was not committed")
	}
	if strings.Contains(res.CredentialRef, newPass) {
		t.Fatal("credential ref contains the password")
	}

	fake.FailAccount = true
	_, err = kern.RotatePassword(ctx, start.Job.ID, RotatePasswordInput{Generate: true})
	if err == nil {
		t.Fatal("expected BMC failure")
	}
	if strings.Contains(err.Error(), newPass) {
		t.Fatal("error contains the password")
	}
	live, err := sec.Get(ctx, res.CredentialRef)
	if err != nil || live.Password != newPass {
		t.Fatal("failure removed the live credential")
	}
	if fake.AccountPass != newPass {
		t.Fatal("BMC password changed after a failed update")
	}
	if len(sec.deleted) == 0 || !strings.HasPrefix(sec.deleted[len(sec.deleted)-1], "pend-") {
		t.Fatalf("pending ref was not deleted, deleted=%v", sec.deleted)
	}
	if _, err := sec.Get(ctx, sec.deleted[len(sec.deleted)-1]); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal("deleted pending ref is still readable")
	}
}

func mustBlobs(t *testing.T) *blobstore.Store {
	t.Helper()
	s, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type recordingSecrets struct {
	secrets.Backend
	deleted []string
}

func (r *recordingSecrets) Delete(ctx context.Context, ref string) error {
	r.deleted = append(r.deleted, ref)
	return r.Backend.Delete(ctx, ref)
}
