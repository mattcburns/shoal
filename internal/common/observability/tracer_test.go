// SPDX-License-Identifier: AGPL-3.0-or-later

package observability_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/observability"
)

func TestTracerRingEvictionAndRedaction(t *testing.T) {
	tr := observability.NewTracer("", 2, "test", nil)
	s1 := tr.StartSpan("", "", "job-1", "dev-1", "job.start", "INTERNAL", map[string]string{
		"bmc_password": "secret-value",
		"intent":       "boot",
	})
	s1.End(nil)

	s2 := tr.StartSpan("", "", "job-2", "dev-2", "job.start", "INTERNAL", nil)
	s2.End(nil)

	s3 := tr.StartSpan("", "", "job-3", "dev-3", "job.start", "INTERNAL", nil)
	s3.End(nil)

	if got := tr.JobTrace("job-1"); len(got) != 0 {
		t.Fatalf("expected job-1 evicted from size-2 ring, got %d spans", len(got))
	}
	if got := tr.JobTrace("job-2"); len(got) != 1 {
		t.Fatalf("expected 1 span for job-2, got %d", len(got))
	}

	// Verify secret key redaction.
	tr2 := observability.NewTracer("", 10, "test", nil)
	sp := tr2.StartSpan("", "", "job-sec", "dev-1", "redfish.request", "CLIENT", map[string]string{
		"password": "my-secret-password",
		"method":   "GET",
	})
	sp.End(nil)
	spans := tr2.JobTrace("job-sec")
	if len(spans) != 1 {
		t.Fatalf("got %d spans", len(spans))
	}
	if spans[0].Attrs["password"] != "[REDACTED]" {
		t.Fatalf("expected redacted password, got %q", spans[0].Attrs["password"])
	}
	if spans[0].Attrs["method"] != "GET" {
		t.Fatalf("expected method=GET, got %q", spans[0].Attrs["method"])
	}
}

func TestTracerExportsOTLPJSON(t *testing.T) {
	var received atomic.Int32
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, ok := body["resourceSpans"]; ok {
			received.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tr := observability.NewTracer(srv.URL, 10, "0.9.0", nil)
	sp := tr.StartSpan(observability.NewTraceID(), "", "job-otlp", "dev-1", "guest.exec", "CLIENT", map[string]string{"cmd": "lsblk"})
	sp.End(nil)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tr.Close(ctx)

	if received.Load() != 1 || gotPath != "/v1/traces" {
		t.Fatalf("received=%d path=%q", received.Load(), gotPath)
	}
}
