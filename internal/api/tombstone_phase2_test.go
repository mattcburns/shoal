// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestPhase2DeletedHTTPRoutesReturn404(t *testing.T) {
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
	h := api.New(config.Config{}, nil).WithPrimitives(k).Handler()

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/agent/scripts/schema"},
		{http.MethodGet, "/v1/agent/scripts"},
		{http.MethodPost, "/v1/agent/scripts"},
		{http.MethodPost, "/v1/agent/scripts/validate"},
		{http.MethodGet, "/v1/agent/scripts/inspect-hardware"},
		{http.MethodDelete, "/v1/agent/scripts/inspect-hardware"},
		{http.MethodPost, "/v1/agent/scripts/inspect-hardware/run"},
		{http.MethodGet, "/v1/agent/bundles"},
		{http.MethodGet, "/v1/agent/bundles/schema"},
		{http.MethodGet, "/v1/agent/bundles/export"},
		{http.MethodPost, "/v1/agent/bundles/import"},
		{http.MethodDelete, "/v1/agent/bundles/example"},
		{http.MethodGet, "/v1/agent/jobs/job-1/guidance"},
		{http.MethodGet, "/v1/agent/guidance"},
		{http.MethodGet, "/v1/agent/guidance/dell-idrac-bios-jobs"},
		{http.MethodPost, "/v1/agent/guidance"},
		{http.MethodDelete, "/v1/agent/guidance/dell-idrac-bios-jobs"},
		{http.MethodPost, "/v1/agent/guidance/dell-idrac-bios-jobs/feedback"},
		{http.MethodPut, "/v1/agent/jobs/job-1/plan"},
		{http.MethodPost, "/v1/agent/jobs/job-1/plan/checkpoint"},
		{http.MethodPost, "/v1/agent/jobs/job-1/plan/pause"},
		{http.MethodPost, "/v1/devices/dev-1/power"},
		{http.MethodPost, "/v1/agent/blobs/pull-oci"},
		{http.MethodPost, "/v1/security/rotations"},
		{http.MethodGet, "/v1/security/rotations"},
		{http.MethodGet, "/v1/security/rotations/run-1"},
		{http.MethodGet, "/v1/security/rotations/run-1/items"},
		{http.MethodPost, "/v1/security/rotations/run-1/pause"},
		{http.MethodPost, "/v1/security/rotations/run-1/resume"},
		{http.MethodPost, "/v1/security/rotations/run-1/cancel"},
		{http.MethodPost, "/v1/security/rotations/run-1/retry"},
		{http.MethodDelete, "/v1/security/rotations/run-1"},
	}
	for _, tc := range cases {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, bytes.NewBufferString(`{}`))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: got %d body=%s, want 404 or 405", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	keep := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs", bytes.NewBufferString(`{"device_id":"d1","bmc_endpoint":"https://10.0.0.1"}`))
	kw := httptest.NewRecorder()
	h.ServeHTTP(kw, keep)
	if kw.Code == http.StatusNotFound {
		t.Fatalf("leased job start must remain available, got 404")
	}
}

func TestPhase2DeletedMCPToolsAndResourcesAbsent(t *testing.T) {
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
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list status=%d body=%s", resp.StatusCode, raw)
	}
	var listed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	banned := map[string]bool{"script_list": true, "script_run": true, "bmc_rotate": true}
	for _, tool := range listed.Result.Tools {
		if banned[tool.Name] {
			t.Errorf("deleted MCP tool %q is still listed", tool.Name)
		}
	}

	req2, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"resources/templates/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	raw2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	body := string(raw2)
	for _, uri := range []string{"shoal://scripts/{id}", "shoal://guidance/{id}", "shoal://security/rotations/{id}"} {
		if strings.Contains(body, uri) {
			t.Errorf("deleted MCP resource template %q is still listed: %s", uri, body)
		}
	}
}
