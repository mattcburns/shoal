// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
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

type certFakeBMC struct {
	*redfish.Fake
}

func (c *certFakeBMC) RawRequest(_ context.Context, req redfish.RawHTTPRequest) (redfish.RawHTTPResponse, error) {
	switch {
	case req.Method == http.MethodGet && strings.HasSuffix(req.Path, "/HTTPS/Certificates"):
		return redfish.RawHTTPResponse{
			StatusCode: 200,
			BodyText:   `{"Members":[{"@odata.id":"/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1"}]}`,
		}, nil
	case req.Method == http.MethodPost && strings.Contains(req.Path, "GenerateCSR"):
		return redfish.RawHTTPResponse{
			StatusCode: 200,
			BodyText:   `{"CSRString":"-----BEGIN CERTIFICATE REQUEST-----\nMOCKCSR\n-----END CERTIFICATE REQUEST-----\n","CertificateCollection":{"@odata.id":"/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates"}}`,
		}, nil
	case req.Method == http.MethodPost && strings.Contains(req.Path, "ReplaceCertificate"):
		return redfish.RawHTTPResponse{
			StatusCode: 200,
			BodyText:   `{}`,
		}, nil
	default:
		return redfish.RawHTTPResponse{StatusCode: 404}, nil
	}
}

func makeTestCertPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "bmc-cert-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(60 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestRedfishCertPrimitivesPolicyAndNoKeyLeak(t *testing.T) {
	ctx := t.Context()
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	dir := directory.NewMemory()
	_, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "node-cert-1",
		Serial:         "SER-CERT-1",
		BMCIP:          "192.0.2.50",
		CredentialRef:  "bmc-shared",
		LifecycleState: models.StateAvailable,
		Labels:         map[string]string{"credential_compromised": "true"},
	})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-shared", secrets.Credential{Username: "root", Password: "old"})
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Blobs:     blobs,
		Directory: dir,
		Secrets:   mem,
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return &certFakeBMC{Fake: redfish.NewFake()}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	blockedJob, err := k.StartJob(ctx, primitives.StartJobInput{DeviceID: "node-cert-1", Intent: "cert inspect"})
	if err != nil {
		t.Fatal(err)
	}
	insp, err := k.RedfishCertInspect(ctx, blockedJob.Job.ID)
	if err != nil {
		t.Fatalf("RedfishCertInspect: %v", err)
	}
	if insp.RedfishCertCount != 1 {
		t.Fatalf("unexpected cert inspect: %+v", insp)
	}
	if _, err := k.RedfishCertCSR(ctx, blockedJob.Job.ID, primitives.RedfishCertCSRRequest{CommonName: "bmc.local"}); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked for CSR, got %v", err)
	}
	_, _ = k.CancelJob(ctx, blockedJob.Job.ID, "done")

	allowedJob, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "node-cert-1",
		Intent:                  "cert mutate",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	csrRes, err := k.RedfishCertCSR(ctx, allowedJob.Job.ID, primitives.RedfishCertCSRRequest{CommonName: "bmc.local"})
	if err != nil || !strings.Contains(csrRes.CSRPEM, "MOCKCSR") {
		t.Fatalf("RedfishCertCSR: res=%+v err=%v", csrRes, err)
	}
	privBlob, err := blobs.Put(ctx, blobstore.PutRequest{
		JobID:    allowedJob.Job.ID,
		Filename: "bmc.key",
		Data:     []byte("SECRET-PRIVATE-KEY-MATERIAL"),
		Secret:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	verifyFalse := false
	instRes, err := k.RedfishCertInstall(ctx, allowedJob.Job.ID, primitives.RedfishCertInstallRequest{
		CertPEM:              makeTestCertPEM(t),
		PrivateKeySecretBlob: privBlob.ID,
		VerifyTLS:            &verifyFalse,
	})
	if err != nil || instRes.Method != "replace_certificate" {
		t.Fatalf("RedfishCertInstall: res=%+v err=%v", instRes, err)
	}
	evs, err := ev.Since(ctx, eventlog.SinceFilter{JobID: allowedJob.Job.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs.Events {
		if strings.Contains(e.Summary, "SECRET-PRIVATE-KEY-MATERIAL") {
			t.Fatalf("private key leaked in event summary: %+v", e)
		}
	}
}

func TestRedfishCertInstallDefaultVerifyTLS(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	leaf := ts.Certificate()
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw}))
	sum := sha256.Sum256(leaf.Raw)
	wantFP := hex.EncodeToString(sum[:])

	ctx := t.Context()
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  ev,
		Blobs:   blobs,
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return &certFakeBMC{Fake: redfish.NewFake()}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	jobRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "node-cert-tls",
		BMCEndpoint:             ts.URL,
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	instRes, err := k.RedfishCertInstall(ctx, jobRes.Job.ID, primitives.RedfishCertInstallRequest{
		CertPEM:          certPEM,
		WaitReadyTimeout: "3s",
	})
	if err != nil {
		t.Fatalf("RedfishCertInstall: %v", err)
	}
	if !instRes.VerifiedTLS || instRes.SHA256Fingerprint != wantFP {
		t.Fatalf("expected default VerifyTLS=true to succeed with fp %s, got %+v", wantFP, instRes)
	}
}
