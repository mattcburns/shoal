// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestHardeningEndpoints(t *testing.T) {
	ctx := context.Background()
	dir := directory.NewMemory()
	_, _ = dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "dev-1",
		BMCIP:          "http://fake",
		LifecycleState: models.StateActive,
	})
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    eventlog.NewMemoryStore(64),
		Blobs:     blobs,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := New(config.Config{}, nil).WithDirectory(dir).WithPrimitives(k)
	h := srv.Handler()

	// 1. PATCH /v1/devices/{id}/state
	patchBody := `{"state":"available","maintenance_mode":true,"maintenance_reason":"upgrade"}`
	req := httptest.NewRequest(http.MethodPatch, "/v1/devices/dev-1/state", strings.NewReader(patchBody))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH state status=%d body=%s", rec.Code, rec.Body.String())
	}
	var updated models.DeviceIdentity
	_ = json.Unmarshal(rec.Body.Bytes(), &updated)
	if updated.LifecycleState != models.StateAvailable || !updated.MaintenanceMode || updated.MaintenanceReason != "upgrade" {
		t.Fatalf("unexpected updated device: %+v", updated)
	}

	// 2. Start job with Idempotency-Key and query /v1/agent/jobs/{id}/trace
	startBody := `{"device_id":"dev-1","intent":"test trace"}`
	req = httptest.NewRequest(http.MethodPost, "/v1/agent/jobs", strings.NewReader(startBody))
	req.Header.Set("Idempotency-Key", "idem-1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST job status=%d body=%s", rec.Code, rec.Body.String())
	}
	var started primitives.StartJobResult
	_ = json.Unmarshal(rec.Body.Bytes(), &started)

	req = httptest.NewRequest(http.MethodGet, "/v1/agent/jobs/"+started.Job.ID+"/trace", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET trace status=%d body=%s", rec.Code, rec.Body.String())
	}
	var tr struct {
		TraceID string           `json:"trace_id"`
		Spans   []map[string]any `json:"spans"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tr)
	if tr.TraceID == "" || len(tr.Spans) == 0 {
		t.Fatalf("expected non-empty trace, got %+v", tr)
	}

	// 3. POST /v1/admin/drain -> /readyz returns 503 and new jobs return 503 with Retry-After
	req = httptest.NewRequest(http.MethodPost, "/v1/admin/drain", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST drain status=%d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz while draining status=%d, want 503", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/agent/jobs", bytes.NewBufferString(`{"device_id":"dev-2","bmc_endpoint":"http://fake","intent":"blocked"}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("POST job while draining status=%d retry-after=%q", rec.Code, rec.Header().Get("Retry-After"))
	}

	// 4. GET /metrics exposes new gauges
	req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	metricsBody := rec.Body.String()
	for _, want := range []string{"shoal_draining 1", "shoal_agent_jobs_active 1", "shoal_blob_cache_bytes", "go_goroutines"} {
		if !strings.Contains(metricsBody, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, metricsBody)
		}
	}
}
