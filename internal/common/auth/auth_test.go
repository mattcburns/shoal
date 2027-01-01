// SPDX-License-Identifier: AGPL-3.0-or-later

package auth_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestAPIKeyLifecycleAndStorageHygiene(t *testing.T) {
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "shoal.db"), Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := auth.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}

	exp := time.Now().UTC().Add(time.Hour)
	created, err := st.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:      "ci-deploy",
		Roles:     []string{auth.RoleProvisioner},
		Scopes:    []auth.Scope{{DeviceSelector: map[string]string{"site": "iad1", "env": "staging"}}},
		ExpiresAt: &exp,
		CreatedBy: "static:api-token",
	})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if !strings.HasPrefix(created.Token, "shoal_ak_") {
		t.Fatalf("unexpected token prefix: %q", created.Token)
	}

	for _, name := range []string{"shoal.db", "shoal.db-wal", "shoal.db-shm"} {
		rawOnDisk, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatal(err)
		}
		if strings.Contains(string(rawOnDisk), created.Token) {
			t.Fatalf("plaintext API key token must never be persisted in %s", name)
		}
	}

	p, err := st.AuthenticateKey(created.Token, time.Now().UTC())
	if err != nil {
		t.Fatalf("AuthenticateKey: %v", err)
	}
	if p.ID != "key:"+created.Key.KeyID || !p.HasPermission(auth.PermJobManage) {
		t.Fatalf("unexpected principal: %+v", p)
	}
	if !p.MatchesDevice(map[string]string{"site": "iad1", "env": "staging"}) {
		t.Fatal("expected matching scope")
	}
	if p.MatchesDevice(map[string]string{"site": "iad1", "env": "prod"}) {
		t.Fatal("expected out-of-scope rejection")
	}

	if _, err := st.AuthenticateKey(created.Token, exp.Add(time.Second)); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for expired key, got %v", err)
	}

	if _, err := st.RevokeKey(t.Context(), created.Key.KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateKey(created.Token, time.Now().UTC()); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for revoked key, got %v", err)
	}

	if err := st.DeleteKey(t.Context(), created.Key.KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetKey(created.Key.KeyID); !errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestAPIKeyVerifiedCacheInvalidation(t *testing.T) {
	st, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	created, err := st.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:  "cache-key",
		Roles: []string{auth.RoleViewer},
	})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := st.AuthenticateKey(created.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if p1.HasPermission(auth.PermJobStart) {
		t.Fatal("viewer should not start jobs")
	}
	p2, err := st.AuthenticateKey(created.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if p2.ID != p1.ID {
		t.Fatalf("cached principal mismatch: %+v vs %+v", p1, p2)
	}
	wrong := created.Token[:len(created.Token)-1] + "x"
	if wrong == created.Token {
		wrong = created.Token + "x"
	}
	if _, err := st.AuthenticateKey(wrong, time.Now().UTC()); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected wrong secret to miss verified cache, got %v", err)
	}

	roles := []string{auth.RoleOperator}
	if _, err := st.UpdateKey(t.Context(), created.Key.KeyID, auth.UpdateKeyInput{Roles: roles}); err != nil {
		t.Fatal(err)
	}
	p3, err := st.AuthenticateKey(created.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if !p3.HasPermission(auth.PermJobStart) {
		t.Fatal("expected UpdateKey to invalidate cached viewer principal")
	}

	if _, err := st.RevokeKey(t.Context(), created.Key.KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateKey(created.Token, time.Now().UTC()); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected revoke to invalidate cache, got %v", err)
	}

	created2, err := st.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:  "delete-key",
		Roles: []string{auth.RoleViewer},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateKey(created2.Token, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteKey(t.Context(), created2.Key.KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateKey(created2.Token, time.Now().UTC()); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected delete to invalidate cache, got %v", err)
	}
}

func TestRoleCRUDAndScopeEvaluator(t *testing.T) {
	st, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutRole(t.Context(), auth.Role{ID: auth.RoleAdmin, Permissions: []string{auth.PermDeviceRead}}); !errors.Is(err, auth.ErrBuiltinReadOnly) {
		t.Fatalf("expected ErrBuiltinReadOnly modifying builtin, got %v", err)
	}
	if err := st.DeleteRole(t.Context(), auth.RoleViewer); !errors.Is(err, auth.ErrBuiltinReadOnly) {
		t.Fatalf("expected ErrBuiltinReadOnly deleting builtin, got %v", err)
	}

	custom, err := st.PutRole(t.Context(), auth.Role{
		ID:              "rack-tech",
		Description:     "Custom rack tech",
		Permissions:     []string{auth.PermDeviceRead, auth.PermJobStart},
		MaxCapabilities: []string{auth.CapDisruptive},
	})
	if err != nil || custom.ID != "rack-tech" {
		t.Fatalf("PutRole: err=%v role=%+v", err, custom)
	}
	p := st.ResolvePrincipal("u1", "api_key", "tech", "api_key", []string{"rack-tech"}, []auth.Scope{
		{DeviceSelector: map[string]string{}},
	})
	if p.MatchesDevice(map[string]string{"rack": "r1"}) {
		t.Fatal("empty device_selector must fail closed")
	}
	p2 := st.ResolvePrincipal("u2", "api_key", "tech", "api_key", []string{"rack-tech"}, []auth.Scope{
		{DeviceSelector: map[string]string{"rack": "r1"}, MaxCapabilities: []string{auth.CapDisruptive, auth.CapDestructive}},
	})
	if ok, _ := p2.AllowsCapabilities(map[string]string{"rack": "r1"}, []string{auth.CapDisruptive}); !ok {
		t.Fatal("expected disruptive allowed")
	}
	if ok, _ := p2.AllowsCapabilities(map[string]string{"rack": "r1"}, []string{auth.CapDestructive}); ok {
		t.Fatal("expected destructive blocked by role ceiling")
	}
	if err := st.DeleteRole(t.Context(), "rack-tech"); err != nil {
		t.Fatal(err)
	}
}

func makeJWT(t *testing.T, alg, kid string, claims map[string]any, sign func([]byte) []byte) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(map[string]any{"typ": "JWT", "alg": alg, "kid": kid})
	payJSON, _ := json.Marshal(claims)
	prefix := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payJSON)
	sig := sign([]byte(prefix))
	return prefix + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func padBigInt(b []byte, size int) []byte {
	if len(b) >= size {
		return b[len(b)-size:]
	}
	out := make([]byte, size)
	copy(out[size-len(b):], b)
	return out
}

func TestOIDCVerifierAlgorithmsRotationAndRejections(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	var rotated atomic.Bool
	var tsURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":   tsURL,
				"jwks_uri": tsURL + "/jwks",
			})
		case "/jwks":
			keys := []map[string]any{
				{
					"kty": "RSA",
					"kid": "rsa-1",
					"n":   base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString([]byte{0x01, 0x00, 0x01}),
				},
				{
					"kty": "EC",
					"kid": "ec-1",
					"crv": "P-256",
					"x":   base64.RawURLEncoding.EncodeToString(padBigInt(ecKey.X.Bytes(), 32)),
					"y":   base64.RawURLEncoding.EncodeToString(padBigInt(ecKey.Y.Bytes(), 32)),
				},
			}
			if rotated.Load() {
				keys = append(keys, map[string]any{
					"kty": "OKP",
					"kid": "ed-rot",
					"crv": "Ed25519",
					"x":   base64.RawURLEncoding.EncodeToString(edPub),
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
		default:
			http.NotFound(w, r)
		}
	}))
	tsURL = ts.URL
	defer ts.Close()

	st, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutOIDCMapping(t.Context(), auth.OIDCMapping{
		ID:         "ci-group",
		Claim:      "groups",
		MatchValue: "baremetal-ci",
		Roles:      []string{auth.RoleProvisioner},
		Scopes:     []auth.Scope{{DeviceSelector: map[string]string{"env": "lab"}}},
	}); err != nil {
		t.Fatal(err)
	}

	verifier, err := auth.NewOIDCVerifier(auth.OIDCConfig{
		Issuer:             tsURL,
		Audience:           "shoal-api",
		RefreshMinInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	baseClaims := map[string]any{
		"iss":    tsURL,
		"aud":    "shoal-api",
		"sub":    "alice",
		"groups": []string{"baremetal-ci"},
		"exp":    float64(now.Add(10 * time.Minute).Unix()),
		"nbf":    float64(now.Add(-time.Minute).Unix()),
	}

	rsTok := makeJWT(t, "RS256", "rsa-1", baseClaims, func(in []byte) []byte {
		sum := sha256.Sum256(in)
		sig, serr := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, sum[:])
		if serr != nil {
			t.Fatal(serr)
		}
		return sig
	})
	claims, err := verifier.VerifyToken(t.Context(), rsTok, now)
	if err != nil {
		t.Fatalf("RS256 verify failed: %v", err)
	}
	p, err := verifier.MapClaimsToPrincipal(claims, st)
	if err != nil || !p.HasPermission(auth.PermJobManage) || !p.MatchesDevice(map[string]string{"env": "lab"}) {
		t.Fatalf("unexpected mapped OIDC principal: err=%v p=%+v", err, p)
	}

	esTok := makeJWT(t, "ES256", "ec-1", baseClaims, func(in []byte) []byte {
		sum := sha256.Sum256(in)
		r, s, serr := ecdsa.Sign(rand.Reader, ecKey, sum[:])
		if serr != nil {
			t.Fatal(serr)
		}
		return append(padBigInt(r.Bytes(), 32), padBigInt(s.Bytes(), 32)...)
	})
	if _, err := verifier.VerifyToken(t.Context(), esTok, now); err != nil {
		t.Fatalf("ES256 verify failed: %v", err)
	}

	rotated.Store(true)
	time.Sleep(20 * time.Millisecond)
	edTok := makeJWT(t, "EdDSA", "ed-rot", baseClaims, func(in []byte) []byte {
		return ed25519.Sign(edPriv, in)
	})
	if _, err := verifier.VerifyToken(t.Context(), edTok, now.Add(30*time.Millisecond)); err != nil {
		t.Fatalf("EdDSA rotated kid verify failed: %v", err)
	}

	noneTok := makeJWT(t, "none", "rsa-1", baseClaims, func([]byte) []byte { return nil })
	if _, err := verifier.VerifyToken(t.Context(), noneTok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected alg=none rejected, got %v", err)
	}
	hsTok := makeJWT(t, "HS256", "rsa-1", baseClaims, func([]byte) []byte { return []byte("sig") })
	if _, err := verifier.VerifyToken(t.Context(), hsTok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected HS256 rejected, got %v", err)
	}
	expClaims := map[string]any{"iss": tsURL, "aud": "shoal-api", "sub": "alice", "exp": float64(now.Add(-5 * time.Minute).Unix())}
	expTok := makeJWT(t, "EdDSA", "ed-rot", expClaims, func(in []byte) []byte { return ed25519.Sign(edPriv, in) })
	if _, err := verifier.VerifyToken(t.Context(), expTok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected expired token rejected, got %v", err)
	}
	wrongAudClaims := map[string]any{"iss": tsURL, "aud": "other", "sub": "alice", "exp": float64(now.Add(5 * time.Minute).Unix())}
	wrongAudTok := makeJWT(t, "EdDSA", "ed-rot", wrongAudClaims, func(in []byte) []byte { return ed25519.Sign(edPriv, in) })
	if _, err := verifier.VerifyToken(t.Context(), wrongAudTok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected wrong aud rejected, got %v", err)
	}
}

func TestOIDCVerifierCNSA2AndPSSAndP521(t *testing.T) {
	rsa1024, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	rsa2048, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsa3072, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		t.Fatal(err)
	}
	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	var tsURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/jwks" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{
					{"kty": "RSA", "kid": "rsa-1024", "n": base64.RawURLEncoding.EncodeToString(rsa1024.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString([]byte{0x01, 0x00, 0x01})},
					{"kty": "RSA", "kid": "rsa-2048", "n": base64.RawURLEncoding.EncodeToString(rsa2048.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString([]byte{0x01, 0x00, 0x01})},
					{"kty": "RSA", "kid": "rsa-3072", "n": base64.RawURLEncoding.EncodeToString(rsa3072.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString([]byte{0x01, 0x00, 0x01})},
					{"kty": "EC", "kid": "ec-256", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(padBigInt(p256.X.Bytes(), 32)), "y": base64.RawURLEncoding.EncodeToString(padBigInt(p256.Y.Bytes(), 32))},
					{"kty": "EC", "kid": "ec-384", "crv": "P-384", "x": base64.RawURLEncoding.EncodeToString(padBigInt(p384.X.Bytes(), 48)), "y": base64.RawURLEncoding.EncodeToString(padBigInt(p384.Y.Bytes(), 48))},
					{"kty": "EC", "kid": "ec-521", "crv": "P-521", "x": base64.RawURLEncoding.EncodeToString(padBigInt(p521.X.Bytes(), 66)), "y": base64.RawURLEncoding.EncodeToString(padBigInt(p521.Y.Bytes(), 66))},
					{"kty": "OKP", "kid": "ed-1", "crv": "Ed25519", "x": base64.RawURLEncoding.EncodeToString(edPub)},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	tsURL = ts.URL
	defer ts.Close()

	if _, err := auth.NewOIDCVerifier(auth.OIDCConfig{Issuer: tsURL, JWKSURL: tsURL + "/jwks", AllowedAlgs: []string{"HS256"}}); !errors.Is(err, auth.ErrValidation) {
		t.Fatalf("expected invalid AllowedAlgs error, got %v", err)
	}

	cnsa, err := auth.NewOIDCVerifier(auth.OIDCConfig{
		Issuer:     tsURL,
		JWKSURL:    tsURL + "/jwks",
		Audience:   "shoal-api",
		TLSPQCMode: "cnsa2",
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	claims := map[string]any{
		"iss": tsURL,
		"aud": "shoal-api",
		"sub": "alice",
		"exp": float64(now.Add(10 * time.Minute).Unix()),
	}

	es384Tok := makeJWT(t, "ES384", "ec-384", claims, func(in []byte) []byte {
		sum := sha512.Sum384(in)
		r, s, serr := ecdsa.Sign(rand.Reader, p384, sum[:])
		if serr != nil {
			t.Fatal(serr)
		}
		return append(padBigInt(r.Bytes(), 48), padBigInt(s.Bytes(), 48)...)
	})
	if _, err := cnsa.VerifyToken(t.Context(), es384Tok, now); err != nil {
		t.Fatalf("cnsa2 ES384 verify failed: %v", err)
	}

	es512Tok := makeJWT(t, "ES512", "ec-521", claims, func(in []byte) []byte {
		sum := sha512.Sum512(in)
		r, s, serr := ecdsa.Sign(rand.Reader, p521, sum[:])
		if serr != nil {
			t.Fatal(serr)
		}
		return append(padBigInt(r.Bytes(), 66), padBigInt(s.Bytes(), 66)...)
	})
	if _, err := cnsa.VerifyToken(t.Context(), es512Tok, now); err != nil {
		t.Fatalf("cnsa2 ES512 verify failed: %v", err)
	}

	ps384Tok := makeJWT(t, "PS384", "rsa-3072", claims, func(in []byte) []byte {
		sum := sha512.Sum384(in)
		sig, serr := rsa.SignPSS(rand.Reader, rsa3072, crypto.SHA384, sum[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: crypto.SHA384})
		if serr != nil {
			t.Fatal(serr)
		}
		return sig
	})
	if _, err := cnsa.VerifyToken(t.Context(), ps384Tok, now); err != nil {
		t.Fatalf("cnsa2 PS384 RSA-3072 verify failed: %v", err)
	}

	rs2048Tok := makeJWT(t, "RS384", "rsa-2048", claims, func(in []byte) []byte {
		sum := sha512.Sum384(in)
		sig, serr := rsa.SignPKCS1v15(rand.Reader, rsa2048, crypto.SHA384, sum[:])
		if serr != nil {
			t.Fatal(serr)
		}
		return sig
	})
	if _, err := cnsa.VerifyToken(t.Context(), rs2048Tok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected cnsa2 to reject RSA-2048, got %v", err)
	}

	es256Tok := makeJWT(t, "ES256", "ec-256", claims, func(in []byte) []byte {
		sum := sha256.Sum256(in)
		r, s, serr := ecdsa.Sign(rand.Reader, p256, sum[:])
		if serr != nil {
			t.Fatal(serr)
		}
		return append(padBigInt(r.Bytes(), 32), padBigInt(s.Bytes(), 32)...)
	})
	if _, err := cnsa.VerifyToken(t.Context(), es256Tok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected cnsa2 to reject ES256, got %v", err)
	}

	edTok := makeJWT(t, "EdDSA", "ed-1", claims, func(in []byte) []byte {
		return ed25519.Sign(edPriv, in)
	})
	if _, err := cnsa.VerifyToken(t.Context(), edTok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected cnsa2 to reject EdDSA, got %v", err)
	}

	restricted, err := auth.NewOIDCVerifier(auth.OIDCConfig{
		Issuer:      tsURL,
		JWKSURL:     tsURL + "/jwks",
		Audience:    "shoal-api",
		AllowedAlgs: []string{"ES512"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restricted.VerifyToken(t.Context(), es512Tok, now); err != nil {
		t.Fatalf("restricted ES512 verify failed: %v", err)
	}
	if _, err := restricted.VerifyToken(t.Context(), es384Tok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected restricted verifier to reject ES384, got %v", err)
	}
	rs1024Tok := makeJWT(t, "RS256", "rsa-1024", claims, func(in []byte) []byte {
		sum := sha256.Sum256(in)
		sig, serr := rsa.SignPKCS1v15(rand.Reader, rsa1024, crypto.SHA256, sum[:])
		if serr != nil {
			t.Fatal(serr)
		}
		return sig
	})
	std, err := auth.NewOIDCVerifier(auth.OIDCConfig{Issuer: tsURL, JWKSURL: tsURL + "/jwks", Audience: "shoal-api"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := std.VerifyToken(t.Context(), rs1024Tok, now); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected RSA-1024 to be rejected, got %v", err)
	}
}

func TestSQLiteStoreReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shoal.db")
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := auth.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	created, err := st.CreateKey(t.Context(), auth.CreateKeyInput{Name: "reload", Roles: []string{auth.RoleViewer}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	st2, err := auth.NewSQLiteStore(db2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st2.AuthenticateKey(created.Token, time.Now().UTC()); err != nil {
		t.Fatalf("reload authenticate: %v", err)
	}
}

func TestAPIKeyLastUsedPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shoal.db")
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := auth.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	created, err := st.CreateKey(t.Context(), auth.CreateKeyInput{Name: "last-used", Roles: []string{auth.RoleViewer}})
	if err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if _, err := st.AuthenticateKey(created.Token, t1); err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(20 * time.Second)
	if _, err := st.AuthenticateKey(created.Token, t2); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	st2, err := auth.NewSQLiteStore(db2)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st2.GetKey(created.Key.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.LastUsedAt == nil || !rec.LastUsedAt.Equal(t1) {
		t.Fatalf("expected persisted LastUsedAt=%v (throttled within 1m), got %v", t1, rec.LastUsedAt)
	}

	t3 := t1.Add(2 * time.Minute)
	if _, err := st2.AuthenticateKey(created.Token, t3); err != nil {
		t.Fatal(err)
	}
	if err := db2.Close(); err != nil {
		t.Fatal(err)
	}

	db3, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db3.Close()
	st3, err := auth.NewSQLiteStore(db3)
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := st3.GetKey(created.Key.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	if rec2.LastUsedAt == nil || !rec2.LastUsedAt.Equal(t3) {
		t.Fatalf("expected persisted LastUsedAt=%v after >1m, got %v", t3, rec2.LastUsedAt)
	}
}

func TestSecurityReadWritePermissionSplit(t *testing.T) {
	st, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	viewerKey, err := st.CreateKey(t.Context(), auth.CreateKeyInput{Name: "v", Roles: []string{auth.RoleViewer}})
	if err != nil {
		t.Fatal(err)
	}
	vp, err := st.AuthenticateKey(viewerKey.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if !vp.HasPermission(auth.PermSecurityAttestRead) || !vp.HasPermission(auth.PermSecuritySanitizeRead) {
		t.Fatalf("viewer missing read-only security permissions: %+v", vp.Permissions)
	}
	if vp.HasPermission(auth.PermSecurityAttest) || vp.HasPermission(auth.PermSecuritySanitize) {
		t.Fatalf("viewer must not have mutating security permissions: %+v", vp.Permissions)
	}

	auditorKey, err := st.CreateKey(t.Context(), auth.CreateKeyInput{Name: "a", Roles: []string{auth.RoleAuditor}})
	if err != nil {
		t.Fatal(err)
	}
	ap, err := st.AuthenticateKey(auditorKey.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if !ap.HasPermission(auth.PermSecurityAttestRead) || !ap.HasPermission(auth.PermSecuritySanitizeRead) || !ap.HasPermission(auth.PermAuditRead) {
		t.Fatalf("auditor missing read permissions: %+v", ap.Permissions)
	}
	if ap.HasPermission(auth.PermSecurityAttest) || ap.HasPermission(auth.PermSecuritySanitize) {
		t.Fatalf("auditor must not have mutating security permissions: %+v", ap.Permissions)
	}
}
