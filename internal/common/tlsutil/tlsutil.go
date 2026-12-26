// SPDX-License-Identifier: AGPL-3.0-or-later

package tlsutil

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
)

type PQCMode string

const (
	PQCModeHybrid PQCMode = "hybrid"
	PQCModeStrict PQCMode = "strict_pq"
)

func ParsePQCMode(raw string) (PQCMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(PQCModeHybrid):
		return PQCModeHybrid, nil
	case string(PQCModeStrict):
		return PQCModeStrict, nil
	default:
		return "", fmt.Errorf("tlsutil: invalid PQC mode %q (want hybrid or strict_pq)", raw)
	}
}

func HybridCurves() []tls.CurveID {
	return []tls.CurveID{
		tls.X25519MLKEM768,
		tls.SecP256r1MLKEM768,
		tls.SecP384r1MLKEM1024,
	}
}

type ClientOptions struct {
	Surface            string
	Mode               PQCMode
	CAFile             string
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
	if mode == PQCModeStrict {
		cfg.MinVersion = tls.VersionTLS13
		cfg.CurvePreferences = HybridCurves()
	}
	if len(wantPin) == 0 {
		if caFile := strings.TrimSpace(opts.CAFile); caFile != "" {
			pool, err := loadCAPool(caFile, opts.IncludeSystemRoots)
			if err != nil {
				return nil, err
			}
			cfg.RootCAs = pool
		}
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
	if mode == PQCModeStrict {
		cfg.CurvePreferences = HybridCurves()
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

func loadCAPool(caFile string, includeSystem bool) (*x509.CertPool, error) {
	pemBytes, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: read ca file: %w", err)
	}
	var pool *x509.CertPool
	if includeSystem {
		pool, _ = x509.SystemCertPool()
	}
	if pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("tlsutil: no valid certificates in %s", caFile)
	}
	return pool, nil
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
