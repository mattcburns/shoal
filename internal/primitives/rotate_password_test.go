// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"context"
	"encoding/json"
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
	"github.com/mattcburns/shoal/internal/primitives"
)

type readOnlySecrets struct {
	inner secrets.Backend
}

func (r readOnlySecrets) Get(ctx context.Context, ref string) (secrets.Credential, error) {
	return r.inner.Get(ctx, ref)
}

func (r readOnlySecrets) Put(context.Context, string, secrets.Credential) error {
	return secrets.ErrReadOnly
}

func (r readOnlySecrets) Delete(context.Context, string) error {
	return secrets.ErrReadOnly
}

func setupRotateKernel(t *testing.T, sec secrets.Backend) (*primitives.Kernel, *redfish.Fake, *eventlog.MemoryStore, *blobstore.Store) {
	t.Helper()
	fake := redfish.NewFake()
	ev := eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	dir := directory.NewMemory()
	_, err := dir.UpsertDevice(context.Background(), models.DeviceIdentity{
		ID:            "node-rot-1",
		BMCIP:         "10.0.0.50",
		CredentialRef: "bmc-node-rot-1",
	})
	if err != nil {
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
		Secrets:   sec,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fake, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return k, fake, ev, blobs
}

func TestRedfishRotatePasswordPolicyAndValidation(t *testing.T) {
	ctx := context.Background()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-node-rot-1", secrets.Credential{Username: "root", Password: "old-password"})
	k, _, _, _ := setupRotateKernel(t, mem)

	blockedJob, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID: "node-rot-1",
		Intent:   "rotate blocked",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = k.RedfishRotatePassword(ctx, blockedJob.Job.ID, primitives.RedfishRotatePasswordRequest{Generate: true})
	if !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked, got %v", err)
	}
	if _, err := k.CancelJob(ctx, blockedJob.Job.ID, "done"); err != nil {
		t.Fatal(err)
	}

	allowedJob, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "node-rot-1",
		Intent:                  "rotate allowed",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.RedfishRotatePassword(ctx, allowedJob.Job.ID, primitives.RedfishRotatePasswordRequest{}); !errors.Is(err, primitives.ErrValidation) {
		t.Fatalf("expected ErrValidation when neither source set, got %v", err)
	}
	if _, err := k.RedfishRotatePassword(ctx, allowedJob.Job.ID, primitives.RedfishRotatePasswordRequest{Generate: true, FromSecretBlob: "blob-1"}); !errors.Is(err, primitives.ErrValidation) {
		t.Fatalf("expected ErrValidation when both sources set, got %v", err)
	}
}

func TestRedfishRotatePasswordGenerateAndNoEventLeak(t *testing.T) {
	ctx := context.Background()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-node-rot-1", secrets.Credential{Username: "root", Password: "old-password"})
	k, fake, ev, _ := setupRotateKernel(t, mem)

	jobRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "node-rot-1",
		Intent:                  "rotate bmc password",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := k.RedfishRotatePassword(ctx, jobRes.Job.ID, primitives.RedfishRotatePasswordRequest{
		Generate: true,
		Length:   24,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.AccountURI != "/redfish/v1/AccountService/Accounts/1" || res.Username != "root" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.CredentialRef == "" || res.CredentialRef == "bmc-node-rot-1" {
		t.Fatalf("expected new allocated credential_ref, got %+v", res)
	}
	if res.PreviousCredentialRef != "bmc-node-rot-1" {
		t.Fatalf("expected previous_credential_ref=bmc-node-rot-1, got %+v", res)
	}
	if len(fake.AccountPassword) != 24 {
		t.Fatalf("expected generated 24-char password on fake BMC, got len=%d", len(fake.AccountPassword))
	}
	oldStored, err := mem.Get(ctx, "bmc-node-rot-1")
	if err != nil || oldStored.Password != "old-password" {
		t.Fatalf("expected old credential preserved untouched, got %+v err=%v", oldStored, err)
	}
	stored, err := mem.Get(ctx, res.CredentialRef)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Password != fake.AccountPassword {
		t.Fatal("stored secret does not match password sent to BMC")
	}

	resEvents, err := ev.Since(ctx, eventlog.SinceFilter{JobID: jobRes.Job.ID, Types: []string{"redfish.password_rotated"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resEvents.Events) != 1 {
		t.Fatalf("expected 1 redfish.password_rotated event, got %d", len(resEvents.Events))
	}
	raw, _ := json.Marshal(resEvents.Events[0])
	if strings.Contains(string(raw), stored.Password) {
		t.Fatal("rotated password leaked into event log")
	}
}

func TestRedfishRotatePasswordFromSecretBlob(t *testing.T) {
	ctx := context.Background()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-node-rot-1", secrets.Credential{Username: "root", Password: "old-password"})
	k, fake, _, blobs := setupRotateKernel(t, mem)

	jobRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "node-rot-1",
		Intent:                  "rotate from secret blob",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := blobs.Put(ctx, blobstore.PutRequest{
		JobID:    jobRes.Job.ID,
		Filename: "newpass.txt",
		Data:     []byte("Rotated-From-Blob-99!\n"),
		Secret:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := k.RedfishRotatePassword(ctx, jobRes.Job.ID, primitives.RedfishRotatePasswordRequest{
		FromSecretBlob: meta.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.AccountPassword != "Rotated-From-Blob-99!" {
		t.Fatalf("unexpected BMC password %q", fake.AccountPassword)
	}
	if res.CredentialRef == "bmc-node-rot-1" || res.PreviousCredentialRef != "bmc-node-rot-1" {
		t.Fatalf("expected new ref with previous=bmc-node-rot-1, got %+v", res)
	}
	stored, err := mem.Get(ctx, res.CredentialRef)
	if err != nil || stored.Password != "Rotated-From-Blob-99!" {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
	oldStored, err := mem.Get(ctx, "bmc-node-rot-1")
	if err != nil || oldStored.Password != "old-password" {
		t.Fatalf("expected old secret untouched, got %+v err=%v", oldStored, err)
	}
}

func TestRedfishRotatePasswordReadOnlyBackend(t *testing.T) {
	ctx := context.Background()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-node-rot-1", secrets.Credential{Username: "root", Password: "old-password"})
	k, _, _, _ := setupRotateKernel(t, readOnlySecrets{inner: mem})

	jobRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "node-rot-1",
		Intent:                  "rotate readonly",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = k.RedfishRotatePassword(ctx, jobRes.Job.ID, primitives.RedfishRotatePasswordRequest{Generate: true})
	if !errors.Is(err, secrets.ErrReadOnly) {
		t.Fatalf("expected secrets.ErrReadOnly, got %v", err)
	}
}

func TestRedfishRotatePasswordTwoPhaseSplitAndCacheInvalidate(t *testing.T) {
	ctx := context.Background()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-node-rot-1", secrets.Credential{Username: "root", Password: "old-password"})
	cached := secrets.NewCached(mem, time.Minute)
	_, _ = cached.Get(ctx, "bmc-node-rot-1")
	fake := redfish.NewFake()
	ev := eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	dir := directory.NewMemory()
	if _, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:            "node-rot-1",
		BMCIP:         "10.0.0.50",
		CredentialRef: "bmc-node-rot-1",
		Labels:        map[string]string{"credential_compromised": "true"},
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
		Secrets:   cached,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fake, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	jobRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "node-rot-1",
		Intent:                  "split shared ref",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := k.RedfishRotatePassword(ctx, jobRes.Job.ID, primitives.RedfishRotatePasswordRequest{
		Generate:         true,
		NewCredentialRef: "bmc-unique-node-rot-1",
	})
	if err != nil {
		t.Fatalf("RedfishRotatePassword split: %v", err)
	}
	if res.CredentialRef != "bmc-unique-node-rot-1" || res.PreviousCredentialRef != "bmc-node-rot-1" || !res.VerifiedLogin {
		t.Fatalf("unexpected rotate result: %+v", res)
	}
	updatedDev, err := dir.GetDevice(ctx, "node-rot-1")
	if err != nil {
		t.Fatal(err)
	}
	if updatedDev.CredentialRef != "bmc-unique-node-rot-1" {
		t.Fatalf("device credential_ref=%q want bmc-unique-node-rot-1", updatedDev.CredentialRef)
	}
	if _, stillFlagged := updatedDev.Labels["credential_compromised"]; stillFlagged {
		t.Fatalf("expected credential_compromised label cleared, got %+v", updatedDev.Labels)
	}
	if _, err := mem.Get(ctx, "bmc-unique-node-rot-1.pending."+jobRes.Job.ID); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("expected pending recovery ref deleted after commit, got %v", err)
	}
}

func TestRedfishRotatePasswordHistoryCapAndRollback(t *testing.T) {
	ctx := context.Background()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-node-rot-1", secrets.Credential{Username: "root", Password: "pw-0"})
	fake := redfish.NewFake()
	ev := eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	defer func() { _ = ev.Close() }()
	dir := directory.NewMemory()
	if _, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:            "node-rot-1",
		BMCIP:         "10.0.0.50",
		CredentialRef: "bmc-node-rot-1",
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
		Secrets:   mem,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fake, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	jobRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "node-rot-1",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := k.RedfishRotatePassword(ctx, jobRes.Job.ID, primitives.RedfishRotatePasswordRequest{
		Generate:          true,
		FromCredentialRef: "bmc-node-rot-1",
	}); !errors.Is(err, primitives.ErrValidation) {
		t.Fatalf("expected ErrValidation when multiple sources set, got %v", err)
	}

	refs := []string{"bmc-node-rot-1"}
	for range 4 {
		res, rerr := k.RedfishRotatePassword(ctx, jobRes.Job.ID, primitives.RedfishRotatePasswordRequest{Generate: true})
		if rerr != nil {
			t.Fatalf("rotate failed: %v", rerr)
		}
		refs = append(refs, res.CredentialRef)
		time.Sleep(time.Millisecond)
	}
	dev, err := dir.GetDevice(ctx, "node-rot-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.PreviousCredentials) != models.MaxPreviousCredentials {
		t.Fatalf("expected %d previous credentials, got %d (%+v)", models.MaxPreviousCredentials, len(dev.PreviousCredentials), dev.PreviousCredentials)
	}
	if dev.PreviousCredentials[0].CredentialRef != refs[3] ||
		dev.PreviousCredentials[1].CredentialRef != refs[2] ||
		dev.PreviousCredentials[2].CredentialRef != refs[1] {
		t.Fatalf("unexpected history order: got %+v want [%s %s %s]", dev.PreviousCredentials, refs[3], refs[2], refs[1])
	}

	rbRes, err := k.RedfishRotatePassword(ctx, jobRes.Job.ID, primitives.RedfishRotatePasswordRequest{
		FromCredentialRef: refs[3],
	})
	if err != nil {
		t.Fatalf("rollback rotation failed: %v", err)
	}
	prevCred, _ := mem.Get(ctx, refs[3])
	if fake.AccountPassword != prevCred.Password {
		t.Fatalf("expected BMC password rolled back to %q, got %q", prevCred.Password, fake.AccountPassword)
	}
	if rbRes.CredentialRef != refs[3] || rbRes.PreviousCredentialRef != refs[4] {
		t.Fatalf("unexpected rollback result: %+v", rbRes)
	}
	dev, err = dir.GetDevice(ctx, "node-rot-1")
	if err != nil {
		t.Fatal(err)
	}
	if dev.CredentialRef != refs[3] || dev.PreviousCredentials[0].CredentialRef != refs[4] {
		t.Fatalf("unexpected device state after rollback: %+v", dev)
	}
}
