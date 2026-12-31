// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/config"
)

func TestOpenAPISpecValidAndMatchesCommittedArtifact(t *testing.T) {
	generated, err := BuildOpenAPISpec()
	if err != nil {
		t.Fatalf("BuildOpenAPISpec: %v", err)
	}
	if err := ValidateOpenAPI(generated); err != nil {
		t.Fatalf("ValidateOpenAPI: %v", err)
	}

	committed, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi.json"))
	if err != nil {
		t.Fatalf("read docs/openapi.json: %v", err)
	}
	committed = bytes.ReplaceAll(committed, []byte("\r\n"), []byte("\n"))
	if !bytes.Equal(generated, committed) {
		t.Fatalf("docs/openapi.json is out of date; run `go run ./cmd/shoal openapi export -out docs/openapi.json`")
	}
}

func TestOpenAPISpecValidateCatchesBrokenDocs(t *testing.T) {
	bad := []byte(`{"openapi":"3.0.3","info":{"title":"X","version":"1"},"paths":{"/v1/a/{id}":{"get":{"operationId":"a","summary":"s","tags":["t"],"responses":{"200":{"description":"ok"}}}}}}`)
	if err := ValidateOpenAPI(bad); err == nil {
		t.Fatal("expected error for wrong OpenAPI version")
	}
	badRef := []byte(`{"openapi":"3.1.0","info":{"title":"X","version":"1"},"paths":{"/v1/a":{"get":{"operationId":"a","summary":"s","tags":["t"],"responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Missing"}}}}}}}},"components":{"schemas":{}}}`)
	if err := ValidateOpenAPI(badRef); err == nil {
		t.Fatal("expected error for dangling $ref")
	}
}

func TestOpenAPIEndpointAndETag(t *testing.T) {
	srv := New(config.Config{APIToken: "tok-123"}, nil)
	h := srv.Handler()

	unauth := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/openapi.json", http.NoBody)
	wUnauth := httptest.NewRecorder()
	h.ServeHTTP(wUnauth, unauth)
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", wUnauth.Code)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/openapi.json", http.NoBody)
	req.Header.Set("Authorization", "Bearer tok-123")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/openapi+json; charset=utf-8" {
		t.Fatalf("unexpected content-type: %q", ct)
	}
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header")
	}
	if err := ValidateOpenAPI(w.Body.Bytes()); err != nil {
		t.Fatalf("served OpenAPI invalid: %v", err)
	}

	req304 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/openapi.json", http.NoBody)
	req304.Header.Set("Authorization", "Bearer tok-123")
	req304.Header.Set("If-None-Match", etag)
	w304 := httptest.NewRecorder()
	h.ServeHTTP(w304, req304)
	if w304.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", w304.Code)
	}

	var parsed map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["openapi"] != "3.1.0" {
		t.Fatalf("got openapi=%v", parsed["openapi"])
	}
}
