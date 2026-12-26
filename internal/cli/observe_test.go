// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCmdObservePowerRejectsInvalidResetType(t *testing.T) {
	rc := cmdObservePower([]string{
		"-device-id", "dev1",
		"-bmc-url", "http://127.0.0.1:1",
		"-reset-type", "NotARealResetType",
	})
	if rc != 2 {
		t.Fatalf("cmdObservePower rc = %d, want 2 (validation rejection)", rc)
	}
}

func TestCmdObserveOCRRemovedAndScreenshotValidation(t *testing.T) {
	if rc := cmdObserve([]string{"ocr", "-device-id", "dev1"}); rc != 2 {
		t.Fatalf("expected exit 2 for removed observe ocr, got %d", rc)
	}
	if rc := cmdObserve([]string{"screenshot"}); rc != 2 {
		t.Fatalf("expected exit 2 for missing screenshot flags, got %d", rc)
	}
}

func TestCmdObserveScreenshotWritesFile(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /redfish/v1/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id": "/redfish/v1/",
			"Systems":   map[string]string{"@odata.id": "/redfish/v1/Systems"},
			"Managers":  map[string]string{"@odata.id": "/redfish/v1/Managers"},
		})
	})
	mux.HandleFunc("GET /redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Members": []map[string]string{{"@odata.id": "/redfish/v1/Systems/1"}},
		})
	})
	mux.HandleFunc("GET /redfish/v1/Systems/1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":    "/redfish/v1/Systems/1",
			"Id":           "1",
			"Name":         "System",
			"Manufacturer": "Dell Inc.",
			"Model":        "PowerEdge R750",
		})
	})
	mux.HandleFunc("GET /redfish/v1/Managers", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Members": []map[string]string{{"@odata.id": "/redfish/v1/Managers/iDRAC.Embedded.1"}},
		})
	})
	mux.HandleFunc("GET /redfish/v1/Managers/iDRAC.Embedded.1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id": "/redfish/v1/Managers/iDRAC.Embedded.1",
			"Id":        "iDRAC.Embedded.1",
			"Name":      "Manager",
			"Model":     "iDRAC 9",
		})
	})
	mux.HandleFunc("POST /redfish/v1/Managers/iDRAC.Embedded.1/Actions/Oem/EID_674_Manager.ExportServerScreenShot", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	outPath := filepath.Join(t.TempDir(), "screen.png")
	rc := cmdObserve([]string{
		"screenshot",
		"-device-id", "dev1",
		"-bmc-url", ts.URL,
		"-out", outPath,
		"-inline",
	})
	if rc != 0 {
		t.Fatalf("cmdObserve screenshot rc=%d, want 0", rc)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, pngBytes) {
		t.Fatalf("written PNG mismatch: got %x want %x", got, pngBytes)
	}
}
