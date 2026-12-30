// SPDX-License-Identifier: AGPL-3.0-or-later

package cc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func genCAAndLeaf(t *testing.T, curve elliptic.Curve, cn string) (pool *x509.CertPool, leafKey *ecdsa.PrivateKey, leafPEM string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn + "-CA"},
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
	pool = x509.NewCertPool()
	pool.AddCert(caCert)

	leafKey, err = ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: cn + "-Leaf"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}))
	return pool, leafKey, leafPEM
}

func TestVerifyAllCCVectors(t *testing.T) {
	nonce := make([]byte, 32)
	for i := range nonce {
		nonce[i] = byte(i + 1)
	}

	amdPool, vcekKey, vcekPEM := genCAAndLeaf(t, elliptic.P384(), "AMD-SEV")
	report := make([]byte, SEVSNPReportSize)
	binary.LittleEndian.PutUint32(report[0x34:0x38], SEVSNPSigAlgP384)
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
	copy(report[0x2a0:0x2d0], reverseBytes(rb))
	copy(report[0x2e8:0x318], reverseBytes(sb))
	sevEv := SEVSNPEvidence{ReportBase64: base64.StdEncoding.EncodeToString(report), VCEKPEM: vcekPEM}
	if res := VerifySEVSNP(sevEv, nonce, amdPool, []byte(`{"boot_loader":2,"tee":1,"snp":5,"microcode":10}`)); !res.Passed {
		t.Fatalf("SEV-SNP verify failed: %+v", res)
	}
	if res := VerifySEVSNP(sevEv, nonce, amdPool, []byte(`{"boot_loader":9,"tee":1,"snp":5,"microcode":10}`)); res.Passed {
		t.Fatal("expected SEV-SNP TCB floor check to fail")
	}

	tdxPool, pckKey, pckPEM := genCAAndLeaf(t, elliptic.P256(), "Intel-TDX")
	const bodyLen = 584
	prefix := make([]byte, TDXQuoteHeaderLen+bodyLen)
	binary.LittleEndian.PutUint16(prefix[0:2], 4)
	binary.LittleEndian.PutUint32(prefix[4:8], TDXTEEType)
	prefix[TDXQuoteHeaderLen] = 5
	copy(prefix[TDXQuoteHeaderLen+520:TDXQuoteHeaderLen+584], nonce)
	qd := sha256.Sum256(prefix)
	tdxSig, err := ecdsa.SignASN1(rand.Reader, pckKey, qd[:])
	if err != nil {
		t.Fatal(err)
	}
	quote := append([]byte(nil), prefix...)
	var lenBuf [4]byte
	binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(tdxSig)))
	quote = append(quote, lenBuf[:]...)
	quote = append(quote, tdxSig...)
	tdxEv := TDXEvidence{QuoteBase64: base64.StdEncoding.EncodeToString(quote), PCKCertPEM: pckPEM}
	if res := VerifyTDX(tdxEv, nonce, tdxPool, []byte(`{"min_tcb_svn":[3]}`)); !res.Passed {
		t.Fatalf("TDX verify failed: %+v", res)
	}

	tdispPool, tdispKey, tdispPEM := genCAAndLeaf(t, elliptic.P256(), "TDISP")
	transcript := append([]byte("spdm-meas:"), nonce...)
	td := sha256.Sum256(transcript)
	tdispSig, _ := ecdsa.SignASN1(rand.Reader, tdispKey, td[:])
	tdispEv := TDISPEvidence{
		DeviceAddress:    "0000:3b:00.0",
		DeviceCertPEM:    tdispPEM,
		TranscriptBase64: base64.StdEncoding.EncodeToString(transcript),
		SignatureBase64:  base64.StdEncoding.EncodeToString(tdispSig),
		IDELinkActive:    true,
	}
	if res := VerifyTDISP(tdispEv, nonce, tdispPool); !res.Passed {
		t.Fatalf("TDISP verify failed: %+v", res)
	}
	tdispEv.IDELinkActive = false
	if res := VerifyTDISP(tdispEv, nonce, tdispPool); res.Passed {
		t.Fatal("expected inactive IDE link to fail")
	}

	nvPool, nvKey, nvPEM := genCAAndLeaf(t, elliptic.P256(), "NVIDIA-CC")
	nvSig, _ := ecdsa.SignASN1(rand.Reader, nvKey, td[:])
	nvEv := NVIDIACCEvidence{
		DeviceID:         "gpu-0",
		DeviceCertPEM:    nvPEM,
		TranscriptBase64: base64.StdEncoding.EncodeToString(transcript),
		SignatureBase64:  base64.StdEncoding.EncodeToString(nvSig),
		DriverVersion:    "550.54",
		VBIOSVersion:     "96.00.89",
		RIMDigestHex:     "deadbeef",
	}
	if res := VerifyNVIDIACC(nvEv, nonce, nvPool, []byte(`{"allowed_drivers":["550.54"],"allowed_vbios":["96.00.89"],"allowed_rims":["deadbeef"]}`)); !res.Passed {
		t.Fatalf("NVIDIA CC verify failed: %+v", res)
	}
	if res := VerifyNVIDIACC(nvEv, nonce, nvPool, []byte(`{"allowed_drivers":["999.0"]}`)); res.Passed {
		t.Fatal("expected NVIDIA driver golden check to fail")
	}
}

func TestVerifyTDXCRLAndQEIdentity(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Intel-TDX-CA"},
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
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))

	pckKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pckSerial := big.NewInt(42)
	pckTmpl := &x509.Certificate{
		SerialNumber: pckSerial,
		Subject:      pkix.Name{CommonName: "Intel-PCK"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	pckDER, err := x509.CreateCertificate(rand.Reader, pckTmpl, caCert, &pckKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pckPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pckDER}))

	nonce := make([]byte, 32)
	nonce[0] = 7
	const bodyLen = 584
	prefix := make([]byte, TDXQuoteHeaderLen+bodyLen)
	binary.LittleEndian.PutUint16(prefix[0:2], 4)
	binary.LittleEndian.PutUint32(prefix[4:8], TDXTEEType)
	prefix[TDXQuoteHeaderLen] = 5
	copy(prefix[TDXQuoteHeaderLen+520:TDXQuoteHeaderLen+584], nonce)
	qd := sha256.Sum256(prefix)
	tdxSig, err := ecdsa.SignASN1(rand.Reader, pckKey, qd[:])
	if err != nil {
		t.Fatal(err)
	}
	var lenBuf [4]byte
	binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(tdxSig)))
	quote := append(append([]byte(nil), prefix...), lenBuf[:]...)
	quote = append(quote, tdxSig...)

	prodID := uint16(2)
	isvSVN := uint16(3)
	tdxEv := TDXEvidence{
		QuoteBase64:      base64.StdEncoding.EncodeToString(quote),
		PCKCertPEM:       pckPEM,
		IntermediatesPEM: []string{caPEM},
		QEMRSignerHex:    "abcdef01",
		QEISVProdID:      &prodID,
		QEISVSVN:         &isvSVN,
	}

	makeCRL := func(revoked []pkix.RevokedCertificate, nextUpdate time.Time) *x509.RevocationList {
		entries := make([]x509.RevocationListEntry, 0, len(revoked))
		for _, rc := range revoked {
			entries = append(entries, x509.RevocationListEntry{SerialNumber: rc.SerialNumber, RevocationTime: rc.RevocationTime})
		}
		der, cErr := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
			Number:                    big.NewInt(1),
			ThisUpdate:                time.Now().Add(-time.Hour),
			NextUpdate:                nextUpdate,
			RevokedCertificateEntries: entries,
		}, caCert, caKey)
		if cErr != nil {
			t.Fatal(cErr)
		}
		crl, pErr := x509.ParseRevocationList(der)
		if pErr != nil {
			t.Fatal(pErr)
		}
		return crl
	}

	qeOK := []byte(`{"enclaveIdentity":{"mrsigner":"abcdef01","isvprodid":2,"tcbLevels":[{"tcb":{"isvsvn":2},"tcbStatus":"UpToDate"}]}}`)
	validCRL := makeCRL(nil, time.Now().Add(24*time.Hour))
	if res := VerifyTDXWithPolicy(tdxEv, nonce, pool, []byte(`{"min_tcb_svn":[3]}`), qeOK, []*x509.RevocationList{validCRL}); !res.Passed {
		t.Fatalf("expected valid TDX CRL+QE check to pass, got %+v", res)
	}

	revokedCRL := makeCRL([]pkix.RevokedCertificate{{SerialNumber: pckSerial, RevocationTime: time.Now()}}, time.Now().Add(24*time.Hour))
	if res := VerifyTDXWithPolicy(tdxEv, nonce, pool, nil, qeOK, []*x509.RevocationList{revokedCRL}); res.Passed {
		t.Fatal("expected revoked PCK serial in CRL to fail")
	}

	expiredCRL := makeCRL(nil, time.Now().Add(-time.Minute))
	if res := VerifyTDXWithPolicy(tdxEv, nonce, pool, nil, qeOK, []*x509.RevocationList{expiredCRL}); res.Passed {
		t.Fatal("expected expired CRL to fail")
	}

	qeMismatch := []byte(`{"enclaveIdentity":{"mrsigner":"deadbeef","isvprodid":2,"tcbLevels":[{"tcb":{"isvsvn":2},"tcbStatus":"UpToDate"}]}}`)
	if res := VerifyTDXWithPolicy(tdxEv, nonce, pool, nil, qeMismatch, nil); res.Passed {
		t.Fatal("expected QE mrsigner mismatch to fail")
	}

	qeRevoked := []byte(`{"enclaveIdentity":{"mrsigner":"abcdef01","isvprodid":2,"tcbLevels":[{"tcb":{"isvsvn":3},"tcbStatus":"Revoked"}]}}`)
	if res := VerifyTDXWithPolicy(tdxEv, nonce, pool, nil, qeRevoked, nil); res.Passed {
		t.Fatal("expected revoked QE TCB level to fail")
	}
}
