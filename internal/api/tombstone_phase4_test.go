// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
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

func TestPhase4LegacyAgentAndInventoryRoutesReturn404(t *testing.T) {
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
		{http.MethodPost, "/v1/agent/jobs"},
		{http.MethodGet, "/v1/agent/jobs"},
		{http.MethodGet, "/v1/agent/jobs/job-1"},
		{http.MethodPost, "/v1/agent/jobs/job-1/complete"},
		{http.MethodGet, "/v1/agent/blobs"},
		{http.MethodPost, "/v1/agent/blobs/put"},
		{http.MethodGet, "/v1/agent/vendors"},
		{http.MethodGet, "/v1/agent/vendors/dell-idrac"},
		{http.MethodPost, "/v1/agent/jobs/job-1/redfish/map"},
		{http.MethodPost, "/v1/agent/jobs/job-1/guest/sanitize"},
		{http.MethodGet, "/v1/devices/dev-1/firmware"},
		{http.MethodGet, "/v1/devices/dev-1/bios"},
		{http.MethodGet, "/v1/devices/dev-1/storage"},
		{http.MethodGet, "/v1/devices/dev-1/network"},
		{http.MethodGet, "/v1/devices/dev-1/bmc"},
	}
	for _, tc := range cases {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, bytes.NewBufferString(`{}`))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s: got %d body=%s, want 404", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	keep := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/jobs", bytes.NewBufferString(`{"device_id":"d1","bmc_endpoint":"https://10.0.0.1"}`))
	kw := httptest.NewRecorder()
	h.ServeHTTP(kw, keep)
	if kw.Code == http.StatusNotFound {
		t.Fatalf("flattened job start must remain available, got 404")
	}

	mcpReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	mcpReq.Header.Set("Content-Type", "application/json")
	mw := httptest.NewRecorder()
	h.ServeHTTP(mw, mcpReq)
	if mw.Code != http.StatusOK {
		t.Fatalf("tools/list status=%d body=%s", mw.Code, mw.Body.String())
	}
	body := mw.Body.String()
	for _, banned := range []string{`"device_list"`, `"job_start"`, `"console_screenshot"`, `"db_backup"`, `"script_run"`} {
		if bytes.Contains(mw.Body.Bytes(), []byte(banned)) {
			t.Errorf("MCP tools/list still includes deleted or ungrouped tool %s: %s", banned, body)
		}
	}
	for _, want := range []string{`"job_manage"`, `"device_manage"`, `"redfish_rotate_password"`, `"console"`} {
		if !bytes.Contains(mw.Body.Bytes(), []byte(want)) {
			t.Errorf("MCP tools/list missing %s: %s", want, body)
		}
	}
}
