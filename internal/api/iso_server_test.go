// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/seediso"
)

func TestISOHandlerRangeAndIndex(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("0123456789ABCDEF")
	if err := os.WriteFile(filepath.Join(dir, "shoal-live.iso"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	h := http.StripPrefix("/iso/", api.NewISOHandler(dir))

	// Index returns JSON file list.
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/iso/", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("index status=%d body=%s", rr.Code, rr.Body.String())
	}
	var idx struct {
		Files []api.ISOFileInfo `json:"files"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Files) != 1 || idx.Files[0].Name != "shoal-live.iso" || idx.Files[0].Size != int64(len(payload)) {
		t.Fatalf("unexpected index: %+v", idx.Files)
	}

	// HEAD returns Content-Length and Accept-Ranges.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodHead, "/iso/shoal-live.iso", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("head status=%d", rr.Code)
	}
	if rr.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("Accept-Ranges=%q want bytes", rr.Header().Get("Accept-Ranges"))
	}
	if rr.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("Content-Type=%q", rr.Header().Get("Content-Type"))
	}

	// Range request returns 206 Partial Content (critical for Redfish Virtual Media).
	req := httptest.NewRequest(http.MethodGet, "/iso/shoal-live.iso", nil)
	req.Header.Set("Range", "bytes=4-7")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("range status=%d want 206", rr.Code)
	}
	if got := rr.Body.String(); got != "4567" {
		t.Fatalf("range body=%q want 4567", got)
	}

	// Path traversal is rejected.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/iso/../secret.txt", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("traversal status=%d want 404", rr.Code)
	}

	// POST is rejected.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/iso/shoal-live.iso", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post status=%d want 405", rr.Code)
	}
}

func TestVirtualISORegistryServesRangeWithoutDiskDuplication(t *testing.T) {
	bkDir := t.TempDir()
	for _, f := range []string{"vmlinuz", "initrd.gz", "efiboot.img", "isolinux.bin", "ldlinux.c32"} {
		if err := os.WriteFile(filepath.Join(bkDir, f), make([]byte, 2048), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	viso, err := seediso.ComposeVirtualISO(seediso.ComposeOptions{
		VolumeID:  "SHOAL_LIVE",
		LiveImage: &seediso.LiveImageConfig{Dir: bkDir},
		Overlays: []seediso.OverlayFile{
			{ISOPath: "shoal/guestd.json", Data: []byte(`{"read_only_disks":false}`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	reg := api.NewVirtualISORegistry()
	reg.Register("jobs/job-99.iso", viso)
	h := http.StripPrefix("/iso/", api.NewISOHandlerWithVirtual("", reg))

	// Range request for sector 16 PVD ("CD001" at offset 16*2048+1..16*2048+5).
	req := httptest.NewRequest(http.MethodGet, "/iso/jobs/job-99.iso", nil)
	req.Header.Set("Range", "bytes=32769-32773")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("virtual range status=%d want 206", rr.Code)
	}
	if rr.Body.String() != "CD001" {
		t.Fatalf("virtual range body=%q want CD001", rr.Body.String())
	}

	// Unregister removes it cleanly.
	reg.Unregister("jobs/job-99.iso")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/iso/jobs/job-99.iso", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("after unregister status=%d want 404", rr.Code)
	}
}
