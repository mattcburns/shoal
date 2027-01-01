// SPDX-License-Identifier: AGPL-3.0-or-later

package attest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/mattcburns/shoal/internal/agent/tpm"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/trustdir"
)

func TestMain(m *testing.M) {
	if os.Getenv("SHOAL_ATTEST_EXEC_HELPER") == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_, _ = os.Stdout.WriteString(`{"verifier":"lab-exec","passed":true,"detail":"ok"}`)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestVerifierModeBuiltinIgnoresExternal(t *testing.T) {
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "builtin", ExternalURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Mode() != "builtin" {
		t.Fatalf("mode=%q", v.Mode())
	}
}

func TestVerifierModeHTTPRequiresURL(t *testing.T) {
	if _, err := attest.NewVerifier(attest.VerifierOptions{Mode: "http"}); err == nil {
		t.Fatal("expected http mode without URL to fail")
	}
}

func TestVerifierModeExecRequiresCmd(t *testing.T) {
	if _, err := attest.NewVerifier(attest.VerifierOptions{Mode: "exec"}); err == nil {
		t.Fatal("expected exec mode without command to fail")
	}
}

func TestVerifierHTTPBackend(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(attest.ExternalVerdict{Verifier: "lab-http", Passed: true, Detail: "ok"})
	}))
	defer ts.Close()
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "http", ExternalURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	got := v.VerifyExternal(context.Background(), "tpm", tpm.AttestEvidence{}, attest.Policy{ID: "p"}, nil)
	if !got.Passed || got.Verifier != "lab-http" {
		t.Fatalf("unexpected verdict: %+v", got)
	}
}

func TestVerifierExecBackend(t *testing.T) {
	t.Setenv("SHOAL_ATTEST_EXEC_HELPER", "1")
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "exec", ExternalCmd: os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	got := v.VerifyExternal(context.Background(), "cc", nil, attest.Policy{}, json.RawMessage(`{"kind":"sev-snp"}`))
	if !got.Passed || got.Verifier != "lab-exec" {
		t.Fatalf("unexpected verdict: %+v", got)
	}
}

func TestVerifierRejectsUnknownMode(t *testing.T) {
	if _, err := attest.NewVerifier(attest.VerifierOptions{Mode: "remote"}); err == nil {
		t.Fatal("expected unknown mode to fail")
	}
}

func TestTrustMaterialTypeAlias(_ *testing.T) {
	var _ trustdir.Material
}
