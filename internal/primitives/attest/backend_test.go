// SPDX-License-Identifier: AGPL-3.0-or-later

package attest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/agent/tpm"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/trustdir"
)

func TestMain(m *testing.M) {
	switch os.Getenv("SHOAL_ATTEST_EXEC_HELPER") {
	case "1":
		_, _ = io.Copy(io.Discard, os.Stdin)
		_, _ = os.Stdout.WriteString(`{"verifier":"lab-exec","passed":true,"detail":"ok"}`)
		os.Exit(0)
	case "nonjson":
		_, _ = io.Copy(io.Discard, os.Stdin)
		_, _ = os.Stdout.WriteString("usage: verify [flags]\n")
		os.Exit(0)
	case "stderr_ok":
		_, _ = io.Copy(io.Discard, os.Stdin)
		_, _ = os.Stderr.WriteString("warn: advisory message\n")
		_, _ = os.Stdout.WriteString(`{"verifier":"lab-exec","passed":true,"detail":"ok"}`)
		os.Exit(0)
	case "args":
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = json.NewEncoder(os.Stdout).Encode(attest.ExternalVerdict{
			Verifier: "lab-exec",
			Passed:   true,
			Detail:   strings.Join(os.Args[1:], "|"),
		})
		os.Exit(0)
	case "fail_stderr":
		_, _ = io.Copy(io.Discard, os.Stdin)
		_, _ = os.Stderr.WriteString("policy rejected host")
		os.Exit(1)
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

func TestVerifierModeExecRejectsUnterminatedQuote(t *testing.T) {
	if _, err := attest.NewVerifier(attest.VerifierOptions{Mode: "exec", ExternalCmd: `verify "unterminated`}); err == nil {
		t.Fatal("expected malformed command to fail")
	}
}

func TestVerifierHTTPBackend(t *testing.T) {
	var gotNonce string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			NonceHex string `json:"nonce_hex"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotNonce = req.NonceHex
		_ = json.NewEncoder(w).Encode(attest.ExternalVerdict{Verifier: "lab-http", Passed: true, Detail: "ok"})
	}))
	defer ts.Close()
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "http", ExternalURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	got := v.VerifyExternal(context.Background(), "tpm", tpm.AttestEvidence{}, "deadbeef", attest.Policy{ID: "p"}, nil)
	if !got.Passed || got.Verifier != "lab-http" || gotNonce != "deadbeef" {
		t.Fatalf("unexpected verdict=%+v nonce=%q", got, gotNonce)
	}
}

func TestVerifierExecBackend(t *testing.T) {
	t.Setenv("SHOAL_ATTEST_EXEC_HELPER", "1")
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "exec", ExternalCmd: os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	got := v.VerifyExternal(context.Background(), "cc", nil, "abcd", attest.Policy{}, json.RawMessage(`{"kind":"sev-snp"}`))
	if !got.Passed || got.Verifier != "lab-exec" {
		t.Fatalf("unexpected verdict: %+v", got)
	}
}

func TestVerifierExecFailsClosedOnNonJSONExitZero(t *testing.T) {
	t.Setenv("SHOAL_ATTEST_EXEC_HELPER", "nonjson")
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "exec", ExternalCmd: os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	got := v.VerifyExternal(context.Background(), "tpm", tpm.AttestEvidence{}, "abcd", attest.Policy{}, nil)
	if got.Passed || !strings.Contains(got.Detail, "invalid JSON output") {
		t.Fatalf("expected fail-closed verdict on non-JSON exit 0, got %+v", got)
	}
}

func TestVerifierExecIgnoresStderrWhenStdoutJSONValid(t *testing.T) {
	t.Setenv("SHOAL_ATTEST_EXEC_HELPER", "stderr_ok")
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "exec", ExternalCmd: os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	got := v.VerifyExternal(context.Background(), "tpm", tpm.AttestEvidence{}, "abcd", attest.Policy{}, nil)
	if !got.Passed || got.Verifier != "lab-exec" {
		t.Fatalf("expected valid stdout JSON to pass despite stderr noise, got %+v", got)
	}
}

func TestVerifierExecReportsStderrOnNonZeroExit(t *testing.T) {
	t.Setenv("SHOAL_ATTEST_EXEC_HELPER", "fail_stderr")
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "exec", ExternalCmd: os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	got := v.VerifyExternal(context.Background(), "tpm", tpm.AttestEvidence{}, "abcd", attest.Policy{}, nil)
	if got.Passed || !strings.Contains(got.Detail, "policy rejected host") {
		t.Fatalf("expected failure detail from stderr, got %+v", got)
	}
}

func TestVerifierExecParsesQuotedArgs(t *testing.T) {
	t.Setenv("SHOAL_ATTEST_EXEC_HELPER", "args")
	cmd := `"` + os.Args[0] + `" --flag "value with spaces"`
	v, err := attest.NewVerifier(attest.VerifierOptions{Mode: "exec", ExternalCmd: cmd})
	if err != nil {
		t.Fatal(err)
	}
	got := v.VerifyExternal(context.Background(), "tpm", tpm.AttestEvidence{}, "abcd", attest.Policy{}, nil)
	if !got.Passed || got.Detail != "--flag|value with spaces" {
		t.Fatalf("unexpected parsed args verdict: %+v", got)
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
