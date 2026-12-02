// SPDX-License-Identifier: AGPL-3.0-or-later

package ui_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/ui"
)

func TestMountServesShellConfigAndAssets(t *testing.T) {
	mux := http.NewServeMux()
	ui.Mount(mux, ui.Options{
		Version:      "1.2.3",
		AuthRequired: true,
		ReadOnly:     true,
		DemoEnabled:  true,
	})

	// Root serves index.html with strict CSP + nosniff.
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET / status=%d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET / Content-Type=%q", ct)
	}
	if csp := rr.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("GET / missing CSP: %q", csp)
	}
	if nosniff := rr.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("GET / X-Content-Type-Options=%q", nosniff)
	}
	if !strings.Contains(rr.Body.String(), `/ui/app.js`) {
		t.Fatalf("GET / missing app.js reference")
	}

	// /ui/config.json returns expected non-sensitive options.
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/ui/config.json", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /ui/config.json status=%d", rr.Code)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("unmarshal config.json: %v", err)
	}
	if cfg["version"] != "1.2.3" || cfg["auth_required"] != true || cfg["readonly"] != true || cfg["demo_enabled"] != true {
		t.Fatalf("unexpected config.json: %#v", cfg)
	}

	// Static ES modules & CSS are served under /ui/.
	for _, asset := range []string{
		"/ui/app.js",
		"/ui/styles.css",
		"/ui/api.js",
		"/ui/events.js",
		"/ui/views/fleet.js",
		"/ui/views/job.js",
		"/ui/views/device.js",
		"/ui/views/library.js",
		"/ui/views/events.js",
		"/ui/views/demo.js",
	} {
		rr = httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, asset, nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d", asset, rr.Code)
		}
		if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s missing nosniff", asset)
		}
	}

	// Unknown root paths still 404 (not shadowed by /{$}).
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/does-not-exist", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET /does-not-exist status=%d, want 404", rr.Code)
	}
}
