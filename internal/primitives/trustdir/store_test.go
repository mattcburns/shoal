// SPDX-License-Identifier: AGPL-3.0-or-later

package trustdir_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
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
