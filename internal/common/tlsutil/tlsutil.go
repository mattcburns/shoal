// SPDX-License-Identifier: AGPL-3.0-or-later

package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

type PQCMode string

const (
	PQCModeHybrid PQCMode = "hybrid"
	PQCModeStrict PQCMode = "strict_pq"
	PQCModeCNSA2  PQCMode = "cnsa2"
)

func ParsePQCMode(raw string) (PQCMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(PQCModeHybrid):
		return PQCModeHybrid, nil
	case string(PQCModeStrict):
		return PQCModeStrict, nil
	case string(PQCModeCNSA2):
		return PQCModeCNSA2, nil
	default:
		return "", fmt.Errorf("tlsutil: invalid PQC mode %q (want hybrid, strict_pq, or cnsa2)", raw)
	}
}

func HybridCurves() []tls.CurveID {
	return []tls.CurveID{
		tls.MLKEM1024,
		tls.SecP384r1MLKEM1024,
		tls.X25519MLKEM768,
		tls.SecP256r1MLKEM768,
	}
}

func CNSA2Curves() []tls.CurveID {
	return []tls.CurveID{
		tls.MLKEM1024,
		tls.SecP384r1MLKEM1024,
	}
}

type CertCryptoAssessment struct {
	PublicKeyAlgorithm string   `json:"public_key_algorithm,omitempty"`
	SignatureAlgorithm string   `json:"signature_algorithm,omitempty"`
	Severity           string   `json:"severity"`
	Warnings           []string `json:"warnings,omitempty"`
}

func escalateSeverity(cur, next string) string {
	switch next {
	case "fail":
		return "fail"
	case "warn":
		if cur == "fail" {
			return cur
		}
		return "warn"
	default:
		if cur == "" {
			return "ok"
		}
		return cur
	}
}

func AnalyzeCertCrypto(cert *x509.Certificate) CertCryptoAssessment {
	return AnalyzeCertCryptoForMode(cert, PQCModeStrict)
}

func AnalyzeCertCryptoForMode(cert *x509.Certificate, mode PQCMode) CertCryptoAssessment {
	strictPQC := mode == PQCModeStrict || mode == PQCModeCNSA2
	out := CertCryptoAssessment{Severity: "ok"}
	if cert == nil {
		return out
	}
	out.SignatureAlgorithm = cert.SignatureAlgorithm.String()
	switch pub := cert.PublicKey.(type) {
	case *mldsa.PublicKey:
		out.PublicKeyAlgorithm = pub.Parameters().String()
	case *ecdsa.PublicKey:
		curveName := "unknown"
		if pub.Curve != nil {
			curveName = pub.Curve.Params().Name
		}
		out.PublicKeyAlgorithm = "ECDSA-" + curveName
		switch pub.Curve {
		case elliptic.P384(), elliptic.P521():
		default:
			if strictPQC {
				out.Severity = escalateSeverity(out.Severity, "warn")
				out.Warnings = append(out.Warnings, fmt.Sprintf("deprecated_ecc_curve: %s (migrate to ML-DSA or P-384/P-521)", curveName))
			}
		}
	case *rsa.PublicKey:
		bits := pub.N.BitLen()
		out.PublicKeyAlgorithm = fmt.Sprintf("RSA-%d", bits)
		switch {
		case bits < 2048:
			out.Severity = escalateSeverity(out.Severity, "fail")
			out.Warnings = append(out.Warnings, fmt.Sprintf("weak_rsa_key: RSA-%d (<2048 bits)", bits))
		case bits < 3072:
			if strictPQC {
				out.Severity = escalateSeverity(out.Severity, "warn")
				out.Warnings = append(out.Warnings, fmt.Sprintf("rsa_key_below_3072: RSA-%d (migrate to ML-DSA, P-384/P-521, or RSA>=3072)", bits))
			}
		}
	default:
		out.PublicKeyAlgorithm = cert.PublicKeyAlgorithm.String()
		switch cert.PublicKeyAlgorithm {
		case x509.DSA:
			out.Severity = escalateSeverity(out.Severity, "fail")
			out.Warnings = append(out.Warnings, "banned_dsa_key: DSA is deprecated for immediate mitigation")
		case x509.Ed25519:
			if strictPQC {
				out.Severity = escalateSeverity(out.Severity, "warn")
				out.Warnings = append(out.Warnings, "deprecated_ed25519: Ed25519 flagged for accelerated migration (migrate to ML-DSA or P-384/P-521)")
			}
		default:
		}
	}

	switch cert.SignatureAlgorithm {
	case x509.MD2WithRSA, x509.MD5WithRSA, x509.SHA1WithRSA, x509.DSAWithSHA1, x509.DSAWithSHA256, x509.ECDSAWithSHA1:
		out.Severity = escalateSeverity(out.Severity, "fail")
		out.Warnings = append(out.Warnings, fmt.Sprintf("weak_signature_algorithm: %s", cert.SignatureAlgorithm.String()))
	case x509.PureEd25519:
		if strictPQC {
			out.Severity = escalateSeverity(out.Severity, "warn")
			out.Warnings = append(out.Warnings, "deprecated_ed25519_signature: PureEd25519 certificate signature flagged for accelerated migration")
		}
	default:
	}
	return out
}

func IsPQCCurve(id tls.CurveID) bool {
	switch id {
	case tls.MLKEM1024, tls.SecP384r1MLKEM1024, tls.X25519MLKEM768, tls.SecP256r1MLKEM768:
		return true
	default:
		return false
	}
}

func AssessHandshakeCrypto(version uint16, curve tls.CurveID) (tlsVersion, curveName string, warnings []string) {
	return AssessHandshakeCryptoForMode(version, curve, PQCModeStrict)
}

func AssessHandshakeCryptoForMode(version uint16, curve tls.CurveID, mode PQCMode) (tlsVersion, curveName string, warnings []string) {
	strictPQC := mode == PQCModeStrict || mode == PQCModeCNSA2
	tlsVersion = formatTLSVersion(version)
	curveName = formatCurveID(curve)
	if version != 0 && version != tls.VersionTLS13 {
		warnings = append(warnings, fmt.Sprintf("non_tls13: negotiated %s", tlsVersion))
	}
	if curve != 0 && strictPQC {
		if !IsPQCCurve(curve) {
			warnings = append(warnings, fmt.Sprintf("non_pqc_kex: negotiated classical %s", curveName))
		}
		if curve == tls.CurveP256 || curve == tls.X25519 {
			warnings = append(warnings, fmt.Sprintf("deprecated_ecc_kex: %s flagged for accelerated migration", curveName))
		}
	}
	return tlsVersion, curveName, warnings
}

type ClientOptions struct {
	Surface            string
	Mode               PQCMode
	CAFile             string
	CADir              string
	PinnedCertSHA256   string
	InsecureSkipVerify bool
	IncludeSystemRoots bool
	Logger             *slog.Logger
}

func NormalizeCertSHA256(raw string) (digest []byte, hexStr string, err error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "sha256:")
	s = strings.ReplaceAll(s, ":", "")
	s = strings.ReplaceAll(s, " ", "")
	if s == "" {
		return nil, "", fmt.Errorf("tlsutil: empty certificate sha256 pin")
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return nil, "", fmt.Errorf("tlsutil: invalid certificate sha256 pin %q", raw)
	}
	return b, hex.EncodeToString(b), nil
}

func CertFileSHA256(certFile string) (string, error) {
	data, err := os.ReadFile(strings.TrimSpace(certFile))
	if err != nil {
		return "", fmt.Errorf("tlsutil: read cert file: %w", err)
	}
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return "", fmt.Errorf("tlsutil: parse cert: %w", err)
			}
			sum := sha256.Sum256(cert.Raw)
			return hex.EncodeToString(sum[:]), nil
		}
		data = rest
	}
	return "", fmt.Errorf("tlsutil: no CERTIFICATE block found in %s", certFile)
}

func verifyPinnedChain(cs tls.ConnectionState, wantSum []byte, wantHex string) error {
	if len(cs.PeerCertificates) == 0 {
		return fmt.Errorf("tlsutil: server presented no peer certificates")
	}
	leaf := cs.PeerCertificates[0]
	leafSum := sha256.Sum256(leaf.Raw)
	if subtle.ConstantTimeCompare(leafSum[:], wantSum) == 1 {
		return nil
	}
	for idx := 1; idx < len(cs.PeerCertificates); idx++ {
		cand := cs.PeerCertificates[idx]
		candSum := sha256.Sum256(cand.Raw)
		if subtle.ConstantTimeCompare(candSum[:], wantSum) != 1 {
			continue
		}
		rootPool := x509.NewCertPool()
		rootPool.AddCert(cand)
		interPool := x509.NewCertPool()
		for j := 1; j < len(cs.PeerCertificates); j++ {
			if j != idx {
				interPool.AddCert(cs.PeerCertificates[j])
			}
		}
		opts := x509.VerifyOptions{
			Roots:         rootPool,
			Intermediates: interPool,
			DNSName:       cs.ServerName,
		}
		if _, err := leaf.Verify(opts); err == nil {
			return nil
		}
	}
	return fmt.Errorf("tlsutil: peer certificate sha256 mismatch (got leaf %s, want %s)", hex.EncodeToString(leafSum[:]), wantHex)
}

func ClientConfig(opts ClientOptions) (*tls.Config, error) {
	mode, err := ParsePQCMode(string(opts.Mode))
	if err != nil {
		return nil, err
	}
	surface := strings.TrimSpace(opts.Surface)
	if surface == "" {
		surface = "outbound"
	}
	var wantPin []byte
	var wantPinHex string
	skipVerify := opts.InsecureSkipVerify
	if strings.TrimSpace(opts.PinnedCertSHA256) != "" {
		wantPin, wantPinHex, err = NormalizeCertSHA256(opts.PinnedCertSHA256)
		if err != nil {
			return nil, err
		}
		skipVerify = true
	}
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: skipVerify,
		VerifyConnection: func(cs tls.ConnectionState) error {
			RecordHandshake(surface, cs.Version, cs.CurveID)
			if opts.Logger != nil {
				opts.Logger.Debug("outbound tls handshake",
					"surface", surface,
					"tls_version", formatTLSVersion(cs.Version),
					"curve_id", formatCurveID(cs.CurveID),
				)
			}
			if len(wantPin) > 0 {
				return verifyPinnedChain(cs, wantPin, wantPinHex)
			}
			return nil
		},
	}
	switch mode {
	case PQCModeStrict:
		cfg.MinVersion = tls.VersionTLS13
		cfg.CurvePreferences = HybridCurves()
	case PQCModeCNSA2:
		cfg.MinVersion = tls.VersionTLS13
		cfg.CurvePreferences = CNSA2Curves()
	case PQCModeHybrid:
	}
	if len(wantPin) == 0 {
		pool, perr := loadCAPoolFromSources(opts.CAFile, opts.CADir, opts.IncludeSystemRoots)
		if perr != nil {
			return nil, perr
		}
		if pool != nil {
			cfg.RootCAs = pool
		}
	}
	return cfg, nil
}

func InspectTLSConfig(base *tls.Config, mode PQCMode) (*tls.Config, error) {
	if base == nil {
		return ClientConfig(ClientOptions{
			Surface:            "bmc_cert_inspect",
			Mode:               mode,
			InsecureSkipVerify: true,
		})
	}
	opts := ClientOptions{
		Surface:            "bmc_cert_inspect",
		Mode:               mode,
		InsecureSkipVerify: true,
	}
	cfg, err := ClientConfig(opts)
	if err != nil {
		return nil, err
	}
	cfg.ServerName = base.ServerName
	if base.MinVersion != 0 {
		cfg.MinVersion = base.MinVersion
	}
	if len(base.CurvePreferences) > 0 {
		cfg.CurvePreferences = base.CurvePreferences
	}
	return cfg, nil
}

type ServerOptions struct {
	CertFile     string
	KeyFile      string
	ClientCAFile string
	Mode         PQCMode
	Logger       *slog.Logger
}

func ServerConfig(opts ServerOptions) (*tls.Config, error) {
	mode, err := ParsePQCMode(string(opts.Mode))
	if err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(strings.TrimSpace(opts.CertFile), strings.TrimSpace(opts.KeyFile))
	if err != nil {
		return nil, fmt.Errorf("tlsutil: load server keypair: %w", err)
	}
	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
		VerifyConnection: func(cs tls.ConnectionState) error {
			RecordHandshake("api_server", cs.Version, cs.CurveID)
			if opts.Logger != nil {
				opts.Logger.Debug("inbound tls handshake",
					"surface", "api_server",
					"tls_version", formatTLSVersion(cs.Version),
					"curve_id", formatCurveID(cs.CurveID),
				)
			}
			return nil
		},
	}
	switch mode {
	case PQCModeStrict:
		cfg.CurvePreferences = HybridCurves()
	case PQCModeCNSA2:
		cfg.CurvePreferences = CNSA2Curves()
	case PQCModeHybrid:
	}
	if caFile := strings.TrimSpace(opts.ClientCAFile); caFile != "" {
		pool, err := loadCAPool(caFile, false)
		if err != nil {
			return nil, fmt.Errorf("tlsutil: load client ca: %w", err)
		}
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return cfg, nil
}

func loadCAPoolFromSources(caFile, caDir string, includeSystem bool) (*x509.CertPool, error) {
	caFile = strings.TrimSpace(caFile)
	caDir = strings.TrimSpace(caDir)
	if caFile == "" && caDir == "" {
		return nil, nil
	}
	var pool *x509.CertPool
	if includeSystem || caFile == "" {
		pool, _ = x509.SystemCertPool()
	}
	if pool == nil {
		pool = x509.NewCertPool()
	}
	if caFile != "" {
		pemBytes, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("tlsutil: read ca file: %w", err)
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("tlsutil: no valid certificates in %s", caFile)
		}
	}
	if caDir != "" {
		entries, err := os.ReadDir(caDir)
		if err != nil {
			if !os.IsNotExist(err) {
				return nil, fmt.Errorf("tlsutil: read ca dir %s: %w", caDir, err)
			}
		} else {
			loaded := false
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				name := strings.ToLower(ent.Name())
				if !strings.HasSuffix(name, ".pem") && !strings.HasSuffix(name, ".crt") {
					continue
				}
				raw, rerr := os.ReadFile(filepath.Join(caDir, ent.Name()))
				if rerr != nil {
					return nil, fmt.Errorf("tlsutil: read ca file %s: %w", ent.Name(), rerr)
				}
				if pool.AppendCertsFromPEM(raw) {
					loaded = true
				}
			}
			if !loaded && caFile == "" && !includeSystem {
				return nil, nil
			}
		}
	}
	return pool, nil
}

func loadCAPool(caFile string, includeSystem bool) (*x509.CertPool, error) {
	return loadCAPoolFromSources(caFile, "", includeSystem)
}

type handshakeKey struct {
	surface    string
	tlsVersion string
	curveID    string
}

type HandshakeStat struct {
	Surface    string
	TLSVersion string
	CurveID    string
	Count      uint64
}

var (
	hsMu     sync.Mutex
	hsCounts = make(map[handshakeKey]uint64)
)

func RecordHandshake(surface string, version uint16, curve tls.CurveID) {
	if surface == "" {
		surface = "unknown"
	}
	k := handshakeKey{
		surface:    surface,
		tlsVersion: formatTLSVersion(version),
		curveID:    formatCurveID(curve),
	}
	hsMu.Lock()
	hsCounts[k]++
	hsMu.Unlock()
}

func SnapshotHandshakes() []HandshakeStat {
	hsMu.Lock()
	out := make([]HandshakeStat, 0, len(hsCounts))
	for k, c := range hsCounts {
		out = append(out, HandshakeStat{
			Surface:    k.surface,
			TLSVersion: k.tlsVersion,
			CurveID:    k.curveID,
			Count:      c,
		})
	}
	hsMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Surface != out[j].Surface {
			return out[i].Surface < out[j].Surface
		}
		if out[i].TLSVersion != out[j].TLSVersion {
			return out[i].TLSVersion < out[j].TLSVersion
		}
		return out[i].CurveID < out[j].CurveID
	})
	return out
}

func formatTLSVersion(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "TLS1.3"
	case tls.VersionTLS12:
		return "TLS1.2"
	default:
		return fmt.Sprintf("0x%04x", v)
	}
}

func formatCurveID(id tls.CurveID) string {
	if id == 0 {
		return "none"
	}
	return id.String()
}
