// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestColdPowerCycleFallback(t *testing.T) {
	origDelay := coldPowerCycleDrainDelay
	coldPowerCycleDrainDelay = 5 * time.Millisecond
	defer func() { coldPowerCycleDrainDelay = origDelay }()

	var mu sync.Mutex
	var actions []string
	powerState := "On"
	allowPowerCycle := false
	rejectPowerCycle := false

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id": "/redfish/v1/",
				"Systems":   map[string]any{"@odata.id": "/redfish/v1/Systems"},
			})
		case "/redfish/v1/Systems":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1"}}})
		case "/redfish/v1/Systems/1":
			mu.Lock()
			ps := powerState
			allow := []string{"On", "ForceOff", "ForceRestart"}
			if allowPowerCycle {
				allow = append(allow, "PowerCycle")
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":  "/redfish/v1/Systems/1",
				"Id":         "1",
				"PowerState": ps,
				"Actions": map[string]any{
					"#ComputerSystem.Reset": map[string]any{
						"target":                            "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
						"ResetType@Redfish.AllowableValues": allow,
					},
				},
			})
		case "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset":
			var body struct {
				ResetType string `json:"ResetType"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			actions = append(actions, body.ResetType)
			if body.ResetType == "PowerCycle" && rejectPowerCycle {
				mu.Unlock()
				w.WriteHeader(http.StatusNotImplemented)
				return
			}
			switch body.ResetType {
			case "ForceOff":
				powerState = "Off"
			case "On":
				powerState = "On"
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	bmc, err := NewBMC(Config{BaseURL: ts.URL, AuthMode: "basic"})
	if err != nil {
		t.Fatal(err)
	}
	if err := bmc.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(t.Context()) }()

	if err := bmc.Power(t.Context(), "1", "PowerCycle"); err != nil {
		t.Fatalf("absent PowerCycle fallback failed: %v", err)
	}
	if strings.Join(actions, ",") != "ForceOff,On" {
		t.Fatalf("expected ForceOff,On fallback, got %v", actions)
	}

	mu.Lock()
	actions = nil
	allowPowerCycle = true
	rejectPowerCycle = true
	powerState = "On"
	mu.Unlock()

	if err := bmc.Power(t.Context(), "1", "PowerCycle"); err != nil {
		t.Fatalf("rejected PowerCycle fallback failed: %v", err)
	}
	if strings.Join(actions, ",") != "PowerCycle,ForceOff,On" {
		t.Fatalf("expected PowerCycle,ForceOff,On fallback, got %v", actions)
	}
}
