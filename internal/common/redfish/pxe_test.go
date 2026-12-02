// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestSetBootOverrideOncePXEClientAndIdempotent(t *testing.T) {
	var (
		mu         sync.Mutex
		enabled    = "Disabled"
		target     = "None"
		patchCount int
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id": "/redfish/v1/",
			"Systems":   map[string]any{"@odata.id": "/redfish/v1/Systems"},
		})
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id": "/redfish/v1/Systems",
			"Members":   []map[string]any{{"@odata.id": "/redfish/v1/Systems/1"}},
		})
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPatch {
			patchCount++
			var body struct {
				Boot map[string]any `json:"Boot"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if v, ok := body.Boot["BootSourceOverrideEnabled"].(string); ok {
				enabled = v
			}
			if v, ok := body.Boot["BootSourceOverrideTarget"].(string); ok {
				target = v
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id": "/redfish/v1/Systems/1",
			"Id":        "1",
			"UUID":      "11111111-2222-3333-4444-555555555555",
			"Boot": map[string]any{
				"BootSourceOverrideEnabled": enabled,
				"BootSourceOverrideTarget":  target,
			},
		})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	bmc, err := NewBMC(Config{
		BaseURL:  ts.URL,
		Username: "admin",
		Password: "secret",
		AuthMode: "basic",
		TLSMode:  "off",
	})
	if err != nil {
		t.Fatalf("NewBMC: %v", err)
	}
	ctx := context.Background()
	if err := bmc.Open(ctx); err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = bmc.Close(ctx) }()

	if err := bmc.SetBootOverrideOncePXE(ctx, "1"); err != nil {
		t.Fatalf("SetBootOverrideOncePXE: %v", err)
	}
	mu.Lock()
	gotEnabled, gotTarget, gotPatches := enabled, target, patchCount
	mu.Unlock()
	if gotEnabled != "Once" || gotTarget != "Pxe" || gotPatches != 1 {
		t.Fatalf("unexpected boot state after PXE override: enabled=%q target=%q patches=%d", gotEnabled, gotTarget, gotPatches)
	}

	// Second call must be idempotent (0 additional PATCHes).
	if err := bmc.SetBootOverrideOncePXE(ctx, "1"); err != nil {
		t.Fatalf("second SetBootOverrideOncePXE: %v", err)
	}
	mu.Lock()
	gotPatches = patchCount
	mu.Unlock()
	if gotPatches != 1 {
		t.Fatalf("expected idempotent PXE override with 1 PATCH total, got %d", gotPatches)
	}
}

func TestFakeSetBootOverrideOncePXE(t *testing.T) {
	f := &Fake{}
	if err := f.SetBootOverrideOncePXE(context.Background(), "sys-1"); err != nil {
		t.Fatalf("Fake.SetBootOverrideOncePXE: %v", err)
	}
	b := f.Boot["sys-1"]
	if b.OverrideEnabled != "Once" || b.OverrideTarget != "Pxe" {
		t.Fatalf("unexpected Fake boot info: %+v", b)
	}
}
