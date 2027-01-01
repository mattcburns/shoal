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

func TestPhase3DeletedHTTPRoutesReturn404(t *testing.T) {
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
		{http.MethodGet, "/v1/agent/trust-bundles"},
		{http.MethodPost, "/v1/agent/trust-bundles"},
		{http.MethodPost, "/v1/agent/trust-bundles/verify"},
		{http.MethodGet, "/v1/agent/trust-bundles/tb-1"},
		{http.MethodPut, "/v1/agent/trust-bundles/tb-1"},
		{http.MethodDelete, "/v1/agent/trust-bundles/tb-1"},
		{http.MethodGet, "/v1/agent/trust-bundles/tb-1/export"},
		{http.MethodGet, "/v1/attest/policies"},
		{http.MethodPost, "/v1/attest/policies"},
		{http.MethodGet, "/v1/attest/policies/p1"},
		{http.MethodPut, "/v1/attest/policies/p1"},
		{http.MethodDelete, "/v1/attest/policies/p1"},
		{http.MethodPost, "/v1/auth/roles"},
		{http.MethodPut, "/v1/auth/roles/custom"},
		{http.MethodDelete, "/v1/auth/roles/custom"},
		{http.MethodPost, "/v1/auth/oidc-mappings"},
		{http.MethodPut, "/v1/auth/oidc-mappings/map-1"},
		{http.MethodDelete, "/v1/auth/oidc-mappings/map-1"},
	}
	for _, tc := range cases {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, bytes.NewBufferString(`{}`))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: got %d body=%s, want 404 or 405", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	keep := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/attest/receipts", nil)
	kw := httptest.NewRecorder()
	h.ServeHTTP(kw, keep)
	if kw.Code == http.StatusNotFound {
		t.Fatalf("attest receipts must remain available, got 404")
	}
}

func TestPhase3DeletedMCPTrustAndPolicyActionsAbsent(t *testing.T) {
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

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"resources/templates/list"}`))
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
	if strings.Contains(string(raw), "shoal://trust-bundles/{id}") {
		t.Fatalf("deleted MCP resource template still listed: %s", raw)
	}

	call := func(body string) string {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	listed := call(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var tools struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				InputSchema any    `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(listed), &tools); err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(tools)
	for _, banned := range []string{"list_policies", "put_policy", "delete_policy", "trust_bundle_list", "trust_bundle_get", "trust_bundle_verify"} {
		if strings.Contains(string(blob), banned) {
			t.Errorf("MCP tools still advertise deleted action %q", banned)
		}
	}
}
