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

func TestTrustBundleLoadsTDXCRLAndQEIdentity(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "TDX-CRL-CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	crlDER, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number:     big.NewInt(1),
		ThisUpdate: time.Now().Add(-time.Hour),
		NextUpdate: time.Now().Add(24 * time.Hour),
	}, caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	crlPEM := string(pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: crlDER}))

	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutJSON(PutInput{
		ID:      "tb-tdx-crl",
		Version: "1.0.0",
		Files: []PutFile{
			{Category: CategoryIntelTDX, Path: "intel_tdx/ca.pem", Content: caPEM},
			{Category: CategoryIntelTDX, Path: "intel_tdx/pck.crl", Content: crlPEM},
			{Category: CategoryIntelTDX, Path: "intel_tdx/qe_identity.json", Content: `{"mrsigner":"abcd","isvprodid":2,"min_isvsvn":1}`},
		},
	}); err != nil {
		t.Fatal(err)
	}
	mat, err := st.ActiveTrustMaterial("tb-tdx-crl")
	if err != nil {
		t.Fatal(err)
	}
	if len(mat.IntelPCKCRLs) != 1 || len(mat.IntelQEIdentity) == 0 {
		t.Fatalf("expected 1 CRL and non-empty QE identity, got crls=%d qe=%q", len(mat.IntelPCKCRLs), string(mat.IntelQEIdentity))
	}
}
