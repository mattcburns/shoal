// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

type bmcScript struct {
	mu     sync.Mutex
	fail   bool
	users  []string
	passes []string
	fake   *redfish.Fake
}

func (b *bmcScript) open(cfg redfish.Config) (redfish.BMC, error) {
	b.mu.Lock()
	b.users = append(b.users, cfg.Username)
	b.passes = append(b.passes, cfg.Password)
	fail := b.fail
	fake := b.fake
	b.mu.Unlock()
	if fail {
		return nil, errors.New("bmc unreachable")
	}
	return fake, nil
}

func (b *bmcScript) setFail(fail bool) {
	b.mu.Lock()
	b.fail = fail
	b.mu.Unlock()
}

func (b *bmcScript) resetSeen() {
	b.mu.Lock()
	b.users = nil
	b.passes = nil
	b.mu.Unlock()
}

func (b *bmcScript) sawPassword(pw string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.passes {
		if p == pw {
			return true
		}
	}
	return false
}

type countingSecrets struct {
	mu    sync.Mutex
	calls int
}

func (c *countingSecrets) note() {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
}

func (c *countingSecrets) Calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *countingSecrets) Put(context.Context, string, secrets.Credential) error {
	c.note()
	return nil
}

func (c *countingSecrets) Get(context.Context, string) (secrets.Credential, error) {
	c.note()
	return secrets.Credential{}, secrets.ErrNotFound
}

func (c *countingSecrets) Delete(context.Context, string) error {
	c.note()
	return nil
}

type readOnlySecrets struct{}

func (readOnlySecrets) Put(context.Context, string, secrets.Credential) error {
	return secrets.ErrNotImplemented
}

func (readOnlySecrets) Get(context.Context, string) (secrets.Credential, error) {
	return secrets.Credential{}, secrets.ErrNotFound
}

func (readOnlySecrets) Delete(context.Context, string) error {
	return secrets.ErrNotImplemented
}

// notFoundDeleter removes the ref, then returns ErrNotFound.
type notFoundDeleter struct {
	inner   secrets.Backend
	deletes int
}

func (n *notFoundDeleter) Put(ctx context.Context, ref string, cred secrets.Credential) error {
	return n.inner.Put(ctx, ref, cred)
}

func (n *notFoundDeleter) Get(ctx context.Context, ref string) (secrets.Credential, error) {
	return n.inner.Get(ctx, ref)
}

func (n *notFoundDeleter) Delete(ctx context.Context, ref string) error {
	n.deletes++
	if err := n.inner.Delete(ctx, ref); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return err
	}
	return secrets.ErrNotFound
}

func newLifeKernel(t *testing.T, jobsDir string, dir directory.Store, sec secrets.Backend, newBMC redfish.Factory, user, pass string) *Kernel {
	t.Helper()
	if jobsDir == "" {
		jobsDir = t.TempDir()
	}
	if newBMC == nil {
		fake := redfish.NewFake()
		newBMC = func(redfish.Config) (redfish.BMC, error) { return fake, nil }
	}
	k, err := NewKernel(KernelOptions{
		JobsDir:            jobsDir,
		Events:             eventlog.NewMemoryStore(256),
		Blobs:              mustBlobStore(t),
		Directory:          dir,
		Secrets:            sec,
		NewBMC:             newBMC,
		DefaultBMCUsername: user,
		DefaultBMCPassword: pass,
	})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func putLifeDevice(t *testing.T, dir directory.Store, id, credRef string) {
	t.Helper()
	_, err := dir.UpsertDevice(context.Background(), models.DeviceIdentity{
		ID:             id,
		BMCIP:          "http://bmc-" + id,
		LifecycleState: models.StateAvailable,
		CredentialRef:  credRef,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func startInline(t *testing.T, k *Kernel, deviceID, user, pw string) StartJobResult {
	t.Helper()
	res, err := k.StartJob(context.Background(), StartJobInput{
		DeviceID:    deviceID,
		Intent:      "provision",
		BMCUsername: user,
		BMCPassword: pw,
	})
	if err != nil {
		if strings.Contains(err.Error(), pw) {
			t.Fatal("start failed and the error contains secret material")
		}
		t.Fatal(err)
	}
	if res.Job.CredentialRef != "agcred-"+res.Job.ID {
		t.Fatalf("credential ref %q", res.Job.CredentialRef)
	}
	return res
}

func credExists(t *testing.T, sec secrets.Backend, ref string) bool {
	t.Helper()
	_, err := sec.Get(context.Background(), ref)
	if err == nil {
		return true
	}
	if errors.Is(err, secrets.ErrNotFound) {
		return false
	}
	t.Fatalf("get credential: %v", err)
	return false
}

func assertNoSecretMaterial(t *testing.T, k *Kernel, secret string) {
	t.Helper()
	if secret == "" {
		t.Fatal("empty secret sentinel")
	}
	for _, j := range k.ListJobs("") {
		raw, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) {
			t.Fatal("job snapshot contains secret material")
		}
	}
	if k.jobsDir != "" {
		ents, err := os.ReadDir(k.jobsDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, ent := range ents {
			raw, err := os.ReadFile(filepath.Join(k.jobsDir, ent.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), secret) {
				t.Fatal("job file contains secret material")
			}
		}
	}
	res, err := k.events.Since(context.Background(), eventlog.SinceFilter{Limit: eventlog.MaxQueryLimit})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(res.Events)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("event log contains secret material")
	}
}

func TestInlineCredentialDeletedOnComplete(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-complete-lifecycle-sentinel"
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-complete", "")
	sec := secrets.NewMemory()
	k := newLifeKernel(t, "", dir, sec, nil, "", "")
	res := startInline(t, k, "node-complete", "root", pw)
	ref := res.Job.CredentialRef
	if !credExists(t, sec, ref) {
		t.Fatal("inline credential was not stored")
	}

	hyg, err := k.VerifyBMCHygiene(ctx, res.Job.ID)
	if err != nil || !hyg.Passed {
		t.Fatalf("hygiene passed=%v err=%v", hyg.Passed, err)
	}
	if _, err := k.CompleteJob(ctx, res.Job.ID, "provisioned", false); err != nil {
		t.Fatal(err)
	}
	if credExists(t, sec, ref) {
		t.Fatal("inline credential still present after complete")
	}
	assertNoSecretMaterial(t, k, pw)
}

func TestInlineCredentialDeleteNotFoundIsSuccess(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-missing-delete-lifecycle-sentinel"
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-missing", "")
	inner := secrets.NewMemory()
	sec := &notFoundDeleter{inner: inner}
	k := newLifeKernel(t, "", dir, sec, nil, "", "")
	res := startInline(t, k, "node-missing", "root", pw)

	hyg, err := k.VerifyBMCHygiene(ctx, res.Job.ID)
	if err != nil || !hyg.Passed {
		t.Fatalf("hygiene passed=%v err=%v", hyg.Passed, err)
	}
	if _, err := k.CompleteJob(ctx, res.Job.ID, "provisioned", false); err != nil {
		if strings.Contains(err.Error(), pw) {
			t.Fatal("complete failed and the error contains secret material")
		}
		t.Fatal(err)
	}
	if sec.deletes != 1 {
		t.Fatalf("deletes=%d, want 1", sec.deletes)
	}
	if credExists(t, inner, res.Job.CredentialRef) {
		t.Fatal("inline credential still present after complete")
	}
	assertNoSecretMaterial(t, k, pw)
}

func TestInlineCredentialDeletedOnCancel(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-cancel-lifecycle-sentinel"
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-cancel", "")
	sec := secrets.NewMemory()
	k := newLifeKernel(t, "", dir, sec, nil, "", "")
	res := startInline(t, k, "node-cancel", "root", pw)
	ref := res.Job.CredentialRef

	if _, err := k.CancelJob(ctx, res.Job.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if credExists(t, sec, ref) {
		t.Fatal("inline credential still present after cancel")
	}
	assertNoSecretMaterial(t, k, pw)
}

func TestInlineCredentialKeptWhenCancelSkipsFlash(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-flash-cancel-lifecycle-sentinel"
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-flash", "")
	sec := secrets.NewMemory()
	k := newLifeKernel(t, "", dir, sec, nil, "", "")
	res := startInline(t, k, "node-flash", "root", pw)
	ref := res.Job.CredentialRef

	k.mu.Lock()
	k.jobs[res.Job.ID].FlashLock = true
	k.jobs[res.Job.ID].FlashTaskURI = "/redfish/v1/TaskService/Tasks/1"
	_ = k.persistJobLocked(k.jobs[res.Job.ID])
	k.mu.Unlock()

	if _, err := k.CancelJob(ctx, res.Job.ID, "stop during flash"); err != nil {
		t.Fatal(err)
	}
	dev, err := dir.GetDevice(ctx, "node-flash")
	if err != nil {
		t.Fatal(err)
	}
	if dev.CleanupPending {
		t.Fatal("flash cancel set cleanup_pending")
	}
	if !credExists(t, sec, ref) {
		t.Fatal("inline credential deleted while flash_lock skipped cleanup")
	}
	assertNoSecretMaterial(t, k, pw)
}

func TestInlineCredentialKeptUntilSweeper(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-sweeper-lifecycle-sentinel"
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-sweep", "")
	sec := secrets.NewMemory()
	script := &bmcScript{fake: redfish.NewFake(), fail: true}
	k := newLifeKernel(t, "", dir, sec, script.open, "", "")
	res := startInline(t, k, "node-sweep", "root", pw)
	ref := res.Job.CredentialRef

	if _, err := k.CancelJob(ctx, res.Job.ID, "bmc down"); err != nil {
		t.Fatal(err)
	}
	dev, err := dir.GetDevice(ctx, "node-sweep")
	if err != nil {
		t.Fatal(err)
	}
	if !dev.CleanupPending {
		t.Fatal("expected cleanup_pending after cancel could not reach the BMC")
	}
	if !credExists(t, sec, ref) {
		t.Fatal("inline credential deleted while cleanup_pending")
	}

	script.setFail(false)
	if cleared := k.SweepPendingCleanups(ctx); cleared != 1 {
		t.Fatalf("cleared=%d, want 1", cleared)
	}
	dev, err = dir.GetDevice(ctx, "node-sweep")
	if err != nil {
		t.Fatal(err)
	}
	if dev.CleanupPending {
		t.Fatal("expected cleanup_pending to clear")
	}
	if credExists(t, sec, ref) {
		t.Fatal("sweeper left the inline credential")
	}
	assertNoSecretMaterial(t, k, pw)
}

func TestInlineCredentialDeletedAtEndOfReconcile(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-reconcile-lifecycle-sentinel"
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-rec", "")
	sec := secrets.NewMemory()
	jobsDir := t.TempDir()
	script := &bmcScript{fake: redfish.NewFake()}
	k1 := newLifeKernel(t, jobsDir, dir, sec, script.open, "", "")
	res := startInline(t, k1, "node-rec", "root", pw)
	ref := res.Job.CredentialRef

	script.resetSeen()
	k2 := newLifeKernel(t, jobsDir, dir, sec, script.open, "", "")
	if n := k2.ReconcileOrphans(ctx); n != 1 {
		t.Fatalf("reconciled=%d, want 1", n)
	}
	if !script.sawPassword(pw) {
		t.Fatal("reconcile cleanup did not resolve the inline credential")
	}
	if credExists(t, sec, ref) {
		t.Fatal("inline credential still present after reconcile")
	}
	assertNoSecretMaterial(t, k2, pw)
}

func TestInlineCredentialKeptWhenReconcileCleanupFails(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-reconcile-pending-lifecycle-sentinel"
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-rec-down", "")
	sec := secrets.NewMemory()
	jobsDir := t.TempDir()
	script := &bmcScript{fake: redfish.NewFake(), fail: true}
	k1 := newLifeKernel(t, jobsDir, dir, sec, script.open, "", "")
	res := startInline(t, k1, "node-rec-down", "root", pw)
	ref := res.Job.CredentialRef

	k2 := newLifeKernel(t, jobsDir, dir, sec, script.open, "", "")
	if n := k2.ReconcileOrphans(ctx); n != 1 {
		t.Fatalf("reconciled=%d, want 1", n)
	}
	dev, err := dir.GetDevice(ctx, "node-rec-down")
	if err != nil {
		t.Fatal(err)
	}
	if !dev.CleanupPending {
		t.Fatal("expected cleanup_pending when reconcile could not reach the BMC")
	}
	if !credExists(t, sec, ref) {
		t.Fatal("inline credential deleted while cleanup_pending")
	}
	assertNoSecretMaterial(t, k2, pw)
}

func TestDirectoryCredentialRefNotDeleted(t *testing.T) {
	ctx := context.Background()
	const (
		ref = "bmc-node-dir"
		pw  = "pw-directory-lifecycle-sentinel"
	)
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-dir", ref)
	sec := secrets.NewMemory()
	if err := sec.Put(ctx, ref, secrets.Credential{Username: "root", Password: pw}); err != nil {
		t.Fatal(err)
	}
	k := newLifeKernel(t, "", dir, sec, nil, "", "")
	res, err := k.StartJob(ctx, StartJobInput{DeviceID: "node-dir", Intent: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Job.CredentialRef != ref {
		t.Fatalf("credential ref %q", res.Job.CredentialRef)
	}
	if _, err := k.CancelJob(ctx, res.Job.ID, "done"); err != nil {
		t.Fatal(err)
	}
	got, err := sec.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "root" || got.Password != pw {
		t.Fatal("directory credential changed")
	}
	assertNoSecretMaterial(t, k, pw)
}

func TestReadOnlyBackendRejectsInlineCredentials(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-readonly-lifecycle-sentinel"
	k := newLifeKernel(t, "", nil, readOnlySecrets{}, nil, "", "")
	_, err := k.StartJob(ctx, StartJobInput{
		DeviceID:    "node-ro",
		BMCEndpoint: "http://bmc-ro",
		Intent:      "provision",
		BMCUsername: "root",
		BMCPassword: pw,
	})
	if err == nil || !errors.Is(err, ErrValidation) {
		t.Fatal("expected a validation error")
	}
	if !strings.Contains(err.Error(), "register the credential externally") {
		t.Fatal("expected the operator to be told to register the credential externally")
	}
	if strings.Contains(err.Error(), pw) || strings.Contains(err.Error(), "root") {
		t.Fatal("validation error contains secret material")
	}
	if jobs := k.ListJobs(""); len(jobs) != 0 {
		t.Fatalf("stored %d jobs", len(jobs))
	}
}

func TestDefaultCredentialsDoNotTouchBackend(t *testing.T) {
	ctx := context.Background()
	const (
		user = "default-bmc-user"
		pw   = "pw-default-lifecycle-sentinel"
	)
	counter := &countingSecrets{}
	script := &bmcScript{fake: redfish.NewFake()}
	k := newLifeKernel(t, "", nil, counter, script.open, user, pw)
	res, err := k.StartJob(ctx, StartJobInput{
		DeviceID:    "node-def",
		BMCEndpoint: "http://bmc-def",
		Intent:      "inspect",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Job.CredentialRef != "" {
		t.Fatalf("credential ref %q", res.Job.CredentialRef)
	}
	if _, err := k.CancelJob(ctx, res.Job.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if n := counter.Calls(); n != 0 {
		t.Fatalf("secrets backend calls = %d, want 0", n)
	}
	script.mu.Lock()
	defer script.mu.Unlock()
	if len(script.passes) == 0 {
		t.Fatal("BMC was not opened")
	}
	for i, p := range script.passes {
		if p != pw || script.users[i] != user {
			t.Fatal("BMC open did not use the configured default credential")
		}
	}
	assertNoSecretMaterial(t, k, pw)
}

// hookSecrets records Put refs and can run a callback after a successful Put.
// The callback runs without the recorder lock held.
type hookSecrets struct {
	inner secrets.Backend
	mu    sync.Mutex
	puts  []string
	hook  func()
}

func (h *hookSecrets) Put(ctx context.Context, ref string, cred secrets.Credential) error {
	if err := h.inner.Put(ctx, ref, cred); err != nil {
		return err
	}
	h.mu.Lock()
	h.puts = append(h.puts, ref)
	hook := h.hook
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (h *hookSecrets) Get(ctx context.Context, ref string) (secrets.Credential, error) {
	return h.inner.Get(ctx, ref)
}

func (h *hookSecrets) Delete(ctx context.Context, ref string) error {
	return h.inner.Delete(ctx, ref)
}

func (h *hookSecrets) putRefs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.puts))
	copy(out, h.puts)
	return out
}

func TestInlineCredentialNotWrittenOnRejectedStart(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-rejected-start-sentinel"
	sec := &hookSecrets{inner: secrets.NewMemory()}
	k := newLifeKernel(t, "", nil, sec, nil, "", "")

	k.SetDraining(true)
	_, err := k.StartJob(ctx, StartJobInput{
		DeviceID:    "node-drain",
		BMCEndpoint: "http://bmc-drain",
		Intent:      "blocked",
		BMCUsername: "root",
		BMCPassword: pw,
	})
	if !errors.Is(err, ErrDraining) {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), pw) {
		t.Fatal("drain error contains the password")
	}

	k.SetDraining(false)
	first, err := k.StartJob(ctx, StartJobInput{
		DeviceID:       "node-idem",
		BMCEndpoint:    "http://bmc-idem",
		Intent:         "provision",
		BMCUsername:    "root",
		BMCPassword:    pw,
		IdempotencyKey: "idem-inline-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := k.StartJob(ctx, StartJobInput{
		DeviceID:       "node-idem",
		BMCEndpoint:    "http://bmc-idem",
		Intent:         "provision",
		BMCUsername:    "root",
		BMCPassword:    pw,
		IdempotencyKey: "idem-inline-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Job.ID != first.Job.ID {
		t.Fatalf("idempotent id %q", second.Job.ID)
	}
	if !credExists(t, sec, first.Job.CredentialRef) {
		t.Fatal("kept job lost its inline credential")
	}

	_, err = k.StartJob(ctx, StartJobInput{
		DeviceID:    "node-idem",
		BMCEndpoint: "http://bmc-idem",
		Intent:      "competing",
		BMCUsername: "root",
		BMCPassword: pw,
	})
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), pw) {
		t.Fatal("lease error contains the password")
	}

	puts := sec.putRefs()
	if len(puts) != 1 || puts[0] != first.Job.CredentialRef {
		t.Fatalf("puts %q", puts)
	}
	assertNoSecretMaterial(t, k, pw)
}

func TestInlineCredentialDiscardedWhenLeaseAppearsDuringPut(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-put-race-sentinel"
	sec := &hookSecrets{inner: secrets.NewMemory()}
	var k *Kernel
	sec.hook = func() {
		sec.hook = nil
		if _, err := k.StartJob(ctx, StartJobInput{
			DeviceID:    "node-race",
			BMCEndpoint: "http://bmc-race",
			Intent:      "winner",
		}); err != nil {
			t.Errorf("competing start: %v", err)
		}
	}
	k = newLifeKernel(t, "", nil, sec, nil, "", "")
	_, err := k.StartJob(ctx, StartJobInput{
		DeviceID:    "node-race",
		BMCEndpoint: "http://bmc-race",
		Intent:      "loser",
		BMCUsername: "root",
		BMCPassword: pw,
	})
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), pw) {
		t.Fatal("lease error contains the password")
	}
	puts := sec.putRefs()
	if len(puts) != 1 {
		t.Fatalf("puts %q", puts)
	}
	if credExists(t, sec, puts[0]) {
		t.Fatal("unpublished inline credential was kept")
	}
	jobs := k.ListJobs("node-race")
	if len(jobs) != 1 || jobs[0].CredentialRef != "" || jobs[0].Intent != "winner" {
		t.Fatalf("jobs %+v", jobs)
	}
	assertNoSecretMaterial(t, k, pw)
}

func TestDefaultCredentialsReachRedfishSOLWithoutBackend(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-default-sol-sentinel"
	dir := directory.NewMemory()
	putLifeDevice(t, dir, "node-sol-def", "")
	sec := &countingSecrets{}
	fake := redfish.NewFake()
	fake.SOLStream = redfish.NewFakeSOLLines(redfish.SOLConnectSSH, "login:")
	bmc := &bmcScript{fake: fake}
	k := newLifeKernel(t, "", dir, sec, bmc.open, "root", pw)

	res, err := k.StartJob(ctx, StartJobInput{
		DeviceID: "node-sol-def",
		Intent:   "attach console with default creds",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = k.CancelJob(ctx, res.Job.ID, "done") }()

	bmc.resetSeen()
	callsBefore := sec.Calls()
	if _, err := k.ConsoleRead(ctx, res.Job.ID, 0, 10, ""); err != nil {
		t.Fatalf("ConsoleRead: %v", err)
	}
	if !bmc.sawPassword(pw) {
		t.Fatal("Redfish SOL did not receive default BMC password")
	}
	if sec.Calls() != callsBefore {
		t.Fatalf("ConsoleRead called secrets backend %d times, want 0", sec.Calls()-callsBefore)
	}
	assertNoSecretMaterial(t, k, pw)
}
