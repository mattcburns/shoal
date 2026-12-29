// SPDX-License-Identifier: AGPL-3.0-or-later

package observability_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestParseTraceparentContextHandlerAndMetrics(t *testing.T) {
	tid, psid, ok := observability.ParseTraceparent("00-4BF92F3577B34DA6A3CE929D0E0E4736-00F067AA0BA902B7-01")
	if !ok || tid != "4bf92f3577b34da6a3ce929d0e0e4736" || psid != "00f067aa0ba902b7" {
		t.Fatalf("unexpected parse result ok=%t tid=%q psid=%q", ok, tid, psid)
	}
	for _, bad := range []string{
		"",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
		"ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-short-00f067aa0ba902b7-01",
	} {
		if _, _, ok := observability.ParseTraceparent(bad); ok {
			t.Fatalf("expected invalid traceparent %q rejected", bad)
		}
	}

	var buf bytes.Buffer
	log := slog.New(observability.NewContextHandler(slog.NewJSONHandler(&buf, nil)))
	ctx := observability.WithLogFields(t.Context(), observability.LogFields{
		TraceID:  tid,
		SpanID:   psid,
		JobID:    "agjob_log",
		DeviceID: "dev-log",
	})
	log.InfoContext(ctx, "hello trace")
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("decode slog json: %v (%s)", err, buf.String())
	}
	if rec["trace_id"] != tid || rec["span_id"] != psid || rec["job_id"] != "agjob_log" || rec["device_id"] != "dev-log" {
		t.Fatalf("missing enriched slog fields: %+v", rec)
	}

	tr := observability.NewTracer("", 10, "test", nil)
	start := time.Now().UTC().Add(-250 * time.Millisecond)
	tr.RecordCompletedSpan(observability.Span{
		TraceID:      tid,
		SpanID:       "1111111111111111",
		ParentSpanID: psid,
		JobID:        "agjob_root",
		DeviceID:     "dev-root",
		Name:         "agent.job",
		Kind:         "SERVER",
		StartTime:    start,
		EndTime:      time.Now().UTC(),
		Attrs:        map[string]string{"password": "nope"},
	})
	got := tr.JobTrace("agjob_root")
	if len(got) != 1 || got[0].Name != "agent.job" || got[0].ParentSpanID != psid || got[0].Attrs["password"] != "[REDACTED]" {
		t.Fatalf("unexpected completed root span: %+v", got)
	}

	observability.ResetMetrics()
	observability.IncHTTPRequest("GET", "/healthz", "2xx")
	observability.IncAgentJob("completed")
	observability.ObserveScriptRun("inspect-hardware", "completed", 250*time.Millisecond)
	observability.IncISORequest("virtual", "GET", "2xx")
	observability.AddISOBytesServed("virtual", 4096)
	observability.IncBlobPull("ok")
	observability.IncOCIPull("ok")
	observability.ObserveRedfishRequest("map", "generic-redfish", "ok", 50*time.Millisecond)
	observability.AddSOLSession("tcp", 1)
	observability.IncSOLReconnect()
	observability.IncSOLNackRetransmit()

	var out bytes.Buffer
	observability.WritePrometheusMetrics(&out)
	text := out.String()
	for _, want := range []string{
		`shoal_http_requests_total{method="GET",route="/healthz",status_class="2xx"} 1`,
		`shoal_agent_jobs_total{outcome="completed"} 1`,
		`shoal_script_runs_total{script="inspect-hardware",outcome="completed"} 1`,
		`shoal_script_duration_seconds_count{script="inspect-hardware",outcome="completed"} 1`,
		`shoal_iso_bytes_served_total{kind="virtual"} 4096`,
		`shoal_iso_requests_total{kind="virtual",method="GET",status_class="2xx"} 1`,
		`shoal_blob_pulls_total{outcome="ok"} 1`,
		`shoal_oci_pulls_total{outcome="ok"} 1`,
		`shoal_redfish_requests_total{op="map",vendor="generic-redfish",outcome="ok"} 1`,
		`shoal_redfish_request_duration_seconds_count{op="map",vendor="generic-redfish"} 1`,
		`shoal_sol_sessions_active{kind="tcp"} 1`,
		`shoal_sol_reconnects_total 1`,
		`shoal_sol_nack_retransmits_total 1`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing metric line %q in:\n%s", want, text)
		}
	}
}
