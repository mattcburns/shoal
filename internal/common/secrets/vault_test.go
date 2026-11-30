// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/secrets"
)

const (
	vaultToken = "hvs.vault-token-sentinel-static"
	vaultPass  = "pw-vault-sentinel-roundtrip"
)

func TestNewVaultRejectsBadConfig(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		cfg  secrets.VaultConfig
		want string
	}{
		{name: "empty addr", cfg: secrets.VaultConfig{Token: vaultToken}, want: "empty vault address"},
		{name: "bad scheme", cfg: secrets.VaultConfig{Addr: "ftp://vault.example", Token: vaultToken}, want: "http or https"},
		{name: "no scheme", cfg: secrets.VaultConfig{Addr: "vault.example:8200", Token: vaultToken}, want: "http or https"},
		{name: "userinfo", cfg: secrets.VaultConfig{Addr: "https://" + vaultToken + "@vault.example", Token: vaultToken}, want: "userinfo"},
		{name: "path", cfg: secrets.VaultConfig{Addr: "https://vault.example/v1", Token: vaultToken}, want: "must not include a path"},
		{name: "query", cfg: secrets.VaultConfig{Addr: "https://vault.example?x=1", Token: vaultToken}, want: "must not include a path"},
		{name: "empty token", cfg: secrets.VaultConfig{Addr: "https://vault.example"}, want: "empty vault token"},
		{name: "blank token", cfg: secrets.VaultConfig{Addr: "https://vault.example", Token: " \t"}, want: "empty vault token"},
		{name: "token newline", cfg: secrets.VaultConfig{Addr: "https://vault.example", Token: "hvs\nhidden"}, want: "invalid vault token"},
		{name: "namespace newline", cfg: secrets.VaultConfig{Addr: "https://vault.example", Token: vaultToken, Namespace: "ns\nlab"}, want: "invalid vault namespace"},
		{name: "mount dotdot", cfg: secrets.VaultConfig{Addr: "https://vault.example", Token: vaultToken, Mount: "secret/../sys"}, want: "invalid vault mount"},
		{name: "prefix dotdot", cfg: secrets.VaultConfig{Addr: "https://vault.example", Token: vaultToken, Prefix: ".."}, want: "invalid vault prefix"},
		{name: "mount newline", cfg: secrets.VaultConfig{Addr: "https://vault.example", Token: vaultToken, Mount: "sec\nret"}, want: "invalid vault mount"},
		{
			name: "missing ca",
			cfg: secrets.VaultConfig{
				Addr:   "https://vault.example",
				Token:  vaultToken,
				CAFile: filepath.Join(dir, "missing-ca.pem"),
			},
			want: "vault ca",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := secrets.NewVault(tc.cfg)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
			assertNoSecret(t, "config error", err.Error(), vaultToken)
		})
	}

	keyOnly := filepath.Join(dir, "vault-ca-key.pem")
	pemText := "-----BEGIN PRIVATE KEY-----\nvault-ca-key-sentinel\n-----END PRIVATE KEY-----\n"
	if err := os.WriteFile(keyOnly, []byte(pemText), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := secrets.NewVault(secrets.VaultConfig{
		Addr:   "https://vault.example",
		Token:  vaultToken,
		CAFile: keyOnly,
	})
	if err == nil || !strings.Contains(err.Error(), "no certificates") {
		t.Fatalf("key-only ca: %v", err)
	}
	assertNoSecret(t, "ca error", err.Error(), vaultToken, "vault-ca-key-sentinel")
}

func TestVaultIgnoresEnvironment(t *testing.T) {
	const envToken = "hvs.from-env-sentinel"
	t.Setenv("SHOAL_VAULT_ADDR", "https://vault.example")
	t.Setenv("SHOAL_VAULT_TOKEN", envToken)
	t.Setenv("SHOAL_VAULT_NAMESPACE", "env-ns")

	_, err := secrets.NewVault(secrets.VaultConfig{Addr: "https://vault.example"})
	if err == nil {
		t.Fatal("expected empty token to fail")
	}
	assertNoSecret(t, "env token", err.Error(), envToken)

	_, err = secrets.NewVault(secrets.VaultConfig{Token: vaultToken})
	if err == nil {
		t.Fatal("expected empty address to fail")
	}
	assertNoSecret(t, "env addr", err.Error(), envToken)
}

func TestVaultRoundTrip(t *testing.T) {
	kv := &kvServer{}
	srv := httptest.NewServer(kv.handler())
	defer srv.Close()

	v := newTestVault(t, srv.URL+"/", secrets.VaultConfig{
		Token:     vaultToken,
		Namespace: "ns-lab",
	})
	if v.String() != "secrets.Vault" || strings.Contains(fmt.Sprint(v), vaultToken) || strings.Contains(fmt.Sprintf("%s", v), vaultToken) {
		t.Fatal("client string contains a secret")
	}

	ctx := context.Background()
	ref := "bmc-1.pending"
	_, err := v.Get(ctx, ref)
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("missing get: %v", err)
	}
	assertNoSecret(t, "missing get", err.Error(), vaultToken, vaultPass)

	cred := secrets.Credential{Username: "root", Password: vaultPass}
	if err := v.Put(ctx, ref, cred); err != nil {
		t.Fatal(err)
	}
	got, err := v.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != cred {
		t.Fatal("get mismatch")
	}
	if err := v.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Get(ctx, ref); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("get after delete: %v", err)
	}
	if err := v.Delete(ctx, ref); err != nil {
		t.Fatalf("second delete: %v", err)
	}

	hits := kv.snapshot()
	if len(hits) != 6 {
		t.Fatalf("requests = %d, want 6", len(hits))
	}
	dataPath := "/v1/secret/data/shoal/bmc/bmc-1.pending"
	metaPath := "/v1/secret/metadata/shoal/bmc/bmc-1.pending"
	want := []struct {
		method string
		path   string
	}{
		{http.MethodGet, dataPath},
		{http.MethodPost, dataPath},
		{http.MethodGet, dataPath},
		{http.MethodDelete, metaPath},
		{http.MethodGet, dataPath},
		{http.MethodDelete, metaPath},
	}
	for i, h := range hits {
		if h.method != want[i].method || h.path != want[i].path {
			t.Fatalf("hit %d = %s %s", i, h.method, h.path)
		}
		if h.token != vaultToken || len(h.tokenVals) != 1 {
			t.Fatal("token header mismatch")
		}
		if len(h.ns) != 1 || h.ns[0] != "ns-lab" {
			t.Fatal("namespace header mismatch")
		}
		assertNoSecret(t, "path", h.path, vaultToken, vaultPass)
		assertNoSecret(t, "query", h.rawQuery, vaultToken, vaultPass)
		assertNoSecret(t, "headers", h.headers, vaultPass)
		if h.method != http.MethodPost {
			assertNoSecret(t, "body", string(h.body), vaultPass)
			if h.ctype != "" {
				t.Fatalf("hit %d content-type %q", i, h.ctype)
			}
		}
	}
	wantBody := []byte(`{"data":{"username":"root","password":"` + vaultPass + `"}}`)
	if !bytes.Equal(hits[1].body, wantBody) {
		t.Fatal("put body mismatch")
	}
	if hits[1].ctype != "application/json" {
		t.Fatalf("put content-type %q", hits[1].ctype)
	}
}

func TestVaultCustomMountOmitsNamespace(t *testing.T) {
	kv := &kvServer{}
	srv := httptest.NewServer(kv.handler())
	defer srv.Close()

	v := newTestVault(t, srv.URL, secrets.VaultConfig{
		Token:  vaultToken,
		Mount:  "kv",
		Prefix: "/lab/site/",
	})
	ref := "bmc-1.pending"
	cred := secrets.Credential{Username: "ops", Password: vaultPass}
	if err := v.Put(context.Background(), ref, cred); err != nil {
		t.Fatal(err)
	}
	got, err := v.Get(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != cred {
		t.Fatal("get mismatch")
	}
	if err := v.Delete(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	hits := kv.snapshot()
	if len(hits) != 3 {
		t.Fatalf("requests = %d", len(hits))
	}
	if hits[0].path != "/v1/kv/data/lab/site/bmc-1.pending" || hits[0].method != http.MethodPost {
		t.Fatalf("put path %s %s", hits[0].method, hits[0].path)
	}
	if hits[2].path != "/v1/kv/metadata/lab/site/bmc-1.pending" || hits[2].method != http.MethodDelete {
		t.Fatalf("delete path %s %s", hits[2].method, hits[2].path)
	}
	for _, h := range hits {
		if len(h.ns) != 0 {
			t.Fatal("namespace header sent")
		}
		assertNoSecret(t, "path", h.path, vaultToken, vaultPass)
	}
}

func TestVaultCustomCA(t *testing.T) {
	kv := &kvServer{}
	srv, caPEM := newTLSVault(t, kv.handler())
	defer srv.Close()

	dir := t.TempDir()
	caPath := filepath.Join(dir, "vault-ca.pem")
	// A second certificate and a private key sit in front of the real CA.
	// Both certificates must be loaded, and the key must stay out of errors.
	other := selfSignedPEM(t, "vault-other-ca")
	keyPEM := []byte("-----BEGIN PRIVATE KEY-----\nvault-ca-key-sentinel\n-----END PRIVATE KEY-----\n")
	bundle := append(append(other, keyPEM...), caPEM...)
	if err := os.WriteFile(caPath, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	v := newTestVault(t, srv.URL, secrets.VaultConfig{Token: vaultToken, CAFile: caPath})
	cred := secrets.Credential{Username: "root", Password: vaultPass}
	if err := v.Put(context.Background(), "bmc-1", cred); err != nil {
		t.Fatal(err)
	}
	got, err := v.Get(context.Background(), "bmc-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != cred {
		t.Fatal("get mismatch")
	}

	wrongPath := filepath.Join(dir, "vault-ca-wrong.pem")
	if err := os.WriteFile(wrongPath, selfSignedPEM(t, "vault-wrong-ca"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong := newTestVault(t, srv.URL, secrets.VaultConfig{Token: vaultToken, CAFile: wrongPath})
	_, err = wrong.Get(context.Background(), "bmc-1")
	if err == nil {
		t.Fatal("expected wrong ca to fail")
	}
	assertNoSecret(t, "wrong ca", err.Error(), vaultToken, vaultPass)

	plain := newTestVault(t, srv.URL, secrets.VaultConfig{Token: vaultToken})
	_, err = plain.Get(context.Background(), "bmc-1")
	if err == nil {
		t.Fatal("expected system roots to reject the test ca")
	}
	assertNoSecret(t, "system roots", err.Error(), vaultToken, vaultPass)
}

func TestVaultStatusAndJSONOmitSecrets(t *testing.T) {
	token := vaultToken
	pass := "pw-vault-sentinel-status"
	kv := &kvServer{
		status: http.StatusInternalServerError,
		body:   []byte(token + " " + pass),
	}
	srv := httptest.NewServer(kv.handler())
	defer srv.Close()

	v := newTestVault(t, srv.URL, secrets.VaultConfig{Token: token})
	err := v.Put(context.Background(), "bmc-1", secrets.Credential{Username: "root", Password: pass})
	if err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Fatalf("put: %v", err)
	}
	assertNoSecret(t, "status", err.Error(), token, pass)
	if errors.Is(err, secrets.ErrNotFound) || errors.Is(err, secrets.ErrNotImplemented) {
		t.Fatal("status error has the wrong sentinel")
	}

	kv2 := &kvServer{status: http.StatusNotFound, body: []byte(token + pass)}
	srv2 := httptest.NewServer(kv2.handler())
	defer srv2.Close()
	v2 := newTestVault(t, srv2.URL, secrets.VaultConfig{Token: token})
	_, err = v2.Get(context.Background(), "bmc-1")
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("404: %v", err)
	}
	assertNoSecret(t, "not found", err.Error(), token, pass)

	kv3 := &kvServer{status: http.StatusOK, body: []byte(`{"data":{"data":"pw-vault-sentinel-badjson"}}`)}
	srv3 := httptest.NewServer(kv3.handler())
	defer srv3.Close()
	v3 := newTestVault(t, srv3.URL, secrets.VaultConfig{Token: token})
	_, err = v3.Get(context.Background(), "bmc-1")
	if err == nil || !strings.Contains(err.Error(), "invalid json") {
		t.Fatalf("json: %v", err)
	}
	assertNoSecret(t, "invalid json", err.Error(), token, "pw-vault-sentinel-badjson")

	kv4 := &kvServer{status: http.StatusOK, body: append([]byte(token), bytes.Repeat([]byte("a"), 300<<10)...)}
	srv4 := httptest.NewServer(kv4.handler())
	defer srv4.Close()
	v4 := newTestVault(t, srv4.URL, secrets.VaultConfig{Token: token})
	_, err = v4.Get(context.Background(), "bmc-1")
	if err == nil || !strings.Contains(err.Error(), "response too large") {
		t.Fatalf("large: %v", err)
	}
	assertNoSecret(t, "large", err.Error(), token)
}

func TestVaultRedirectRefused(t *testing.T) {
	kv := &kvServer{redirect: "http://127.0.0.1:1/" + vaultToken}
	srv := httptest.NewServer(kv.handler())
	defer srv.Close()

	v := newTestVault(t, srv.URL, secrets.VaultConfig{Token: vaultToken})
	_, err := v.Get(context.Background(), "bmc-1")
	if err == nil || !strings.Contains(err.Error(), "redirect refused") {
		t.Fatalf("redirect: %v", err)
	}
	assertNoSecret(t, "redirect", err.Error(), vaultToken)
	if len(kv.snapshot()) != 1 {
		t.Fatal("redirect was followed")
	}
}

func TestVaultRejectsBadRef(t *testing.T) {
	kv := &kvServer{}
	srv := httptest.NewServer(kv.handler())
	defer srv.Close()
	v := newTestVault(t, srv.URL, secrets.VaultConfig{Token: vaultToken})

	ctx := context.Background()
	cred := secrets.Credential{Username: "root", Password: vaultPass}
	for _, ref := range []string{"", "a/b", `a\b`, ".", "..", "a\x00b"} {
		if err := v.Put(ctx, ref, cred); err == nil {
			t.Fatalf("put %q succeeded", ref)
		}
		if _, err := v.Get(ctx, ref); err == nil {
			t.Fatalf("get %q succeeded", ref)
		}
		if err := v.Delete(ctx, ref); err == nil {
			t.Fatalf("delete %q succeeded", ref)
		}
	}
	if hits := kv.snapshot(); len(hits) != 0 {
		t.Fatalf("bad refs made %d requests", len(hits))
	}
}

func TestVaultCanceled(t *testing.T) {
	kv := &kvServer{}
	srv := httptest.NewServer(kv.handler())
	defer srv.Close()
	v := newTestVault(t, srv.URL, secrets.VaultConfig{Token: vaultToken})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := v.Get(ctx, "bmc-1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	assertNoSecret(t, "cancel", err.Error(), vaultToken)

	slow := &kvServer{sleep: 5 * time.Second}
	slowSrv := httptest.NewServer(slow.handler())
	defer slowSrv.Close()
	slowV := newTestVault(t, slowSrv.URL, secrets.VaultConfig{Token: vaultToken})
	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = slowV.Get(ctx, "bmc-1")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	assertNoSecret(t, "timeout", err.Error(), vaultToken)
}

func newTestVault(t *testing.T, addr string, cfg secrets.VaultConfig) *secrets.Vault {
	t.Helper()
	cfg.Addr = addr
	v, err := secrets.NewVault(cfg)
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	return v
}

func assertNoSecret(t *testing.T, label, text string, banned ...string) {
	t.Helper()
	for _, s := range banned {
		if s != "" && strings.Contains(text, s) {
			t.Fatalf("%s contains a secret", label)
		}
	}
}

type vaultHit struct {
	method    string
	path      string
	rawQuery  string
	token     string
	tokenVals []string
	ns        []string
	ctype     string
	headers   string
	body      []byte
}

type kvServer struct {
	mu       sync.Mutex
	data     map[string][]byte
	hits     []vaultHit
	status   int
	body     []byte
	redirect string
	sleep    time.Duration
}

func (s *kvServer) handler() http.Handler {
	return http.HandlerFunc(s.serve)
}

func (s *kvServer) snapshot() []vaultHit {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]vaultHit, len(s.hits))
	copy(out, s.hits)
	return out
}

func (s *kvServer) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read", http.StatusBadRequest)
		return
	}
	var headers strings.Builder
	for k, vs := range r.Header {
		for _, v := range vs {
			headers.WriteString(k)
			headers.WriteByte('=')
			headers.WriteString(v)
			headers.WriteByte('\n')
		}
	}
	s.mu.Lock()
	s.hits = append(s.hits, vaultHit{
		method:    r.Method,
		path:      r.URL.Path,
		rawQuery:  r.URL.RawQuery,
		token:     r.Header.Get("X-Vault-Token"),
		tokenVals: append([]string(nil), r.Header.Values("X-Vault-Token")...),
		ns:        append([]string(nil), r.Header.Values("X-Vault-Namespace")...),
		ctype:     r.Header.Get("Content-Type"),
		headers:   headers.String(),
		body:      append([]byte(nil), body...),
	})
	status := s.status
	respBody := append([]byte(nil), s.body...)
	redirect := s.redirect
	sleep := s.sleep
	s.mu.Unlock()

	if sleep > 0 {
		timer := time.NewTimer(sleep)
		select {
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if redirect != "" {
		http.Redirect(w, r, redirect, http.StatusFound)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write(respBody)
		return
	}
	s.serveKV(w, r, body)
}

func (s *kvServer) serveKV(w http.ResponseWriter, r *http.Request, body []byte) {
	switch r.Method {
	case http.MethodPost:
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &env); err != nil || len(env.Data) == 0 {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		if s.data == nil {
			s.data = map[string][]byte{}
		}
		s.data[r.URL.Path] = append([]byte(nil), env.Data...)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"version":1}}`))
	case http.MethodGet:
		s.mu.Lock()
		stored, ok := s.data[r.URL.Path]
		copied := append([]byte(nil), stored...)
		s.mu.Unlock()
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errors":[]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"request_id":"test","data":{"data":`))
		_, _ = w.Write(copied)
		_, _ = w.Write([]byte(`,"metadata":{"version":1}}}`))
	case http.MethodDelete:
		dataPath := strings.Replace(r.URL.Path, "/metadata/", "/data/", 1)
		s.mu.Lock()
		delete(s.data, dataPath)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func newTLSVault(t *testing.T, h http.Handler) (*httptest.Server, []byte) {
	t.Helper()
	caDER, caKey := mintCA(t, "vault-test-ca")
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{srvDER, caDER},
			PrivateKey:  srvKey,
		}},
	}
	srv.StartTLS()
	return srv, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func selfSignedPEM(t *testing.T, name string) []byte {
	t.Helper()
	der, _ := mintCA(t, name)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func mintCA(t *testing.T, name string) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der, key
}
