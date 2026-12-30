// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/seediso"
)

func TestISOHandlerRangeAndIndex(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("0123456789ABCDEF")
	if err := os.WriteFile(filepath.Join(dir, "shoal-live.iso"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	h := http.StripPrefix("/iso/", api.NewISOHandler(dir))

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/iso/", http.NoBody))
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

	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/iso/shoal-live.iso", http.NoBody))
	if rr.Code != http.StatusOK {
		t.Fatalf("head status=%d", rr.Code)
	}
	if rr.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("Accept-Ranges=%q want bytes", rr.Header().Get("Accept-Ranges"))
	}
	if rr.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("Content-Type=%q", rr.Header().Get("Content-Type"))
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/iso/shoal-live.iso", http.NoBody)
	req.Header.Set("Range", "bytes=4-7")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("range status=%d want 206", rr.Code)
	}
	if got := rr.Body.String(); got != "4567" {
		t.Fatalf("range body=%q want 4567", got)
	}

	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/iso/../secret.txt", http.NoBody))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("traversal status=%d want 404", rr.Code)
	}

	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/iso/shoal-live.iso", http.NoBody))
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

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/iso/jobs/job-99.iso", http.NoBody)
	req.Header.Set("Range", "bytes=32769-32773")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("virtual range status=%d want 206", rr.Code)
	}
	if rr.Body.String() != "CD001" {
		t.Fatalf("virtual range body=%q want CD001", rr.Body.String())
	}

	reg.Unregister("jobs/job-99.iso")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/iso/jobs/job-99.iso", http.NoBody))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("after unregister status=%d want 404", rr.Code)
	}
}

func TestISOHandlerServesPassthroughBlobExposure(t *testing.T) {
	payload := []byte("PASSTHROUGH-EXPOSED-BLOB-CONTENT-0123456789")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"pt-expose-1"`)
		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(w, r, "asset.bin", time.Unix(1700000000, 0).UTC(), bytes.NewReader(payload))
	}))
	defer upstream.Close()

	bs, err := blobstore.New(blobstore.Options{
		StorageProfile: "switch",
		HTTPClient:     upstream.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := bs.Fetch(context.Background(), blobstore.FetchRequest{
		JobID:  "job-pt",
		Source: upstream.URL + "/asset.bin",
	})
	if err != nil {
		t.Fatal(err)
	}
	exp, err := bs.Expose("job-pt", meta.ID, "asset.bin")
	if err != nil {
		t.Fatal(err)
	}

	reg := api.NewVirtualISORegistry()
	reg.SetBlobStore(bs)
	h := http.StripPrefix("/iso/", api.NewISOHandlerWithVirtual("", reg))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/iso/"+exp.RelPath, http.NoBody)
	req.Header.Set("Range", "bytes=12-18")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("exposure range status=%d want 206 body=%s", rr.Code, rr.Body.String())
	}
	if rr.Body.String() != "EXPOSED" {
		t.Fatalf("exposure range body=%q want EXPOSED", rr.Body.String())
	}
}

func TestH5VirtualISORegistryActiveStreamCount(t *testing.T) {
	bkDir := t.TempDir()
	for _, f := range []string{"vmlinuz", "initrd.gz", "efiboot.img", "isolinux.bin", "ldlinux.c32"} {
		if err := os.WriteFile(filepath.Join(bkDir, f), make([]byte, 2048), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	viso, err := seediso.ComposeVirtualISO(seediso.ComposeOptions{
		VolumeID:  "SHOAL_STREAM",
		LiveImage: &seediso.LiveImageConfig{Dir: bkDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := api.NewVirtualISORegistry()
	reg.Register("jobs/stream.iso", viso)
	defer reg.Unregister("jobs/stream.iso")

	if got := reg.ActiveStreamCount(); got != 0 {
		t.Fatalf("idle ActiveStreamCount=%d, want 0", got)
	}
	h := http.StripPrefix("/iso/", api.NewISOHandlerWithVirtual("", reg))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/iso/jobs/stream.iso", http.NoBody)
	req.Header.Set("Range", "bytes=32769-32773")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent || rr.Body.String() != "CD001" {
		t.Fatalf("unexpected response code=%d body=%q", rr.Code, rr.Body.String())
	}
	if got := reg.ActiveStreamCount(); got != 0 {
		t.Fatalf("post-request ActiveStreamCount=%d, want 0", got)
	}
}
