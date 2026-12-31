// SPDX-License-Identifier: AGPL-3.0-or-later

package doctor

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/security"
	"github.com/mattcburns/shoal/internal/primitives"
)

func writeTempCertWithCurve(t *testing.T, curve elliptic.Curve, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "shoal-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "cert.pem")
	var out strings.Builder
	if err := pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(out.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func findCheck(t *testing.T, r Report, id string) CheckResult {
	t.Helper()
	for _, c := range r.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("check %q not found in report", id)
	return CheckResult{}
}

func TestDoctorLocalConfigAndCertExpiry(t *testing.T) {
	dir := t.TempDir()
	warnCert := writeTempCertWithCurve(t, elliptic.P384(), time.Now().Add(15*24*time.Hour))
	t.Setenv("SHOAL_DATA_DIR", dir)
	t.Setenv("SHOAL_STORAGE_PROFILE", "standard")
	t.Setenv("SHOAL_TELEMETRY_STORE", "memory")
	t.Setenv("SHOAL_ISO_BASE_URL", "http://127.0.0.1:8088/iso")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.TLSCertFile = warnCert
	cfg.TLSKeyFile = warnCert

	rep := Run(t.Context(), Options{
		Mode:    "local",
		Version: "test",
		Config:  cfg,
	})
	if c := findCheck(t, rep, "iso_base_url"); c.Status != StatusWarn {
		t.Fatalf("iso_base_url status=%s want warn", c.Status)
	}
	if c := findCheck(t, rep, "server_tls_cert"); c.Status != StatusWarn {
		t.Fatalf("server_tls_cert status=%s want warn", c.Status)
	}
	if c := findCheck(t, rep, "crypto_policy"); c.Status != StatusPass {
		t.Fatalf("crypto_policy status=%s want pass", c.Status)
	}
	if c := findCheck(t, rep, "drain_state"); c.Status != StatusSkip {
		t.Fatalf("drain_state status=%s want skip in local mode", c.Status)
	}
	if rep.Status != StatusWarn {
		t.Fatalf("overall status=%s want warn (checks=%+v)", rep.Status, rep.Checks)
	}
}

func TestDoctorCryptoHygieneChecks(t *testing.T) {
	tmp := t.TempDir()

	p256Cert := writeTempCertWithCurve(t, elliptic.P256(), time.Now().Add(180*24*time.Hour))
	p384Cert := writeTempCertWithCurve(t, elliptic.P384(), time.Now().Add(180*24*time.Hour))

	mldsaPriv, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	mldsaTpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "shoal-mldsa"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(180 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	mldsaDER, err := x509.CreateCertificate(rand.Reader, mldsaTpl, mldsaTpl, mldsaPriv.PublicKey(), mldsaPriv)
	if err != nil {
		t.Fatal(err)
	}
	mldsaCert := filepath.Join(tmp, "mldsa-cert.pem")
	if err := os.WriteFile(mldsaCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: mldsaDER}), 0o600); err != nil {
		t.Fatal(err)
	}

	privPEM, _, _, err := security.GenerateSigningKeyPEM("ml-dsa-87")
	if err != nil {
		t.Fatal(err)
	}
	goodKey := filepath.Join(tmp, "mldsa-sign.pem")
	if err := os.WriteFile(goodKey, privPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edDER, err := x509.MarshalPKCS8PrivateKey(edPriv)
	if err != nil {
		t.Fatal(err)
	}
	badKey := filepath.Join(tmp, "ed-sign.pem")
	if err := os.WriteFile(badKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: edDER}), 0o600); err != nil {
		t.Fatal(err)
	}

	rep := Run(t.Context(), Options{
		Mode:       "local",
		Categories: []string{"security"},
		Config: config.Config{
			StorageProfile:        "standard",
			TLSPQCMode:            "cnsa2",
			BMCTLSPQCMode:         "strict_pq",
			TLSCertFile:           p256Cert,
			TLSKeyFile:            p256Cert,
			ReceiptSigningKeyFile: goodKey,
		},
	})
	if c := findCheck(t, rep, "server_tls_cert"); c.Status != StatusWarn {
		t.Fatalf("P-256 cert expected warn, got %s (%s)", c.Status, c.Summary)
	}
	if c := findCheck(t, rep, "receipt_signing_key"); c.Status != StatusPass {
		t.Fatalf("ML-DSA-87 signing key expected pass, got %s (%s)", c.Status, c.Summary)
	}

	repBad := Run(t.Context(), Options{
		Mode:       "local",
		Categories: []string{"security"},
		Config: config.Config{
			StorageProfile:        "standard",
			TLSCertFile:           mldsaCert,
			TLSKeyFile:            mldsaCert,
			ReceiptSigningKeyFile: badKey,
		},
	})
	if c := findCheck(t, repBad, "server_tls_cert"); c.Status != StatusPass {
		t.Fatalf("ML-DSA cert expected pass, got %s (%s)", c.Status, c.Summary)
	}
	if c := findCheck(t, repBad, "receipt_signing_key"); c.Status != StatusFail {
		t.Fatalf("Ed25519 signing key expected fail, got %s (%s)", c.Status, c.Summary)
	}

	repP384 := Run(t.Context(), Options{
		Mode:       "local",
		Categories: []string{"security"},
		Config: config.Config{
			StorageProfile: "standard",
			TLSCertFile:    p384Cert,
			TLSKeyFile:     p384Cert,
		},
	})
	if c := findCheck(t, repP384, "server_tls_cert"); c.Status != StatusPass {
		t.Fatalf("P-384 cert expected pass, got %s (%s)", c.Status, c.Summary)
	}
}

func TestDoctorServerRuntimeAndBMCProbes(t *testing.T) {
	ev := eventlog.NewMemoryStore(32)
	defer func() { _ = ev.Close() }()
	k, err := primitives.NewKernel(primitives.KernelOptions{Events: ev})
	if err != nil {
		t.Fatal(err)
	}
	k.SetDraining(true)

	bmcSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer bmcSrv.Close()

	liveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer liveSrv.Close()

	memDir := directory.NewMemory()
	_, err = memDir.UpsertDevice(t.Context(), models.DeviceIdentity{
		ID:             "dev-1",
		Serial:         "SER-1",
		BMCIP:          bmcSrv.URL,
		LifecycleState: models.StateAvailable,
		CleanupPending: true,
		Labels:         map[string]string{"credential_compromised": "true"},
	})
	if err != nil {
		t.Fatal(err)
	}

	rep := Run(t.Context(), Options{
		Mode:         "server",
		ProbeBMCs:    true,
		ProbeTimeout: 2 * time.Second,
		Directory:    memDir,
		Kernel:       k,
		HTTPClient:   liveSrv.Client(),
		AuthActive:   true,
		Config: config.Config{
			DataDir:        t.TempDir(),
			StorageProfile: "standard",
			TelemetryStore: "memory",
			ISOBaseURL:     "http://10.0.0.1:8088/iso",
			LiveImageDir:   liveSrv.URL,
			BMCTLSPQCMode:  "hybrid",
		},
	})

	if c := findCheck(t, rep, "drain_state"); c.Status != StatusWarn {
		t.Fatalf("drain_state=%s want warn", c.Status)
	}
	if c := findCheck(t, rep, "cleanup_pending"); c.Status != StatusWarn {
		t.Fatalf("cleanup_pending=%s want warn", c.Status)
	}
	if c := findCheck(t, rep, "compromised_creds"); c.Status != StatusWarn {
		t.Fatalf("compromised_creds=%s want warn", c.Status)
	}
	if c := findCheck(t, rep, "live_image"); c.Status != StatusPass {
		t.Fatalf("live_image=%s summary=%s want pass", c.Status, c.Summary)
	}
	if c := findCheck(t, rep, "bmc_probes"); c.Status != StatusWarn {
		t.Fatalf("bmc_probes=%s summary=%s want warn (self-signed)", c.Status, c.Summary)
	}
}

func TestDoctorCategoryFilter(t *testing.T) {
	rep := Run(t.Context(), Options{
		Mode:       "local",
		Categories: []string{"config"},
		Config: config.Config{
			StorageProfile: "standard",
		},
	})
	if len(rep.Checks) == 0 {
		t.Fatal("expected config checks")
	}
	for _, c := range rep.Checks {
		if c.Category != "config" {
			t.Fatalf("unexpected category %q in filtered report", c.Category)
		}
	}
}
