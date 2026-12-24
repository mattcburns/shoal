// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
)

func TestMetricsEndpoint(t *testing.T) {
	api.ResetMetricsForTest()
	s := api.New(config.Config{}, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", http.NoBody)
	s.Handler().ServeHTTP(rr, req)

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	body := rr.Body.String()
	for _, want := range []string{
		"shoal_http_requests_total",
		"shoal_jobs_started_total",
		"shoal_jobs_cancel_total",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %q:\n%s", want, body)
		}
	}
	if !strings.Contains(body, "shoal_http_requests_total ") {
		t.Fatalf("expected counter line, body=%s", body)
	}
}
