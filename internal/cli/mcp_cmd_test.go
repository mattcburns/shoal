// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPStdioBridgeForwardsFrames(t *testing.T) {
	var sawSession string
	var calls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		calls++
		if strings.Contains(string(body), "notifications/initialized") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if calls > 1 {
			sawSession = r.Header.Get("Mcp-Session-Id")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-1")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	}))
	defer ts.Close()

	in := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		"",
	}, "\n"))
	var out, errOut bytes.Buffer
	code := runMCP([]string{"-api", ts.URL, "-token", "tok"}, in, &out, &errOut)
	if code != 0 {
		t.Fatalf("runMCP=%d stderr=%s", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout lines=%q", out.String())
	}
	if !strings.Contains(lines[0], `"ok":true`) || !strings.Contains(lines[1], `"ok":true`) {
		t.Fatalf("stdout=%s", out.String())
	}
	if sawSession != "sess-1" {
		t.Fatalf("session forwarded=%q", sawSession)
	}
}
