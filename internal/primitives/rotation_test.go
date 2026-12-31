// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/primitives"
)

type fakeRotateRevoker struct {
	mu     sync.Mutex
	cutoff time.Time
	ids    []string
}

func (f *fakeRotateRevoker) RevokeKeysBefore(_ context.Context, cutoff time.Time) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cutoff = cutoff
	return f.ids, nil
}

type rotCertFakeBMC struct {
	*redfish.Fake
}

func (f *rotCertFakeBMC) RawRequest(ctx context.Context, req redfish.RawHTTPRequest) (redfish.RawHTTPResponse, error) {
	if req.Method == http.MethodPost && strings.Contains(req.Path, "GenerateCSR") {
		return redfish.RawHTTPResponse{
			StatusCode: 200,
			BodyText:   `{"CSRString":"-----BEGIN CERTIFICATE REQUEST-----\nMOCK\n-----END CERTIFICATE REQUEST-----\n","CertificateCollection":{"@odata.id":"/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates"}}`,
		}, nil
	}
	if req.Method == http.MethodPost && strings.Contains(req.Path, "ReplaceCertificate") {
		return redfish.RawHTTPResponse{StatusCode: 200, BodyText: `{}`}, nil
	}
	if req.Method == http.MethodGet && strings.Contains(req.Path, "/HTTPS/Certificates") {
		return redfish.RawHTTPResponse{StatusCode: 200, BodyText: `{"Members":[{"@odata.id":"/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1"}]}`}, nil
	}
	return f.Fake.RawRequest(ctx, req)
}

type rotationTestEnv struct {
	k   *primitives.Kernel
	dir directory.Store
	mem *secrets.Memory
	db  *sqlite.DB
}

func closedLoopbackAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func newRotationTestEnv(t *testing.T, useSQLite bool, signerCmd string) rotationTestEnv {
	t.Helper()
	ctx := t.Context()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-shared-rack1", secrets.Credential{Username: "root", Password: "initial-shared-password"})

	addr1 := closedLoopbackAddr(t)
	addr2 := closedLoopbackAddr(t)
	addr3 := closedLoopbackAddr(t)

	dir := directory.NewMemory()
	for _, dev := range []models.DeviceIdentity{
		{ID: "dev-1", Name: "node-1", BMCIP: addr1, CredentialRef: "bmc-shared-rack1", Labels: map[string]string{"env": "prod", "rack": "r1"}},
		{ID: "dev-2", Name: "node-2", BMCIP: addr2, CredentialRef: "bmc-shared-rack1", Labels: map[string]string{"env": "prod", "rack": "r1"}},
		{ID: "dev-3", Name: "node-3", BMCIP: addr3, CredentialRef: "bmc-shared-rack1", Labels: map[string]string{"env": "prod", "rack": "r1"}},
	} {
		if _, err := dir.UpsertDevice(ctx, dev); err != nil {
			t.Fatal(err)
		}
	}

	ev := eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	t.Cleanup(func() { _ = ev.Close() })
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	var rotStore primitives.RotationStore
	var db *sqlite.DB
	if useSQLite {
		db, err = sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "shoal.db"), Kind: sqlite.KindShoal})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		rotStore, err = primitives.NewSQLiteRotationStore(db)
		if err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	offline := make(map[string]bool)
	fakes := map[string]*redfish.Fake{
		addr1: redfish.NewFake(),
		addr2: redfish.NewFake(),
		addr3: redfish.NewFake(),
	}
	setOffline := func(ip string) (*redfish.Fake, error) {
		mu.Lock()
		defer mu.Unlock()
		if ip == "" {
			return nil, nil
		}
		return fakes[ip], nil
	}
	t.Cleanup(func() {
		mu.Lock()
		clear(offline)
		mu.Unlock()
	})
	_ = offline

	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       t.TempDir(),
		Events:        ev,
		Blobs:         blobs,
		Secrets:       mem,
		Directory:     dir,
		RotationStore: rotStore,
		CertSignerCmd: signerCmd,
		APIKeyRevoker: &fakeRotateRevoker{ids: []string{"key-old-1"}},
		NewBMC: func(cfg redfish.Config) (redfish.BMC, error) {
			for ip, fk := range fakes {
				if strings.Contains(cfg.BaseURL, ip) {
					return &rotCertFakeBMC{Fake: fk}, nil
				}
			}
			return nil, errors.New("dial tcp timeout: BMC unreachable")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.StopRotations)
	_ = setOffline
	return rotationTestEnv{k: k, dir: dir, mem: mem, db: db}
}

func waitRotationTerminal(t *testing.T, k *primitives.Kernel, runID string) primitives.RotationRunSummary {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sum, err := k.GetRotationRun(t.Context(), runID)
		if err != nil {
			t.Fatal(err)
		}
		switch sum.Run.State {
		case primitives.RotationRunCompleted,
			primitives.RotationRunCompletedWithFailures,
			primitives.RotationRunFailed,
			primitives.RotationRunCancelled,
			primitives.RotationRunPaused:
			return sum
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("rotation run %s did not reach terminal state in time", runID)
	return primitives.RotationRunSummary{}
}

func TestRotationEmergencySplitOfflineDeferAndRetry(t *testing.T) {
	ctx := t.Context()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-shared", secrets.Credential{Username: "root", Password: "shared-old-password"})

	dir := directory.NewMemory()
	for _, dev := range []models.DeviceIdentity{
		{ID: "dev-1", Name: "n1", BMCIP: "10.1.0.1", CredentialRef: "bmc-shared", Labels: map[string]string{"env": "prod"}},
		{ID: "dev-2", Name: "n2", BMCIP: "10.1.0.2", CredentialRef: "bmc-shared", Labels: map[string]string{"env": "prod"}},
		{ID: "dev-3", Name: "n3", BMCIP: "10.1.0.3", CredentialRef: "bmc-shared", Labels: map[string]string{"env": "prod"}},
	} {
		if _, err := dir.UpsertDevice(ctx, dev); err != nil {
			t.Fatal(err)
		}
	}

	ev := eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	defer func() { _ = ev.Close() }()
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "shoal.db"), Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rotStore, err := primitives.NewSQLiteRotationStore(db)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	dev2Offline := true
	fakes := map[string]*redfish.Fake{
		"10.1.0.1": redfish.NewFake(),
		"10.1.0.2": redfish.NewFake(),
		"10.1.0.3": redfish.NewFake(),
	}
	revoker := &fakeRotateRevoker{ids: []string{"old-key-1"}}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       t.TempDir(),
		Events:        ev,
		Blobs:         blobs,
		Secrets:       mem,
		Directory:     dir,
		RotationStore: rotStore,
		APIKeyRevoker: revoker,
		NewBMC: func(cfg redfish.Config) (redfish.BMC, error) {
			mu.Lock()
			off := dev2Offline
			mu.Unlock()
			if off && strings.Contains(cfg.BaseURL, "10.1.0.2") {
				return nil, errors.New("dial tcp 10.1.0.2:443: i/o timeout")
			}
			for ip, fk := range fakes {
				if strings.Contains(cfg.BaseURL, ip) {
					return fk, nil
				}
			}
			return nil, errors.New("unknown bmc")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer k.StopRotations()

	dry, err := k.CreateRotationRun(ctx, primitives.CreateRotationRequest{
		Kind:     primitives.RotationKindPassword,
		Mode:     primitives.RotationModeEmergency,
		Selector: map[string]string{"env": "prod"},
		DryRun:   true,
	})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !dry.DryRun || dry.SplitPlan == nil || len(dry.SplitPlan.SharedRefGroups) != 1 || !dry.SplitPlan.SharedRefGroups[0].WillSplit {
		t.Fatalf("unexpected dry-run split plan: %+v", dry.SplitPlan)
	}

	busyJob, err := k.StartJob(ctx, primitives.StartJobInput{DeviceID: "dev-3", Intent: "hold lease"})
	if err != nil {
		t.Fatal(err)
	}

	cutoff := time.Now().UTC()
	since := cutoff.Add(-time.Hour)
	created, err := k.CreateRotationRun(ctx, primitives.CreateRotationRequest{
		Kind:                primitives.RotationKindPassword,
		Mode:                primitives.RotationModeEmergency,
		Selector:            map[string]string{"env": "prod"},
		Reason:              "incident-test",
		RevokeAPIKeysBefore: &cutoff,
		EmitRekeyReminder:   true,
		ExportAuditSince:    &since,
	})
	if err != nil {
		t.Fatalf("CreateRotationRun: %v", err)
	}
	if len(created.RevokedAPIKeyIDs) != 1 || len(created.RemediationChecklist) == 0 || created.AuditQueryPath == "" {
		t.Fatalf("expected breach containment metadata, got %+v", created)
	}

	sum := waitRotationTerminal(t, k, created.Run.ID)
	if sum.Run.State != primitives.RotationRunCompletedWithFailures {
		t.Fatalf("state=%s want completed_with_failures counts=%+v", sum.Run.State, sum.CountsByState)
	}
	if sum.CountsByState[primitives.RotationItemSucceeded] != 1 ||
		sum.CountsByState[primitives.RotationItemSkippedOffline] != 1 ||
		sum.CountsByState[primitives.RotationItemDeferredBusy] != 1 {
		t.Fatalf("unexpected counts: %+v", sum.CountsByState)
	}
	if sum.RetryableCount != 2 || sum.RetryHint == "" {
		t.Fatalf("expected retryable_count=2 and retry_hint, got %+v", sum)
	}
	if len(sum.RetiredRefs) != 1 || sum.RetiredRefs[0].ReadyToRetire || sum.RetiredRefs[0].RemainingDevices != 2 {
		t.Fatalf("unexpected retired refs: %+v", sum.RetiredRefs)
	}

	dev1, _ := dir.GetDevice(ctx, "dev-1")
	dev2, _ := dir.GetDevice(ctx, "dev-2")
	if dev1.CredentialRef != "bmc-dev-1" {
		t.Fatalf("dev-1 credential_ref=%q want bmc-dev-1", dev1.CredentialRef)
	}
	if dev2.Labels["credential_compromised"] != "true" {
		t.Fatalf("expected dev-2 tagged credential_compromised=true, got %+v", dev2.Labels)
	}

	c1, err := mem.Get(ctx, "bmc-dev-1")
	if err != nil {
		t.Fatal(err)
	}
	var countLeaks int
	if err := db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM rotation_items WHERE data_json LIKE ?`, "%"+c1.Password+"%").Scan(&countLeaks); err != nil {
		t.Fatal(err)
	}
	if countLeaks != 0 {
		t.Fatalf("secret leaked into rotation_items SQLite rows")
	}

	if _, err := k.CancelJob(ctx, busyJob.Job.ID, "lease released"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	dev2Offline = false
	mu.Unlock()

	if _, err := k.RetryRotationRun(ctx, created.Run.ID, nil); err != nil {
		t.Fatalf("RetryRotationRun: %v", err)
	}
	done := waitRotationTerminal(t, k, created.Run.ID)
	if done.Run.State != primitives.RotationRunCompleted {
		t.Fatalf("after retry state=%s counts=%+v", done.Run.State, done.CountsByState)
	}
	if len(done.RetiredRefs) != 1 || !done.RetiredRefs[0].ReadyToRetire || done.RetiredRefs[0].RemainingDevices != 0 {
		t.Fatalf("expected shared ref ready to retire, got %+v", done.RetiredRefs)
	}

	page, err := k.ListRotationRuns(ctx, primitives.RotationRunListQuery{Limit: 10})
	if err != nil || len(page.Runs) != 1 {
		t.Fatalf("ListRotationRuns: %+v err=%v", page, err)
	}
	itPage, err := k.ListRotationItems(ctx, primitives.RotationItemListQuery{RunID: created.Run.ID, Limit: 2})
	if err != nil || len(itPage.Items) != 2 || itPage.NextCursor == "" {
		t.Fatalf("ListRotationItems page 1: %+v err=%v", itPage, err)
	}
	itPage2, err := k.ListRotationItems(ctx, primitives.RotationItemListQuery{RunID: created.Run.ID, Limit: 2, Cursor: itPage.NextCursor})
	if err != nil || len(itPage2.Items) != 1 || itPage2.NextCursor != "" {
		t.Fatalf("ListRotationItems page 2: %+v err=%v", itPage2, err)
	}
	if err := k.DeleteRotationRun(ctx, created.Run.ID); err != nil {
		t.Fatalf("DeleteRotationRun: %v", err)
	}
}

func TestRotationCanaryPauseResumeCancelAndReconcileOrphans(t *testing.T) {
	ctx := t.Context()
	env := newRotationTestEnv(t, true, "")
	k, dir, mem := env.k, env.dir, env.mem

	d1, _ := dir.GetDevice(ctx, "dev-1")
	d1.BMCIP = "10.99.99.99"
	_, _ = dir.UpsertDevice(ctx, d1)

	run, err := k.CreateRotationRun(ctx, primitives.CreateRotationRequest{
		Kind:        primitives.RotationKindPassword,
		Mode:        primitives.RotationModeCanary,
		DeviceIDs:   []string{"dev-1", "dev-2"},
		CanaryCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := waitRotationTerminal(t, k, run.Run.ID)
	if sum.Run.State != primitives.RotationRunPaused {
		t.Fatalf("expected canary failure to pause run, got %s counts=%+v", sum.Run.State, sum.CountsByState)
	}
	if _, err := k.CancelRotationRun(ctx, run.Run.ID); err != nil {
		t.Fatalf("CancelRotationRun: %v", err)
	}
	if err := k.DeleteRotationRun(ctx, run.Run.ID); err != nil {
		t.Fatalf("DeleteRotationRun: %v", err)
	}

	orphanRunID := "rot-orphan-1"
	rotStore, err := primitives.NewSQLiteRotationStore(mustTempShoalDB(t))
	if err != nil {
		t.Fatal(err)
	}
	_ = rotStore
	_ = mem.Put(ctx, "bmc-dev-2.pending."+orphanRunID, secrets.Credential{Username: "root", Password: "pending-password"})
	env2 := newRotationTestEnv(t, true, "")
	k2, mem2, db2 := env2.k, env2.mem, env2.db
	rs2, _ := primitives.NewSQLiteRotationStore(db2)
	now := time.Now().UTC()
	_ = rs2.SaveRun(ctx, primitives.RotationRun{
		ID:        orphanRunID,
		Kind:      primitives.RotationKindPassword,
		Mode:      primitives.RotationModeEmergency,
		State:     primitives.RotationRunRunning,
		CreatedAt: now,
		UpdatedAt: now,
	})
	_ = rs2.SaveItem(ctx, primitives.RotationItem{
		RunID:            orphanRunID,
		DeviceID:         "dev-2",
		State:            primitives.RotationItemMutating,
		OldCredentialRef: "bmc-shared-rack1",
		NewCredentialRef: "bmc-dev-2",
		UpdatedAt:        now,
	})
	_ = mem2.Put(ctx, "bmc-dev-2.pending."+orphanRunID, secrets.Credential{Username: "root", Password: "recovered-password"})
	if n := k2.ReconcileOrphans(ctx); n < 1 {
		t.Fatalf("expected ReconcileOrphans to recover >=1 item, got %d", n)
	}
	item, err := rs2.GetItem(ctx, orphanRunID, "dev-2")
	if err != nil || item.State != primitives.RotationItemSucceeded {
		t.Fatalf("expected recovered item succeeded, got %+v err=%v", item, err)
	}
}

func mustTempShoalDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "s.db"), Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestRotationBulkCertsWithExecSigner(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(9),
		Subject:      pkix.Name{CommonName: "bulk.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(48 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))

	t.Setenv("GO_WANT_ROTATE_SIGNER", "1")
	t.Setenv("SHOAL_ROTATE_CERT_PEM", certPEM)
	cmd := fmt.Sprintf(`%q -test.run=TestHelperRotateSigner`, os.Args[0])
	env := newRotationTestEnv(t, false, cmd)
	k := env.k
	verifyTLS := false
	created, err := k.CreateRotationRun(t.Context(), primitives.CreateRotationRequest{
		Kind:          primitives.RotationKindCert,
		Mode:          primitives.RotationModeEmergency,
		DeviceIDs:     []string{"dev-1", "dev-2"},
		CertVerifyTLS: &verifyTLS,
	})
	if err != nil {
		t.Fatalf("CreateRotationRun cert: %v", err)
	}
	done := waitRotationTerminal(t, k, created.Run.ID)
	if done.Run.State != primitives.RotationRunCompleted {
		t.Fatalf("expected cert rotation completed, got %+v", done)
	}
}

func TestHelperRotateSigner(_ *testing.T) {
	if os.Getenv("GO_WANT_ROTATE_SIGNER") != "1" {
		return
	}
	_, _ = io.ReadAll(os.Stdin)
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{
		"cert_pem": os.Getenv("SHOAL_ROTATE_CERT_PEM"),
	})
	os.Exit(0)
}
