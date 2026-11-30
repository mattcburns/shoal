// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/federation"
	"github.com/mattcburns/shoal/internal/primitives/bundle"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func TestCapabilityTenantMismatchAndLocalBearer(t *testing.T) {
	key, err := federation.NewCapabilityKey()
	if err != nil {
		t.Fatal(err)
	}
	dir := directory.NewMemory()
	if _, err := dir.UpsertDevice(context.Background(), models.DeviceIdentity{ID: "dev-1", TenantID: "acme"}); err != nil {
		t.Fatal(err)
	}
	h := New(config.Config{
		APIToken:         "site-token",
		SiteID:           "local",
		HubCapabilityPub: key.PublicPEM(),
	}, nil).WithDirectory(dir)
	ts := httptest.NewServer(h.Handler())
	defer ts.Close()

	tok, err := key.SignCapability(federation.Capability{
		Audience: "local",
		Subject:  "hub",
		TenantID: "other",
		DeviceID: "dev-1",
		Scope:    "operator",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/devices/dev-1/jobs", nil)
	req.Header.Set("Authorization", "Bearer site-token")
	req.Header.Set("X-Shoal-Capability", tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("mismatch %d", res.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/v1/devices/dev-1/jobs", nil)
	req.Header.Set("Authorization", "Bearer site-token")
	req.Header.Set("X-Shoal-Capability", "not-a-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad capability %d", res.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/v1/devices/dev-1/jobs", nil)
	req.Header.Set("Authorization", "Bearer site-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("local bearer %d", res.StatusCode)
	}
}

func TestSignedBundleImport(t *testing.T) {
	key, err := federation.NewCapabilityKey()
	if err != nil {
		t.Fatal(err)
	}
	srcScripts, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srcGuid, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcScripts.Save(script.Package{Script: script.Script{
		SchemaVersion: 1,
		ID:            "custom-lab-check",
		Version:       "1.2.0",
		Title:         "Lab Custom Check",
		Steps: []script.Step{
			{ID: "map", Title: "Map", Primitive: "redfish.map"},
			{ID: "hyg", Title: "Hygiene", Primitive: "verify.bmc-hygiene"},
		},
	}}); err != nil {
		t.Fatal(err)
	}
	srcBundles, err := bundle.NewStore(t.TempDir(), "0.8.0", srcScripts, srcGuid)
	if err != nil {
		t.Fatal(err)
	}
	tarGz, _, err := srcBundles.Export(bundle.ExportOptions{ID: "dell-pack", Version: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	blob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(tarGz)
	}))
	defer blob.Close()
	sum := sha256.Sum256(tarGz)
	sha := hex.EncodeToString(sum[:])
	rawURL := blob.URL + "/dell-pack.tar.gz"
	sig, err := key.SignBundle("dell-pack", "1.0.0", sha, rawURL)
	if err != nil {
		t.Fatal(err)
	}

	dstScripts, _ := script.NewStore(t.TempDir())
	dstGuid, _ := guidance.New(t.TempDir())
	dst, err := bundle.NewStore(t.TempDir(), "0.8.0", dstScripts, dstGuid)
	if err != nil {
		t.Fatal(err)
	}
	h := New(config.Config{APIToken: "site-token", HubCapabilityPub: key.PublicPEM()}, nil).WithBundles(dst)
	ts := httptest.NewServer(h.Handler())
	defer ts.Close()

	post := func(body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/agent/bundles/import", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer site-token")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	good, _ := json.Marshal(map[string]string{
		"url": rawURL, "sha256": sha, "signature": sig, "id": "dell-pack", "version": "1.0.0",
	})
	res := post(string(good))
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("import %d", res.StatusCode)
	}
	bad, _ := json.Marshal(map[string]string{
		"url": rawURL, "sha256": sha, "signature": "aaaa", "id": "dell-pack", "version": "1.0.0",
	})
	res = post(string(bad))
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad signature %d", res.StatusCode)
	}
}
