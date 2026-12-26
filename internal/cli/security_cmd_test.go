// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPhase5CLICommands(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/security/signing-key":
			_, _ = w.Write([]byte(`{"enabled":false,"warnings":["receipt_signing_disabled"]}`))
		case "/v1/attest/policies":
			_, _ = w.Write([]byte(`{"policies":[]}`))
		case "/v1/agent/trust-bundles":
			_, _ = w.Write([]byte(`{"trust_bundles":[]}`))
		case "/v1/sanitization/certificates":
			_, _ = w.Write([]byte(`{"certificates":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer ts.Close()

	cases := [][]string{
		{"security", "signing-key", "-api", ts.URL},
		{"attest", "policy", "list", "-api", ts.URL},
		{"trust-bundle", "list", "-api", ts.URL},
		{"trust-bundle", "schema"},
		{"sanitize", "cert", "list", "-api", ts.URL},
	}
	for _, args := range cases {
		if code := Run(args); code != 0 {
			t.Fatalf("Run(%v) = %d, want 0", args, code)
		}
	}
}
