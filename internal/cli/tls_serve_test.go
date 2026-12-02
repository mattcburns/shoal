// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
)

func generateTestCertKey(t *testing.T, dir string) (certPath, keyPath, wantPin string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "shoal-serve-test"},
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
	certPath = filepath.Join(dir, "shoal.crt")
	keyPath = filepath.Join(dir, "shoal.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	pin, err := config.CertFileSHA256(certPath)
	if err != nil {
		t.Fatalf("CertFileSHA256: %v", err)
	}
	return certPath, keyPath, pin
}

func TestServeRejectsBadTLSConfig(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	t.Setenv("SHOAL_LOG_LEVEL", "error")
	t.Setenv("SHOAL_LOG_FORMAT", "text")
	t.Setenv("SHOAL_DATA_DIR", t.TempDir())
	t.Setenv("SHOAL_TLS_CERT_FILE", "")
	t.Setenv("SHOAL_TLS_KEY_FILE", "")

	// Unpaired -tls-cert flag without -tls-key.
	code, _, errOut := runCLI(t, "serve", "-addr", "127.0.0.1:0", "-tls-cert", "/tmp/only-cert.pem")
	if code == 0 {
		t.Fatal("expected nonzero exit for unpaired -tls-cert")
	}
	if !strings.Contains(errOut, "must both be set") {
		t.Fatalf("unexpected stderr: %s", errOut)
	}

	// Corrupt key file paired with valid cert fails startup and does not leak key content.
	dir := t.TempDir()
	certPath, _, _ := generateTestCertKey(t, dir)
	const keySentinel = "PRIVATE-KEY-SENTINEL-DO-NOT-LOG"
	badKey := filepath.Join(dir, "bad.key")
	if err := os.WriteFile(badKey, []byte(keySentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "serve", "-addr", "127.0.0.1:0", "-tls-cert", certPath, "-tls-key", badKey)
	if code == 0 {
		t.Fatal("expected nonzero exit for invalid TLS key")
	}
	if strings.Contains(out+errOut, keySentinel) {
		t.Fatal("private key material leaked into serve output")
	}
}

func TestServeNativeHTTPSAndPinMatch(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, wantPin := generateTestCertKey(t, dir)

	bin := filepath.Join(dir, "shoal")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	buildCmd := exec.Command("go", "build", "-o", bin, "github.com/mattcburns/shoal/cmd/shoal")
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	serve := exec.Command(bin, "serve", "-addr", addr, "-tls-cert", certPath, "-tls-key", keyPath)
	serve.Env = append(os.Environ(),
		"SHOAL_LOG_LEVEL=info",
		"SHOAL_DATA_DIR="+filepath.Join(dir, "data"),
	)
	var stderrBuf bytes.Buffer
	serve.Stderr = &stderrBuf
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = serve.Process.Kill()
		_, _ = serve.Process.Wait()
	}()

	var pinMatched bool
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS12,
				InsecureSkipVerify: true, // verified strictly via SHA-256 pin below
				VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					for _, raw := range rawCerts {
						sum := sha256.Sum256(raw)
						got := hex.EncodeToString(sum[:])
						if subtle.ConstantTimeCompare([]byte(got), []byte(wantPin)) == 1 {
							pinMatched = true
							return nil
						}
					}
					return fmt.Errorf("certificate pin mismatch")
				},
			},
		},
	}
	defer client.CloseIdleConnections()

	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get("https://" + addr + "/healthz")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("healthz status %d body=%s", resp.StatusCode, body)
			}
			if !bytes.Contains(body, []byte(`"status"`)) {
				t.Fatalf("unexpected healthz body: %s", body)
			}
			if !pinMatched {
				t.Fatal("expected VerifyPeerCertificate pin match")
			}
			// Plain HTTP against the HTTPS listener must not return 200 OK.
			plainClient := &http.Client{Timeout: 2 * time.Second}
			if plainResp, perr := plainClient.Get("http://" + addr + "/healthz"); perr == nil {
				_ = plainResp.Body.Close()
				if plainResp.StatusCode == http.StatusOK {
					t.Fatal("expected plain HTTP request to HTTPS server to fail")
				}
			}
			return
		}
		lastErr = err
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("HTTPS server never became ready: %v\nstderr=%s", lastErr, stderrBuf.String())
}
