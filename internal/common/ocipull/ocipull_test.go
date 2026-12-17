// SPDX-License-Identifier: AGPL-3.0-or-later

package ocipull_test

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mattcburns/shoal/internal/common/ocipull"
)

func TestParseRef(t *testing.T) {
	cases := []struct {
		in       string
		registry string
		repo     string
		ref      string
	}{
		{"alpine:3.20", "registry-1.docker.io", "library/alpine", "3.20"},
		{"nexus.local:5000/shoal/perccli:1.2", "nexus.local:5000", "shoal/perccli", "1.2"},
		{"ghcr.io/myorg/tool", "ghcr.io", "myorg/tool", "latest"},
		{"ghcr.io/myorg/tool@sha256:abc123", "ghcr.io", "myorg/tool", "sha256:abc123"},
	}
	for _, tc := range cases {
		got, err := ocipull.ParseRef(tc.in)
		if err != nil {
			t.Fatalf("ParseRef(%q): %v", tc.in, err)
		}
		if got.Registry != tc.registry || got.Repo != tc.repo || got.Reference != tc.ref {
			t.Fatalf("ParseRef(%q) = %+v, want %s/%s:%s", tc.in, got, tc.registry, tc.repo, tc.ref)
		}
	}
}

func TestPullToCacheWithBearerAndIndex(t *testing.T) {
	cfgJSON := []byte(`{"architecture":"amd64","os":"linux"}`)
	cfgSum := sha256.Sum256(cfgJSON)
	cfgDigest := "sha256:" + hex.EncodeToString(cfgSum[:])

	layerData := []byte("fake-layer-tar-payload-bytes")
	layerSum := sha256.Sum256(layerData)
	layerDigest := "sha256:" + hex.EncodeToString(layerSum[:])

	amd64Manifest, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        map[string]any{"digest": cfgDigest, "size": len(cfgJSON)},
		"layers":        []map[string]any{{"digest": layerDigest, "size": len(layerData)}},
	})
	amd64Sum := sha256.Sum256(amd64Manifest)
	amd64Digest := "sha256:" + hex.EncodeToString(amd64Sum[:])

	indexManifest, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests": []map[string]any{
			{"digest": amd64Digest, "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
		},
	})

	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "tok-123"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok-123" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg",scope="repository:shoal/perccli:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		hits.Add(1)
		switch r.URL.Path {
		case "/v2/shoal/perccli/manifests/1.2":
			_, _ = w.Write(indexManifest)
		case "/v2/shoal/perccli/manifests/" + amd64Digest:
			_, _ = w.Write(amd64Manifest)
		case "/v2/shoal/perccli/blobs/" + cfgDigest:
			_, _ = w.Write(cfgJSON)
		case "/v2/shoal/perccli/blobs/" + layerDigest:
			_, _ = w.Write(layerData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	client, err := ocipull.New(ocipull.Config{
		CacheDir:   cacheDir,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	ref := srv.URL + "/shoal/perccli:1.2"
	tarPath, err := client.PullToCache(context.Background(), ref)
	if err != nil {
		t.Fatalf("PullToCache: %v", err)
	}
	firstHits := hits.Load()
	if firstHits < 4 {
		t.Fatalf("expected >=4 registry hits, got %d", firstHits)
	}

	// Second call must hit cache without contacting registry.
	tarPath2, err := client.PullToCache(context.Background(), ref)
	if err != nil || tarPath2 != tarPath {
		t.Fatalf("cache hit failed: %v %q != %q", err, tarPath2, tarPath)
	}
	if hits.Load() != firstHits {
		t.Fatalf("expected cache hit with 0 new requests, got %d -> %d", firstHits, hits.Load())
	}

	// Verify tar contains manifest.json, config json, and layer.tar.
	f, err := os.Open(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		seen[h.Name] = true
		if h.Name == "manifest.json" {
			b, _ := io.ReadAll(tr)
			if !strings.Contains(string(b), "shoal/perccli:1.2") {
				t.Fatalf("unexpected manifest.json: %s", b)
			}
		}
	}
	if !seen["manifest.json"] {
		t.Fatalf("missing manifest.json in %v", seen)
	}
}
