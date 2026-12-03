// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunDeviceEnrollListStateAndCredentials(t *testing.T) {
	var enrolled map[string]any
	var storedCreds map[string]any
	var patchedState map[string]any

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/devices":
			_ = json.NewDecoder(r.Body).Decode(&enrolled)
			enrolled["id"] = "dev-rack1-01"
			enrolled["lifecycle_state"] = "discovered"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(enrolled)
		case r.Method == http.MethodPut && r.URL.Path == "/v1/devices/dev-rack1-01/credentials":
			_ = json.NewDecoder(r.Body).Decode(&storedCreds)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_id":    "dev-rack1-01",
				"username":     storedCreds["username"],
				"has_password": storedCreds["password"] != "",
				"bmc_ip":       storedCreds["bmc_ip"],
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{"devices": []any{enrolled}})
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/devices/dev-rack1-01/state":
			_ = json.NewDecoder(r.Body).Decode(&patchedState)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":               "dev-rack1-01",
				"lifecycle_state":  patchedState["state"],
				"maintenance_mode": patchedState["maintenance_mode"],
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/devices/dev-rack1-01/credentials":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_id":    "dev-rack1-01",
				"username":     "root",
				"has_password": true,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	// 1. Enroll with custom name + BMC creds.
	var out, errOut bytes.Buffer
	code := runDevice([]string{
		"enroll",
		"-api", ts.URL,
		"-name", "rack1-node-01",
		"-serial", "SN-RACK1-01",
		"-vendor", "Dell",
		"-model", "PowerEdge R750",
		"-bmc-ip", "192.168.10.50",
		"-bmc-user", "root",
		"-bmc-pass", "secret-bmc-pw",
	}, &out, &errOut)
	if code != 0 {
		t.Fatalf("enroll code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if enrolled["name"] != "rack1-node-01" || enrolled["bmc_ip"] != "192.168.10.50" {
		t.Fatalf("unexpected enrolled payload: %#v", enrolled)
	}
	if storedCreds["username"] != "root" || storedCreds["password"] != "secret-bmc-pw" {
		t.Fatalf("unexpected stored creds: %#v", storedCreds)
	}
	if strings.Contains(out.String(), "secret-bmc-pw") {
		t.Fatalf("enroll output leaked BMC password: %s", out.String())
	}

	// 2. List devices.
	out.Reset()
	errOut.Reset()
	code = runDevice([]string{"list", "-api", ts.URL}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "rack1-node-01") {
		t.Fatalf("list code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	// 3. Update state & maintenance mode.
	out.Reset()
	errOut.Reset()
	code = runDevice([]string{"state", "-api", ts.URL, "-device", "dev-rack1-01", "-state", "available", "-maintenance", "true"}, &out, &errOut)
	if code != 0 || patchedState["state"] != "available" || patchedState["maintenance_mode"] != true {
		t.Fatalf("state code=%d patched=%#v out=%s err=%s", code, patchedState, out.String(), errOut.String())
	}

	// 4. Read credentials view.
	out.Reset()
	errOut.Reset()
	code = runDevice([]string{"credentials", "-api", ts.URL, "-device", "dev-rack1-01"}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"has_password": true`) {
		t.Fatalf("credentials code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
}
