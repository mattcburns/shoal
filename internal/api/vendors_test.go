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
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestVendorProfilesCRUDAndMatchAPI(t *testing.T) {
	reg, err := profiles.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ev := eventlog.NewMemoryStore(64)
	t.Cleanup(func() { _ = ev.Close() })
	fakeBMC := redfish.NewFake()
	fakeBMC.Systems[0].Manufacturer = "Dell Inc."
	fakeBMC.Systems[0].Model = "PowerEdge R750"

	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:        t.TempDir(),
		Events:         ev,
		VendorProfiles: reg,
		NewBMC:         func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{}, nil).WithVendors(reg).WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doJSON := func(method, path, body string) (status int, respBody string) {
		t.Helper()
		var reader io.Reader = http.NoBody
		if body != "" {
			reader = bytes.NewBufferString(body)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}

	if st, body := doJSON(http.MethodGet, "/v1/agent/vendors/schema", ""); st != http.StatusOK || !strings.Contains(body, "vendor_profile.v1.json") {
		t.Fatalf("schema failed st=%d body=%s", st, body)
	}
	if st, body := doJSON(http.MethodGet, "/v1/agent/vendors", ""); st != http.StatusOK || !strings.Contains(body, "dell-idrac") || !strings.Contains(body, "generic-redfish") {
		t.Fatalf("list failed st=%d body=%s", st, body)
	}
	if st, _ := doJSON(http.MethodGet, "/v1/agent/vendors?layer=invalid", ""); st != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid layer, got %d", st)
	}

	custom := `{"schema_version":1,"id":"gigabyte-bmc","version":"1.0.0","priority":120,"match":{"manufacturer_any":["gigabyte"]}}`
	if st, body := doJSON(http.MethodPost, "/v1/agent/vendors/validate", custom); st != http.StatusOK || !strings.Contains(body, `"valid":true`) {
		t.Fatalf("validate valid failed st=%d body=%s", st, body)
	}
	if st, body := doJSON(http.MethodPost, "/v1/agent/vendors/validate", `{"schema_version":1,"id":"BAD","version":"1.0.0","priority":1}`); st != http.StatusBadRequest || !strings.Contains(body, `"valid":false`) {
		t.Fatalf("validate invalid failed st=%d body=%s", st, body)
	}

	if st, body := doJSON(http.MethodPost, "/v1/agent/vendors", custom); st != http.StatusCreated || !strings.Contains(body, `"layer":"local"`) {
		t.Fatalf("create failed st=%d body=%s", st, body)
	}
	if st, body := doJSON(http.MethodGet, "/v1/agent/vendors/gigabyte-bmc", ""); st != http.StatusOK || !strings.Contains(body, `"version":"1.0.0"`) {
		t.Fatalf("get failed st=%d body=%s", st, body)
	}
	if st, _ := doJSON(http.MethodPut, "/v1/agent/vendors/other-id", custom); st != http.StatusBadRequest {
		t.Fatalf("expected 400 on mismatched PUT id, got %d", st)
	}
	updated := `{"schema_version":1,"id":"gigabyte-bmc","version":"1.1.0","priority":120,"match":{"manufacturer_any":["gigabyte"]}}`
	if st, body := doJSON(http.MethodPut, "/v1/agent/vendors/gigabyte-bmc", updated); st != http.StatusOK || !strings.Contains(body, `"version":"1.1.0"`) {
		t.Fatalf("put update failed st=%d body=%s", st, body)
	}

	if st, body := doJSON(http.MethodPost, "/v1/agent/vendors/match", `{"manufacturer":"Gigabyte Technology"}`); st != http.StatusOK || !strings.Contains(body, `"id":"gigabyte-bmc"`) {
		t.Fatalf("match failed st=%d body=%s", st, body)
	}

	if st, _ := doJSON(http.MethodDelete, "/v1/agent/vendors/dell-idrac", ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 deleting builtin, got %d", st)
	}
	if st, _ := doJSON(http.MethodDelete, "/v1/agent/vendors/missing-vendor", ""); st != http.StatusNotFound {
		t.Fatalf("expected 404 deleting missing, got %d", st)
	}
	if st, _ := doJSON(http.MethodDelete, "/v1/agent/vendors/gigabyte-bmc", ""); st != http.StatusOK {
		t.Fatalf("delete local failed st=%d", st)
	}

	dellOverride := `{"schema_version":1,"id":"dell-idrac","version":"2.0.0","priority":100,"vendor_hint":"dell","match":{"manufacturer_any":["dell"]}}`
	if st, _ := doJSON(http.MethodPut, "/v1/agent/vendors/dell-idrac", dellOverride); st != http.StatusOK {
		t.Fatalf("put dell override failed st=%d", st)
	}
	st, body := doJSON(http.MethodDelete, "/v1/agent/vendors/dell-idrac", "")
	if st != http.StatusOK || !strings.Contains(body, `"fallback_layer":"builtin"`) {
		t.Fatalf("expected fallback to builtin on delete, got st=%d body=%s", st, body)
	}

	st, jobBody := doJSON(http.MethodPost, "/v1/agent/jobs", `{"device_id":"dev-1","bmc_endpoint":"http://192.0.2.1","intent":"vendor check"}`)
	if st != http.StatusCreated && st != http.StatusOK {
		t.Fatalf("job start failed st=%d body=%s", st, jobBody)
	}
	var startRes primitives.StartJobResult
	if err := json.Unmarshal([]byte(jobBody), &startRes); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = kern.CancelJob(t.Context(), startRes.Job.ID, "cleanup") })
	if startRes.MatchedVendorProfile == nil || startRes.MatchedVendorProfile.ID != "dell-idrac" || startRes.MatchedVendorProfile.Layer != "builtin" {
		t.Fatalf("expected matched_vendor_profile dell-idrac/builtin, got %+v", startRes.MatchedVendorProfile)
	}
}
