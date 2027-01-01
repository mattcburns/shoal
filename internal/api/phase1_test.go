// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestPhase1PowerBootOverrideAndOptionalIntentHTTP(t *testing.T) {
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	fake := redfish.NewFake()
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  ev,
		Blobs:   blobs,
		NewBMC:  func(redfish.Config) (redfish.BMC, error) { return fake, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{}, nil).WithPrimitives(k)
	h := srv.Handler()

	startReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs", bytes.NewBufferString(`{"device_id":"d1","bmc_endpoint":"https://10.0.0.1","allow_disruptive":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, startReq)
	if w.Code != http.StatusOK && w.Code != http.StatusCreated {
		t.Fatalf("start job without intent failed: code=%d body=%s", w.Code, w.Body.String())
	}
	var started struct {
		Job primitives.AgentJob `json:"job"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	jobID := started.Job.ID

	powReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/"+jobID+"/redfish/power", bytes.NewBufferString(`{"reset_type":"On"}`))
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, powReq)
	if w2.Code != http.StatusOK {
		t.Fatalf("redfish/power failed: code=%d body=%s", w2.Code, w2.Body.String())
	}

	bootReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/"+jobID+"/redfish/boot-override", bytes.NewBufferString(`{"target":"cd"}`))
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, bootReq)
	if w3.Code != http.StatusOK {
		t.Fatalf("redfish/boot-override failed: code=%d body=%s", w3.Code, w3.Body.String())
	}

	compReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/"+jobID+"/complete", bytes.NewBufferString(`{"summary":"premature"}`))
	w4 := httptest.NewRecorder()
	h.ServeHTTP(w4, compReq)
	if w4.Code != http.StatusForbidden {
		t.Fatalf("expected 403 completing after boot-override without hygiene, got %d body=%s", w4.Code, w4.Body.String())
	}

	clrReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/"+jobID+"/redfish/boot-override", bytes.NewBufferString(`{"target":"none"}`))
	w5 := httptest.NewRecorder()
	h.ServeHTTP(w5, clrReq)
	if w5.Code != http.StatusOK {
		t.Fatalf("redfish/boot-override none failed: code=%d body=%s", w5.Code, w5.Body.String())
	}

	hygReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/"+jobID+"/verify/bmc-hygiene", bytes.NewBufferString(`{}`))
	w6 := httptest.NewRecorder()
	h.ServeHTTP(w6, hygReq)
	if w6.Code != http.StatusOK {
		t.Fatalf("verify/bmc-hygiene failed: code=%d body=%s", w6.Code, w6.Body.String())
	}

	compReq2 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/"+jobID+"/complete", bytes.NewBufferString(`{"summary":"done"}`))
	w7 := httptest.NewRecorder()
	h.ServeHTTP(w7, compReq2)
	if w7.Code != http.StatusOK {
		t.Fatalf("complete after hygiene failed: code=%d body=%s", w7.Code, w7.Body.String())
	}
}
