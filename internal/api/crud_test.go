// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

func TestDeviceAndGuidanceCRUD(t *testing.T) {
	dir, err := directory.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	devID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "node-crud",
		Serial:         "SN-CRUD-1",
		Vendor:         "Dell",
		Model:          "R750",
		LifecycleState: models.StateAvailable,
	})
	if err != nil {
		t.Fatal(err)
	}
	evStore := eventlog.NewMemoryStore(64)
	t.Cleanup(func() { _ = evStore.Close() })
	guid, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guid.Save(guidance.Entry{
		ID:   "crud-quirk",
		Kind: guidance.KindQuirk,
		Tags: []string{"vendor:dell"},
		Body: "delete me",
	}); err != nil {
		t.Fatal(err)
	}
	guid.SetOverlay(func() map[string]guidance.Entry {
		return map[string]guidance.Entry{
			"ro-bundle-quirk": {ID: "ro-bundle-quirk", Kind: guidance.KindQuirk, Body: "read only"},
		}
	})
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:  t.TempDir(),
		Events:   evStore,
		Guidance: guid,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{}, nil).WithDirectory(dir).WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doReq := func(method, path string) int {
		t.Helper()
		req, reqErr := http.NewRequestWithContext(t.Context(), method, ts.URL+path, http.NoBody)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		resp, respErr := (&http.Client{}).Do(req)
		if respErr != nil {
			t.Fatal(respErr)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if st := doReq(http.MethodGet, "/v1/devices/"+devID); st != http.StatusOK {
		t.Fatalf("GET device status=%d", st)
	}
	if st := doReq(http.MethodDelete, "/v1/devices/"+devID); st != http.StatusOK {
		t.Fatalf("DELETE device status=%d", st)
	}
	if st := doReq(http.MethodGet, "/v1/devices/"+devID); st != http.StatusNotFound {
		t.Fatalf("GET deleted device status=%d", st)
	}
	if st := doReq(http.MethodDelete, "/v1/devices/missing"); st != http.StatusNotFound {
		t.Fatalf("DELETE missing device status=%d", st)
	}

	if st := doReq(http.MethodDelete, "/v1/agent/guidance/crud-quirk"); st != http.StatusOK {
		t.Fatalf("DELETE guidance status=%d", st)
	}
	if st := doReq(http.MethodDelete, "/v1/agent/guidance/crud-quirk"); st != http.StatusNotFound {
		t.Fatalf("DELETE deleted guidance status=%d", st)
	}
	if st := doReq(http.MethodDelete, "/v1/agent/guidance/ro-bundle-quirk"); st != http.StatusConflict {
		t.Fatalf("DELETE bundle guidance status=%d", st)
	}
	if !strings.HasPrefix(ts.URL, "http") {
		t.Fatal("unexpected server url")
	}
}
