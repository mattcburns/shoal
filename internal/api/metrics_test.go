// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestMetricsEndpoint(t *testing.T) {
	api.ResetMetricsForTest()
	dir := directory.NewMemory()
	devID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:            "metrics-node",
		Serial:          "SN-MET-1",
		BMCIP:           "192.0.2.90",
		LifecycleState:  models.StateAvailable,
		MaintenanceMode: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "cleanup-node",
		Serial:         "SN-MET-2",
		BMCIP:          "192.0.2.91",
		LifecycleState: models.StateAvailable,
		CleanupPending: true,
	}); err != nil {
		t.Fatal(err)
	}
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	tracer := observability.NewTracer("", 64, "test", nil)
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Directory: dir,
		Tracer:    tracer,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	s := api.New(config.Config{}, nil).WithDirectory(dir).WithPrimitives(kern)
	h := s.Handler()

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", http.NoBody)
	h.ServeHTTP(rr, req)

	const parentTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const parentSpanID = "00f067aa0ba902b7"
	startReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs", bytes.NewBufferString(`{"device_id":"`+devID+`","intent":"metrics trace check","maintenance_override":true}`))
	startReq.Header.Set("Content-Type", "application/json")
	startReq.Header.Set("traceparent", "00-"+parentTraceID+"-"+parentSpanID+"-01")
	startRR := httptest.NewRecorder()
	h.ServeHTTP(startRR, startReq)
	if startRR.Code != http.StatusCreated {
		t.Fatalf("start job status=%d body=%s", startRR.Code, startRR.Body.String())
	}
	var started primitives.StartJobResult
	if err := json.Unmarshal(startRR.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	jobID := started.Job.ID
	if started.Job.TraceID != parentTraceID || started.Job.ParentSpanID != parentSpanID {
		t.Fatalf("expected traceparent propagated, got trace_id=%q parent_span_id=%q", started.Job.TraceID, started.Job.ParentSpanID)
	}

	if _, err := kern.RedfishMap(t.Context(), jobID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := kern.RedfishRequest(t.Context(), jobID, redfish.RawHTTPRequest{Method: http.MethodGet, Path: "/redfish/v1/Systems/1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := kern.VerifyRedfish(t.Context(), jobID, "/redfish/v1/Systems/1", map[string]string{"Id": "1"}); err != nil {
		t.Fatal(err)
	}
	cancelRR := httptest.NewRecorder()
	h.ServeHTTP(cancelRR, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/"+jobID+"/cancel", bytes.NewBufferString(`{"reason":"metrics test done"}`)))
	if cancelRR.Code != http.StatusOK {
		t.Fatalf("cancel job status=%d body=%s", cancelRR.Code, cancelRR.Body.String())
	}

	traceRR := httptest.NewRecorder()
	h.ServeHTTP(traceRR, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/agent/jobs/"+jobID+"/trace", http.NoBody))
	if traceRR.Code != http.StatusOK {
		t.Fatalf("trace status=%d body=%s", traceRR.Code, traceRR.Body.String())
	}
	var traceDoc struct {
		TraceID string               `json:"trace_id"`
		Spans   []observability.Span `json:"spans"`
	}
	if err := json.Unmarshal(traceRR.Body.Bytes(), &traceDoc); err != nil {
		t.Fatal(err)
	}
	if traceDoc.TraceID != parentTraceID {
		t.Fatalf("trace_id=%q want %q", traceDoc.TraceID, parentTraceID)
	}
	seen := make(map[string]bool)
	for _, sp := range traceDoc.Spans {
		seen[sp.Name] = true
		if sp.Name == "agent.job" && sp.ParentSpanID != parentSpanID {
			t.Fatalf("expected root agent.job parent_span_id=%q, got %q", parentSpanID, sp.ParentSpanID)
		}
	}
	for _, wantSpan := range []string{"agent.job", "job.start", "redfish.map", "redfish.request", "verify.redfish", "job.cancel"} {
		if !seen[wantSpan] {
			t.Fatalf("missing span %q in %+v", wantSpan, seen)
		}
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody)
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	body := rr.Body.String()
	for _, want := range []string{
		`shoal_http_requests_total{method="GET",route="/healthz",status_class="2xx"}`,
		`shoal_jobs_started_total 1`,
		`shoal_jobs_cancel_total 1`,
		`shoal_agent_jobs_total{outcome="canceled"} 1`,
		`shoal_devices_by_state{state="available"} 2`,
		`shoal_devices_maintenance_mode 1`,
		`shoal_devices_cleanup_pending 1`,
		`shoal_virtual_isos_active 0`,
		`shoal_redfish_requests_total{op="map",`,
		`shoal_redfish_requests_total{op="request",`,
		`shoal_redfish_request_duration_seconds_count{op="request",`,
		`shoal_iso_bytes_served_total`,
		`shoal_iso_requests_total`,
		`shoal_blob_pulls_total`,
		`shoal_oci_pulls_total`,
		`shoal_script_runs_total`,
		`shoal_script_duration_seconds`,
		`shoal_sol_sessions_active`,
		`shoal_sol_reconnects_total`,
		`shoal_sol_nack_retransmits_total`,
		`go_goroutines`,
		`go_memstats_heap_inuse_bytes`,
		`process_uptime_seconds`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %q:\n%s", want, body)
		}
	}
}
