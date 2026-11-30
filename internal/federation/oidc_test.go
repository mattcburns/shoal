// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOIDCAddKeyAndRoles(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	v := &OIDCVerifier{Issuer: "https://idp.example", Audience: "shoal-hub"}
	v.AddKey("k1", &key.PublicKey)
	tok, err := SignAccessToken(key, "k1", map[string]any{
		"iss":          "https://idp.example",
		"sub":          "ada",
		"aud":          "shoal-hub",
		"exp":          time.Now().Add(time.Hour).Unix(),
		"shoal_access": map[string]string{"acme": "operator", "nope space": "admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := v.Principal(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if p.Subject != "ada" || !p.Can("acme", RoleViewer) || !p.Can("acme", RoleOperator) || p.Can("acme", RoleAdmin) {
		t.Fatalf("%+v", p)
	}
	if p.Can("other", RoleViewer) || p.Can("nope space", RoleAdmin) {
		t.Fatalf("unexpected access %+v", p.Access)
	}
	if _, err := v.Principal(context.Background(), tok+"x"); err == nil {
		t.Fatal("bad signature accepted")
	}
}

func TestOIDCDiscoveryES256(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"jwks_uri": srv.URL + "/jwks"})
		case "/jwks":
			xb := key.X.FillBytes(make([]byte, 32))
			yb := key.Y.FillBytes(make([]byte, 32))
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kty": "EC", "crv": "P-256", "kid": "disc",
				"x": base64.RawURLEncoding.EncodeToString(xb),
				"y": base64.RawURLEncoding.EncodeToString(yb),
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	v := &OIDCVerifier{Issuer: srv.URL, Audience: "shoal-hub"}
	tok, err := SignAccessToken(key, "disc", map[string]any{
		"iss":        srv.URL,
		"sub":        "bea",
		"aud":        []string{"shoal-hub"},
		"exp":        time.Now().Add(time.Hour).Unix(),
		"tenant_id":  "acme",
		"shoal_role": "viewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := v.Principal(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Can("acme", RoleViewer) || p.Can("acme", RoleOperator) {
		t.Fatalf("%+v", p)
	}
}

func TestOIDCRS256(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	v := &OIDCVerifier{Issuer: "https://idp.example", Audience: "shoal-hub"}
	v.AddKey("rsa1", &key.PublicKey)
	claims, _ := json.Marshal(map[string]any{
		"iss":        "https://idp.example",
		"sub":        "cy",
		"aud":        "shoal-hub",
		"exp":        time.Now().Add(time.Hour).Unix(),
		"tenant_id":  "acme",
		"shoal_role": "admin",
	})
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "rsa1"})
	body := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(body))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	tok := body + "." + base64.RawURLEncoding.EncodeToString(sig)
	p, err := v.Principal(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Can("acme", RoleAdmin) {
		t.Fatalf("%+v", p)
	}
}
