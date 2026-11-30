// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Role is a tenant RBAC role. admin implies operator implies viewer.
type Role string

const (
	RoleViewer   Role = "viewer"
	RoleOperator Role = "operator"
	RoleAdmin    Role = "admin"
)

// Principal is a hub caller. Admin is the break-glass API token, which is
// not limited to one tenant.
type Principal struct {
	Subject string
	Admin   bool
	Access  map[string]Role
}

// Can reports whether the caller may act as need on tenant.
func (p Principal) Can(tenant string, need Role) bool {
	if p.Admin {
		return true
	}
	have, ok := p.Access[tenant]
	if !ok {
		return false
	}
	return roleRank(have) >= roleRank(need)
}

func roleRank(r Role) int {
	switch r {
	case RoleAdmin:
		return 3
	case RoleOperator:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// OIDCVerifier checks access tokens from one issuer. Keys come from discovery
// unless a test injects them with AddKey.
type OIDCVerifier struct {
	Issuer   string
	Audience string
	Client   *http.Client

	mu         sync.Mutex
	keys       map[string]crypto.PublicKey
	keysUntil  time.Time
	staticKeys map[string]crypto.PublicKey
}

// AddKey installs a verification key and skips discovery for that kid.
func (v *OIDCVerifier) AddKey(kid string, pub crypto.PublicKey) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.staticKeys == nil {
		v.staticKeys = map[string]crypto.PublicKey{}
	}
	v.staticKeys[kid] = pub
}

// Principal verifies a bearer access token and reads shoal_access.
func (v *OIDCVerifier) Principal(ctx context.Context, raw string) (Principal, error) {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) != 3 {
		return Principal{}, fmt.Errorf("federation: oidc token")
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Principal{}, fmt.Errorf("federation: oidc token")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return Principal{}, fmt.Errorf("federation: oidc token")
	}
	pub, err := v.key(ctx, header.Kid)
	if err != nil {
		return Principal{}, err
	}
	payload, err := verifyOIDCSig(pub, header.Alg, parts)
	if err != nil {
		return Principal{}, err
	}
	var claims struct {
		Issuer   string            `json:"iss"`
		Subject  string            `json:"sub"`
		Audience any               `json:"aud"`
		Expires  int64             `json:"exp"`
		Access   map[string]string `json:"shoal_access"`
		TenantID string            `json:"tenant_id"`
		Role     string            `json:"shoal_role"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Principal{}, fmt.Errorf("federation: oidc claims")
	}
	if claims.Issuer != strings.TrimRight(v.Issuer, "/") && claims.Issuer != v.Issuer {
		return Principal{}, fmt.Errorf("federation: oidc issuer")
	}
	if v.Audience != "" && !audienceHas(claims.Audience, v.Audience) {
		return Principal{}, fmt.Errorf("federation: oidc audience")
	}
	if claims.Expires == 0 || time.Now().After(time.Unix(claims.Expires, 0).Add(capabilitySkew)) {
		return Principal{}, fmt.Errorf("federation: oidc expired")
	}
	access := map[string]Role{}
	for tenant, role := range claims.Access {
		if r, ok := parseRole(role); ok && ValidSiteID(tenant) {
			access[tenant] = r
		}
	}
	if claims.TenantID != "" {
		if r, ok := parseRole(claims.Role); ok && ValidSiteID(claims.TenantID) {
			access[claims.TenantID] = r
		}
	}
	return Principal{Subject: claims.Subject, Access: access}, nil
}

func (v *OIDCVerifier) key(ctx context.Context, kid string) (crypto.PublicKey, error) {
	v.mu.Lock()
	if pub, ok := v.staticKeys[kid]; ok {
		v.mu.Unlock()
		return pub, nil
	}
	if v.keys != nil && time.Now().Before(v.keysUntil) {
		pub, ok := v.keys[kid]
		v.mu.Unlock()
		if ok {
			return pub, nil
		}
		return nil, fmt.Errorf("federation: oidc kid")
	}
	v.mu.Unlock()
	keys, err := v.discover(ctx)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	v.keys = keys
	v.keysUntil = time.Now().Add(5 * time.Minute)
	pub, ok := v.keys[kid]
	v.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("federation: oidc kid")
	}
	return pub, nil
}

// SignAccessToken mints an ES256 token for tests and for a hub that is also
// the issuer. Production callers present tokens from the identity provider.
func SignAccessToken(key *ecdsa.PrivateKey, kid string, claims any) (string, error) {
	return signES256(key, kid, claims)
}

func (v *OIDCVerifier) discover(ctx context.Context) (map[string]crypto.PublicKey, error) {
	client := v.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	issuer := strings.TrimRight(v.Issuer, "/")
	docReq, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, err
	}
	docResp, err := client.Do(docReq)
	if err != nil {
		return nil, err
	}
	defer docResp.Body.Close()
	if docResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("federation: oidc discovery status %d", docResp.StatusCode)
	}
	var doc struct {
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.NewDecoder(io.LimitReader(docResp.Body, 1<<20)).Decode(&doc); err != nil {
		return nil, err
	}
	if doc.JWKSURI == "" {
		return nil, fmt.Errorf("federation: oidc jwks_uri")
	}
	jwksReq, err := http.NewRequestWithContext(ctx, http.MethodGet, doc.JWKSURI, nil)
	if err != nil {
		return nil, err
	}
	jwksResp, err := client.Do(jwksReq)
	if err != nil {
		return nil, err
	}
	defer jwksResp.Body.Close()
	if jwksResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("federation: oidc jwks status %d", jwksResp.StatusCode)
	}
	var jwks struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(jwksResp.Body, 1<<20)).Decode(&jwks); err != nil {
		return nil, err
	}
	out := map[string]crypto.PublicKey{}
	for _, raw := range jwks.Keys {
		kid, pub, err := parseJWK(raw)
		if err != nil {
			continue
		}
		out[kid] = pub
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("federation: oidc jwks empty")
	}
	return out, nil
}

func parseJWK(raw json.RawMessage) (string, crypto.PublicKey, error) {
	var meta struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Crv string `json:"crv"`
		X   string `json:"x"`
		Y   string `json:"y"`
		N   string `json:"n"`
		E   string `json:"e"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", nil, err
	}
	switch meta.Kty {
	case "EC":
		if meta.Crv != "P-256" {
			return "", nil, fmt.Errorf("federation: jwk crv")
		}
		xb, err := base64.RawURLEncoding.DecodeString(meta.X)
		if err != nil {
			return "", nil, err
		}
		yb, err := base64.RawURLEncoding.DecodeString(meta.Y)
		if err != nil {
			return "", nil, err
		}
		pub := &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(xb),
			Y:     new(big.Int).SetBytes(yb),
		}
		return meta.Kid, pub, nil
	case "RSA":
		nb, err := base64.RawURLEncoding.DecodeString(meta.N)
		if err != nil {
			return "", nil, err
		}
		eb, err := base64.RawURLEncoding.DecodeString(meta.E)
		if err != nil {
			return "", nil, err
		}
		e := 0
		for _, b := range eb {
			e = e<<8 | int(b)
		}
		if e == 0 {
			return "", nil, fmt.Errorf("federation: jwk exponent")
		}
		return meta.Kid, &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}, nil
	default:
		return "", nil, fmt.Errorf("federation: jwk kty")
	}
}

func verifyOIDCSig(pub crypto.PublicKey, alg string, parts []string) (json.RawMessage, error) {
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("federation: oidc signature")
	}
	switch alg {
	case "ES256":
		ec, ok := pub.(*ecdsa.PublicKey)
		if !ok || len(sig) != 64 {
			return nil, fmt.Errorf("federation: oidc signature")
		}
		r := new(big.Int).SetBytes(sig[:32])
		s := new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(ec, sum[:], r, s) {
			return nil, fmt.Errorf("federation: oidc signature")
		}
	case "RS256":
		rk, ok := pub.(*rsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("federation: oidc signature")
		}
		if err := rsa.VerifyPKCS1v15(rk, crypto.SHA256, sum[:], sig); err != nil {
			return nil, fmt.Errorf("federation: oidc signature")
		}
	default:
		return nil, fmt.Errorf("federation: oidc alg")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("federation: oidc token")
	}
	return payload, nil
}

func audienceHas(aud any, want string) bool {
	switch t := aud.(type) {
	case string:
		return t == want
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}

func parseRole(s string) (Role, bool) {
	switch Role(strings.ToLower(strings.TrimSpace(s))) {
	case RoleViewer:
		return RoleViewer, true
	case RoleOperator:
		return RoleOperator, true
	case RoleAdmin:
		return RoleAdmin, true
	default:
		return "", false
	}
}
