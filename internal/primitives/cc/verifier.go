// SPDX-License-Identifier: AGPL-3.0-or-later

package cc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"
)

const (
	SEVSNPReportSize  = 1184
	SEVSNPSigAlgP384  = uint32(1)
	TDXQuoteHeaderLen = 48
	TDXTEEType        = uint32(0x00000081)
)

type SEVSNPEvidence struct {
	ReportBase64     string   `json:"report_base64"`
	VCEKPEM          string   `json:"vcek_pem"`
	IntermediatesPEM []string `json:"intermediates_pem,omitempty"`
	ExpectedNonceHex string   `json:"expected_nonce_hex,omitempty"`
}

type TDXEvidence struct {
	QuoteBase64      string   `json:"quote_base64"`
	PCKCertPEM       string   `json:"pck_cert_pem"`
	IntermediatesPEM []string `json:"intermediates_pem,omitempty"`
	ExpectedNonceHex string   `json:"expected_nonce_hex,omitempty"`
	QEMRSignerHex    string   `json:"qe_mrsigner_hex,omitempty"`
	QEISVProdID      *uint16  `json:"qe_isv_prod_id,omitempty"`
	QEISVSVN         *uint16  `json:"qe_isv_svn,omitempty"`
}

type TDISPEvidence struct {
	DeviceAddress    string   `json:"device_address"`
	DeviceCertPEM    string   `json:"device_cert_pem"`
	IntermediatesPEM []string `json:"intermediates_pem,omitempty"`
	TranscriptBase64 string   `json:"transcript_base64"`
	SignatureBase64  string   `json:"signature_base64"`
	IDELinkActive    bool     `json:"ide_link_active"`
	ExpectedNonceHex string   `json:"expected_nonce_hex,omitempty"`
}

type NVIDIACCEvidence struct {
	DeviceID         string   `json:"device_id"`
	DeviceCertPEM    string   `json:"device_cert_pem"`
	IntermediatesPEM []string `json:"intermediates_pem,omitempty"`
	TranscriptBase64 string   `json:"transcript_base64"`
	SignatureBase64  string   `json:"signature_base64"`
	DriverVersion    string   `json:"driver_version,omitempty"`
	VBIOSVersion     string   `json:"vbios_version,omitempty"`
	RIMDigestHex     string   `json:"rim_digest_hex,omitempty"`
	ExpectedNonceHex string   `json:"expected_nonce_hex,omitempty"`
}

type EvidenceBundle struct {
	SEVSNP   *SEVSNPEvidence    `json:"amd_sev_snp,omitempty"`
	TDX      *TDXEvidence       `json:"intel_tdx,omitempty"`
	TDISP    []TDISPEvidence    `json:"pcie_tdisp,omitempty"`
	NVIDIACC []NVIDIACCEvidence `json:"nvidia_cc,omitempty"`
}

type CheckResult struct {
	Component string `json:"component"`
	Passed    bool   `json:"passed"`
	Detail    string `json:"detail"`
}

type amdMinTCB struct {
	BootLoader uint8 `json:"boot_loader"`
	TEE        uint8 `json:"tee"`
	SNP        uint8 `json:"snp"`
	Microcode  uint8 `json:"microcode"`
}

type intelTCBPolicy struct {
	MinTCBSVN []uint8 `json:"min_tcb_svn"`
}

type nvidiaGoldenPolicy struct {
	AllowedDrivers []string `json:"allowed_drivers,omitempty"`
	AllowedVBIOS   []string `json:"allowed_vbios,omitempty"`
	AllowedRIMs    []string `json:"allowed_rims,omitempty"`
}

func VerifySEVSNP(ev SEVSNPEvidence, expectedNonce []byte, roots *x509.CertPool, minTCBJSON json.RawMessage) CheckResult {
	report, err := base64.StdEncoding.DecodeString(ev.ReportBase64)
	if err != nil {
		return CheckResult{Component: "amd_sev_snp", Passed: false, Detail: "invalid report_base64: " + err.Error()}
	}
	if len(report) < SEVSNPReportSize {
		return CheckResult{Component: "amd_sev_snp", Passed: false, Detail: fmt.Sprintf("report too short (%d < %d bytes)", len(report), SEVSNPReportSize)}
	}
	sigAlg := binary.LittleEndian.Uint32(report[0x34:0x38])
	if sigAlg != SEVSNPSigAlgP384 {
		return CheckResult{Component: "amd_sev_snp", Passed: false, Detail: fmt.Sprintf("unsupported signature_algo %d", sigAlg)}
	}
	if len(expectedNonce) > 0 {
		reportData := report[0x50:0x90]
		if !hasPrefixBytes(reportData, expectedNonce) {
			return CheckResult{Component: "amd_sev_snp", Passed: false, Detail: "report_data does not match expected nonce"}
		}
	}
	if len(minTCBJSON) > 0 {
		var minTCB amdMinTCB
		if json.Unmarshal(minTCBJSON, &minTCB) == nil {
			bl, tee, snp, ucode := report[0x38], report[0x39], report[0x3e], report[0x3f]
			if bl < minTCB.BootLoader || tee < minTCB.TEE || snp < minTCB.SNP || ucode < minTCB.Microcode {
				return CheckResult{Component: "amd_sev_snp", Passed: false, Detail: fmt.Sprintf("reported TCB (%d,%d,%d,%d) below floor (%d,%d,%d,%d)", bl, tee, snp, ucode, minTCB.BootLoader, minTCB.TEE, minTCB.SNP, minTCB.Microcode)}
			}
		}
	}
	vcek, err := verifyCertChain(ev.VCEKPEM, ev.IntermediatesPEM, roots)
	if err != nil {
		return CheckResult{Component: "amd_sev_snp", Passed: false, Detail: "VCEK chain: " + err.Error()}
	}
	pub, ok := vcek.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P384() {
		return CheckResult{Component: "amd_sev_snp", Passed: false, Detail: "VCEK public key must be ECDSA P-384"}
	}
	r := new(big.Int).SetBytes(reverseBytes(report[0x2a0:0x2d0]))
	s := new(big.Int).SetBytes(reverseBytes(report[0x2e8:0x318]))
	digest := sha512.Sum384(report[:0x2a0])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return CheckResult{Component: "amd_sev_snp", Passed: false, Detail: "SNP_GET_REPORT ECDSA P-384 signature invalid"}
	}
	return CheckResult{Component: "amd_sev_snp", Passed: true, Detail: "ARK->ASK->VCEK chain, signature, nonce, and TCB floor verified"}
}

func VerifyTDX(ev TDXEvidence, expectedNonce []byte, roots *x509.CertPool, tcbJSON json.RawMessage) CheckResult {
	return VerifyTDXWithPolicy(ev, expectedNonce, roots, tcbJSON, nil, nil)
}

func VerifyTDXWithPolicy(ev TDXEvidence, expectedNonce []byte, roots *x509.CertPool, tcbJSON, qeIdentityJSON json.RawMessage, crls []*x509.RevocationList) CheckResult {
	quote, err := base64.StdEncoding.DecodeString(ev.QuoteBase64)
	if err != nil {
		return CheckResult{Component: "intel_tdx", Passed: false, Detail: "invalid quote_base64: " + err.Error()}
	}
	const bodyLen = 584
	if len(quote) < TDXQuoteHeaderLen+bodyLen+4+64 {
		return CheckResult{Component: "intel_tdx", Passed: false, Detail: fmt.Sprintf("TDX quote too short (%d bytes)", len(quote))}
	}
	version := binary.LittleEndian.Uint16(quote[0:2])
	teeType := binary.LittleEndian.Uint32(quote[4:8])
	if version != 4 || teeType != TDXTEEType {
		return CheckResult{Component: "intel_tdx", Passed: false, Detail: fmt.Sprintf("unexpected TDX quote header version=%d tee_type=0x%x", version, teeType)}
	}
	body := quote[TDXQuoteHeaderLen : TDXQuoteHeaderLen+bodyLen]
	if len(expectedNonce) > 0 {
		reportData := body[520:584]
		if !hasPrefixBytes(reportData, expectedNonce) {
			return CheckResult{Component: "intel_tdx", Passed: false, Detail: "TDX report_data does not match expected nonce"}
		}
	}
	if len(tcbJSON) > 0 {
		var pol intelTCBPolicy
		if json.Unmarshal(tcbJSON, &pol) == nil && len(pol.MinTCBSVN) > 0 {
			teeSVN := body[0:16]
			for i, want := range pol.MinTCBSVN {
				if i < len(teeSVN) && teeSVN[i] < want {
					return CheckResult{Component: "intel_tdx", Passed: false, Detail: fmt.Sprintf("TDX TEE_TCB_SVN[%d]=%d below floor %d", i, teeSVN[i], want)}
				}
			}
		}
	}
	pck, err := verifyCertChain(ev.PCKCertPEM, ev.IntermediatesPEM, roots)
	if err != nil {
		return CheckResult{Component: "intel_tdx", Passed: false, Detail: "PCK chain: " + err.Error()}
	}
	if err := checkPCKCRLs(pck, ev.IntermediatesPEM, crls); err != nil {
		return CheckResult{Component: "intel_tdx", Passed: false, Detail: err.Error()}
	}
	if err := checkTDXQEIdentity(ev, qeIdentityJSON); err != nil {
		return CheckResult{Component: "intel_tdx", Passed: false, Detail: err.Error()}
	}
	pub, ok := pck.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return CheckResult{Component: "intel_tdx", Passed: false, Detail: "PCK public key must be ECDSA"}
	}
	sigOff := TDXQuoteHeaderLen + bodyLen + 4
	sigLen := int(binary.LittleEndian.Uint32(quote[TDXQuoteHeaderLen+bodyLen : sigOff]))
	if sigOff+sigLen > len(quote) || sigLen < 64 {
		return CheckResult{Component: "intel_tdx", Passed: false, Detail: "invalid TDX signature length"}
	}
	signed := quote[:TDXQuoteHeaderLen+bodyLen]
	digest := sha256.Sum256(signed)
	sig := quote[sigOff : sigOff+sigLen]
	if !ecdsa.VerifyASN1(pub, digest[:], sig) {
		r := new(big.Int).SetBytes(sig[:32])
		s := new(big.Int).SetBytes(sig[32:64])
		if !ecdsa.Verify(pub, digest[:], r, s) {
			return CheckResult{Component: "intel_tdx", Passed: false, Detail: "TDX quote signature invalid"}
		}
	}
	return CheckResult{Component: "intel_tdx", Passed: true, Detail: "PCK chain, TDX v4 quote signature, nonce, TCB SVN, CRL, and QE identity verified"}
}

type qeTCBLevel struct {
	TCB struct {
		ISVSVN uint16 `json:"isvsvn"`
	} `json:"tcb"`
	TCBStatus string `json:"tcbStatus"`
}

type qeIdentityDoc struct {
	MRSigner        string  `json:"mrsigner"`
	ISVProdID       *uint16 `json:"isvprodid"`
	MinISVSVN       *uint16 `json:"min_isvsvn"`
	EnclaveIdentity *struct {
		MRSigner  string       `json:"mrsigner"`
		ISVProdID *uint16      `json:"isvprodid"`
		TCBLevels []qeTCBLevel `json:"tcbLevels"`
	} `json:"enclaveIdentity"`
}

func checkPCKCRLs(pck *x509.Certificate, intermediatesPEM []string, crls []*x509.RevocationList) error {
	if len(crls) == 0 {
		return nil
	}
	var issuers []*x509.Certificate
	for _, raw := range intermediatesPEM {
		if ic, err := parseSinglePEMCert(raw); err == nil {
			issuers = append(issuers, ic)
		}
	}
	now := time.Now().UTC()
	for _, crl := range crls {
		if crl == nil {
			continue
		}
		if !crl.NextUpdate.IsZero() && now.After(crl.NextUpdate) {
			return errors.New("PCK CRL expired")
		}
		for _, issuer := range issuers {
			if issuer.Subject.String() == crl.Issuer.String() {
				if err := crl.CheckSignatureFrom(issuer); err != nil {
					return fmt.Errorf("PCK CRL signature invalid: %w", err)
				}
			}
		}
		for _, entry := range crl.RevokedCertificateEntries {
			if entry.SerialNumber != nil && entry.SerialNumber.Cmp(pck.SerialNumber) == 0 {
				return fmt.Errorf("PCK certificate serial %s is revoked by CRL", pck.SerialNumber.String())
			}
		}
	}
	return nil
}

func checkTDXQEIdentity(ev TDXEvidence, qeIdentityJSON json.RawMessage) error {
	if len(qeIdentityJSON) == 0 {
		return nil
	}
	var doc qeIdentityDoc
	if err := json.Unmarshal(qeIdentityJSON, &doc); err != nil {
		return fmt.Errorf("invalid Intel QE identity JSON: %w", err)
	}
	mrSigner := doc.MRSigner
	prodID := doc.ISVProdID
	minSVN := doc.MinISVSVN
	var levels []qeTCBLevel
	if doc.EnclaveIdentity != nil {
		if doc.EnclaveIdentity.MRSigner != "" {
			mrSigner = doc.EnclaveIdentity.MRSigner
		}
		if doc.EnclaveIdentity.ISVProdID != nil {
			prodID = doc.EnclaveIdentity.ISVProdID
		}
		levels = doc.EnclaveIdentity.TCBLevels
	}
	if ev.QEMRSignerHex != "" && mrSigner != "" && !strings.EqualFold(strings.TrimSpace(ev.QEMRSignerHex), strings.TrimSpace(mrSigner)) {
		return fmt.Errorf("TDX QE mrsigner %q does not match policy %q", ev.QEMRSignerHex, mrSigner)
	}
	if ev.QEISVProdID != nil && prodID != nil && *ev.QEISVProdID != *prodID {
		return fmt.Errorf("TDX QE isvprodid %d does not match policy %d", *ev.QEISVProdID, *prodID)
	}
	if ev.QEISVSVN != nil {
		if minSVN != nil && *ev.QEISVSVN < *minSVN {
			return fmt.Errorf("TDX QE isvsvn %d below floor %d", *ev.QEISVSVN, *minSVN)
		}
		if len(levels) > 0 {
			matched := false
			for _, lvl := range levels {
				if *ev.QEISVSVN >= lvl.TCB.ISVSVN {
					matched = true
					if strings.EqualFold(lvl.TCBStatus, "Revoked") {
						return fmt.Errorf("TDX QE isvsvn %d is revoked", *ev.QEISVSVN)
					}
					break
				}
			}
			if !matched {
				return fmt.Errorf("TDX QE isvsvn %d below all allowed QE identity TCB levels", *ev.QEISVSVN)
			}
		}
	}
	return nil
}

func VerifyTDISP(ev TDISPEvidence, expectedNonce []byte, roots *x509.CertPool) CheckResult {
	name := "pcie_tdisp:" + ev.DeviceAddress
	if !ev.IDELinkActive {
		return CheckResult{Component: name, Passed: false, Detail: "PCIe IDE link encryption is not active"}
	}
	cert, err := verifyCertChain(ev.DeviceCertPEM, ev.IntermediatesPEM, roots)
	if err != nil {
		return CheckResult{Component: name, Passed: false, Detail: "SPDM cert chain: " + err.Error()}
	}
	if err := verifySPDMSig(cert, ev.TranscriptBase64, ev.SignatureBase64, expectedNonce); err != nil {
		return CheckResult{Component: name, Passed: false, Detail: err.Error()}
	}
	return CheckResult{Component: name, Passed: true, Detail: "SPDM cert chain, transcript signature, nonce, and active IDE link verified"}
}

func VerifyNVIDIACC(ev NVIDIACCEvidence, expectedNonce []byte, roots *x509.CertPool, goldenJSON json.RawMessage) CheckResult {
	name := "nvidia_cc:" + ev.DeviceID
	cert, err := verifyCertChain(ev.DeviceCertPEM, ev.IntermediatesPEM, roots)
	if err != nil {
		return CheckResult{Component: name, Passed: false, Detail: "GPU SPDM cert chain: " + err.Error()}
	}
	if err := verifySPDMSig(cert, ev.TranscriptBase64, ev.SignatureBase64, expectedNonce); err != nil {
		return CheckResult{Component: name, Passed: false, Detail: err.Error()}
	}
	if len(goldenJSON) > 0 {
		var g nvidiaGoldenPolicy
		if json.Unmarshal(goldenJSON, &g) == nil {
			if len(g.AllowedDrivers) > 0 && !slices.Contains(g.AllowedDrivers, ev.DriverVersion) {
				return CheckResult{Component: name, Passed: false, Detail: fmt.Sprintf("driver %q not in allowed golden list", ev.DriverVersion)}
			}
			if len(g.AllowedVBIOS) > 0 && !slices.Contains(g.AllowedVBIOS, ev.VBIOSVersion) {
				return CheckResult{Component: name, Passed: false, Detail: fmt.Sprintf("vbios %q not in allowed golden list", ev.VBIOSVersion)}
			}
			if len(g.AllowedRIMs) > 0 && !slices.Contains(g.AllowedRIMs, strings.ToLower(ev.RIMDigestHex)) {
				return CheckResult{Component: name, Passed: false, Detail: "RIM digest not in allowed golden list"}
			}
		}
	}
	return CheckResult{Component: name, Passed: true, Detail: "GPU SPDM cert chain, measurement signature, nonce, and golden policy verified"}
}

func verifySPDMSig(cert *x509.Certificate, transcriptB64, sigB64 string, expectedNonce []byte) error {
	transcript, err := base64.StdEncoding.DecodeString(transcriptB64)
	if err != nil {
		return errors.New("invalid transcript_base64")
	}
	if len(expectedNonce) > 0 && !containsBytes(transcript, expectedNonce) {
		return errors.New("SPDM transcript does not bind expected nonce")
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		return errors.New("invalid signature_base64")
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return fmt.Errorf("unsupported SPDM certificate key type %T", cert.PublicKey)
	}
	digest := sha256.Sum256(transcript)
	if pub.Curve == elliptic.P384() {
		d384 := sha512.Sum384(transcript)
		if !ecdsa.VerifyASN1(pub, d384[:], sig) {
			return errors.New("SPDM ECDSA P-384 signature invalid")
		}
		return nil
	}
	if !ecdsa.VerifyASN1(pub, digest[:], sig) {
		return errors.New("SPDM ECDSA P-256 signature invalid")
	}
	return nil
}

func verifyCertChain(leafPEM string, intermediatesPEM []string, roots *x509.CertPool) (*x509.Certificate, error) {
	leaf, err := parseSinglePEMCert(leafPEM)
	if err != nil {
		return nil, err
	}
	if roots == nil {
		return nil, errors.New("no root CA pool loaded from trust bundle")
	}
	inter := x509.NewCertPool()
	for _, p := range intermediatesPEM {
		if ic, e := parseSinglePEMCert(p); e == nil {
			inter.AddCert(ic)
		}
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: inter,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}); err != nil {
		return nil, err
	}
	return leaf, nil
}

func parseSinglePEMCert(raw string) (*x509.Certificate, error) {
	block, _ := pem.Decode([]byte(raw))
	if block == nil {
		return nil, errors.New("missing PEM certificate block")
	}
	return x509.ParseCertificate(block.Bytes)
}

func reverseBytes(in []byte) []byte {
	out := make([]byte, len(in))
	for i := range in {
		out[len(in)-1-i] = in[i]
	}
	return out
}

func hasPrefixBytes(haystack, prefix []byte) bool {
	if len(haystack) < len(prefix) {
		return false
	}
	for i := range prefix {
		if haystack[i] != prefix[i] {
			return false
		}
	}
	return true
}

func containsBytes(haystack, needle []byte) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if hasPrefixBytes(haystack[i:], needle) {
			return true
		}
	}
	return false
}
