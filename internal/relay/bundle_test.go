// SPDX-License-Identifier: AGPL-3.0-or-later

package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattcburns/shoal/internal/federation"
)

func TestImportBundlePostsSignedFields(t *testing.T) {
	var got map[string]string
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/devices" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"devices":[{"id":"a","tenant_id":"acme"},{"id":"b"}]}`)
			return
		}
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"dell-pack"}`)
	}))
	defer srv.Close()
	ca, err := federation.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := New(Config{
		HubURL:         "https://hub.example",
		BootstrapToken: "boot",
		CACertPEM:      ca.CertPEM(),
		SiteID:         "iad1",
		APIURL:         srv.URL,
		APIToken:       "site-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	rel.importBundle(federation.Frame{
		Type:      federation.FrameBundle,
		ID:        "dell-pack",
		Version:   "1.0.0",
		URL:       "https://example.com/dell-pack.tar.gz",
		SHA256:    "abcd",
		Signature: "sig",
	})
	if auth != "Bearer site-token" {
		t.Fatalf("auth %q", auth)
	}
	if got["url"] != "https://example.com/dell-pack.tar.gz" || got["sha256"] != "abcd" || got["signature"] != "sig" || got["id"] != "dell-pack" || got["version"] != "1.0.0" {
		t.Fatalf("%v", got)
	}
	devs, _, err := rel.inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 2 || devs[0].TenantID != "acme" || devs[1].TenantID != federation.TenantDefault {
		t.Fatalf("%+v", devs)
	}
}
