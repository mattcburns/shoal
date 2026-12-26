// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCmdDiscoverConfirmAndPhotoRemoved(t *testing.T) {
	if rc := cmdDiscover([]string{"confirm"}); rc != 2 {
		t.Fatalf("expected exit 2 for removed discover confirm, got %d", rc)
	}
	tmp := filepath.Join(t.TempDir(), "img.jpg")
	if err := os.WriteFile(tmp, []byte{0xff, 0xd8, 0xff}, 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := cmdDiscover([]string{"ingest", "-kind", "photo", "-file", tmp}); rc != 2 {
		t.Fatalf("expected exit 2 for removed photo kind, got %d", rc)
	}
}

func TestCmdDiscoverIngestDeterministicAndMissingFields(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("SHOAL_DATA_DIR", dataDir)
	t.Setenv("SHOAL_DEVICE_STORE_DIR", "")
	t.Setenv("SHOAL_SECRETS_DIR", "")

	csvFile := filepath.Join(dataDir, "asset.csv")
	if err := os.WriteFile(csvFile, []byte("serial,vendor,model,bmc_ip\nSN-CLI-1,Dell,R750,10.0.0.21\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := cmdDiscover([]string{"ingest", "-kind", "csv", "-file", csvFile}); rc != 0 {
		t.Fatalf("expected exit 0 for complete csv ingest, got %d", rc)
	}

	incompleteFile := filepath.Join(dataDir, "incomplete.json")
	if err := os.WriteFile(incompleteFile, []byte(`{"Id":"1","Name":"no-serial"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := cmdDiscover([]string{"ingest", "-kind", "redfish_json", "-file", incompleteFile}); rc != 2 {
		t.Fatalf("expected exit 2 for incomplete redfish_json ingest, got %d", rc)
	}
}

func TestCmdConsoleScreenshotAndRemovedKVMOCRFlag(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	var gotInline bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Kind   string `json:"kind"`
			Inline bool   `json:"inline"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotInline = body.Inline
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"blob":         map[string]any{"blob_id": "b1"},
			"vendor":       "dell",
			"media_type":   "image/png",
			"image_base64": base64.StdEncoding.EncodeToString(pngBytes),
			"latest_seq":   7,
		})
	}))
	defer ts.Close()

	outPath := filepath.Join(t.TempDir(), "console.png")
	if rc := cmdConsole([]string{"screenshot", "-api", ts.URL, "-job", "j1", "-out", outPath}); rc != 0 {
		t.Fatalf("cmdConsole screenshot rc=%d, want 0", rc)
	}
	if !gotInline {
		t.Fatal("expected CLI to request inline:true when -out is provided")
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, pngBytes) {
		t.Fatalf("written console screenshot mismatch: got %x want %x", got, pngBytes)
	}

	if rc := cmdVerify([]string{"boot-evidence", "-job", "j1", "-kvm-ocr", "foo"}); rc != 2 {
		t.Fatalf("expected exit 2 for removed -kvm-ocr flag, got %d", rc)
	}
}
