// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
)

func TestHealthz(t *testing.T) {
	s := api.New(config.Config{}, nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" {
		t.Fatalf("body=%v", body)
	}
}

func TestReadyz(t *testing.T) {
	s := api.New(config.Config{}, nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" || body["store"] != "local" {
		t.Fatalf("body=%v", body)
	}
}

func TestEmbeddedUIMountAndAuthIsolation(t *testing.T) {
	s := api.New(config.Config{
		APIToken:      "super-secret-token",
		UIReadOnly:    true,
		UIDemoEnabled: true,
	}, nil).WithVersion("0.9.0-test")

	// UI shell and /ui/config.json load without Bearer token.
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET / status=%d", rr.Code)
	}

	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/ui/config.json", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /ui/config.json status=%d", rr.Code)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["version"] != "0.9.0-test" || cfg["auth_required"] != true || cfg["readonly"] != true || cfg["demo_enabled"] != true {
		t.Fatalf("unexpected config.json: %#v", cfg)
	}

	// /v1/* remains strictly gated by APIToken.
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/devices", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("GET /v1/devices without token status=%d, want 401", rr.Code)
	}
}

func TestEmbeddedUIDisabled(t *testing.T) {
	s := api.New(config.Config{UIDisabled: true}, nil)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET / when UIDisabled status=%d, want 404", rr.Code)
	}
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/ui/config.json", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET /ui/config.json when UIDisabled status=%d, want 404", rr.Code)
	}
}
