// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestPhase4PrimitivesDerivedFromOpenAPI(t *testing.T) {
	all := api.PrimitiveCatalog()
	if len(all) == 0 {
		t.Fatal("OpenAPI-derived catalog must not be empty")
	}
	seen := make(map[string]struct{}, len(all))
	found := map[string]bool{
		"job.start":               false,
		"media.compose-iso":       false,
		"guest.sanitize":          false,
		"redfish.sanitize":        false,
		"redfish.rotate-password": false,
		"device.inventory":        false,
		"guest.exec":              false,
		"discover.probe":          false,
	}
	for _, sp := range all {
		if sp.Name == "" || sp.HTTPMethod == "" || sp.HTTPPath == "" || sp.Summary == "" {
			t.Fatalf("incomplete derived spec: %+v", sp)
		}
		if strings.Contains(sp.HTTPPath, "/v1/agent/") {
			t.Fatalf("derived catalog still uses /v1/agent path: %+v", sp)
		}
		if _, dup := seen[sp.Name]; dup {
			t.Fatalf("duplicate derived primitive %q", sp.Name)
		}
		seen[sp.Name] = struct{}{}
		if _, ok := found[sp.Name]; ok {
			found[sp.Name] = true
		}
		if sp.Name == "sanitize.run" || sp.Name == "sanitize.redfish" {
			t.Fatalf("alias primitive %q must be dropped", sp.Name)
		}
	}
	for name, ok := range found {
		if !ok {
			t.Errorf("derived catalog missing %q", name)
		}
	}

	h := api.New(config.Config{}, nil).Handler()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/primitives?group=media", http.NoBody)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/primitives status=%d body=%s", w.Code, w.Body.String())
	}
	var listed struct {
		Primitives []primitives.PrimitiveSpec `json:"primitives"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Primitives) == 0 {
		t.Fatal("expected media primitives from OpenAPI catalog")
	}
	for _, sp := range listed.Primitives {
		if sp.Group != "media" {
			t.Fatalf("group filter leaked %s", sp.Name)
		}
	}

	desc := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/primitives/job.start", http.NoBody)
	dw := httptest.NewRecorder()
	h.ServeHTTP(dw, desc)
	if dw.Code != http.StatusOK || !strings.Contains(dw.Body.String(), `"name":"job.start"`) {
		t.Fatalf("describe job.start status=%d body=%s", dw.Code, dw.Body.String())
	}
}
