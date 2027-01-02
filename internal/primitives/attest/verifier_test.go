// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent/tpm"
	"github.com/mattcburns/shoal/internal/primitives/trustdir"
)

func buildSignedEvidence(t *testing.T, nonce []byte) (ev tpm.AttestEvidence, ekPool *x509.CertPool, pcr0Hex string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test-TPM-Root-CA", Organization: []string{"TestVendor"}},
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
	ekPool = x509.NewCertPool()
	ekPool.AddCert(caCert)

	ekKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ekTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "EK-Leaf"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	ekDER, err := x509.CreateCertificate(rand.Reader, ekTmpl, caCert, &ekKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}

	akKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	akDER, _ := x509.MarshalPKIXPublicKey(&akKey.PublicKey)

	evDigest := sha256.Sum256([]byte("firmware-boot"))
	pcr0 := make([]byte, 32)
	var pcrInput []byte
	pcrInput = append(pcrInput, pcr0...)
	pcrInput = append(pcrInput, evDigest[:]...)
	ext := sha256.Sum256(pcrInput)
	pcr0 = ext[:]
	pcr0Hex = hex.EncodeToString(pcr0)

	var eventLog bytes.Buffer
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(0))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(3))
	_, _ = eventLog.Write(make([]byte, 20))
	var spec bytes.Buffer
	_, _ = spec.Write([]byte("Spec ID Event03\x00"))
	_, _ = spec.Write(make([]byte, 8))
	_ = binary.Write(&spec, binary.LittleEndian, uint32(1))
	_ = binary.Write(&spec, binary.LittleEndian, algSHA256)
	_ = binary.Write(&spec, binary.LittleEndian, uint16(32))
	spec.WriteByte(0)
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(spec.Len()))
	_, _ = eventLog.Write(spec.Bytes())
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(0))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(1))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(1))
	_ = binary.Write(&eventLog, binary.LittleEndian, algSHA256)
	_, _ = eventLog.Write(evDigest[:])
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(4))
	_, _ = eventLog.Write([]byte("test"))

	var att bytes.Buffer
	_ = binary.Write(&att, binary.BigEndian, tpm.AttestMagic)
	_ = binary.Write(&att, binary.BigEndian, tpm.AttestQuote)
	_ = binary.Write(&att, binary.BigEndian, uint16(2))
	_, _ = att.Write([]byte("ak"))
	_ = binary.Write(&att, binary.BigEndian, uint16(len(nonce)))
	_, _ = att.Write(nonce)
	_ = binary.Write(&att, binary.BigEndian, uint64(1))
	_ = binary.Write(&att, binary.BigEndian, uint32(0))
	_ = binary.Write(&att, binary.BigEndian, uint32(1))
	att.WriteByte(0)
	_ = binary.Write(&att, binary.BigEndian, uint64(0x2025010100000001))
	_ = binary.Write(&att, binary.BigEndian, uint32(1))
	_ = binary.Write(&att, binary.BigEndian, algSHA256)
	att.WriteByte(3)
	_, _ = att.Write([]byte{0x01, 0x00, 0x00})
	pd := sha256.Sum256(pcr0)
	_ = binary.Write(&att, binary.BigEndian, uint16(len(pd)))
	_, _ = att.Write(pd[:])

	attDigest := sha256.Sum256(att.Bytes())
	sig, err := ecdsa.SignASN1(rand.Reader, akKey, attDigest[:])
	if err != nil {
		t.Fatal(err)
	}

	ev = tpm.AttestEvidence{
		NonceHex:          hex.EncodeToString(nonce),
		AttestBytesBase64: base64.StdEncoding.EncodeToString(att.Bytes()),
		SignatureBase64:   base64.StdEncoding.EncodeToString(sig),
		SigAlg:            "ecdsa",
		HashAlg:           "sha256",
		AKPublicDERBase64: base64.StdEncoding.EncodeToString(akDER),
		EKCertDERBase64:   base64.StdEncoding.EncodeToString(ekDER),
		PCRBank:           "sha256",
		PCRs:              map[int]string{0: pcr0Hex},
		EventLogBase64:    base64.StdEncoding.EncodeToString(eventLog.Bytes()),
		SecureBootState:   "enabled",
		FirmwareVersion:   "2.1.0",
	}
	return ev, ekPool, pcr0Hex
}

func TestVerifyTPMAndExternalAndStore(t *testing.T) {
	nonce := bytes.Repeat([]byte{0x42}, 32)
	ev, ekPool, pcr0Hex := buildSignedEvidence(t, nonce)

	vBuiltin, err := NewVerifier(VerifierOptions{Mode: "builtin"})
	if err != nil {
		t.Fatal(err)
	}
	pol := Policy{
		ID:                 "strict-pcr0",
		ExpectedPCRs:       map[string]string{"0": pcr0Hex},
		RequireSecureBoot:  true,
		RequireEKCert:      true,
		MinFirmwareVersion: "2.0.0",
		AllowedEKVendors:   []string{"TestVendor"},
	}
	mat := trustdir.Material{TPMCAs: ekPool}
	rec := vBuiltin.VerifyTPM(context.Background(), ev, hex.EncodeToString(nonce), pol, mat)
	if !rec.Passed || !rec.EKVerified || !rec.EventLogReplayed || !rec.SecureBootVerified {
		t.Fatalf("expected full pass, got %+v", rec)
	}

	recBadNonce := vBuiltin.VerifyTPM(context.Background(), ev, hex.EncodeToString(bytes.Repeat([]byte{0x99}, 32)), pol, mat)
	if recBadNonce.Passed {
		t.Fatal("expected nonce mismatch to fail")
	}

	evNoLog := ev
	evNoLog.EventLogBase64 = ""
	recNoLog := vBuiltin.VerifyTPM(context.Background(), evNoLog, hex.EncodeToString(nonce), pol, mat)
	if recNoLog.Passed || recNoLog.EventLogReplayed || recNoLog.EventLogCount != 0 {
		t.Fatalf("expected missing event log to fail closed, got %+v", recNoLog)
	}
	raw, err := json.Marshal(recNoLog)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"event_log_replayed":false`)) || !bytes.Contains(raw, []byte(`"event_log_count":0`)) {
		t.Fatalf("receipt JSON omitted event log fields: %s", raw)
	}

	var gotKind, gotNonce string
	passVerdict := true
	httpStatus := http.StatusOK
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Kind     string `json:"kind"`
			NonceHex string `json:"nonce_hex"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotKind = req.Kind
		gotNonce = req.NonceHex
		w.WriteHeader(httpStatus)
		if httpStatus == http.StatusOK {
			_ = json.NewEncoder(w).Encode(ExternalVerdict{Verifier: "mock-keylime", Passed: passVerdict, Detail: "delegated"})
		} else {
			_, _ = w.Write([]byte("upstream error"))
		}
	}))
	defer extSrv.Close()

	vHTTP, err := NewVerifier(VerifierOptions{Mode: "http", ExternalURL: extSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	recExt := vHTTP.VerifyTPM(context.Background(), ev, hex.EncodeToString(nonce), pol, trustdir.Material{})
	if !recExt.Passed || recExt.ExternalVerdict == nil || !recExt.ExternalVerdict.Passed || len(recExt.Checks) != 1 || recExt.Checks[0].Name != "external_verifier" {
		t.Fatalf("expected delegated http pass without local roots, got %+v", recExt)
	}
	if gotKind != "tpm" || gotNonce != hex.EncodeToString(nonce) {
		t.Fatalf("unexpected delegated payload kind=%q nonce=%q", gotKind, gotNonce)
	}

	passVerdict = false
	recExtFail := vHTTP.VerifyTPM(context.Background(), ev, hex.EncodeToString(nonce), pol, trustdir.Material{})
	if recExtFail.Passed || recExtFail.ExternalVerdict == nil || recExtFail.ExternalVerdict.Passed {
		t.Fatalf("expected delegated http reject to fail, got %+v", recExtFail)
	}

	httpStatus = http.StatusInternalServerError
	recExtErr := vHTTP.VerifyTPM(context.Background(), ev, hex.EncodeToString(nonce), pol, trustdir.Material{})
	if recExtErr.Passed {
		t.Fatalf("expected delegated http 500 to fail closed, got %+v", recExtErr)
	}

	t.Setenv("SHOAL_ATTEST_EXEC_HELPER", "1")
	vExec, err := NewVerifier(VerifierOptions{Mode: "exec", ExternalCmd: os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	recExec := vExec.VerifyTPM(context.Background(), tpm.AttestEvidence{}, hex.EncodeToString(nonce), pol, trustdir.Material{})
	if !recExec.Passed || len(recExec.Checks) != 1 || recExec.Checks[0].Name != "external_verifier" {
		t.Fatalf("expected delegated exec pass without local decode, got %+v", recExec)
	}

	st := NewStore()
	saved, err := st.SaveReceipt(t.Context(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetReceipt(t.Context(), saved.ReceiptID); err != nil {
		t.Fatal(err)
	}
}

func TestReplayTCGEventLogNoActionAndUTF16SecureBoot(t *testing.T) {
	var eventLog bytes.Buffer
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(0))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(3))
	_, _ = eventLog.Write(make([]byte, 20))
	var spec bytes.Buffer
	_, _ = spec.Write([]byte("Spec ID Event03\x00"))
	_, _ = spec.Write(make([]byte, 8))
	_ = binary.Write(&spec, binary.LittleEndian, uint32(1))
	_ = binary.Write(&spec, binary.LittleEndian, algSHA256)
	_ = binary.Write(&spec, binary.LittleEndian, uint16(32))
	spec.WriteByte(0)
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(spec.Len()))
	_, _ = eventLog.Write(spec.Bytes())

	noActionDigest := sha256.Sum256([]byte("should-not-extend"))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(0))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(3))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(1))
	_ = binary.Write(&eventLog, binary.LittleEndian, algSHA256)
	_, _ = eventLog.Write(noActionDigest[:])
	noActionData := []byte("StartupLocality\x00\x00")
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(len(noActionData)))
	_, _ = eventLog.Write(noActionData)

	evDigest := sha256.Sum256([]byte("fw"))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(0))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(1))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(1))
	_ = binary.Write(&eventLog, binary.LittleEndian, algSHA256)
	_, _ = eventLog.Write(evDigest[:])
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(2))
	_, _ = eventLog.Write([]byte("ok"))

	sbDigest := sha256.Sum256([]byte("sb"))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(7))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(0x80000001))
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(1))
	_ = binary.Write(&eventLog, binary.LittleEndian, algSHA256)
	_, _ = eventLog.Write(sbDigest[:])
	sbData := append([]byte("S\x00e\x00c\x00u\x00r\x00e\x00B\x00o\x00o\x00t\x00"), 1)
	_ = binary.Write(&eventLog, binary.LittleEndian, uint32(len(sbData)))
	_, _ = eventLog.Write(sbData)

	pcrs, count, sbState, err := replayTCGEventLog(eventLog.Bytes(), "sha256")
	if err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("expected 3 events, got %d", count)
	}
	if sbState != "enabled" {
		t.Fatalf("expected secure boot enabled, got %q", sbState)
	}
	wantInput := append(make([]byte, 32), evDigest[:]...)
	wantPCR0 := sha256.Sum256(wantInput)
	if !bytes.Equal(pcrs[0], wantPCR0[:]) {
		t.Fatalf("PCR0 mismatch after EV_NO_ACTION: got %x want %x", pcrs[0], wantPCR0)
	}
}

func TestAttestBoundsRejected(t *testing.T) {
	var big2B bytes.Buffer
	_ = binary.Write(&big2B, binary.BigEndian, uint16(maxTPMS2BBytes+1))
	if _, err := read2B(bytes.NewReader(big2B.Bytes())); err == nil {
		t.Fatal("expected oversized read2B to fail")
	}

	var bigSpec bytes.Buffer
	_ = binary.Write(&bigSpec, binary.LittleEndian, uint32(0))
	_ = binary.Write(&bigSpec, binary.LittleEndian, uint32(3))
	_, _ = bigSpec.Write(make([]byte, 20))
	_ = binary.Write(&bigSpec, binary.LittleEndian, uint32(maxTCGSpecBytes+1))
	if _, _, _, err := replayTCGEventLog(bigSpec.Bytes(), "sha256"); err == nil {
		t.Fatal("expected oversized specLen to fail")
	}

	var bigEv bytes.Buffer
	_ = binary.Write(&bigEv, binary.LittleEndian, uint32(0))
	_ = binary.Write(&bigEv, binary.LittleEndian, uint32(3))
	_, _ = bigEv.Write(make([]byte, 20))
	spec := []byte("Spec ID Event03\x00")
	_ = binary.Write(&bigEv, binary.LittleEndian, uint32(len(spec)))
	_, _ = bigEv.Write(spec)
	_ = binary.Write(&bigEv, binary.LittleEndian, uint32(0))
	_ = binary.Write(&bigEv, binary.LittleEndian, uint32(1))
	_ = binary.Write(&bigEv, binary.LittleEndian, uint32(0))
	_ = binary.Write(&bigEv, binary.LittleEndian, uint32(maxTCGEventBytes+1))
	if _, _, _, err := replayTCGEventLog(bigEv.Bytes(), "sha256"); err == nil {
		t.Fatal("expected oversized evSz to fail")
	}

	var bigSel bytes.Buffer
	_ = binary.Write(&bigSel, binary.BigEndian, tpm.AttestMagic)
	_ = binary.Write(&bigSel, binary.BigEndian, tpm.AttestQuote)
	_ = binary.Write(&bigSel, binary.BigEndian, uint16(0))
	_ = binary.Write(&bigSel, binary.BigEndian, uint16(0))
	_ = binary.Write(&bigSel, binary.BigEndian, uint64(0))
	_ = binary.Write(&bigSel, binary.BigEndian, uint32(0))
	_ = binary.Write(&bigSel, binary.BigEndian, uint32(0))
	bigSel.WriteByte(0)
	_ = binary.Write(&bigSel, binary.BigEndian, uint64(0))
	_ = binary.Write(&bigSel, binary.BigEndian, uint32(maxTPMSPCRSelectCount+1))
	if _, err := parseTPMSAttest(bigSel.Bytes()); err == nil {
		t.Fatal("expected oversized pcr selection count to fail")
	}
}
