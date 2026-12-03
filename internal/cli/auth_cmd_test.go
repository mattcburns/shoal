// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveTokenAndURLPrecedence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SHOAL_DATA_DIR", dir)
	t.Setenv("SHOAL_API_TOKEN", "")
	t.Setenv("SHOAL_API_TOKEN_FILE", "")
	t.Setenv("SHOAL_API_URL", "")
	t.Setenv("SHOAL_HTTP_ADDR", "")

	// Default when nothing is set.
	if tok, src := resolveDefaultAPIToken(); tok != "" || src != "none" {
		t.Fatalf("empty token=(%q,%q)", tok, src)
	}
	if u := resolveDefaultAPIURL(); u != "http://localhost:8088" {
		t.Fatalf("default url=%q", u)
	}

	// File fallback in SHOAL_DATA_DIR/token and api_url.
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("file-tok-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "api_url"), []byte("http://10.0.0.5:8088/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, src := resolveDefaultAPIToken(); tok != "file-tok-1" || !strings.HasPrefix(src, "file:") {
		t.Fatalf("data dir token=(%q,%q)", tok, src)
	}
	if u := resolveDefaultAPIURL(); u != "http://10.0.0.5:8088" {
		t.Fatalf("data dir url=%q", u)
	}

	// SHOAL_API_TOKEN_FILE overrides default token file.
	otherFile := filepath.Join(dir, "custom.tok")
	if err := os.WriteFile(otherFile, []byte("custom-file-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHOAL_API_TOKEN_FILE", otherFile)
	if tok, src := resolveDefaultAPIToken(); tok != "custom-file-tok" || src != "file:"+otherFile {
		t.Fatalf("token file=(%q,%q)", tok, src)
	}

	// SHOAL_API_TOKEN env overrides file.
	t.Setenv("SHOAL_API_TOKEN", "env-tok-win")
	if tok, src := resolveDefaultAPIToken(); tok != "env-tok-win" || src != "env:SHOAL_API_TOKEN" {
		t.Fatalf("env token=(%q,%q)", tok, src)
	}

	// SHOAL_API_URL env overrides api_url file.
	t.Setenv("SHOAL_API_URL", "https://shoal.example:8443/")
	if u := resolveDefaultAPIURL(); u != "https://shoal.example:8443" {
		t.Fatalf("env url=%q", u)
	}
}

func TestAuthLoginStatusLogoutFlow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SHOAL_DATA_DIR", dir)
	t.Setenv("SHOAL_API_TOKEN", "")
	t.Setenv("SHOAL_API_TOKEN_FILE", "")
	t.Setenv("SHOAL_API_URL", "")

	const secretTok = "super-secret-agent-token-xyz"

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+secretTok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"devices": []any{}})
	}))
	defer ts.Close()

	// 1. Login via stdin (keeps token out of argv).
	var out, errOut bytes.Buffer
	code := runAuth([]string{"login", "-api", ts.URL}, strings.NewReader(secretTok+"\n"), &out, &errOut)
	if code != 0 {
		t.Fatalf("login code=%d stderr=%s", code, errOut.String())
	}
	if strings.Contains(out.String(), secretTok) {
		t.Fatalf("login output leaked token: %s", out.String())
	}

	// 2. Status verifies authentication and never leaks token.
	out.Reset()
	errOut.Reset()
	code = runAuth([]string{"status"}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("status code=%d out=%s stderr=%s", code, out.String(), errOut.String())
	}
	if strings.Contains(out.String(), secretTok) {
		t.Fatalf("status output leaked token: %s", out.String())
	}
	var st map[string]any
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if st["status"] != "authenticated" || st["token_set"] != true {
		t.Fatalf("unexpected status: %#v", st)
	}

	// 3. Logout removes token & api_url.
	out.Reset()
	errOut.Reset()
	code = runAuth([]string{"logout", "-all"}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("logout code=%d stderr=%s", code, errOut.String())
	}
	if tok, _ := resolveDefaultAPIToken(); tok != "" {
		t.Fatalf("expected empty token after logout, got %q", tok)
	}

	// 4. Status now reports unauthorized (exit 3).
	out.Reset()
	errOut.Reset()
	code = runAuth([]string{"status", "-api", ts.URL}, strings.NewReader(""), &out, &errOut)
	if code != 3 {
		t.Fatalf("expected exit 3 when unauthorized, got %d out=%s", code, out.String())
	}
}
