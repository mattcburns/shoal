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
	"sync/atomic"
	"testing"
	"time"
)

func tlsServerCertPin(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	if len(ts.TLS.Certificates) == 0 || len(ts.TLS.Certificates[0].Certificate) == 0 {
		t.Fatal("httptest TLS server has no certificate")
	}
	sum := sha256.Sum256(ts.TLS.Certificates[0].Certificate[0])
	return hex.EncodeToString(sum[:])
}

func TestPinnedHTTPClientMatchAndMismatch(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pinned-ok"))
	}))
	defer ts.Close()

	goodPin := tlsServerCertPin(t, ts)
	c, err := NewPinnedHTTPClient(goodPin)
	if err != nil {
		t.Fatalf("NewPinnedHTTPClient good: %v", err)
	}
	resp, err := c.Get(ts.URL)
	if err != nil {
		t.Fatalf("GET with matching pin failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "pinned-ok" {
		t.Fatalf("unexpected body %q", string(body))
	}

	// Mismatched pin must fail handshake.
	badPin := strings.Repeat("0", 64)
	if badPin == goodPin {
		badPin = strings.Repeat("f", 64)
	}
	badClient, err := NewPinnedHTTPClient(badPin)
	if err != nil {
		t.Fatalf("NewPinnedHTTPClient bad: %v", err)
	}
	if _, err := badClient.Get(ts.URL); err == nil {
		t.Fatalf("expected TLS pin mismatch to fail")
	}

	// Invalid hex pin rejected on construction.
	if _, err := NewPinnedHTTPClient("not-a-pin"); err == nil {
		t.Fatalf("expected error on invalid pin")
	}
}

type fakeContainerRunner struct {
	mu           sync.Mutex
	seenImage    string
	seenContents []byte
}

func (f *fakeContainerRunner) Run(_ context.Context, spec ContainerSpec, _ string, _ map[string]string) error {
	b, err := os.ReadFile(spec.Image)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.seenImage = spec.Image
	f.seenContents = b
	f.mu.Unlock()
	return nil
}

func TestServeHTTPReadyPollDispatchBlobStreamAndCleanShutdown(t *testing.T) {
	rawDiskPayload := []byte("SHOAL_DISK_IMAGE_CONTENT_1234567890_VERIFIED")
	wantDiskSum := sha256.Sum256(rawDiskPayload)
	wantDiskHex := hex.EncodeToString(wantDiskSum[:])

	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write(rawDiskPayload)
	_ = gzw.Close()
	gzDiskPayload := gzBuf.Bytes()

	tarPayload := []byte("FAKE_OCI_CONTAINER_TAR_BYTES")
	targetDisk := filepath.Join(t.TempDir(), "disk.img")

	const (
		wantBootstrap = "gtok_test_bootstrap_123"
		wantSession   = "gsess_test_session_456"
	)

	var (
		pollCount atomic.Int32
		mu        sync.Mutex
		results   = map[string]GuestRPCResponse{}
		readySeen GuestHello
	)

	rpcs := []GuestRPCRequest{
		{ID: "rpc_ping", Method: "ping"},
		{ID: "rpc_stream", Method: "stream_image", Source: "blob://sha256:diskgz", Target: targetDisk},
		{ID: "rpc_ctr", Method: "exec", ContainerTar: "blob://local:ctr.tar", Command: "flash"},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/guest/ready", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantBootstrap {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var h GuestHello
		_ = json.NewDecoder(r.Body).Decode(&h)
		mu.Lock()
		readySeen = h
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"session_token": wantSession})
	})
	mux.HandleFunc("GET /v1/guest/poll", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantSession {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		n := pollCount.Add(1)
		switch {
		case n == 1:
			// First poll returns 204 No Content to exercise idle re-poll.
			w.WriteHeader(http.StatusNoContent)
		case int(n-2) < len(rpcs):
			_ = json.NewEncoder(w).Encode(rpcs[n-2])
		default:
			// Revoke session after all RPCs complete -> ServeHTTP should exit cleanly.
			w.WriteHeader(http.StatusUnauthorized)
		}
	})
	mux.HandleFunc("POST /v1/guest/rpc/{id}/result", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantSession {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var resp GuestRPCResponse
		if err := json.NewDecoder(r.Body).Decode(&resp); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		results[resp.ID] = resp
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /v1/guest/blobs/{blob_id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantSession {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.PathValue("blob_id") {
		case "sha256:diskgz":
			_, _ = w.Write(gzDiskPayload)
		case "local:ctr.tar":
			_, _ = w.Write(tarPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	ts := httptest.NewTLSServer(mux)
	defer ts.Close()
	pin := tlsServerCertPin(t, ts)

	runner := &fakeContainerRunner{}
	gd := &GuestDaemon{
		WorkDir: t.TempDir(),
		Runner:  runner,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := gd.ServeHTTP(ctx, HTTPTransportConfig{
		URL:          ts.URL,
		Token:        wantBootstrap,
		CASHA256:     pin,
		PollWait:     time.Second,
		ReadyTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("ServeHTTP returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if readySeen.OS == "" || readySeen.Arch == "" {
		t.Fatalf("expected GuestHello populated, got %+v", readySeen)
	}
	if r := results["rpc_ping"]; !r.OK || r.Hello == nil {
		t.Fatalf("unexpected ping result: %+v", r)
	}
	if r := results["rpc_stream"]; !r.OK || r.SHA256 != wantDiskHex || r.BytesWritten != int64(len(rawDiskPayload)) {
		t.Fatalf("unexpected stream_image result: %+v (want sha=%s len=%d)", r, wantDiskHex, len(rawDiskPayload))
	}
	diskBytes, err := os.ReadFile(targetDisk)
	if err != nil || !bytes.Equal(diskBytes, rawDiskPayload) {
		t.Fatalf("target disk mismatch: err=%v got=%q", err, string(diskBytes))
	}
	if r := results["rpc_ctr"]; !r.OK {
		t.Fatalf("unexpected container exec result: %+v", r)
	}
	runner.mu.Lock()
	seenCtr := runner.seenContents
	seenImgPath := runner.seenImage
	runner.mu.Unlock()
	if !bytes.Equal(seenCtr, tarPayload) {
		t.Fatalf("container runner received wrong tar bytes: %q", string(seenCtr))
	}
	if _, err := os.Stat(seenImgPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp container tar %s to be cleaned up", seenImgPath)
	}
}

func TestFetchFilePinned(t *testing.T) {
	want := []byte("SQUASHFS_ROOTFS_PAYLOAD_BYTES")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(want)
	}))
	defer ts.Close()
	pin := tlsServerCertPin(t, ts)

	dest := filepath.Join(t.TempDir(), "rootfs.squashfs")
	if err := FetchFilePinned(context.Background(), ts.URL+"/v1/boot/squashfs", pin, dest); err != nil {
		t.Fatalf("FetchFilePinned: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("fetched file mismatch: err=%v got=%q", err, string(got))
	}

	// Wrong pin must fail and not create dest.
	dest2 := filepath.Join(t.TempDir(), "bad.squashfs")
	if err := FetchFilePinned(context.Background(), ts.URL+"/v1/boot/squashfs", strings.Repeat("a", 64), dest2); err == nil {
		t.Fatalf("expected FetchFilePinned with wrong pin to fail")
	}
	if _, err := os.Stat(dest2); !os.IsNotExist(err) {
		t.Fatalf("dest2 should not exist after failed fetch")
	}
}
