// SPDX-License-Identifier: AGPL-3.0-or-later

package security

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	ReceiptSigningDisabledWarning = "receipt_signing_disabled: configure SHOAL_RECEIPT_SIGNING_KEY_FILE to cryptographically sign this receipt"
	StartupSigningDisabledLog     = "receipt signing disabled; set SHOAL_RECEIPT_SIGNING_KEY_FILE to cryptographically sign attestation receipts and sanitization certificates"
	AlgEd25519                    = "Ed25519"
)

type SignatureEnvelope struct {
	Alg           string `json:"alg"`
	KeyID         string `json:"key_id"`
	SigBase64     string `json:"sig_base64"`
	PayloadSHA256 string `json:"payload_sha256"`
}

type PublicKeyInfo struct {
	Enabled         bool     `json:"enabled"`
	Alg             string   `json:"alg,omitempty"`
	KeyID           string   `json:"key_id,omitempty"`
	PublicKeyBase64 string   `json:"public_key_base64,omitempty"`
	PublicKeyPEM    string   `json:"public_key_pem,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

type ReceiptSigner struct {
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
	keyID string
	pem   string
}

func NewDisabledSigner() *ReceiptSigner {
	return &ReceiptSigner{}
}

func NewReceiptSignerFromPrivateKey(priv ed25519.PrivateKey) (*ReceiptSigner, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("security: invalid ed25519 private key length %d", len(priv))
	}
	pubAny := priv.Public()
	pub, ok := pubAny.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("security: failed to derive ed25519 public key")
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("security: marshal ed25519 public key: %w", err)
	}
	sum := sha256.Sum256(pub)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	return &ReceiptSigner{
		priv:  append(ed25519.PrivateKey(nil), priv...),
		pub:   append(ed25519.PublicKey(nil), pub...),
		keyID: hex.EncodeToString(sum[:8]),
		pem:   string(pemBytes),
	}, nil
}

func NewReceiptSignerFromFile(path string) (*ReceiptSigner, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return NewDisabledSigner(), nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("security: read receipt signing key %s: %w", path, err)
	}
	priv, err := parseEd25519PrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("security: parse receipt signing key %s: %w", path, err)
	}
	return NewReceiptSignerFromPrivateKey(priv)
}

func parseEd25519PrivateKey(raw []byte) (ed25519.PrivateKey, error) {
	if len(raw) == ed25519.SeedSize {
		return ed25519.NewKeyFromSeed(raw), nil
	}
	if len(raw) == ed25519.PrivateKeySize {
		return ed25519.PrivateKey(raw), nil
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("expected PEM or raw 32/64-byte ed25519 private key")
	}
	switch block.Type {
	case "ED25519 PRIVATE KEY":
		if len(block.Bytes) == ed25519.SeedSize {
			return ed25519.NewKeyFromSeed(block.Bytes), nil
		}
		if len(block.Bytes) == ed25519.PrivateKeySize {
			return ed25519.PrivateKey(block.Bytes), nil
		}
		return nil, fmt.Errorf("unexpected ED25519 PRIVATE KEY byte length %d", len(block.Bytes))
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse pkcs8 private key: %w", err)
		}
		priv, ok := parsed.(ed25519.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("pkcs8 key is %T, want ed25519.PrivateKey", parsed)
		}
		return priv, nil
	default:
		return nil, fmt.Errorf("unsupported PEM block type %q", block.Type)
	}
}

func (s *ReceiptSigner) Enabled() bool {
	return s != nil && len(s.priv) == ed25519.PrivateKeySize && len(s.pub) == ed25519.PublicKeySize
}

func (s *ReceiptSigner) PublicKeyInfo() PublicKeyInfo {
	if !s.Enabled() {
		return PublicKeyInfo{
			Enabled:  false,
			Warnings: []string{ReceiptSigningDisabledWarning},
		}
	}
	return PublicKeyInfo{
		Enabled:         true,
		Alg:             AlgEd25519,
		KeyID:           s.keyID,
		PublicKeyBase64: base64.StdEncoding.EncodeToString(s.pub),
		PublicKeyPEM:    s.pem,
	}
}

func (s *ReceiptSigner) Sign(payload any) (*SignatureEnvelope, []string, error) {
	if !s.Enabled() {
		return nil, []string{ReceiptSigningDisabledWarning}, nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("security: marshal receipt payload: %w", err)
	}
	sum := sha256.Sum256(raw)
	sig := ed25519.Sign(s.priv, raw)
	return &SignatureEnvelope{
		Alg:           AlgEd25519,
		KeyID:         s.keyID,
		SigBase64:     base64.StdEncoding.EncodeToString(sig),
		PayloadSHA256: hex.EncodeToString(sum[:]),
	}, nil, nil
}

func VerifySignature(pub ed25519.PublicKey, payload any, env SignatureEnvelope) error {
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("security: invalid ed25519 public key length %d", len(pub))
	}
	if env.Alg != AlgEd25519 {
		return fmt.Errorf("security: unsupported signature alg %q", env.Alg)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("security: marshal receipt payload: %w", err)
	}
	sum := sha256.Sum256(raw)
	gotSHA := hex.EncodeToString(sum[:])
	if !strings.EqualFold(gotSHA, env.PayloadSHA256) {
		return fmt.Errorf("security: payload sha256 mismatch (got %s want %s)", gotSHA, env.PayloadSHA256)
	}
	sig, err := base64.StdEncoding.DecodeString(env.SigBase64)
	if err != nil {
		return fmt.Errorf("security: decode signature base64: %w", err)
	}
	if !ed25519.Verify(pub, raw, sig) {
		return errors.New("security: ed25519 signature verification failed")
	}
	return nil
}
