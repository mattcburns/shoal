// SPDX-License-Identifier: AGPL-3.0-or-later

package trustdir_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/primitives/trustdir"
)

func TestLoadPlainTrustDir(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"tpm-cas", "secure-boot", "amd-sev", "intel-tdx", "nvidia-cc", "tdisp", "bmc-cas", "policies"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	pemBytes := mustSelfSignedPEM(t)
	if err := os.WriteFile(filepath.Join(dir, "tpm-cas", "ek-ca.pem"), pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "amd-sev", "ask.pem"), pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bmc-cas", "bmc-ca.pem"), pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "policies", "lab-tpm.json"), []byte(`{"id":"lab-tpm","pcr_bank":"sha256","require_secure_boot":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tcb.json"), []byte(`{"amd_min_tcb":{"boot_loader":1,"tee":0,"snp":1,"microcode":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := trustdir.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	mat := st.Material()
	if mat.TPMCAs == nil {
		t.Fatal("expected TPM CA pool")
	}
	if mat.AMDSEV == nil {
		t.Fatal("expected AMD SEV pool")
	}
	if st.CertCount() < 2 {
		t.Fatalf("expected loaded certs, got %d", st.CertCount())
	}
	if len(mat.AMDMinTCB) == 0 {
		t.Fatal("expected tcb.json AMD min TCB")
	}
	pol, err := st.GetPolicy("lab-tpm")
	if err != nil || pol.ID != "lab-tpm" || !pol.RequireSecureBoot {
		t.Fatalf("policy: err=%v pol=%+v", err, pol)
	}
	if _, err := st.GetPolicy("missing"); err == nil {
		t.Fatal("expected missing policy error")
	}
}

func TestLoadMissingTrustDirIsEmpty(t *testing.T) {
	st, err := trustdir.Load(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Material().TPMCAs == nil {
		t.Fatal("empty trust dir must still return cert pools")
	}
}

func TestDynamicReloadAndFailSafe(t *testing.T) {
	dir := t.TempDir()
	polDir := filepath.Join(dir, "policies")
	certDir := filepath.Join(dir, "tpm-cas")
	if err := os.MkdirAll(polDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(certDir, 0o750); err != nil {
		t.Fatal(err)
	}
	st, err := trustdir.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.PolicyCount() != 0 || st.CertCount() != 0 {
		t.Fatalf("expected empty store, got policies=%d certs=%d", st.PolicyCount(), st.CertCount())
	}

	polPath := filepath.Join(polDir, "dyn.json")
	if err := os.WriteFile(polPath, []byte(`{"id":"dyn","pcr_bank":"sha256","require_secure_boot":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := st.GetPolicy("dyn")
	if err != nil || !pol.RequireSecureBoot || st.PolicyCount() != 1 {
		t.Fatalf("expected dynamic policy load, err=%v pol=%+v count=%d", err, pol, st.PolicyCount())
	}

	if err := os.WriteFile(polPath, []byte(`{"id":"dyn","pcr_bank":"sha384","require_secure_boot":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err = st.GetPolicy("dyn")
	if err != nil || pol.PCRBank != "sha384" || pol.RequireSecureBoot {
		t.Fatalf("expected updated policy, err=%v pol=%+v", err, pol)
	}

	certPath := filepath.Join(certDir, "ca.pem")
	if err := os.WriteFile(certPath, mustSelfSignedPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if st.CertCount() != 1 {
		t.Fatalf("expected dynamic cert count 1, got %d", st.CertCount())
	}

	if err := os.WriteFile(polPath, []byte(`{invalid json`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err = st.GetPolicy("dyn")
	if err != nil || pol.PCRBank != "sha384" {
		t.Fatalf("expected last-known-good policy preserved on malformed file, err=%v pol=%+v", err, pol)
	}
	if err := st.Reload(); !errors.Is(err, trustdir.ErrValidation) {
		t.Fatalf("expected explicit Reload validation error, got %v", err)
	}

	if err := os.Remove(polPath); err != nil {
		t.Fatal(err)
	}
	if st.PolicyCount() != 0 {
		t.Fatalf("expected policy count 0 after removal, got %d", st.PolicyCount())
	}
	if _, err := st.GetPolicy("dyn"); !errors.Is(err, trustdir.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after removal, got %v", err)
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 25 {
				_ = st.Material()
				_ = st.ListPolicies()
				_ = st.CertCount()
				_ = st.PolicyCount()
			}
		})
	}
	for i := range 10 {
		if i%2 == 0 {
			_ = os.WriteFile(polPath, []byte(`{"id":"dyn","pcr_bank":"sha256"}`), 0o600)
		} else {
			_ = os.Remove(polPath)
		}
	}
	wg.Wait()
}

func mustSelfSignedPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "shoal-test-ca"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true,
		KeyUsage:     x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
