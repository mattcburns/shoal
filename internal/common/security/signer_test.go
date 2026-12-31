// SPDX-License-Identifier: AGPL-3.0-or-later

package security

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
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

func TestReceiptSignerMLDSAPEMAndRawRoundTrip(t *testing.T) {
	priv87, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	pkcs887, err := x509.MarshalPKCS8PrivateKey(priv87)
	if err != nil {
		t.Fatal(err)
	}
	priv65, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	pkcs865, err := x509.MarshalPKCS8PrivateKey(priv65)
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	pem87Path := filepath.Join(tmp, "mldsa87.pem")
	if err := os.WriteFile(pem87Path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs887}), 0o600); err != nil {
		t.Fatal(err)
	}
	seed87Path := filepath.Join(tmp, "mldsa87.seed")
	if err := os.WriteFile(seed87Path, priv87.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	block87Path := filepath.Join(tmp, "mldsa87-block.pem")
	if err := os.WriteFile(block87Path, pem.EncodeToMemory(&pem.Block{Type: "ML-DSA-87 PRIVATE KEY", Bytes: priv87.Bytes()}), 0o600); err != nil {
		t.Fatal(err)
	}
	pem65Path := filepath.Join(tmp, "mldsa65.pem")
	if err := os.WriteFile(pem65Path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs865}), 0o600); err != nil {
		t.Fatal(err)
	}
	block65Path := filepath.Join(tmp, "mldsa65-block.pem")
	if err := os.WriteFile(block65Path, pem.EncodeToMemory(&pem.Block{Type: "ML-DSA-65 PRIVATE KEY", Bytes: priv65.Bytes()}), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path string
		alg  string
		pub  *mldsa.PublicKey
	}{
		{pem87Path, AlgMLDSA87, priv87.PublicKey()},
		{seed87Path, AlgMLDSA87, priv87.PublicKey()},
		{block87Path, AlgMLDSA87, priv87.PublicKey()},
		{pem65Path, AlgMLDSA65, priv65.PublicKey()},
		{block65Path, AlgMLDSA65, priv65.PublicKey()},
	}

	payload := map[string]any{"receipt_id": "rcpt_1", "passed": true}
	for _, tc := range cases {
		signer, err := NewReceiptSignerFromFile(tc.path)
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		if !signer.Enabled() {
			t.Fatalf("%s: expected enabled", tc.path)
		}
		info := signer.PublicKeyInfo()
		if !info.Enabled || info.Alg != tc.alg || len(info.KeyID) != 16 || len(info.Warnings) != 0 {
			t.Fatalf("%s: unexpected info %+v", tc.path, info)
		}
		env, warnings, err := signer.Sign(payload)
		if err != nil {
			t.Fatalf("%s: sign: %v", tc.path, err)
		}
		if len(warnings) != 0 || env == nil || env.Alg != tc.alg {
			t.Fatalf("%s: unexpected sign result env=%v warnings=%v", tc.path, env, warnings)
		}
		if err := VerifySignature(tc.pub, payload, *env); err != nil {
			t.Fatalf("%s: verify: %v", tc.path, err)
		}
		if err := VerifySignature(tc.pub, map[string]any{"receipt_id": "rcpt_1", "passed": false}, *env); err == nil {
			t.Fatalf("%s: expected tampered payload verification to fail", tc.path)
		}
	}
}

func TestReceiptSignerRejectsLegacyAndMLDSA44(t *testing.T) {
	tmp := t.TempDir()

	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edDER, err := x509.MarshalPKCS8PrivateKey(edPriv)
	if err != nil {
		t.Fatal(err)
	}
	edPath := filepath.Join(tmp, "ed25519.pem")
	if err := os.WriteFile(edPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: edDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewReceiptSignerFromFile(edPath); err == nil {
		t.Fatal("expected legacy Ed25519 key to be rejected")
	}

	ecPriv, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKCS8PrivateKey(ecPriv)
	if err != nil {
		t.Fatal(err)
	}
	ecPath := filepath.Join(tmp, "ec.pem")
	if err := os.WriteFile(ecPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewReceiptSignerFromFile(ecPath); err == nil {
		t.Fatal("expected ECDSA key to be rejected for receipt signing")
	}

	priv44, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewReceiptSignerFromPrivateKey(priv44); err == nil {
		t.Fatal("expected ML-DSA-44 key to be rejected")
	}
}

func TestGenerateSigningKeyPEM(t *testing.T) {
	for _, tc := range []struct {
		alg  string
		want string
	}{
		{"", AlgMLDSA87},
		{"ml-dsa-87", AlgMLDSA87},
		{"ml-dsa-65", AlgMLDSA65},
	} {
		privPEM, pubPEM, info, err := GenerateSigningKeyPEM(tc.alg)
		if err != nil {
			t.Fatalf("GenerateSigningKeyPEM(%q): %v", tc.alg, err)
		}
		if info.Alg != tc.want || !info.Enabled || len(pubPEM) == 0 || len(privPEM) == 0 {
			t.Fatalf("GenerateSigningKeyPEM(%q): unexpected info %+v", tc.alg, info)
		}
		p := filepath.Join(t.TempDir(), "gen.pem")
		if err := os.WriteFile(p, privPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		signer, err := NewReceiptSignerFromFile(p)
		if err != nil {
			t.Fatalf("reload generated key: %v", err)
		}
		if signer.PublicKeyInfo().KeyID != info.KeyID {
			t.Fatalf("key_id mismatch: got %s want %s", signer.PublicKeyInfo().KeyID, info.KeyID)
		}
	}
	if _, _, _, err := GenerateSigningKeyPEM("ed25519"); err == nil {
		t.Fatal("expected ed25519 keygen to be rejected")
	}
}
