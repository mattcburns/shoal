// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent/tpm"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives/trustdir"
)

const (
	algSHA1   uint16 = 0x0004
	algSHA256 uint16 = 0x000B
	algSHA384 uint16 = 0x000C

	maxTPMSPCRSelectCount = 16
	maxTPMSPCRMaskBytes   = 16
	maxTPMS2BBytes        = 4096
	maxTCGSpecBytes       = 65536
	maxTCGDigestCount     = 16
	maxTCGDigestBytes     = 64
	maxTCGEventBytes      = 1 << 20
)

type VerifierOptions struct {
	Mode        string
	ExternalURL string
	ExternalCmd string
}

type Verifier struct {
	opts VerifierOptions
}

func NewVerifier(opts VerifierOptions) (*Verifier, error) {
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		switch {
		case strings.TrimSpace(opts.ExternalURL) != "":
			mode = "http"
		case strings.TrimSpace(opts.ExternalCmd) != "":
			mode = "exec"
		default:
			mode = "builtin"
		}
	}
	switch mode {
	case "builtin":
	case "http":
		if strings.TrimSpace(opts.ExternalURL) == "" {
			return nil, fmt.Errorf("attest: SHOAL_ATTEST_VERIFIER=http requires SHOAL_ATTEST_VERIFIER_URL")
		}
	case "exec":
		if strings.TrimSpace(opts.ExternalCmd) == "" {
			return nil, fmt.Errorf("attest: SHOAL_ATTEST_VERIFIER=exec requires SHOAL_ATTEST_VERIFIER_CMD")
		}
		if _, _, err := secrets.ParseExecCommand(opts.ExternalCmd); err != nil {
			return nil, fmt.Errorf("attest: invalid SHOAL_ATTEST_VERIFIER_CMD: %w", err)
		}
	default:
		return nil, fmt.Errorf("attest: unknown verifier mode %q (want builtin, http, or exec)", opts.Mode)
	}
	opts.Mode = mode
	return &Verifier{opts: opts}, nil
}

func (v *Verifier) Mode() string {
	if v == nil {
		return "builtin"
	}
	return v.opts.Mode
}

type parsedQuote struct {
	extraData []byte
	hashAlg   uint16
	pcrs      []int
	pcrDigest []byte
}

func parseTPMSAttest(raw []byte) (parsedQuote, error) {
	r := bytes.NewReader(raw)
	var magic uint32
	if err := binary.Read(r, binary.BigEndian, &magic); err != nil {
		return parsedQuote{}, fmt.Errorf("attest: read magic: %w", err)
	}
	if magic != tpm.AttestMagic {
		return parsedQuote{}, fmt.Errorf("attest: invalid TPMS_ATTEST magic 0x%08x", magic)
	}
	var typ uint16
	if err := binary.Read(r, binary.BigEndian, &typ); err != nil {
		return parsedQuote{}, fmt.Errorf("attest: read type: %w", err)
	}
	if typ != tpm.AttestQuote {
		return parsedQuote{}, fmt.Errorf("attest: unexpected attest type 0x%04x", typ)
	}
	if _, err := read2B(r); err != nil {
		return parsedQuote{}, fmt.Errorf("attest: read qualifiedSigner: %w", err)
	}
	extra, err := read2B(r)
	if err != nil {
		return parsedQuote{}, fmt.Errorf("attest: read extraData: %w", err)
	}
	var clock uint64
	var resetCnt, restartCnt uint32
	var safe byte
	if err := binary.Read(r, binary.BigEndian, &clock); err != nil {
		return parsedQuote{}, err
	}
	if err := binary.Read(r, binary.BigEndian, &resetCnt); err != nil {
		return parsedQuote{}, err
	}
	if err := binary.Read(r, binary.BigEndian, &restartCnt); err != nil {
		return parsedQuote{}, err
	}
	if err := binary.Read(r, binary.BigEndian, &safe); err != nil {
		return parsedQuote{}, err
	}
	var fwVersion uint64
	if err := binary.Read(r, binary.BigEndian, &fwVersion); err != nil {
		return parsedQuote{}, fmt.Errorf("attest: read firmwareVersion: %w", err)
	}
	var selCount uint32
	if err := binary.Read(r, binary.BigEndian, &selCount); err != nil {
		return parsedQuote{}, fmt.Errorf("attest: read pcr selection count: %w", err)
	}
	if selCount > maxTPMSPCRSelectCount {
		return parsedQuote{}, fmt.Errorf("attest: pcr selection count %d exceeds limit", selCount)
	}
	var pq parsedQuote
	pq.extraData = extra
	var maskBuf [maxTPMSPCRMaskBytes]byte
	for i := range selCount {
		var alg uint16
		var sz byte
		if err := binary.Read(r, binary.BigEndian, &alg); err != nil {
			return parsedQuote{}, err
		}
		if err := binary.Read(r, binary.BigEndian, &sz); err != nil {
			return parsedQuote{}, err
		}
		if int(sz) > maxTPMSPCRMaskBytes || int(sz) > r.Len() {
			return parsedQuote{}, fmt.Errorf("attest: pcr mask size %d exceeds limit", sz)
		}
		mask := maskBuf[:int(sz)]
		if _, err := io.ReadFull(r, mask); err != nil {
			return parsedQuote{}, err
		}
		if i == 0 {
			pq.hashAlg = alg
		}
		for bi, mb := range mask {
			for bit := range 8 {
				if mb&(1<<uint(bit)) != 0 {
					pq.pcrs = append(pq.pcrs, bi*8+bit)
				}
			}
		}
	}
	digest, err := read2B(r)
	if err != nil {
		return parsedQuote{}, fmt.Errorf("attest: read pcrDigest: %w", err)
	}
	pq.pcrDigest = digest
	return pq, nil
}

func read2B(r *bytes.Reader) ([]byte, error) {
	var n uint16
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	if n > maxTPMS2BBytes || int(n) > r.Len() {
		return nil, fmt.Errorf("attest: 2B field size %d exceeds limit", n)
	}
	if n == 0 {
		return []byte{}, nil
	}
	var buf [maxTPMS2BBytes]byte
	if _, err := io.ReadFull(r, buf[:n]); err != nil {
		return nil, err
	}
	return bytes.Clone(buf[:n]), nil
}

func verifyQuoteSignature(akDER, attestBytes, sigBytes []byte, hashAlg string) error {
	pubAny, err := x509.ParsePKIXPublicKey(akDER)
	if err != nil {
		return fmt.Errorf("parse AK public key: %w", err)
	}
	var digest []byte
	var ch crypto.Hash
	if strings.EqualFold(hashAlg, "sha384") {
		s := sha512.Sum384(attestBytes)
		digest = s[:]
		ch = crypto.SHA384
	} else {
		s := sha256.Sum256(attestBytes)
		digest = s[:]
		ch = crypto.SHA256
	}
	switch pub := pubAny.(type) {
	case *ecdsa.PublicKey:
		if !ecdsa.VerifyASN1(pub, digest, sigBytes) {
			return errors.New("ecdsa quote signature invalid")
		}
		return nil
	case *rsa.PublicKey:
		if err := rsa.VerifyPKCS1v15(pub, ch, digest, sigBytes); err == nil {
			return nil
		}
		if err := rsa.VerifyPSS(pub, ch, digest, sigBytes, nil); err == nil {
			return nil
		}
		return errors.New("rsa quote signature invalid")
	default:
		return fmt.Errorf("unsupported AK key type %T", pubAny)
	}
}

func (v *Verifier) VerifyTPM(ctx context.Context, ev tpm.AttestEvidence, expectedNonceHex string, pol Policy, mat trustdir.Material) Receipt {
	now := time.Now().UTC()
	rec := Receipt{
		Kind:     "tpm",
		PolicyID: pol.ID,
		NonceHex: expectedNonceHex,
		PCRs:     ev.PCRs,
		IssuedAt: now,
		Passed:   true,
	}
	addCheck := func(name string, ok bool, detail string) {
		rec.Checks = append(rec.Checks, CheckDetail{Name: name, Passed: ok, Detail: detail})
		if !ok {
			rec.Passed = false
		}
	}

	if v.Mode() == "http" || v.Mode() == "exec" {
		ext := v.VerifyExternal(ctx, "tpm", ev, expectedNonceHex, pol, nil)
		rec.ExternalVerdict = &ext
		addCheck("external_verifier", ext.Passed, ext.Verifier+": "+ext.Detail)
		return rec
	}

	attBytes, err := base64.StdEncoding.DecodeString(ev.AttestBytesBase64)
	if err != nil {
		addCheck("attest_decode", false, "invalid attest_bytes_base64: "+err.Error())
		return rec
	}
	sigBytes, err := base64.StdEncoding.DecodeString(ev.SignatureBase64)
	if err != nil {
		addCheck("signature_decode", false, "invalid signature_base64: "+err.Error())
		return rec
	}
	akDER, err := base64.StdEncoding.DecodeString(ev.AKPublicDERBase64)
	if err != nil {
		addCheck("ak_decode", false, "invalid ak_public_der_base64: "+err.Error())
		return rec
	}

	pq, err := parseTPMSAttest(attBytes)
	if err != nil {
		addCheck("tpms_attest", false, err.Error())
		return rec
	}
	addCheck("tpms_attest", true, fmt.Sprintf("magic=0x%08x type=quote pcrs=%v", tpm.AttestMagic, pq.pcrs))

	wantNonce, err := hex.DecodeString(strings.TrimSpace(expectedNonceHex))
	if err != nil || len(wantNonce) == 0 || !bytes.Equal(pq.extraData, wantNonce) {
		addCheck("nonce_freshness", false, "quote extraData does not match expected nonce")
	} else {
		addCheck("nonce_freshness", true, "quote bound to fresh nonce")
	}

	bank := ev.HashAlg
	if bank == "" {
		bank = ev.PCRBank
	}
	if bank == "" {
		bank = "sha256"
	}
	if err := verifyQuoteSignature(akDER, attBytes, sigBytes, bank); err != nil {
		addCheck("quote_signature", false, err.Error())
	} else {
		addCheck("quote_signature", true, "AK signature verified ("+bank+")")
	}

	pcrDigestOK, pcrDigestDetail := verifyPCRDigest(pq, ev.PCRs, bank)
	addCheck("pcr_digest", pcrDigestOK, pcrDigestDetail)

	if ev.EKCertDERBase64 != "" {
		ekDER, decErr := base64.StdEncoding.DecodeString(ev.EKCertDERBase64)
		if decErr != nil {
			addCheck("ek_cert", false, "invalid ek_cert_der_base64")
		} else {
			ekCert, parseErr := x509.ParseCertificate(bytes.TrimRight(ekDER, "\x00"))
			if parseErr != nil {
				addCheck("ek_cert", false, "parse EK cert: "+parseErr.Error())
			} else {
				rec.EKSubject = ekCert.Subject.CommonName
				if rec.EKSubject == "" {
					rec.EKSubject = ekCert.Issuer.CommonName
				}
				if mat.TPMCAs != nil {
					intermediates := x509.NewCertPool()
					for _, b64 := range ev.EKChainDERBase64 {
						if d, e := base64.StdEncoding.DecodeString(b64); e == nil {
							if ic, ce := x509.ParseCertificate(d); ce == nil {
								intermediates.AddCert(ic)
							}
						}
					}
					if _, vErr := ekCert.Verify(x509.VerifyOptions{
						Roots:         mat.TPMCAs,
						Intermediates: intermediates,
						KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
					}); vErr != nil {
						addCheck("ek_cert_chain", !pol.RequireEKCert, "EK chain verification failed: "+vErr.Error())
					} else {
						rec.EKVerified = true
						addCheck("ek_cert_chain", true, "EK certificate verified against trust bundle")
					}
				} else if pol.RequireEKCert {
					addCheck("ek_cert_chain", false, "policy requires EK cert chain but no tpm_cas loaded")
				}
				if len(pol.AllowedEKVendors) > 0 {
					matched := false
					subLower := strings.ToLower(ekCert.Issuer.String() + " " + ekCert.Subject.String())
					for _, av := range pol.AllowedEKVendors {
						if strings.Contains(subLower, strings.ToLower(av)) {
							matched = true
							break
						}
					}
					addCheck("ek_vendor", matched, fmt.Sprintf("allowed=%v subject=%q", pol.AllowedEKVendors, ekCert.Subject.String()))
				}
			}
		}
	} else if pol.RequireEKCert {
		addCheck("ek_cert", false, "policy requires EK certificate but none provided")
	}

	if ev.EventLogBase64 == "" {
		addCheck("event_log", false, "TCG event log missing from TPM evidence")
	} else {
		logBytes, err := base64.StdEncoding.DecodeString(ev.EventLogBase64)
		if err != nil {
			addCheck("event_log", false, "invalid event_log_base64")
		} else {
			replayed, count, sbState, replayErr := replayTCGEventLog(logBytes, bank)
			if replayErr != nil {
				addCheck("event_log", false, "event log replay error: "+replayErr.Error())
			} else {
				rec.EventLogReplayed = true
				rec.EventLogCount = count
				mismatch := ""
				for pcrIdx := range 8 {
					qHex, hasQ := ev.PCRs[pcrIdx]
					rBytes, hasR := replayed[pcrIdx]
					if hasQ && hasR {
						rHex := hex.EncodeToString(rBytes)
						if !strings.EqualFold(qHex, rHex) {
							mismatch = fmt.Sprintf("PCR %d mismatch (quote=%s replay=%s)", pcrIdx, qHex, rHex)
							break
						}
					}
				}
				if mismatch != "" {
					addCheck("event_log_replay", false, mismatch)
				} else {
					addCheck("event_log_replay", true, fmt.Sprintf("replayed %d events across PCR 0-7", count))
				}
				if sbState == "enabled" {
					rec.SecureBootVerified = true
				}
			}
		}
	}

	if strings.EqualFold(ev.SecureBootState, "enabled") {
		rec.SecureBootVerified = true
	}
	if pol.RequireSecureBoot {
		addCheck("secure_boot", rec.SecureBootVerified, "secure_boot_state="+ev.SecureBootState)
	}

	if len(pol.ExpectedPCRs) > 0 {
		for k, want := range pol.ExpectedPCRs {
			idx, err := strconv.Atoi(strings.TrimSpace(k))
			if err != nil {
				addCheck("expected_pcr_"+k, false, "invalid pcr index")
				continue
			}
			got, ok := ev.PCRs[idx]
			if !ok || !strings.EqualFold(got, strings.TrimSpace(want)) {
				addCheck("expected_pcr_"+k, false, fmt.Sprintf("got %q want %q", got, want))
			} else {
				addCheck("expected_pcr_"+k, true, "matched expected digest")
			}
		}
	}

	if pol.MinFirmwareVersion != "" && ev.FirmwareVersion != "" {
		if compareVersions(ev.FirmwareVersion, pol.MinFirmwareVersion) < 0 {
			addCheck("firmware_version", false, fmt.Sprintf("firmware %s < min %s", ev.FirmwareVersion, pol.MinFirmwareVersion))
		} else {
			addCheck("firmware_version", true, fmt.Sprintf("firmware %s >= min %s", ev.FirmwareVersion, pol.MinFirmwareVersion))
		}
	}

	return rec
}

func verifyPCRDigest(pq parsedQuote, pcrs map[int]string, bank string) (ok bool, detail string) {
	sorted := append([]int(nil), pq.pcrs...)
	sort.Ints(sorted)
	var concat []byte
	for _, idx := range sorted {
		hexStr, ok := pcrs[idx]
		if !ok {
			return false, fmt.Sprintf("missing PCR %d value in evidence", idx)
		}
		raw, err := hex.DecodeString(strings.TrimSpace(hexStr))
		if err != nil {
			return false, fmt.Sprintf("invalid hex for PCR %d", idx)
		}
		concat = append(concat, raw...)
	}
	var got []byte
	if strings.EqualFold(bank, "sha384") {
		s := sha512.Sum384(concat)
		got = s[:]
	} else {
		s := sha256.Sum256(concat)
		got = s[:]
	}
	if !bytes.Equal(got, pq.pcrDigest) {
		return false, "recomputed PCR digest does not match TPMS_ATTEST"
	}
	return true, fmt.Sprintf("matched %d quoted PCRs", len(sorted))
}

func replayTCGEventLog(data []byte, bank string) (pcrs map[int][]byte, count int, secureBootState string, err error) {
	wantAlg := algSHA256
	digestLen := 32
	if strings.EqualFold(bank, "sha384") {
		wantAlg = algSHA384
		digestLen = 48
	}
	pcrs = make(map[int][]byte)
	r := bytes.NewReader(data)
	var headerPCR, headerType uint32
	if err := binary.Read(r, binary.LittleEndian, &headerPCR); err != nil {
		return nil, 0, "", err
	}
	if err := binary.Read(r, binary.LittleEndian, &headerType); err != nil {
		return nil, 0, "", err
	}
	var sha1Skip [20]byte
	if _, err := io.ReadFull(r, sha1Skip[:]); err != nil {
		return nil, 0, "", err
	}
	var specLen uint32
	if err := binary.Read(r, binary.LittleEndian, &specLen); err != nil {
		return nil, 0, "", err
	}
	if specLen > maxTCGSpecBytes || int(specLen) > r.Len() {
		return nil, 0, "", fmt.Errorf("event log spec size %d exceeds limit", specLen)
	}
	specData := make([]byte, int(specLen))
	if _, err := io.ReadFull(r, specData); err != nil {
		return nil, 0, "", err
	}
	if !bytes.Contains(specData, []byte("Spec ID Event03")) {
		return nil, 0, "", errors.New("unsupported legacy TCG event log (expected Spec ID Event03 crypto-agile)")
	}
	algSizes := map[uint16]int{
		algSHA1:   20,
		algSHA256: 32,
		algSHA384: 48,
	}
	if len(specData) >= 28 {
		sr := bytes.NewReader(specData[24:])
		var numAlgs uint32
		if binary.Read(sr, binary.LittleEndian, &numAlgs) == nil && numAlgs <= maxTCGDigestCount {
			for range numAlgs {
				var aID, aSz uint16
				if binary.Read(sr, binary.LittleEndian, &aID) == nil && binary.Read(sr, binary.LittleEndian, &aSz) == nil {
					if aSz > 0 && aSz <= maxTCGDigestBytes {
						algSizes[aID] = int(aSz)
					}
				}
			}
		}
	}

	utf16SecureBoot := []byte("S\x00e\x00c\x00u\x00r\x00e\x00B\x00o\x00o\x00t\x00")
	startupLocalityPrefix := []byte("StartupLocality\x00")
	var digestBuf [maxTCGDigestBytes]byte

	for r.Len() > 0 {
		var pcrIdx, evType, dCount uint32
		if err := binary.Read(r, binary.LittleEndian, &pcrIdx); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, 0, "", err
		}
		if err := binary.Read(r, binary.LittleEndian, &evType); err != nil {
			return nil, 0, "", err
		}
		if err := binary.Read(r, binary.LittleEndian, &dCount); err != nil {
			return nil, 0, "", err
		}
		if dCount > maxTCGDigestCount {
			return nil, 0, "", fmt.Errorf("event log digest count %d exceeds limit", dCount)
		}
		var matchedDigest []byte
		for range dCount {
			var algID uint16
			if err := binary.Read(r, binary.LittleEndian, &algID); err != nil {
				return nil, 0, "", err
			}
			sz, ok := algSizes[algID]
			if !ok {
				return nil, 0, "", fmt.Errorf("unknown digest algorithm 0x%04x in event log", algID)
			}
			if sz <= 0 || sz > maxTCGDigestBytes || sz > r.Len() {
				return nil, 0, "", fmt.Errorf("event log digest size %d exceeds limit", sz)
			}
			d := digestBuf[:sz]
			if _, err := io.ReadFull(r, d); err != nil {
				return nil, 0, "", err
			}
			if algID == wantAlg && pcrIdx < 24 {
				matchedDigest = append(matchedDigest[:0], d...)
			}
		}
		var evSz uint32
		if err := binary.Read(r, binary.LittleEndian, &evSz); err != nil {
			return nil, 0, "", err
		}
		if evSz > maxTCGEventBytes || int(evSz) > r.Len() {
			return nil, 0, "", fmt.Errorf("event log event size %d exceeds limit", evSz)
		}
		evData := make([]byte, int(evSz))
		if _, err := io.ReadFull(r, evData); err != nil {
			return nil, 0, "", err
		}
		if evType == 3 {
			if bytes.HasPrefix(evData, startupLocalityPrefix) && len(evData) > len(startupLocalityPrefix) {
				if _, exists := pcrs[0]; !exists {
					if loc := evData[len(startupLocalityPrefix)]; loc != 0 {
						init := make([]byte, digestLen)
						init[digestLen-1] = loc
						pcrs[0] = init
					}
				}
			}
		} else if len(matchedDigest) > 0 && pcrIdx < 24 {
			idx := int(pcrIdx)
			cur, exists := pcrs[idx]
			if !exists {
				cur = make([]byte, digestLen)
			}
			var combined []byte
			combined = append(combined, cur...)
			combined = append(combined, matchedDigest...)
			if wantAlg == algSHA384 {
				s := sha512.Sum384(combined)
				pcrs[idx] = s[:]
			} else {
				s := sha256.Sum256(combined)
				pcrs[idx] = s[:]
			}
		}
		if pcrIdx == 7 && (bytes.Contains(evData, utf16SecureBoot) || bytes.Contains(evData, []byte("SecureBoot"))) {
			if len(evData) > 0 && evData[len(evData)-1] == 1 {
				secureBootState = "enabled"
			}
		}
		count++
	}
	return pcrs, count, secureBootState, nil
}

func compareVersions(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(strings.TrimSpace(a), "v"), ".")
	pb := strings.Split(strings.TrimPrefix(strings.TrimSpace(b), "v"), ".")
	maxLen := max(len(pa), len(pb))
	for i := range maxLen {
		var va, vb int
		if i < len(pa) {
			va, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(pb[i])
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	return 0
}
