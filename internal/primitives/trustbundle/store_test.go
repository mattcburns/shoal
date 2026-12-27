// SPDX-License-Identifier: AGPL-3.0-or-later

package trustbundle

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func selfSignedCertPEM(t *testing.T, cn string) string {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestTrustBundleCRUDAndVerify(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	tpmCA := selfSignedCertPEM(t, "Test TPM EK Root")
	info, err := st.PutJSON(PutInput{
		ID:          "lab-trust",
		Version:     "1.0.0",
		Description: "Lab HW trust bundle",
		Files: []PutFile{
			{Category: CategoryTPMCAs, Path: "tpm_cas/ek-root.pem", Content: tpmCA},
			{Category: CategoryAMDSEV, Path: "amd_sev/min_tcb.json", Content: `{"boot_loader":1,"tee":0,"snp":1,"microcode":1}`},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Ref != "lab-trust@1.0.0" || info.EntryCount != 2 {
		t.Fatalf("unexpected info: %+v", info)
	}
	list := st.List()
	if len(list) != 1 || list[0].ID != "lab-trust" {
		t.Fatalf("unexpected list: %+v", list)
	}
	vr, err := st.VerifyID("lab-trust")
	if err != nil || !vr.Valid || vr.CertCount != 1 || vr.JSONCount != 1 {
		t.Fatalf("verify failed: vr=%+v err=%v", vr, err)
	}
	raw, _, err := st.ExportTarGz("lab-trust")
	if err != nil {
		t.Fatal(err)
	}
	if vr2 := st.VerifyTarGz(raw); !vr2.Valid {
		t.Fatalf("exported archive failed verify: %+v", vr2)
	}
	mat, err := st.ActiveTrustMaterial("lab-trust")
	if err != nil {
		t.Fatal(err)
	}
	if len(mat.BundleIDs) != 1 || len(mat.AMDMinTCB) == 0 {
		t.Fatalf("unexpected material: %+v", mat)
	}
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-1] ^= 0xff
	if vrBad := st.VerifyTarGz(tampered); vrBad.Valid {
		t.Fatal("expected tampered archive to fail verification")
	}
	if removed, err := st.Delete("lab-trust"); err != nil || len(removed) != 1 {
		t.Fatalf("delete failed: removed=%v err=%v", removed, err)
	}
	if len(st.List()) != 0 {
		t.Fatal("expected empty list after delete")
	}
}
