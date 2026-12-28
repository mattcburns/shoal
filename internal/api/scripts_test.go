// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func TestScriptEndpoints(t *testing.T) {
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(64),
		Blobs:   blobs,
		NewBMC:  func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runner := &script.Runner{Store: st, Kernel: k, Secrets: secrets.NewMemory()}
	h := New(config.Config{}, nil).WithPrimitives(k).WithScripts(st, runner).Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/agent/scripts/schema", http.NoBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"shoal://schemas/script.v1.json"`) {
		t.Fatalf("GET schema status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/agent/scripts", http.NoBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"inspect-hardware"`) {
		t.Fatalf("GET scripts status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/scripts/inspect-hardware/run",
		strings.NewReader(`{"device_id":"node-1","bmc_endpoint":"http://fake"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST run status=%d body=%s", rec.Code, rec.Body.String())
	}
	var runRes script.RunResult
	_ = json.Unmarshal(rec.Body.Bytes(), &runRes)
	if runRes.Status != "completed" || runRes.StepsRun != 2 {
		t.Fatalf("unexpected run result: %+v", runRes)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/scripts/inspect-hardware/run",
		strings.NewReader(`{"device_id":"node-2","bmc_endpoint":"http://fake","async":true}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST async run status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &runRes)
	if runRes.Status != "accepted" || runRes.JobID == "" {
		t.Fatalf("unexpected async run result: %+v", runRes)
	}
	if k.ActiveJobCount() < 1 {
		t.Fatalf("async script should count toward drain, active=%d", k.ActiveJobCount())
	}
	k.SetDraining(true)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", http.NoBody))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz during async drain status=%d", rec.Code)
	}
	k.SetDraining(false)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := k.GetJob(runRes.JobID)
		if err == nil && (j.State == primitives.JobStateCompleted || j.State == primitives.JobStateFailed || j.State == primitives.JobStateCanceled) {
			if k.ActiveJobCount() != 0 {
				t.Fatalf("async script still counted active: %d", k.ActiveJobCount())
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("async script did not finish")
}
