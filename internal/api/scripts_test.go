// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

	// 1. GET /v1/agent/scripts/schema
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/agent/scripts/schema", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"shoal://schemas/script.v1.json"`) {
		t.Fatalf("GET schema status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. GET /v1/agent/scripts
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/agent/scripts", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"inspect-hardware"`) {
		t.Fatalf("GET scripts status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. POST /v1/agent/scripts/inspect-hardware/run
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/agent/scripts/inspect-hardware/run",
		strings.NewReader(`{"device_id":"node-1","bmc_endpoint":"http://fake"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST run status=%d body=%s", rec.Code, rec.Body.String())
	}
	var runRes script.RunResult
	_ = json.Unmarshal(rec.Body.Bytes(), &runRes)
	if runRes.Status != "completed" || runRes.StepsRun != 2 {
		t.Fatalf("unexpected run result: %+v", runRes)
	}
}
