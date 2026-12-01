// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	appRoleID     = "role-id-sentinel"
	appSecretID   = "secret-id-sentinel"
	appToken1     = "hvs.approle-token-sentinel-1"
	appToken2     = "hvs.approle-token-sentinel-2"
	appPass       = "pw-approle-sentinel"
	appLease      = 90
	fileTokenA    = "hvs.file-token-sentinel-a"
	fileTokenB    = "hvs.file-token-sentinel-b"
	fileTokenC    = "hvs.file-token-sentinel-c"
	filePass      = "pw-vault-file-sentinel"
	envFileToken  = "hvs.env-file-token-sentinel"
	envRoleID     = "env-role-id-sentinel"
	envSecretID   = "env-secret-id-sentinel"
	vaultLogin    = "/v1/auth/approle/login"
	vaultRenew    = "/v1/auth/token/renew-self"
	vaultDataPath = "/v1/secret/data/shoal/bmc/bmc-1.pending"
)

func TestVaultAuthRejectsBadConfig(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "vault-token")
	if err := os.WriteFile(tokenFile, []byte(fileTokenA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyFile := filepath.Join(dir, "vault-token-empty")
	if err := os.WriteFile(emptyFile, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badFile := filepath.Join(dir, "vault-token-bad")
	if err := os.WriteFile(badFile, []byte("hvs\nfile-token-sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing-token")

	cases := []struct {
		name string
		cfg  secrets.VaultConfig
		want string
		ban  []string
	}{
		{
			name: "token and file",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", Token: vaultToken, TokenFile: missing},
			want: "multiple vault auth methods",
			ban:  []string{vaultToken},
		},
		{
			name: "token and role",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", Token: vaultToken, RoleID: appRoleID, SecretID: appSecretID},
			want: "multiple vault auth methods",
			ban:  []string{vaultToken, appSecretID},
		},
		{
			name: "file and secret",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", TokenFile: tokenFile, SecretID: appSecretID},
			want: "multiple vault auth methods",
			ban:  []string{fileTokenA, appSecretID},
		},
		{
			name: "role only",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", RoleID: appRoleID},
			want: "empty vault secret id",
			ban:  []string{appRoleID},
		},
		{
			name: "secret only",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", SecretID: appSecretID},
			want: "empty vault role id",
			ban:  []string{appSecretID},
		},
		{
			name: "role newline",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", RoleID: "role\n" + appRoleID, SecretID: appSecretID},
			want: "invalid vault role id",
			ban:  []string{appRoleID, appSecretID},
		},
		{
			name: "secret newline",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", RoleID: appRoleID, SecretID: "sec\n" + appSecretID},
			want: "invalid vault secret id",
			ban:  []string{appRoleID, appSecretID},
		},
		{
			name: "missing file",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", TokenFile: missing},
			want: "vault token file",
		},
		{
			name: "empty file",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", TokenFile: emptyFile},
			want: "empty vault token",
		},
		{
			name: "file newline",
			cfg:  secrets.VaultConfig{Addr: "https://vault.example", TokenFile: badFile},
			want: "invalid vault token",
			ban:  []string{"file-token-sentinel"},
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
			assertNoSecret(t, tc.name, err.Error(), tc.ban...)
		})
	}

	v, err := secrets.NewVault(secrets.VaultConfig{
		Addr:     "https://vault.example",
		RoleID:   appRoleID,
		SecretID: appSecretID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if v.String() != "secrets.Vault" || strings.Contains(fmt.Sprint(v), appSecretID) {
		t.Fatal("client string contains a secret")
	}
}

func TestVaultAuthIgnoresEnvironment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault-token")
	if err := os.WriteFile(path, []byte(envFileToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHOAL_VAULT_TOKEN_FILE", path)
	t.Setenv("SHOAL_VAULT_ROLE_ID", envRoleID)
	t.Setenv("SHOAL_VAULT_SECRET_ID", envSecretID)
	t.Setenv("SHOAL_VAULT_TOKEN", envFileToken)

	_, err := secrets.NewVault(secrets.VaultConfig{Addr: "https://vault.example"})
	if err == nil || !strings.Contains(err.Error(), "empty vault token") {
		t.Fatalf("empty config: %v", err)
	}
	assertNoSecret(t, "env", err.Error(), envFileToken, envSecretID, envRoleID)

	srv := &authHTTP{}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()
	v := newTestVault(t, ts.URL, secrets.VaultConfig{Token: vaultToken})
	if _, err := v.Get(context.Background(), "bmc-1.pending"); err != nil {
		t.Fatal(err)
	}
	hits := srv.snapshot()
	if len(hits) != 1 || hits[0].path != vaultDataPath || oneToken(hits[0]) != vaultToken {
		t.Fatal("env auth was used")
	}
	for _, h := range hits {
		assertNoSecret(t, "env hit", h.path+" "+string(h.body), envFileToken, envSecretID)
	}
}

func TestVaultStaticTokenForbiddenOnce(t *testing.T) {
	srv := &authHTTP{forbidAll: true}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()
	v := newTestVault(t, ts.URL, secrets.VaultConfig{Token: vaultToken})
	_, err := v.Get(context.Background(), "bmc-1.pending")
	if err == nil || errors.Is(err, secrets.ErrNotFound) || !strings.Contains(err.Error(), "status 403") {
		t.Fatalf("get: %v", err)
	}
	assertNoSecret(t, "static 403", err.Error(), vaultToken)
	if hits := srv.snapshot(); len(hits) != 1 {
		t.Fatalf("requests = %d, want 1", len(hits))
	}
}

func TestVaultAppRoleLoginRenewAndRelogin(t *testing.T) {
	srv := &authHTTP{lease: appLease, tokens: []string{appToken1, appToken2}, pass: appPass}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()

	v := newTestVault(t, ts.URL, secrets.VaultConfig{
		RoleID:    appRoleID,
		SecretID:  appSecretID,
		Namespace: "ns-lab",
	})
	if v.String() != "secrets.Vault" || strings.Contains(fmt.Sprint(v), appSecretID) || strings.Contains(fmt.Sprint(v), appToken1) {
		t.Fatal("client string contains a secret")
	}
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cur := start
	v.SetClock(func() time.Time { return cur })

	ctx := context.Background()
	cred := secrets.Credential{Username: "root", Password: appPass}
	got, err := v.Get(ctx, "bmc-1.pending")
	if err != nil {
		t.Fatal(err)
	}
	if got != cred {
		t.Fatal("get mismatch")
	}

	cur = start.Add(59 * time.Second)
	if _, err := v.Get(ctx, "bmc-1.pending"); err != nil {
		t.Fatal(err)
	}
	cur = start.Add(60 * time.Second)
	if _, err := v.Get(ctx, "bmc-1.pending"); err != nil {
		t.Fatal(err)
	}
	cur = start.Add(119 * time.Second)
	if _, err := v.Get(ctx, "bmc-1.pending"); err != nil {
		t.Fatal(err)
	}
	cur = start.Add(120 * time.Second)
	if _, err := v.Get(ctx, "bmc-1.pending"); err != nil {
		t.Fatal(err)
	}

	srv.reject(appToken1)
	cur = start.Add(121 * time.Second)
	got, err = v.Get(ctx, "bmc-1.pending")
	if err != nil {
		t.Fatalf("relogin get: %v", err)
	}
	if got != cred {
		t.Fatal("relogin get mismatch")
	}

	loginBody := `{"role_id":"` + appRoleID + `","secret_id":"` + appSecretID + `"}`
	want := []authWant{
		{method: http.MethodPost, path: vaultLogin, body: loginBody, ctype: "application/json"},
		{method: http.MethodGet, path: vaultDataPath, token: appToken1},
		{method: http.MethodGet, path: vaultDataPath, token: appToken1},
		{method: http.MethodPost, path: vaultRenew, token: appToken1},
		{method: http.MethodGet, path: vaultDataPath, token: appToken1},
		{method: http.MethodGet, path: vaultDataPath, token: appToken1},
		{method: http.MethodPost, path: vaultRenew, token: appToken1},
		{method: http.MethodGet, path: vaultDataPath, token: appToken1},
		{method: http.MethodGet, path: vaultDataPath, token: appToken1},
		{method: http.MethodPost, path: vaultLogin, body: loginBody, ctype: "application/json"},
		{method: http.MethodGet, path: vaultDataPath, token: appToken2},
	}
	assertAuthHits(t, srv.snapshot(), want, "ns-lab", []string{appSecretID, appPass})
}

func TestVaultAppRoleForbiddenReloginStops(t *testing.T) {
	srv := &authHTTP{lease: appLease, tokens: []string{appToken1, appToken2}, forbidAll: true, pass: appPass}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()
	v := newTestVault(t, ts.URL, secrets.VaultConfig{RoleID: appRoleID, SecretID: appSecretID})
	_, err := v.Get(context.Background(), "bmc-1.pending")
	if err == nil || errors.Is(err, secrets.ErrNotFound) || !strings.Contains(err.Error(), "status 403") {
		t.Fatalf("get: %v", err)
	}
	assertNoSecret(t, "relogin 403", err.Error(), appToken1, appToken2, appSecretID, appPass)
	hits := srv.snapshot()
	if len(hits) != 4 || hits[0].path != vaultLogin || hits[1].path != vaultDataPath || hits[2].path != vaultLogin || hits[3].path != vaultDataPath {
		t.Fatal("403 retry did not stop after one re-login")
	}
	if oneToken(hits[1]) != appToken1 || oneToken(hits[3]) != appToken2 {
		t.Fatal("retry token mismatch")
	}
}

func TestVaultAppRoleLoginNotFound(t *testing.T) {
	srv := &authHTTP{loginStatus: http.StatusNotFound}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()
	v := newTestVault(t, ts.URL, secrets.VaultConfig{RoleID: appRoleID, SecretID: appSecretID})
	_, err := v.Get(context.Background(), "bmc-1.pending")
	if err == nil || errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("get: %v", err)
	}
	if !strings.Contains(err.Error(), "login") || !strings.Contains(err.Error(), "status 404") {
		t.Fatalf("get: %v", err)
	}
	assertNoSecret(t, "login 404", err.Error(), appSecretID, appRoleID)
	if hits := srv.snapshot(); len(hits) != 1 || hits[0].path != vaultLogin {
		t.Fatal("login failure still called kv")
	}
}

func TestVaultTokenFileRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault-token")
	if err := os.WriteFile(path, []byte(fileTokenA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &authHTTP{pass: filePass}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()
	v := newTestVault(t, ts.URL, secrets.VaultConfig{TokenFile: path})
	if strings.Contains(fmt.Sprint(v), fileTokenA) {
		t.Fatal("client string contains a secret")
	}

	if err := os.WriteFile(path, []byte(fileTokenB+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := v.Get(ctx, "bmc-1.pending"); err != nil {
		t.Fatal(err)
	}
	hits := srv.snapshot()
	if len(hits) != 1 || oneToken(hits[0]) != fileTokenA {
		t.Fatal("token file was re-read before a 403")
	}

	srv.reject(fileTokenA)
	got, err := v.Get(ctx, "bmc-1.pending")
	if err != nil {
		t.Fatal(err)
	}
	if got.Password != filePass || got.Username != "root" {
		t.Fatal("get mismatch")
	}

	if err := os.WriteFile(path, []byte(fileTokenC+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.reject(fileTokenB)
	err = v.Put(ctx, "bmc-1.pending", secrets.Credential{Username: "root", Password: filePass})
	if err != nil {
		t.Fatal(err)
	}

	srv.reject(fileTokenC)
	_, err = v.Get(ctx, "bmc-1.pending")
	if err == nil || !strings.Contains(err.Error(), "status 403") {
		t.Fatalf("unchanged file: %v", err)
	}
	assertNoSecret(t, "file 403", err.Error(), fileTokenA, fileTokenB, fileTokenC, filePass)

	putBody := `{"data":{"username":"root","password":"` + filePass + `"}}`
	want := []authWant{
		{method: http.MethodGet, path: vaultDataPath, token: fileTokenA},
		{method: http.MethodGet, path: vaultDataPath, token: fileTokenA},
		{method: http.MethodGet, path: vaultDataPath, token: fileTokenB},
		{method: http.MethodPost, path: vaultDataPath, token: fileTokenB, body: putBody, ctype: "application/json"},
		{method: http.MethodPost, path: vaultDataPath, token: fileTokenC, body: putBody, ctype: "application/json"},
		{method: http.MethodGet, path: vaultDataPath, token: fileTokenC},
	}
	assertAuthHits(t, srv.snapshot(), want, "", []string{filePass})
}

type authWant struct {
	method string
	path   string
	token  string
	body   string
	ctype  string
}

type authHit struct {
	method string
	path   string
	token  []string
	ns     []string
	ctype  string
	body   []byte
}

type authHTTP struct {
	mu          sync.Mutex
	hits        []authHit
	rejected    map[string]bool
	forbidAll   bool
	loginStatus int
	lease       int
	tokens      []string
	logins      int
	pass        string
}

func (s *authHTTP) handler() http.Handler {
	return http.HandlerFunc(s.serve)
}

func (s *authHTTP) reject(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rejected == nil {
		s.rejected = make(map[string]bool)
	}
	s.rejected[token] = true
}

func (s *authHTTP) snapshot() []authHit {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]authHit, len(s.hits))
	copy(out, s.hits)
	return out
}

func (s *authHTTP) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read", http.StatusBadRequest)
		return
	}
	hit := authHit{
		method: r.Method,
		path:   r.URL.Path,
		token:  append([]string(nil), r.Header.Values("X-Vault-Token")...),
		ns:     append([]string(nil), r.Header.Values("X-Vault-Namespace")...),
		ctype:  r.Header.Get("Content-Type"),
		body:   body,
	}
	s.mu.Lock()
	s.hits = append(s.hits, hit)
	rejected := s.rejected[oneToken(hit)]
	forbidAll := s.forbidAll
	loginStatus := s.loginStatus
	lease := s.lease
	pass := s.pass
	loginN := 0
	if r.URL.Path == vaultLogin {
		s.logins++
		loginN = s.logins
	}
	tokens := append([]string(nil), s.tokens...)
	s.mu.Unlock()

	switch r.URL.Path {
	case vaultLogin:
		if loginStatus != 0 {
			w.WriteHeader(loginStatus)
			_, _ = io.WriteString(w, appSecretID)
			return
		}
		tok := appToken1
		if loginN-1 < len(tokens) {
			tok = tokens[loginN-1]
		}
		writeVaultAuth(w, tok, lease)
	case vaultRenew:
		writeVaultAuth(w, oneToken(hit), lease)
	default:
		if forbidAll || rejected {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, oneToken(hit)+"\n"+appSecretID+"\n"+filePass+"\n"+appPass)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"data": map[string]string{"username": "root", "password": pass},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeVaultAuth(w http.ResponseWriter, token string, lease int) {
	if lease == 0 {
		lease = appLease
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"auth": map[string]any{
			"client_token":   token,
			"lease_duration": lease,
			"renewable":      true,
		},
	})
}

func oneToken(h authHit) string {
	if len(h.token) != 1 {
		return ""
	}
	return h.token[0]
}

func assertAuthHits(t *testing.T, hits []authHit, want []authWant, namespace string, banned []string) {
	t.Helper()
	if len(hits) != len(want) {
		t.Fatalf("requests = %d, want %d (%s)", len(hits), len(want), hitPaths(hits))
	}
	for i, h := range hits {
		w := want[i]
		if h.method != w.method || h.path != w.path || h.ctype != w.ctype || string(h.body) != w.body {
			t.Fatalf("hit %d mismatch: %s %s", i, h.method, h.path)
		}
		if w.token == "" {
			if len(h.token) != 0 {
				t.Fatalf("hit %d has a token header", i)
			}
		} else if len(h.token) != 1 || h.token[0] != w.token {
			t.Fatalf("hit %d token mismatch", i)
		}
		if namespace == "" {
			if len(h.ns) != 0 {
				t.Fatalf("hit %d has a namespace", i)
			}
		} else if len(h.ns) != 1 || h.ns[0] != namespace {
			t.Fatalf("hit %d namespace mismatch", i)
		}
		// The login and put bodies are checked exactly above. Scan the
		// other hits, and every header, so a secret does not leak there.
		secretText := strings.Join(h.token, ",") + "\n" + strings.Join(h.ns, ",") + "\n" + h.ctype
		if w.body == "" {
			secretText += "\n" + string(h.body)
		}
		assertNoSecret(t, "hit", secretText, banned...)
	}
}

func hitPaths(hits []authHit) string {
	parts := make([]string, len(hits))
	for i, h := range hits {
		parts[i] = h.method + " " + h.path
	}
	return strings.Join(parts, ", ")
}
