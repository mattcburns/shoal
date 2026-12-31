// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

var supportedJWTAlgs = map[string]bool{
	"RS256": true,
	"RS384": true,
	"RS512": true,
	"PS256": true,
	"PS384": true,
	"PS512": true,
	"ES256": true,
	"ES384": true,
	"ES512": true,
	"EdDSA": true,
}

var cnsa2JWTAlgs = map[string]bool{
	"ES384": true,
	"ES512": true,
	"PS384": true,
	"PS512": true,
	"RS384": true,
	"RS512": true,
}

type OIDCConfig struct {
	Issuer             string
	Audience           string
	JWKSURL            string
	RolesClaim         string
	ScopeClaim         string
	CAFile             string
	TLSPQCMode         string
	AllowedAlgs        []string
	ClockSkew          time.Duration
	RefreshMinInterval time.Duration
	HTTPClient         *http.Client
}

type jwkKey struct {
	kid string
	pub crypto.PublicKey
}

type OIDCVerifier struct {
	cfg         OIDCConfig
	httpClient  *http.Client
	allowedAlgs map[string]bool
	minRSABits  int

	mu          sync.RWMutex
	jwksURL     string
	keys        []jwkKey
	lastRefresh time.Time
}

func resolveJWTAlgPolicy(pqcMode string, requested []string) (allowed map[string]bool, minRSABits int, err error) {
	cnsa2 := strings.EqualFold(strings.TrimSpace(pqcMode), string(tlsutil.PQCModeCNSA2))
	minRSABits = 2048
	if cnsa2 {
		minRSABits = 3072
	}
	if len(requested) > 0 {
		allowed = make(map[string]bool, len(requested))
		for _, raw := range requested {
			alg := strings.TrimSpace(raw)
			if alg == "" {
				continue
			}
			if !supportedJWTAlgs[alg] {
				return nil, 0, fmt.Errorf("%w: unsupported OIDC allowed algorithm %q", ErrValidation, alg)
			}
			allowed[alg] = true
		}
		if len(allowed) == 0 {
			return nil, 0, fmt.Errorf("%w: OIDC allowed algorithms list is empty", ErrValidation)
		}
		return allowed, minRSABits, nil
	}
	if cnsa2 {
		return cnsa2JWTAlgs, minRSABits, nil
	}
	return supportedJWTAlgs, minRSABits, nil
}

func NewOIDCVerifier(cfg OIDCConfig) (*OIDCVerifier, error) {
	cfg.Issuer = strings.TrimRight(strings.TrimSpace(cfg.Issuer), "/")
	cfg.Audience = strings.TrimSpace(cfg.Audience)
	cfg.JWKSURL = strings.TrimSpace(cfg.JWKSURL)
	if cfg.Issuer == "" && cfg.JWKSURL == "" {
		return nil, fmt.Errorf("%w: OIDC issuer or JWKS URL required", ErrValidation)
	}
	if cfg.RolesClaim == "" {
		cfg.RolesClaim = "roles"
	}
	if cfg.ClockSkew <= 0 {
		cfg.ClockSkew = 30 * time.Second
	}
	if cfg.RefreshMinInterval <= 0 {
		cfg.RefreshMinInterval = 30 * time.Second
	}
	allowedAlgs, minRSABits, err := resolveJWTAlgPolicy(cfg.TLSPQCMode, cfg.AllowedAlgs)
	if err != nil {
		return nil, err
	}
	hc := cfg.HTTPClient
	if hc == nil {
		baseTr, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			return nil, fmt.Errorf("auth: unexpected default transport %T", http.DefaultTransport)
		}
		tr := baseTr.Clone()
		mode, err := tlsutil.ParsePQCMode(cfg.TLSPQCMode)
		if err != nil {
			return nil, err
		}
		tlsCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface: "oidc",
			Mode:    mode,
			CAFile:  cfg.CAFile,
		})
		if err != nil {
			return nil, err
		}
		tr.TLSClientConfig = tlsCfg
		hc = &http.Client{Transport: tr, Timeout: 10 * time.Second}
	}
	return &OIDCVerifier{
		cfg:         cfg,
		jwksURL:     cfg.JWKSURL,
		httpClient:  hc,
		allowedAlgs: allowedAlgs,
		minRSABits:  minRSABits,
	}, nil
}

func (v *OIDCVerifier) VerifyToken(ctx context.Context, rawJWT string, now time.Time) (map[string]any, error) {
	parts := strings.Split(rawJWT, ".")
	if len(parts) != 3 {
		return nil, ErrUnauthorized
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrUnauthorized
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return nil, ErrUnauthorized
	}
	if !v.allowedAlgs[hdr.Alg] {
		return nil, fmt.Errorf("%w: unsupported or disallowed JWT alg %q", ErrUnauthorized, hdr.Alg)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrUnauthorized
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, ErrUnauthorized
	}

	signingInput := []byte(parts[0] + "." + parts[1])
	pub, err := v.lookupOrRefreshKey(ctx, hdr.Kid, now)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnauthorized, err)
	}
	if !verifySignature(hdr.Alg, pub, signingInput, sigBytes, v.minRSABits) {
		return nil, fmt.Errorf("%w: invalid JWT signature", ErrUnauthorized)
	}

	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, ErrUnauthorized
	}
	if err := v.validateClaims(claims, now); err != nil {
		return nil, err
	}
	return claims, nil
}

func (v *OIDCVerifier) MapClaimsToPrincipal(claims map[string]any, st *Store) (Principal, error) {
	roleSet := make(map[string]bool)
	var scopes []Scope
	if st != nil {
		for _, m := range st.ListOIDCMappings() {
			if claimMatches(claims, m.Claim, m.MatchValue) {
				for _, r := range m.Roles {
					roleSet[r] = true
				}
				scopes = append(scopes, cloneScopes(m.Scopes)...)
			}
		}
	}
	for _, r := range claimStrings(claims, v.cfg.RolesClaim) {
		roleSet[r] = true
	}
	if v.cfg.ScopeClaim != "" {
		sel := map[string]string{}
		for _, tag := range claimStrings(claims, v.cfg.ScopeClaim) {
			if k, val, ok := strings.Cut(tag, "="); ok && strings.TrimSpace(k) != "" && strings.TrimSpace(val) != "" {
				sel[strings.TrimSpace(k)] = strings.TrimSpace(val)
			}
		}
		if len(sel) > 0 {
			scopes = append(scopes, Scope{DeviceSelector: sel})
		}
	}
	roleNames := sortedKeys(roleSet)
	if len(roleNames) == 0 {
		return Principal{}, fmt.Errorf("%w: no mapped roles for OIDC token", ErrForbidden)
	}
	sub, _ := claims["sub"].(string)
	if sub == "" {
		sub = "unknown"
	}
	name, _ := claims["name"].(string)
	if name == "" {
		name, _ = claims["preferred_username"].(string)
	}
	if name == "" {
		name = sub
	}
	if st != nil {
		return st.ResolvePrincipal("oidc:"+sub, "oidc", name, "oidc", roleNames, scopes), nil
	}
	builtins := builtinRoles()
	var roles []Role
	for _, rn := range roleNames {
		if r, ok := builtins[rn]; ok {
			roles = append(roles, r)
		}
	}
	return buildPrincipal("oidc:"+sub, "oidc", name, "oidc", roles, scopes), nil
}

func (v *OIDCVerifier) lookupOrRefreshKey(ctx context.Context, kid string, now time.Time) (crypto.PublicKey, error) {
	if pub, ok := v.findKey(kid); ok {
		return pub, nil
	}
	if err := v.refreshJWKS(ctx, now, false); err != nil {
		return nil, err
	}
	if pub, ok := v.findKey(kid); ok {
		return pub, nil
	}
	return nil, fmt.Errorf("jwk kid %q not found", kid)
}

func (v *OIDCVerifier) findKey(kid string) (pub crypto.PublicKey, ok bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if kid == "" {
		if len(v.keys) == 1 {
			return v.keys[0].pub, true
		}
		return nil, false
	}
	for _, k := range v.keys {
		if k.kid == kid {
			return k.pub, true
		}
	}
	return nil, false
}

func (v *OIDCVerifier) refreshJWKS(ctx context.Context, now time.Time, force bool) error {
	v.mu.Lock()
	if !force && !v.lastRefresh.IsZero() && now.Sub(v.lastRefresh) < v.cfg.RefreshMinInterval {
		v.mu.Unlock()
		return fmt.Errorf("jwks refresh rate-limited")
	}
	jwksURL := v.jwksURL
	v.lastRefresh = now
	v.mu.Unlock()

	if jwksURL == "" {
		discURL := v.cfg.Issuer + "/.well-known/openid-configuration"
		body, err := v.fetchBytes(ctx, discURL)
		if err != nil {
			return err
		}
		var doc struct {
			JWKSURI string `json:"jwks_uri"`
		}
		if err := json.Unmarshal(body, &doc); err != nil || doc.JWKSURI == "" {
			return fmt.Errorf("invalid OIDC discovery document")
		}
		jwksURL = doc.JWKSURI
		v.mu.Lock()
		v.jwksURL = jwksURL
		v.mu.Unlock()
	}

	raw, err := v.fetchBytes(ctx, jwksURL)
	if err != nil {
		return err
	}
	keys, err := parseJWKS(raw)
	if err != nil {
		return err
	}
	v.mu.Lock()
	v.keys = keys
	v.mu.Unlock()
	return nil
}

func (v *OIDCVerifier) fetchBytes(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch %s: HTTP %d", u, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
}

func parseJWKS(raw []byte) ([]jwkKey, error) {
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Crv string `json:"crv"`
			N   string `json:"n"`
			E   string `json:"e"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, fmt.Errorf("decode JWKS: %w", err)
	}
	var out []jwkKey
	for _, k := range set.Keys {
		switch k.Kty {
		case "RSA":
			nb, errN := base64.RawURLEncoding.DecodeString(k.N)
			eb, errE := base64.RawURLEncoding.DecodeString(k.E)
			if errN != nil || errE != nil || len(nb) == 0 || len(eb) == 0 {
				continue
			}
			n := new(big.Int).SetBytes(nb)
			if n.BitLen() < 2048 {
				continue
			}
			e := int(new(big.Int).SetBytes(eb).Int64())
			if e <= 0 {
				continue
			}
			out = append(out, jwkKey{kid: k.Kid, pub: &rsa.PublicKey{N: n, E: e}})
		case "EC":
			var curve elliptic.Curve
			var coordLen int
			var uncompressed []byte
			switch k.Crv {
			case "P-256":
				curve = elliptic.P256()
				coordLen = 32
				uncompressed = make([]byte, 65)
			case "P-384":
				curve = elliptic.P384()
				coordLen = 48
				uncompressed = make([]byte, 97)
			case "P-521":
				curve = elliptic.P521()
				coordLen = 66
				uncompressed = make([]byte, 133)
			default:
				continue
			}
			xb, errX := base64.RawURLEncoding.DecodeString(k.X)
			yb, errY := base64.RawURLEncoding.DecodeString(k.Y)
			if errX != nil || errY != nil || len(xb) == 0 || len(yb) == 0 || len(xb) > coordLen || len(yb) > coordLen {
				continue
			}
			uncompressed[0] = 0x04
			copy(uncompressed[1+coordLen-len(xb):1+coordLen], xb)
			copy(uncompressed[1+coordLen*2-len(yb):], yb)
			pub, err := ecdsa.ParseUncompressedPublicKey(curve, uncompressed)
			if err != nil {
				continue
			}
			out = append(out, jwkKey{kid: k.Kid, pub: pub})
		case "OKP":
			if k.Crv != "Ed25519" {
				continue
			}
			xb, errX := base64.RawURLEncoding.DecodeString(k.X)
			if errX != nil || len(xb) != ed25519.PublicKeySize {
				continue
			}
			out = append(out, jwkKey{kid: k.Kid, pub: ed25519.PublicKey(xb)})
		}
	}
	return out, nil
}

func rsaHashAndDigest(alg string, input []byte) (crypto.Hash, []byte, bool) {
	switch alg {
	case "RS256", "PS256":
		s := sha256.Sum256(input)
		return crypto.SHA256, s[:], true
	case "RS384", "PS384":
		s := sha512.Sum384(input)
		return crypto.SHA384, s[:], true
	case "RS512", "PS512":
		s := sha512.Sum512(input)
		return crypto.SHA512, s[:], true
	default:
		return 0, nil, false
	}
}

func verifySignature(alg string, pub crypto.PublicKey, input, sig []byte, minRSABits int) bool {
	if minRSABits < 2048 {
		minRSABits = 2048
	}
	switch alg {
	case "RS256", "RS384", "RS512":
		rpub, ok := pub.(*rsa.PublicKey)
		if !ok || rpub.N == nil || rpub.N.BitLen() < minRSABits {
			return false
		}
		h, sum, ok := rsaHashAndDigest(alg, input)
		if !ok {
			return false
		}
		return rsa.VerifyPKCS1v15(rpub, h, sum, sig) == nil
	case "PS256", "PS384", "PS512":
		rpub, ok := pub.(*rsa.PublicKey)
		if !ok || rpub.N == nil || rpub.N.BitLen() < minRSABits {
			return false
		}
		h, sum, ok := rsaHashAndDigest(alg, input)
		if !ok {
			return false
		}
		return rsa.VerifyPSS(rpub, h, sum, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: h}) == nil
	case "ES256", "ES384", "ES512":
		epub, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return false
		}
		var size int
		var sum []byte
		var wantCurve elliptic.Curve
		switch alg {
		case "ES256":
			wantCurve = elliptic.P256()
			size = 32
			s := sha256.Sum256(input)
			sum = s[:]
		case "ES384":
			wantCurve = elliptic.P384()
			size = 48
			s := sha512.Sum384(input)
			sum = s[:]
		case "ES512":
			wantCurve = elliptic.P521()
			size = 66
			s := sha512.Sum512(input)
			sum = s[:]
		}
		if epub.Curve != wantCurve || len(sig) != size*2 {
			return false
		}
		r := new(big.Int).SetBytes(sig[:size])
		s := new(big.Int).SetBytes(sig[size:])
		return ecdsa.Verify(epub, sum, r, s)
	case "EdDSA":
		edpub, ok := pub.(ed25519.PublicKey)
		if !ok {
			return false
		}
		return ed25519.Verify(edpub, input, sig)
	default:
		return false
	}
}

func (v *OIDCVerifier) validateClaims(claims map[string]any, now time.Time) error {
	if v.cfg.Issuer != "" {
		iss, _ := claims["iss"].(string)
		if strings.TrimRight(iss, "/") != v.cfg.Issuer {
			return fmt.Errorf("%w: issuer mismatch", ErrUnauthorized)
		}
	}
	if v.cfg.Audience != "" {
		if !slices.Contains(claimStrings(claims, "aud"), v.cfg.Audience) {
			return fmt.Errorf("%w: audience mismatch", ErrUnauthorized)
		}
	}
	expFloat, ok := claims["exp"].(float64)
	if !ok {
		return fmt.Errorf("%w: missing exp claim", ErrUnauthorized)
	}
	exp := time.Unix(int64(expFloat), 0)
	if now.After(exp.Add(v.cfg.ClockSkew)) {
		return fmt.Errorf("%w: token expired", ErrUnauthorized)
	}
	if nbfFloat, ok := claims["nbf"].(float64); ok {
		nbf := time.Unix(int64(nbfFloat), 0)
		if now.Add(v.cfg.ClockSkew).Before(nbf) {
			return fmt.Errorf("%w: token not yet valid", ErrUnauthorized)
		}
	}
	return nil
}

func claimStrings(claims map[string]any, key string) []string {
	raw, ok := claims[key]
	if !ok || raw == nil {
		return nil
	}
	switch t := raw.(type) {
	case string:
		if strings.TrimSpace(t) == "" {
			return nil
		}
		return []string{strings.TrimSpace(t)}
	case []any:
		var out []string
		for _, el := range t {
			if s, ok := el.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func claimMatches(claims map[string]any, key, want string) bool {
	return slices.Contains(claimStrings(claims, key), want)
}
