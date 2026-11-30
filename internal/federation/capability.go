// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// CapabilityIssuer is the iss claim on hub-minted capability tokens.
	CapabilityIssuer = "shoal-hub"
	// CapabilityTTL is the lifetime of a proxied-call token.
	CapabilityTTL  = 2 * time.Minute
	capabilitySkew = 30 * time.Second
)

// Capability is the X-Shoal-Capability claim set.
type Capability struct {
	Issuer   string `json:"iss"`
	Audience string `json:"aud"`
	Subject  string `json:"sub"`
	TenantID string `json:"tenant_id"`
	DeviceID string `json:"device_id,omitempty"`
	JobID    string `json:"job_id,omitempty"`
	Scope    string `json:"scope"`
	Issued   int64  `json:"iat"`
	Expires  int64  `json:"exp"`
}

// CapabilityKey signs capability tokens and bundle catalog rows.
type CapabilityKey struct {
	key *ecdsa.PrivateKey
}

// NewCapabilityKey generates an in-memory P-256 key.
func NewCapabilityKey() (*CapabilityKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &CapabilityKey{key: key}, nil
}

// LoadOrCreateCapability reads capability.key from dir, or creates and saves it.
// An empty dir returns an in-memory key.
func LoadOrCreateCapability(dir string) (*CapabilityKey, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return NewCapabilityKey()
	}
	k, err := LoadCapability(dir)
	if err == nil {
		return k, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k, err = NewCapabilityKey()
	if err != nil {
		return nil, err
	}
	if err := k.Save(dir); err != nil {
		return nil, err
	}
	return k, nil
}

// LoadCapability reads capability.key.
func LoadCapability(dir string) (*CapabilityKey, error) {
	b, err := os.ReadFile(filepath.Join(dir, "capability.key"))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("federation: capability.key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("federation: capability key is not P-256")
	}
	return &CapabilityKey{key: key}, nil
}

// Save writes capability.key (mode 0600) and capability.pub.
func (k *CapabilityKey) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k.key)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(filepath.Join(dir, "capability.key"), keyPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "capability.pub"), k.PublicPEM(), 0o644)
}

// PublicPEM is the PKIX public key a site configures as SHOAL_HUB_CAPABILITY_PUB.
func (k *CapabilityKey) PublicPEM() []byte {
	der, err := x509.MarshalPKIXPublicKey(&k.key.PublicKey)
	if err != nil {
		return nil
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

// Public returns the verification key.
func (k *CapabilityKey) Public() *ecdsa.PublicKey { return &k.key.PublicKey }

// SignCapability returns a compact ES256 JWT. Zero Expires uses CapabilityTTL.
func (k *CapabilityKey) SignCapability(c Capability, now time.Time) (string, error) {
	if strings.TrimSpace(c.Audience) == "" || strings.TrimSpace(c.TenantID) == "" {
		return "", fmt.Errorf("federation: capability audience and tenant_id are required")
	}
	if c.Issuer == "" {
		c.Issuer = CapabilityIssuer
	}
	if c.Scope == "" {
		c.Scope = "operator"
	}
	if now.IsZero() {
		now = time.Now()
	}
	c.Issued = now.Unix()
	if c.Expires == 0 {
		c.Expires = now.Add(CapabilityTTL).Unix()
	}
	return signES256(k.key, "", c)
}

// VerifyCapability checks the signature, issuer, and expiry.
func VerifyCapability(pub *ecdsa.PublicKey, token string, now time.Time) (Capability, error) {
	raw, err := verifyES256(pub, token)
	if err != nil {
		return Capability{}, err
	}
	var c Capability
	if err := json.Unmarshal(raw, &c); err != nil {
		return Capability{}, fmt.Errorf("federation: capability claims")
	}
	if c.Issuer != CapabilityIssuer {
		return Capability{}, fmt.Errorf("federation: capability issuer")
	}
	if strings.TrimSpace(c.TenantID) == "" || strings.TrimSpace(c.Audience) == "" {
		return Capability{}, fmt.Errorf("federation: capability tenant_id and aud are required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	if c.Expires == 0 || now.After(time.Unix(c.Expires, 0).Add(capabilitySkew)) {
		return Capability{}, fmt.Errorf("federation: capability expired")
	}
	return c, nil
}

// ParsePublicPEM parses a PKIX EC public key.
func ParsePublicPEM(pemBytes []byte) (*ecdsa.PublicKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("federation: public key is not PEM")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, fmt.Errorf("federation: public key is not P-256")
	}
	return pub, nil
}

// BundlePayload is the signed catalog statement. The site checks the downloaded
// bytes against sha256 before trusting the row.
func BundlePayload(id, version, sha, rawURL string) []byte {
	return []byte("shoal-bundle\n" + strings.TrimSpace(id) + "\n" + strings.TrimSpace(version) + "\n" + strings.ToLower(strings.TrimSpace(sha)) + "\n" + strings.TrimSpace(rawURL))
}

// SignBundle signs a catalog row. sha is hex of the archive.
func (k *CapabilityKey) SignBundle(id, version, sha, rawURL string) (string, error) {
	sum := sha256.Sum256(BundlePayload(id, version, sha, rawURL))
	r, s, err := ecdsa.Sign(rand.Reader, k.key, sum[:])
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(ecdsaRS(r, s)), nil
}

// VerifyBundle checks a catalog signature.
func VerifyBundle(pub *ecdsa.PublicKey, id, version, sha, rawURL, sig string) error {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(sig))
	if err != nil || len(raw) != 64 {
		return fmt.Errorf("federation: bundle signature")
	}
	r := new(big.Int).SetBytes(raw[:32])
	s := new(big.Int).SetBytes(raw[32:])
	sum := sha256.Sum256(BundlePayload(id, version, sha, rawURL))
	if !ecdsa.Verify(pub, sum[:], r, s) {
		return fmt.Errorf("federation: bundle signature")
	}
	return nil
}

func signES256(key *ecdsa.PrivateKey, kid string, claims any) (string, error) {
	h := map[string]string{"alg": "ES256", "typ": "JWT"}
	if kid != "" {
		h["kid"] = kid
	}
	headerJSON, err := json.Marshal(h)
	if err != nil {
		return "", err
	}
	header := base64.RawURLEncoding.EncodeToString(headerJSON)
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	body := header + "." + base64.RawURLEncoding.EncodeToString(payload)
	sum := sha256.Sum256([]byte(body))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	return body + "." + base64.RawURLEncoding.EncodeToString(ecdsaRS(r, s)), nil
}

func verifyES256(pub *ecdsa.PublicKey, token string) (json.RawMessage, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("federation: capability token")
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("federation: capability token")
	}
	var header struct {
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil || header.Alg != "ES256" {
		return nil, fmt.Errorf("federation: capability alg")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, fmt.Errorf("federation: capability signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, sum[:], r, s) {
		return nil, fmt.Errorf("federation: capability signature")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("federation: capability token")
	}
	return payload, nil
}

func ecdsaRS(r, s *big.Int) []byte {
	out := make([]byte, 64)
	r.FillBytes(out[:32])
	s.FillBytes(out[32:])
	return out
}
