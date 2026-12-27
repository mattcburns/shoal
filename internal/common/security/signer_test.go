// SPDX-License-Identifier: AGPL-3.0-or-later

package security

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDisabledSignerWarns(t *testing.T) {
	s, err := NewReceiptSignerFromFile("")
	if err != nil {
		t.Fatal(err)
	}
	if s.Enabled() {
		t.Fatal("expected disabled signer")
	}
	info := s.PublicKeyInfo()
	if info.Enabled || !slices.Contains(info.Warnings, ReceiptSigningDisabledWarning) {
		t.Fatalf("unexpected disabled key info: %+v", info)
	}
	env, warnings, err := s.Sign(map[string]any{"ok": true})
	if err != nil {
		t.Fatal(err)
	}
	if env != nil {
		t.Fatalf("expected nil envelope, got %+v", env)
	}
	if !slices.Contains(warnings, ReceiptSigningDisabledWarning) {
		t.Fatalf("expected unsigned warning, got %v", warnings)
	}
}

func TestReceiptSignerPEMAndRawRoundTrip(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	pemPath := filepath.Join(tmp, "ed25519.pem")
	if err := os.WriteFile(pemPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), 0o600); err != nil {
		t.Fatal(err)
	}
	rawSeedPath := filepath.Join(tmp, "ed25519.seed")
	if err := os.WriteFile(rawSeedPath, priv.Seed(), 0o600); err != nil {
		t.Fatal(err)
	}
	rawFullPath := filepath.Join(tmp, "ed25519.raw")
	if err := os.WriteFile(rawFullPath, priv, 0o600); err != nil {
		t.Fatal(err)
	}

	payload := map[string]any{"receipt_id": "rcpt_1", "passed": true}
	for _, p := range []string{pemPath, rawSeedPath, rawFullPath} {
		signer, err := NewReceiptSignerFromFile(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if !signer.Enabled() {
			t.Fatalf("%s: expected enabled", p)
		}
		info := signer.PublicKeyInfo()
		if !info.Enabled || info.Alg != AlgEd25519 || len(info.KeyID) != 16 || len(info.Warnings) != 0 {
			t.Fatalf("%s: unexpected info %+v", p, info)
		}
		env, warnings, err := signer.Sign(payload)
		if err != nil {
			t.Fatalf("%s: sign: %v", p, err)
		}
		if len(warnings) != 0 || env == nil {
			t.Fatalf("%s: unexpected sign result env=%v warnings=%v", p, env, warnings)
		}
		if err := VerifySignature(pub, payload, *env); err != nil {
			t.Fatalf("%s: verify: %v", p, err)
		}
		if err := VerifySignature(pub, map[string]any{"receipt_id": "rcpt_1", "passed": false}, *env); err == nil {
			t.Fatalf("%s: expected tampered payload verification to fail", p)
		}
	}
}
