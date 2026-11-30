// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
)

func TestRBACListAndProxy(t *testing.T) {
	st := NewMem()
	ctx := context.Background()
	if err := st.UpsertDevice(ctx, federation.Device{ID: "d-acme", SiteID: "iad1", TenantID: "acme"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertDevice(ctx, federation.Device{ID: "d-other", SiteID: "iad1", TenantID: "other"}); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	v := &federation.OIDCVerifier{Issuer: "https://idp.example", Audience: "shoal-hub"}
	v.AddKey("k1", &key.PublicKey)
	h, err := New(Config{Store: st, APIToken: "break-glass", OIDC: v})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h.Handler())
	defer ts.Close()

	viewer := accessToken(t, key, map[string]string{"acme": "viewer"})
	op := accessToken(t, key, map[string]string{"acme": "operator"})

	res := hubGET(t, ts.URL+"/v1/devices", viewer)
	body := readAll(t, res)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(body, "d-acme") || strings.Contains(body, "d-other") {
		t.Fatalf("viewer list %d %s", res.StatusCode, body)
	}

	res = hubGET(t, ts.URL+"/v1/devices", "break-glass")
	body = readAll(t, res)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(body, "d-acme") || !strings.Contains(body, "d-other") {
		t.Fatalf("admin list %d %s", res.StatusCode, body)
	}

	res = hubPOST(t, ts.URL+"/v1/devices/d-other/power", op, `{}`)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-tenant status %d", res.StatusCode)
	}
	res = hubPOST(t, ts.URL+"/v1/devices/d-acme/power", op, `{}`)
	b := readAll(t, res)
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(b, "site unavailable") {
		t.Fatalf("same-tenant status %d %s", res.StatusCode, b)
	}
}

func TestCatalogSignsAndNotifies(t *testing.T) {
	st := NewMem()
	ctx := context.Background()
	if err := st.UpsertSite(ctx, Site{ID: "iad1", AllowedTenants: []string{"acme"}}); err != nil {
		t.Fatal(err)
	}
	h, err := New(Config{Store: st, APIToken: "break-glass"})
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	h.mu.Lock()
	h.sessions["iad1"] = &liveSession{gen: 1, control: server}
	h.mu.Unlock()
	got := make(chan federation.Frame, 1)
	go func() {
		f, err := federation.ReadFrame(bufio.NewReader(client))
		if err == nil {
			got <- f
		}
	}()
	ts := httptest.NewServer(h.Handler())
	defer ts.Close()
	sha := strings.Repeat("ab", 32)
	res := hubPOST(t, ts.URL+"/v1/hub/catalog", "break-glass", `{"id":"dell-pack","version":"1.0.0","url":"https://example.com/dell-pack.tar.gz","sha256":"`+sha+`","tenant_id":"acme"}`)
	body := readAll(t, res)
	res.Body.Close()
	if res.StatusCode != http.StatusCreated || !strings.Contains(body, "signature") {
		t.Fatalf("catalog %d %s", res.StatusCode, body)
	}
	select {
	case f := <-got:
		if f.Type != federation.FrameBundle || f.ID != "dell-pack" || f.SHA256 != sha || f.Signature == "" {
			t.Fatalf("%+v", f)
		}
		pub, err := federation.ParsePublicPEM(h.CapabilityPublicPEM())
		if err != nil {
			t.Fatal(err)
		}
		if err := federation.VerifyBundle(pub, f.ID, f.Version, f.SHA256, f.URL, f.Signature); err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bundle frame was not written")
	}
}

func accessToken(t *testing.T, key *ecdsa.PrivateKey, access map[string]string) string {
	t.Helper()
	tok, err := federation.SignAccessToken(key, "k1", map[string]any{
		"iss":          "https://idp.example",
		"sub":          "ada",
		"aud":          "shoal-hub",
		"exp":          time.Now().Add(time.Hour).Unix(),
		"shoal_access": access,
	})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func hubGET(t *testing.T, url, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func hubPOST(t *testing.T, url, token, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func readAll(t *testing.T, res *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
