// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewGuestHTTPClientRejectsPinWithoutHTTPS(t *testing.T) {
	if _, err := NewGuestHTTPClient("http://127.0.0.1:8088", strings.Repeat("a", 64), nil); err == nil {
		t.Fatal("expected error when ca_sha256 pin is used with http://")
	}
}

func TestGuestDaemonHTTPSModeStreamAndUpload(t *testing.T) {
	dir := t.TempDir()
	rawDiskPayload := bytes.Repeat([]byte("SHOAL_OS_SECTOR_"), 4096)
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(rawDiskPayload)
	_ = gw.Close()
	wantSum := sha256.Sum256(rawDiskPayload)
	wantSHA := hex.EncodeToString(wantSum[:])

	srcFile := filepath.Join(dir, "evidence.bin")
	evData := bytes.Repeat([]byte("TPM_EVENT_LOG_"), 20000)
	if err := os.WriteFile(srcFile, evData, 0o600); err != nil {
		t.Fatal(err)
	}
	dstDisk := filepath.Join(dir, "disk.img")

	var mu sync.Mutex
	tokenUsed := false
	reqQueue := []GuestRPCRequest{
		{ID: "r1", Method: "stream_image", Source: "blob:sha256:diskgz", Target: dstDisk},
		{ID: "r2", Method: "get_file", Path: srcFile, Target: "blob:ev-upload-1"},
	}
	results := make(map[string]GuestRPCResponse)
	var uploaded []byte
	gotAll := make(chan struct{})
	closedOnce := false

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/guest/ready", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer gtok_1_abc" || tokenUsed {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tokenUsed = true
		_ = json.NewEncoder(w).Encode(GuestReadyResponse{
			SessionToken: "gsess_1_xyz",
			JobID:        "agjob_1",
			DeviceID:     "node-1",
			RPCMaxBytes:  16 << 20,
		})
	})
	mux.HandleFunc("GET /v1/guest/poll", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gsess_1_xyz" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if len(reqQueue) == 0 {
			w.WriteHeader(http.StatusGone)
			return
		}
		next := reqQueue[0]
		reqQueue = reqQueue[1:]
		_ = json.NewEncoder(w).Encode(next)
	})
	mux.HandleFunc("POST /v1/guest/rpc/{id}/result", func(w http.ResponseWriter, r *http.Request) {
		var resp GuestRPCResponse
		_ = json.NewDecoder(r.Body).Decode(&resp)
		mu.Lock()
		results[r.PathValue("id")] = resp
		if len(results) == 2 && !closedOnce {
			closedOnce = true
			close(gotAll)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /v1/guest/blobs/{blob_id}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Shoal-Filename", "os.raw.gz")
		_, _ = w.Write(gzBuf.Bytes())
	})
	mux.HandleFunc("PUT /v1/guest/blobs/{upload_id}", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		uploaded = b
		mu.Unlock()
		sum := sha256.Sum256(b)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"blob": map[string]any{
				"blob_id":    "sha256:" + hex.EncodeToString(sum[:]),
				"sha256":     hex.EncodeToString(sum[:]),
				"size_bytes": len(b),
			},
		})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	gd := &GuestDaemon{
		TransportMode:  TransportHTTPS,
		APIURL:         ts.URL,
		BootstrapToken: "gtok_1_abc",
		HTTPClient:     ts.Client(),
		WorkDir:        dir,
	}
	if err := gd.Serve(ctx); err != nil {
		t.Fatalf("Serve(https): %v", err)
	}
	<-gotAll

	gotDisk, err := os.ReadFile(dstDisk)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotDisk, rawDiskPayload) {
		t.Fatalf("streamed disk mismatch: got %d want %d", len(gotDisk), len(rawDiskPayload))
	}
	if !results["r1"].OK || results["r1"].SHA256 != wantSHA {
		t.Fatalf("unexpected r1 result: %+v", results["r1"])
	}
	if !results["r2"].OK || !bytes.Equal(uploaded, evData) {
		t.Fatalf("unexpected r2 upload result: ok=%v uploaded=%d", results["r2"].OK, len(uploaded))
	}
}
