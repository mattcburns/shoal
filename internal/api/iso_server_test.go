package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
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
