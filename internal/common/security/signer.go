// SPDX-License-Identifier: AGPL-3.0-or-later

package security

import (
	"crypto/mldsa"
	"crypto/rand"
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
	ReceiptSigningDisabledWarning = "receipt_signing_disabled: configure SHOAL_RECEIPT_SIGNING_KEY_FILE with an ML-DSA-87 or ML-DSA-65 private key to cryptographically sign this receipt"
	StartupSigningDisabledLog     = "receipt signing disabled; set SHOAL_RECEIPT_SIGNING_KEY_FILE (ML-DSA-87 or ML-DSA-65) to cryptographically sign attestation receipts and sanitization certificates"
	AlgMLDSA87                    = "ML-DSA-87"
	AlgMLDSA65                    = "ML-DSA-65"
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
	priv  *mldsa.PrivateKey
	pub   *mldsa.PublicKey
	alg   string
	keyID string
	pem   string
}

func NewDisabledSigner() *ReceiptSigner {
	return &ReceiptSigner{}
}

func mldsaAlgName(params mldsa.Parameters) (string, error) {
	switch params {
	case mldsa.MLDSA87():
		return AlgMLDSA87, nil
	case mldsa.MLDSA65():
		return AlgMLDSA65, nil
	default:
		return "", fmt.Errorf("security: unsupported ML-DSA parameter set %s (want ML-DSA-87 or ML-DSA-65)", params.String())
	}
}

func parseMLDSAParams(alg string) (mldsa.Parameters, error) {
	switch strings.ToLower(strings.TrimSpace(alg)) {
	case "", "ml-dsa-87", "mldsa87", "mldsa-87":
		return mldsa.MLDSA87(), nil
	case "ml-dsa-65", "mldsa65", "mldsa-65":
		return mldsa.MLDSA65(), nil
	default:
		return mldsa.Parameters{}, fmt.Errorf("security: unsupported receipt signing algorithm %q (want ml-dsa-87 or ml-dsa-65)", alg)
	}
}

func GenerateSigningKeyPEM(alg string) (privPEM, pubPEM []byte, info PublicKeyInfo, err error) {
	params, err := parseMLDSAParams(alg)
	if err != nil {
		return nil, nil, PublicKeyInfo{}, err
	}
	priv, err := mldsa.GenerateKey(params)
	if err != nil {
		return nil, nil, PublicKeyInfo{}, fmt.Errorf("security: generate %s key: %w", params.String(), err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, PublicKeyInfo{}, fmt.Errorf("security: marshal %s private key: %w", params.String(), err)
	}
	signer, err := NewReceiptSignerFromPrivateKey(priv)
	if err != nil {
		return nil, nil, PublicKeyInfo{}, err
	}
	privPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	return privPEM, []byte(signer.pem), signer.PublicKeyInfo(), nil
}

func NewReceiptSignerFromPrivateKey(priv *mldsa.PrivateKey) (*ReceiptSigner, error) {
	if priv == nil {
		return nil, errors.New("security: nil ML-DSA private key")
	}
	pub := priv.PublicKey()
	alg, err := mldsaAlgName(pub.Parameters())
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("security: marshal %s public key: %w", alg, err)
	}
	sum := sha256.Sum256(pub.Bytes())
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	return &ReceiptSigner{
		priv:  priv,
		pub:   pub,
		alg:   alg,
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
	priv, err := parseMLDSAPrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("security: parse receipt signing key %s: %w", path, err)
	}
	return NewReceiptSignerFromPrivateKey(priv)
}

func parseMLDSAPrivateKey(raw []byte) (*mldsa.PrivateKey, error) {
	if len(raw) == mldsa.PrivateKeySize {
		return mldsa.NewPrivateKey(mldsa.MLDSA87(), raw)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("expected PKCS#8 PEM or raw 32-byte ML-DSA-87 seed")
	}
	switch block.Type {
	case "ML-DSA-87 PRIVATE KEY":
		if len(block.Bytes) != mldsa.PrivateKeySize {
			return nil, fmt.Errorf("unexpected ML-DSA-87 PRIVATE KEY seed length %d", len(block.Bytes))
		}
		return mldsa.NewPrivateKey(mldsa.MLDSA87(), block.Bytes)
	case "ML-DSA-65 PRIVATE KEY":
		if len(block.Bytes) != mldsa.PrivateKeySize {
			return nil, fmt.Errorf("unexpected ML-DSA-65 PRIVATE KEY seed length %d", len(block.Bytes))
		}
		return mldsa.NewPrivateKey(mldsa.MLDSA65(), block.Bytes)
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse pkcs8 private key: %w", err)
		}
		priv, ok := parsed.(*mldsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("pkcs8 key is %T, want *mldsa.PrivateKey (ML-DSA-87 or ML-DSA-65)", parsed)
		}
		if _, err := mldsaAlgName(priv.PublicKey().Parameters()); err != nil {
			return nil, err
		}
		return priv, nil
	default:
		return nil, fmt.Errorf("unsupported PEM block type %q (want PRIVATE KEY, ML-DSA-87 PRIVATE KEY, or ML-DSA-65 PRIVATE KEY)", block.Type)
	}
}

func (s *ReceiptSigner) Enabled() bool {
	return s != nil && s.priv != nil && s.pub != nil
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
		Alg:             s.alg,
		KeyID:           s.keyID,
		PublicKeyBase64: base64.StdEncoding.EncodeToString(s.pub.Bytes()),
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
	sig, err := s.priv.Sign(rand.Reader, raw, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("security: sign receipt payload with %s: %w", s.alg, err)
	}
	return &SignatureEnvelope{
		Alg:           s.alg,
		KeyID:         s.keyID,
		SigBase64:     base64.StdEncoding.EncodeToString(sig),
		PayloadSHA256: hex.EncodeToString(sum[:]),
	}, nil, nil
}

func VerifySignature(pub *mldsa.PublicKey, payload any, env SignatureEnvelope) error {
	if pub == nil {
		return errors.New("security: nil ML-DSA public key")
	}
	wantAlg, err := mldsaAlgName(pub.Parameters())
	if err != nil {
		return err
	}
	if env.Alg != wantAlg {
		return fmt.Errorf("security: signature alg %q does not match public key alg %q", env.Alg, wantAlg)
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
	if err := mldsa.Verify(pub, raw, sig, nil); err != nil {
		return fmt.Errorf("security: %s signature verification failed: %w", wantAlg, err)
	}
	return nil
}
