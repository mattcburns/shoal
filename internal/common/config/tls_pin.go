// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// IsValidSHA256Hex reports whether s is a valid 64-character hexadecimal SHA-256 digest.
func IsValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// CertFileSHA256 reads certFile and returns the lowercase hex SHA-256 digest of
// the first X.509 CERTIFICATE PEM block.
func CertFileSHA256(certFile string) (string, error) {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return "", fmt.Errorf("config: read TLS cert %q: %w", certFile, err)
	}
	rest := raw
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			return "", fmt.Errorf("config: no CERTIFICATE PEM block found in %q", certFile)
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return "", fmt.Errorf("config: parse certificate in %q: %w", certFile, err)
		}
		sum := sha256.Sum256(cert.Raw)
		return hex.EncodeToString(sum[:]), nil
	}
}

// ResolveGuestBaseURL resolves the base URL dialed by in-band shoal-guestd:
//  1. Explicit SHOAL_GUEST_URL (trailing slash trimmed)
//  2. Origin/prefix derived from SHOAL_ISO_BASE_URL with trailing "/iso" stripped
//  3. Local listen address fallback ("https://" if native TLS is enabled, else "http://")
func ResolveGuestBaseURL(cfg Config) string {
	if g := strings.TrimRight(strings.TrimSpace(cfg.GuestURL), "/"); g != "" {
		return g
	}
	if iso := strings.TrimRight(strings.TrimSpace(cfg.ISOBaseURL), "/"); iso != "" {
		if u, err := url.Parse(iso); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			p := strings.TrimRight(u.Path, "/")
			if p == "/iso" {
				u.Path = ""
			} else if strings.HasSuffix(p, "/iso") {
				u.Path = strings.TrimSuffix(p, "/iso")
			} else {
				u.Path = p
			}
			u.RawPath = ""
			u.RawQuery = ""
			u.Fragment = ""
			return strings.TrimRight(u.String(), "/")
		}
	}
	addr := strings.TrimSpace(cfg.HTTPAddr)
	if addr == "" {
		return ""
	}
	if strings.HasPrefix(addr, ":") {
		addr = "localhost" + addr
	}
	scheme := "http"
	if cfg.TLSCertFile != "" && cfg.TLSKeyFile != "" {
		scheme = "https"
	}
	return scheme + "://" + addr
}

// ResolveGuestCASHA256 returns the configured SHOAL_GUEST_CA_SHA256 pin if set,
// or derives the SHA-256 fingerprint of cfg.TLSCertFile when native TLS is enabled.
func ResolveGuestCASHA256(cfg Config) (string, error) {
	if pin := strings.ToLower(strings.TrimSpace(cfg.GuestCASHA256)); pin != "" {
		if !IsValidSHA256Hex(pin) {
			return "", fmt.Errorf("config: invalid SHOAL_GUEST_CA_SHA256 (must be 64 hex characters)")
		}
		return pin, nil
	}
	if cfg.TLSCertFile != "" {
		return CertFileSHA256(cfg.TLSCertFile)
	}
	return "", nil
}
