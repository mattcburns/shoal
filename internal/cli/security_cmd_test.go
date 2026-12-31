// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/security"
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

	keyPath := filepath.Join(t.TempDir(), "receipt.pem")
	cases := [][]string{
		{"security", "signing-key", "-api", ts.URL},
		{"security", "keygen", "-alg", "ml-dsa-87", "-out", keyPath, "-json"},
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
	signer, err := security.NewReceiptSignerFromFile(keyPath)
	if err != nil {
		t.Fatalf("load generated signing key: %v", err)
	}
	if !signer.Enabled() || signer.PublicKeyInfo().Alg != security.AlgMLDSA87 {
		t.Fatalf("unexpected generated signer info: %+v", signer.PublicKeyInfo())
	}
	if code := Run([]string{"security", "keygen", "-out", keyPath}); code != 4 {
		t.Fatalf("expected exit 4 without -force, got %d", code)
	}
	if code := Run([]string{"security", "keygen", "-alg", "ml-dsa-65", "-out", keyPath, "-force", "-json"}); code != 0 {
		t.Fatalf("expected exit 0 with -force, got %d", code)
	}
	signer65, err := security.NewReceiptSignerFromFile(keyPath)
	if err != nil {
		t.Fatalf("load overwritten signing key: %v", err)
	}
	if signer65.PublicKeyInfo().Alg != security.AlgMLDSA65 {
		t.Fatalf("expected ML-DSA-65, got %+v", signer65.PublicKeyInfo())
	}
}
