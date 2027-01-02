// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	agentcc "github.com/mattcburns/shoal/internal/agent/cc"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/security"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/cc"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
	"github.com/mattcburns/shoal/internal/primitives/trustdir"
)

func TestH4RedfishSanitizeTaskPollAndPlatformPurge(t *testing.T) {
	var eraseTaskPolls atomic.Int32
	var tpmCleared atomic.Bool
	var sbReset atomic.Bool
	var failTask atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id": "/redfish/v1/",
				"Systems":   map[string]any{"@odata.id": "/redfish/v1/Systems"},
				"Managers":  map[string]any{"@odata.id": "/redfish/v1/Managers"},
			})
		case "/redfish/v1/Systems":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1"}}})
		case "/redfish/v1/Systems/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":  "/redfish/v1/Systems/1",
				"Id":         "1",
				"SecureBoot": map[string]any{"@odata.id": "/redfish/v1/Systems/1/SecureBoot"},
			})
		case "/redfish/v1/Systems/1/Storage/1/Drives/0/Actions/Drive.SecureErase":
			eraseTaskPolls.Store(0)
			w.Header().Set("Location", "/redfish/v1/TaskService/Tasks/erase-1")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"@odata.id": "/redfish/v1/TaskService/Tasks/erase-1", "TaskState": "Running"})
		case "/redfish/v1/TaskService/Tasks/erase-1":
			n := eraseTaskPolls.Add(1)
			state := "Running"
			if n >= 2 {
				if failTask.Load() {
					state = "Exception"
				} else {
					state = "Completed"
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"@odata.id": "/redfish/v1/TaskService/Tasks/erase-1", "TaskState": state})
		case "/redfish/v1/Systems/1/TrustedModules/Actions/TrustedModule.ClearTPM":
			tpmCleared.Store(true)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"OK": true})
		case "/redfish/v1/Systems/1/SecureBoot":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":             "/redfish/v1/Systems/1/SecureBoot",
				"SecureBootEnable":      true,
				"SecureBootCurrentBoot": "Enabled",
				"Actions": map[string]any{
					"#SecureBoot.ResetKeys": map[string]any{"target": "/redfish/v1/Systems/1/SecureBoot/Actions/SecureBoot.ResetKeys"},
				},
			})
		case "/redfish/v1/Systems/1/SecureBoot/Actions/SecureBoot.ResetKeys":
			sbReset.Store(true)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"OK": true})
		case "/redfish/v1/Managers":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       t.TempDir(),
		Events:        ev,
		ReceiptSigner: security.NewDisabledSigner(),
		SanitizeStore: sanitize.NewStore(),
		AuthMode:      "basic",
		NewBMC:        redfish.NewBMC,
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:         "h4-san-node",
		BMCEndpoint:      ts.URL,
		Intent:           "h4 redfish sanitize",
		AllowDisruptive:  true,
		AllowDestructive: true,
		AllowSanitize:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	res, err := kern.RedfishSanitize(t.Context(), started.Job.ID, primitives.RedfishSanitizeRequest{
		DriveURIs:       []string{"/redfish/v1/Systems/1/Storage/1/Drives/0"},
		Level:           "purge",
		IncludePlatform: true,
		TaskPollMS:      5,
	})
	if err != nil {
		t.Fatalf("RedfishSanitize failed: %v", err)
	}
	if !res.Certificate.Passed || !res.Certificate.Platform.TPMCleared || !res.Certificate.Platform.UEFIReset || !tpmCleared.Load() || !sbReset.Load() {
		t.Fatalf("expected passing sanitize with TPM+UEFI purge, got %+v", res.Certificate)
	}

	failTask.Store(true)
	resFail, err := kern.RedfishSanitize(t.Context(), started.Job.ID, primitives.RedfishSanitizeRequest{
		DriveURIs:  []string{"/redfish/v1/Systems/1/Storage/1/Drives/0"},
		Level:      "purge",
		TaskPollMS: 5,
	})
	if err != nil {
		t.Fatalf("RedfishSanitize fail case err: %v", err)
	}
	if resFail.Certificate.Passed {
		t.Fatalf("expected Exception task to mark certificate failed, got %+v", resFail.Certificate)
	}
}

func TestH4CCConfigureWaitForConfirm(t *testing.T) {
	var biosPolls atomic.Int32
	var forceRestarted atomic.Bool
	var neverMatch atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/redfish/v1/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id": "/redfish/v1/",
				"Systems":   map[string]any{"@odata.id": "/redfish/v1/Systems"},
			})
		case r.URL.Path == "/redfish/v1/Systems":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1"}}})
		case r.URL.Path == "/redfish/v1/Systems/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id": "/redfish/v1/Systems/1",
				"Id":        "1",
				"Actions": map[string]any{
					"#ComputerSystem.Reset": map[string]any{"target": "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset"},
				},
			})
		case r.URL.Path == "/redfish/v1/Systems/1/Bios/Settings" && r.Method == http.MethodPatch:
			biosPolls.Store(0)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"OK": true})
		case r.URL.Path == "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset":
			forceRestarted.Store(true)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/redfish/v1/Systems/1/Bios" && r.Method == http.MethodGet:
			val := "Disabled"
			if !neverMatch.Load() && biosPolls.Add(1) >= 2 {
				val = "Enabled"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Attributes": map[string]any{"SevSnpSupport": val}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:  t.TempDir(),
		Events:   ev,
		AuthMode: "basic",
		NewBMC:   redfish.NewBMC,
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:        "h4-cc-cfg",
		BMCEndpoint:     ts.URL,
		Intent:          "h4 cc configure confirm",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	res, err := kern.CCConfigure(t.Context(), started.Job.ID, primitives.CCConfigureRequest{
		Technology:        "amd-sev-snp",
		Attributes:        map[string]any{"SevSnpSupport": "Enabled"},
		Reboot:            true,
		WaitForConfirm:    true,
		ConfirmTimeoutSec: 5,
		ConfirmPollMS:     5,
	})
	if err != nil {
		t.Fatalf("CCConfigure confirm failed: %v", err)
	}
	if !res.Rebooted || !forceRestarted.Load() || !res.Confirmed || res.ConfirmedAttributes["SevSnpSupport"] != "Enabled" {
		t.Fatalf("unexpected CCConfigureResult: %+v", res)
	}

	neverMatch.Store(true)
	if _, err := kern.CCConfigure(t.Context(), started.Job.ID, primitives.CCConfigureRequest{
		Technology:        "amd-sev-snp",
		Attributes:        map[string]any{"SevSnpSupport": "Enabled"},
		WaitForConfirm:    true,
		ConfirmTimeoutSec: 1,
		ConfirmPollMS:     20,
	}); !errors.Is(err, primitives.ErrTimeout) {
		t.Fatalf("expected ErrTimeout on mismatched active BIOS attrs, got %v", err)
	}
}

func TestH4InbandCCAttestFromEvidenceDir(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "H4-AMD-CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))

	vcekKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	vcekTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "H4-VCEK"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	vcekDER, err := x509.CreateCertificate(rand.Reader, vcekTmpl, caCert, &vcekKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	vcekPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: vcekDER}))

	nonce := make([]byte, 32)
	for i := range nonce {
		nonce[i] = byte(i + 3)
	}
	nonceHex := hex.EncodeToString(nonce)
	report := make([]byte, cc.SEVSNPReportSize)
	binary.LittleEndian.PutUint32(report[0x34:0x38], cc.SEVSNPSigAlgP384)
	report[0x38], report[0x39], report[0x3e], report[0x3f] = 3, 1, 8, 12
	copy(report[0x50:0x90], nonce)
	d384 := sha512.Sum384(report[:0x2a0])
	r, s, err := ecdsa.Sign(rand.Reader, vcekKey, d384[:])
	if err != nil {
		t.Fatal(err)
	}
	rb := make([]byte, 48)
	sb := make([]byte, 48)
	r.FillBytes(rb)
	s.FillBytes(sb)
	rev := func(in []byte) []byte {
		out := make([]byte, len(in))
		for i := range in {
			out[len(in)-1-i] = in[i]
		}
		return out
	}
	copy(report[0x2a0:0x2d0], rev(rb))
	copy(report[0x2e8:0x318], rev(sb))

	evDir := t.TempDir()
	sevJSON, _ := json.Marshal(map[string]any{
		"report_base64": base64.StdEncoding.EncodeToString(report),
		"vcek_pem":      vcekPEM,
	})
	if err := os.WriteFile(filepath.Join(evDir, "sev_snp.json"), sevJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	collected, err := agentcc.CollectEvidence(t.Context(), agentcc.AttestRequest{NonceHex: nonceHex, EvidenceDir: evDir})
	if err != nil || !collected.HasAny() {
		t.Fatalf("expected CollectEvidence OK, got err=%v collected=%+v", err, collected)
	}
	collectedRaw, _ := json.Marshal(collected)

	trustRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(trustRoot, "amd-sev"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trustRoot, "amd-sev", "ca.pem"), []byte(caPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trustRoot, "tcb.json"), []byte(`{"amd_min_tcb":{"boot_loader":2,"tee":1,"snp":5,"microcode":10}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tbStore, err := trustdir.Load(trustRoot)
	if err != nil {
		t.Fatal(err)
	}

	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       t.TempDir(),
		Events:        ev,
		TrustDir:      tbStore,
		AttestStore:   attest.NewStore(),
		ReceiptSigner: security.NewDisabledSigner(),
		NewBMC:        func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    "h4-cc-attest",
		BMCEndpoint: "http://fake",
		Intent:      "h4 inband cc attest",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	var bundle cc.EvidenceBundle
	if err := json.Unmarshal(collectedRaw, &bundle); err != nil {
		t.Fatal(err)
	}
	rec, _, err := kern.CCAttest(t.Context(), started.Job.ID, primitives.CCAttestRequest{
		NonceHex: nonceHex,
		Evidence: &bundle,
	})
	if err != nil || !rec.Passed {
		t.Fatalf("expected CCAttest passing receipt, got err=%v rec=%+v", err, rec)
	}
}

func TestCCAttestExternalVerifierDelegatesWithoutLocalRoots(t *testing.T) {
	pass := true
	var gotKind, gotNonce string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Kind     string `json:"kind"`
			NonceHex string `json:"nonce_hex"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotKind = req.Kind
		gotNonce = req.NonceHex
		_ = json.NewEncoder(w).Encode(attest.ExternalVerdict{Verifier: "kbs-http", Passed: pass, Detail: "delegated"})
	}))
	defer srv.Close()

	verifier, err := attest.NewVerifier(attest.VerifierOptions{Mode: "http", ExternalURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	emptyTrust, err := trustdir.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:        t.TempDir(),
		Events:         ev,
		TrustDir:       emptyTrust,
		AttestStore:    attest.NewStore(),
		AttestVerifier: verifier,
		ReceiptSigner:  security.NewDisabledSigner(),
		NewBMC:         func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    "cc-ext-delegated",
		BMCEndpoint: "http://fake",
		Intent:      "external cc attest",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	nonceHex := hex.EncodeToString(bytes.Repeat([]byte{0x24}, 32))
	bundle := cc.EvidenceBundle{
		SEVSNP: &cc.SEVSNPEvidence{},
	}
	rec, _, err := kern.CCAttest(t.Context(), started.Job.ID, primitives.CCAttestRequest{
		NonceHex: nonceHex,
		Evidence: &bundle,
	})
	if err != nil || !rec.Passed || len(rec.Checks) != 1 || rec.Checks[0].Name != "external_verifier" {
		t.Fatalf("expected delegated CCAttest pass without local roots, got err=%v rec=%+v", err, rec)
	}
	if gotKind != "cc" || gotNonce != nonceHex {
		t.Fatalf("unexpected external request kind=%q nonce=%q", gotKind, gotNonce)
	}

	pass = false
	recFail, _, err := kern.CCAttest(t.Context(), started.Job.ID, primitives.CCAttestRequest{
		NonceHex: nonceHex,
		Evidence: &bundle,
	})
	if err != nil || recFail.Passed {
		t.Fatalf("expected delegated CCAttest reject to fail, got err=%v rec=%+v", err, recFail)
	}
}
