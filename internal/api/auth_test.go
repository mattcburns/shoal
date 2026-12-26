// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
)

func TestAPIAuthOpenWhenTokenEmpty(t *testing.T) {
	s := api.New(config.Config{}, nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/agent/jobs/x", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code == http.StatusUnauthorized {
		t.Fatalf("unexpected 401 when token empty")
	}
}

func TestAPIAuthProtectsV1(t *testing.T) {
	s := api.New(config.Config{APIToken: "secret-token"}, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/agent/jobs/x", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without bearer, got %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("healthz should stay open, got %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("metrics should require auth by default when auth enabled, got %d", rr.Code)
	}

	sPublic := api.New(config.Config{APIToken: "secret-token", MetricsPublic: true}, nil)
	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody)
	sPublic.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("metrics should stay open when MetricsPublic=true, got %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/agent/jobs/x", http.NoBody)
	req.Header.Set("Authorization", "Bearer secret-token")
	s.Handler().ServeHTTP(rr, req)
	if rr.Code == http.StatusUnauthorized {
		t.Fatalf("valid bearer still unauthorized")
	}
	var body map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
}

func TestAPIAuthProtectsV1Routes(t *testing.T) {
	s := api.New(config.Config{APIToken: "secret-token"}, nil)
	for _, path := range []string{
		"/v1/primitives",
		"/v1/devices/x/jobs",
		"/v1/devices/x/sensors",
		"/v1/events/since",
	} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s: want 401 without bearer, got %d", path, rr.Code)
		}

		rr = httptest.NewRecorder()
		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		req.Header.Set("Authorization", "Bearer secret-token")
		s.Handler().ServeHTTP(rr, req)
		if rr.Code == http.StatusUnauthorized {
			t.Fatalf("%s: valid bearer still unauthorized", path)
		}
	}
}

func TestAPIAuthProtectsDevicePower(t *testing.T) {
	s := api.New(config.Config{APIToken: "secret-token"}, nil)
	body := strings.NewReader(`{"reset_type":"On","bmc_endpoint":"https://bmc"}`)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/devices/6/power", body)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without bearer, got %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/devices/6/power", strings.NewReader(`{"reset_type":"On","bmc_endpoint":"https://bmc"}`))
	req.Header.Set("Authorization", "Bearer secret-token")
	s.Handler().ServeHTTP(rr, req)
	if rr.Code == http.StatusUnauthorized {
		t.Fatal("valid bearer still unauthorized")
	}
}

func TestAPIAuthRejectsWrongToken(t *testing.T) {
	s := api.New(config.Config{APIToken: "secret-token"}, nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/agent/jobs/x", http.NoBody)
	req.Header.Set("Authorization", "Bearer wrong")
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rr.Code)
	}
}
