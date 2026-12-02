// SPDX-License-Identifier: AGPL-3.0-or-later

package config_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
)

func writeSelfSignedCert(t *testing.T, dir string) (certPath, keyPath, wantSHA string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "shoal-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPath = filepath.Join(dir, "server.crt")
	keyPath = filepath.Join(dir, "server.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	sum := sha256.Sum256(der)
	return certPath, keyPath, hex.EncodeToString(sum[:])
}

func TestLoadTLSAndGuestConfig(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, wantSHA := writeSelfSignedCert(t, dir)

	// Paired cert + key + explicit guest URL + explicit uppercase pin (normalized lowercase).
	t.Setenv("SHOAL_TLS_CERT_FILE", certPath)
	t.Setenv("SHOAL_TLS_KEY_FILE", keyPath)
	t.Setenv("SHOAL_GUEST_URL", " https://shoal.lab.internal:8443/ ")
	t.Setenv("SHOAL_GUEST_CA_SHA256", " "+strings.ToUpper(wantSHA)+" ")

	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.TLSCertFile != certPath || c.TLSKeyFile != keyPath {
		t.Fatalf("tls files cert=%q key=%q", c.TLSCertFile, c.TLSKeyFile)
	}
	if c.GuestURL != "https://shoal.lab.internal:8443" {
		t.Fatalf("GuestURL=%q", c.GuestURL)
	}
	if c.GuestCASHA256 != wantSHA {
		t.Fatalf("GuestCASHA256=%q want %q", c.GuestCASHA256, wantSHA)
	}

	// Auto-derivation from TLSCertFile when SHOAL_GUEST_CA_SHA256 is unset.
	t.Setenv("SHOAL_GUEST_CA_SHA256", "")
	c2, err := config.Load()
	if err != nil {
		t.Fatalf("Load without explicit pin: %v", err)
	}
	pin, err := config.ResolveGuestCASHA256(c2)
	if err != nil {
		t.Fatalf("ResolveGuestCASHA256: %v", err)
	}
	if pin != wantSHA {
		t.Fatalf("derived pin=%q want %q", pin, wantSHA)
	}
}

func TestLoadTLSAndGuestConfigValidation(t *testing.T) {
	// Unpaired cert without key.
	t.Setenv("SHOAL_TLS_CERT_FILE", "/tmp/cert.pem")
	t.Setenv("SHOAL_TLS_KEY_FILE", "")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOAL_TLS_CERT_FILE") {
		t.Fatalf("expected paired TLS error, got %v", err)
	}

	// Unpaired key without cert.
	t.Setenv("SHOAL_TLS_CERT_FILE", "")
	t.Setenv("SHOAL_TLS_KEY_FILE", "/tmp/key.pem")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOAL_TLS_KEY_FILE") {
		t.Fatalf("expected paired TLS error, got %v", err)
	}
	t.Setenv("SHOAL_TLS_KEY_FILE", "")

	// Bad GuestURL scheme.
	t.Setenv("SHOAL_GUEST_URL", "ftp://shoal.example")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOAL_GUEST_URL") {
		t.Fatalf("expected invalid SHOAL_GUEST_URL error, got %v", err)
	}

	// GuestURL with userinfo rejected.
	t.Setenv("SHOAL_GUEST_URL", "https://user:pass@shoal.example:8443")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "userinfo") {
		t.Fatalf("expected userinfo error, got %v", err)
	}
	t.Setenv("SHOAL_GUEST_URL", "")

	// Invalid SHA-256 pin (wrong length / non-hex).
	t.Setenv("SHOAL_GUEST_CA_SHA256", "deadbeef")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOAL_GUEST_CA_SHA256") {
		t.Fatalf("expected invalid pin error, got %v", err)
	}
	t.Setenv("SHOAL_GUEST_CA_SHA256", strings.Repeat("z", 64))
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOAL_GUEST_CA_SHA256") {
		t.Fatalf("expected non-hex pin error, got %v", err)
	}
}

func TestResolveGuestBaseURL(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want string
	}{
		{
			name: "explicit guest url wins",
			cfg: config.Config{
				GuestURL:   "https://guest.example:8443/",
				ISOBaseURL: "http://192.168.1.10:8088/iso",
				HTTPAddr:   ":8088",
			},
			want: "https://guest.example:8443",
		},
		{
			name: "derives from iso base url stripping /iso",
			cfg: config.Config{
				ISOBaseURL: "http://192.168.1.10:8088/iso/",
				HTTPAddr:   ":8088",
			},
			want: "http://192.168.1.10:8088",
		},
		{
			name: "derives from prefixed iso base url",
			cfg: config.Config{
				ISOBaseURL: "https://proxy.example/shoal/iso",
				HTTPAddr:   ":8088",
			},
			want: "https://proxy.example/shoal",
		},
		{
			name: "http fallback from listen addr",
			cfg: config.Config{
				HTTPAddr: ":8088",
			},
			want: "http://localhost:8088",
		},
		{
			name: "https fallback when native tls enabled",
			cfg: config.Config{
				HTTPAddr:    "10.0.0.5:8443",
				TLSCertFile: "/etc/shoal/cert.pem",
				TLSKeyFile:  "/etc/shoal/key.pem",
			},
			want: "https://10.0.0.5:8443",
		},
		{
			name: "empty when all unset",
			cfg:  config.Config{},
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := config.ResolveGuestBaseURL(tc.cfg); got != tc.want {
				t.Fatalf("ResolveGuestBaseURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCertFileSHA256Errors(t *testing.T) {
	if _, err := config.CertFileSHA256(filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Fatal("expected missing file error")
	}
	badPEM := filepath.Join(t.TempDir(), "not-a-cert.pem")
	if err := os.WriteFile(badPEM, []byte("not pem data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.CertFileSHA256(badPEM); err == nil {
		t.Fatal("expected error for non-PEM file")
	}
}
