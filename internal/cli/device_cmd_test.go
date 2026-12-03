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

func TestRunDeviceTelemetryPowerAndDownloadBlob(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/devices/n1/status":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"device_id": "n1", "power_state": "On"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/devices/n1/sensors":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"device_id": "n1", "sensors": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/devices/n1/poll":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"device_id": "n1", "polled": true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/devices/n1/power":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"device_id": "n1", "reset_type": "ForceRestart"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agent/blobs/b1":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("raw-blob-bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	var out, errOut bytes.Buffer
	if code := runDevice([]string{"status", "-api", ts.URL, "-device", "n1"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"On"`) {
		t.Fatalf("status code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := runDevice([]string{"sensors", "-api", ts.URL, "-device", "n1"}, &out, &errOut); code != 0 {
		t.Fatalf("sensors code=%d err=%s", code, errOut.String())
	}
	out.Reset()
	if code := runDevice([]string{"poll", "-api", ts.URL, "-device", "n1"}, &out, &errOut); code != 0 {
		t.Fatalf("poll code=%d err=%s", code, errOut.String())
	}
	out.Reset()
	if code := runDevice([]string{"power", "-api", ts.URL, "-device", "n1", "-reset-type", "ForceRestart"}, &out, &errOut); code != 0 {
		t.Fatalf("power code=%d err=%s", code, errOut.String())
	}
	out.Reset()
	if code := downloadBlob(ts.URL, "", "b1", "", &out, &errOut); code != 0 || out.String() != "raw-blob-bytes" {
		t.Fatalf("downloadBlob code=%d out=%q err=%s", code, out.String(), errOut.String())
	}
}
