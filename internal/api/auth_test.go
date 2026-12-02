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
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestAPIAuthOpenWhenTokenEmpty(t *testing.T) {
	s := api.New(config.Config{}, nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/agent/jobs/x", nil)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code == http.StatusUnauthorized {
		t.Fatalf("unexpected 401 when token empty")
	}
}

func TestAPIAuthProtectsV1(t *testing.T) {
	s := api.New(config.Config{APIToken: "secret-token"}, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/agent/jobs/x", nil)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without bearer, got %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("healthz should stay open, got %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("metrics should stay open, got %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/agent/jobs/x", nil)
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
		req := httptest.NewRequest(http.MethodGet, path, nil)
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s: want 401 without bearer, got %d", path, rr.Code)
		}

		rr = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, path, nil)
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
	req := httptest.NewRequest(http.MethodPost, "/v1/devices/6/power", body)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without bearer, got %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/devices/6/power", strings.NewReader(`{"reset_type":"On","bmc_endpoint":"https://bmc"}`))
	req.Header.Set("Authorization", "Bearer secret-token")
	s.Handler().ServeHTTP(rr, req)
	if rr.Code == http.StatusUnauthorized {
		t.Fatal("valid bearer still unauthorized")
	}
}

func TestAPIAuthRejectsWrongToken(t *testing.T) {
	s := api.New(config.Config{APIToken: "secret-token"}, nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/agent/jobs/x", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rr.Code)
	}
}

func TestAPIAuthProtectsPprofAndMCP(t *testing.T) {
	s := api.New(config.Config{APIToken: "secret-token"}, nil).WithPprof()
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/cmdline", "/mcp"} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s: want 401 without bearer, got %d", path, rr.Code)
		}

		rr = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer secret-token")
		s.Handler().ServeHTTP(rr, req)
		if rr.Code == http.StatusUnauthorized {
			t.Fatalf("%s: valid bearer still unauthorized", path)
		}
	}
}

func TestAPIAuthGuestAndBootExemptionsAndTokenIsolation(t *testing.T) {
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(64),
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	s := api.New(config.Config{APIToken: "operator-secret"}, nil).WithPrimitives(k)

	// Path traversal from /v1/guest/.. or /v1/boot/.. must NOT bypass operator API auth.
	for _, p := range []string{"/v1/guest/../agent/jobs", "/v1/boot/../primitives"} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, p, nil)
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401 on path traversal bypass attempt, got %d", p, rr.Code)
		}
	}

	// /v1/guest/* without any token must still return 401 (enforced by guest handlers).
	guestProbes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/v1/guest/ready", `{}`},
		{http.MethodGet, "/v1/guest/poll", ``},
		{http.MethodPost, "/v1/guest/rpc/rpc_1/result", `{"id":"rpc_1","ok":true}`},
		{http.MethodGet, "/v1/guest/blobs/sha256:abc", ``},
	}
	for _, gp := range guestProbes {
		// Unauthenticated -> 401
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(gp.method, gp.path, strings.NewReader(gp.body))
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without token: want 401, got %d", gp.method, gp.path, rr.Code)
		}
		// Operator SHOAL_API_TOKEN must be rejected by /v1/guest/* -> 401
		rr = httptest.NewRecorder()
		req = httptest.NewRequest(gp.method, gp.path, strings.NewReader(gp.body))
		req.Header.Set("Authorization", "Bearer operator-secret")
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with operator token: want 401, got %d", gp.method, gp.path, rr.Code)
		}
	}

	// Guest tokens (gtok_ and gsess_) must be rejected by /v1/agent/* -> 401.
	gtok, err := k.GuestBroker().MintBootstrap("job-auth-test", "dev-1", 0)
	if err != nil {
		t.Fatalf("MintBootstrap: %v", err)
	}
	defer k.GuestBroker().RevokeJob("job-auth-test")

	for _, tok := range []string{gtok, "gsess_0123456789abcdef"} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/agent/jobs", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("/v1/agent/jobs with guest token: want 401, got %d", rr.Code)
		}
	}

	// /v1/boot/* is exempt from operator API auth (does not return 401 even when APIToken is set).
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/boot/ipxe", nil)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code == http.StatusUnauthorized {
		t.Fatalf("/v1/boot/ipxe should be exempt from operator API auth, got 401")
	}
}
