//go:build e2e_switch && linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type switchLabConfig struct {
	ctrlVRF      string
	mgmtVRF      string
	artVRF       string
	ctrlSWIP     string
	mgmtSWIP     string
	ctrlProbeURL string
	mgmtProbeURL string
	artURL       string
	flashDir     string
}

func loadSwitchLabConfig(t *testing.T) switchLabConfig {
	t.Helper()
	artURL := strings.TrimSpace(os.Getenv("SHOAL_SWITCH_ART_URL"))
	if artURL == "" {
		t.Skip("SHOAL_SWITCH_ART_URL not set; run via scripts/e2e-switch-setup.sh")
	}
	return switchLabConfig{
		ctrlVRF:      envOrDefault("SHOAL_SWITCH_CTRL_VRF", "vrf-ctrl"),
		mgmtVRF:      envOrDefault("SHOAL_SWITCH_MGMT_VRF", "mgmt"),
		artVRF:       envOrDefault("SHOAL_SWITCH_ART_VRF", "vrf-art"),
		ctrlSWIP:     envOrDefault("SHOAL_SWITCH_CTRL_SW_IP", "10.60.1.2"),
		mgmtSWIP:     envOrDefault("SHOAL_SWITCH_MGMT_SW_IP", "10.60.2.2"),
		ctrlProbeURL: envOrDefault("SHOAL_SWITCH_CTRL_PROBE_URL", "http://10.60.1.1:19081"),
		mgmtProbeURL: envOrDefault("SHOAL_SWITCH_MGMT_PROBE_URL", "http://10.60.2.1:19082"),
		artURL:       strings.TrimRight(artURL, "/"),
		flashDir:     envOrDefault("SHOAL_SWITCH_FLASH_DIR", "/var/lib/shoal-switch-lab/flash/shoal"),
	}
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func bindToDeviceControl(vrf string) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		if vrf == "" {
			return nil
		}
		var sockErr error
		err := c.Control(func(fd uintptr) {
			sockErr = unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, vrf)
		})
		if err != nil {
			return err
		}
		return sockErr
	}
}

func newVRFHTTPClient(vrf string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: bindToDeviceControl(vrf),
	}
	transport := &http.Transport{
		DialContext:       dialer.DialContext,
		DisableKeepAlives: true,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
}

func listenVRF(t *testing.T, vrf, addr string) net.Listener {
	t.Helper()
	lc := net.ListenConfig{
		Control: bindToDeviceControl(vrf),
	}
	ln, err := lc.Listen(context.Background(), "tcp4", addr)
	if err != nil {
		t.Fatalf("listen %s on vrf %q: %v", addr, vrf, err)
	}
	return ln
}

func httpGetBody(client *http.Client, rawURL string) (int, string, error) {
	resp, err := client.Get(rawURL)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, "", err
	}
	return resp.StatusCode, string(body), nil
}

func dirStats(t *testing.T, root string) (int, int64) {
	t.Helper()
	files := 0
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files++
		total += info.Size()
		return nil
	})
	if err != nil {
		t.Fatalf("walk flash dir %s: %v", root, err)
	}
	return files, total
}

func TestSwitchLabVRFDialIsolation(t *testing.T) {
	cfg := loadSwitchLabConfig(t)
	unbound := newVRFHTTPClient("", 2*time.Second)
	ctrlClient := newVRFHTTPClient(cfg.ctrlVRF, 2*time.Second)
	mgmtClient := newVRFHTTPClient(cfg.mgmtVRF, 2*time.Second)
	artClient := newVRFHTTPClient(cfg.artVRF, 2*time.Second)

	for _, target := range []string{
		cfg.ctrlProbeURL + "/healthz",
		cfg.mgmtProbeURL + "/healthz",
		cfg.artURL + "/test-image-8m.bin",
	} {
		if code, _, err := httpGetBody(unbound, target); err == nil {
			t.Fatalf("expected unbound dial to %s to fail, got status %d", target, code)
		}
	}

	code, body, err := httpGetBody(ctrlClient, cfg.ctrlProbeURL+"/healthz")
	if err != nil || code != http.StatusOK || !strings.Contains(body, cfg.ctrlVRF) {
		t.Fatalf("ctrl VRF probe failed: code=%d body=%q err=%v", code, body, err)
	}

	code, body, err = httpGetBody(mgmtClient, cfg.mgmtProbeURL+"/healthz")
	if err != nil || code != http.StatusOK || !strings.Contains(body, cfg.mgmtVRF) {
		t.Fatalf("mgmt VRF probe failed: code=%d body=%q err=%v", code, body, err)
	}

	crossTargets := []struct {
		name   string
		client *http.Client
		url    string
	}{
		{name: "mgmt-to-ctrl", client: mgmtClient, url: cfg.ctrlProbeURL + "/healthz"},
		{name: "mgmt-to-art", client: mgmtClient, url: cfg.artURL + "/test-image-8m.bin"},
		{name: "ctrl-to-mgmt", client: ctrlClient, url: cfg.mgmtProbeURL + "/healthz"},
		{name: "art-to-mgmt", client: artClient, url: cfg.mgmtProbeURL + "/healthz"},
	}
	for _, tc := range crossTargets {
		if code, _, err := httpGetBody(tc.client, tc.url); err == nil {
			t.Fatalf("expected cross-VRF dial %s (%s) to fail, got status %d", tc.name, tc.url, code)
		}
	}
}

func TestSwitchLabVRFListenIsolation(t *testing.T) {
	cfg := loadSwitchLabConfig(t)

	ctrlLn := listenVRF(t, cfg.ctrlVRF, "0.0.0.0:18188")
	mgmtLn := listenVRF(t, cfg.mgmtVRF, "0.0.0.0:18189")

	ctrlSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, cfg.ctrlVRF)
		}),
		ReadHeaderTimeout: 2 * time.Second,
	}
	mgmtSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, cfg.mgmtVRF)
		}),
		ReadHeaderTimeout: 2 * time.Second,
	}

	go func() { _ = ctrlSrv.Serve(ctrlLn) }()
	go func() { _ = mgmtSrv.Serve(mgmtLn) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = ctrlSrv.Shutdown(ctx)
		_ = mgmtSrv.Shutdown(ctx)
	}()

	ctrlClient := newVRFHTTPClient(cfg.ctrlVRF, 2*time.Second)
	mgmtClient := newVRFHTTPClient(cfg.mgmtVRF, 2*time.Second)

	code, body, err := httpGetBody(ctrlClient, fmt.Sprintf("http://%s:18188/", cfg.ctrlSWIP))
	if err != nil || code != http.StatusOK || body != cfg.ctrlVRF {
		t.Fatalf("expected ctrl listener response %q, got code=%d body=%q err=%v", cfg.ctrlVRF, code, body, err)
	}

	code, body, err = httpGetBody(mgmtClient, fmt.Sprintf("http://%s:18189/", cfg.mgmtSWIP))
	if err != nil || code != http.StatusOK || body != cfg.mgmtVRF {
		t.Fatalf("expected mgmt listener response %q, got code=%d body=%q err=%v", cfg.mgmtVRF, code, body, err)
	}

	if code, _, err := httpGetBody(mgmtClient, fmt.Sprintf("http://%s:18188/", cfg.ctrlSWIP)); err == nil {
		t.Fatalf("expected mgmt->ctrl listener access to fail, got status %d", code)
	}
	if code, _, err := httpGetBody(ctrlClient, fmt.Sprintf("http://%s:18189/", cfg.mgmtSWIP)); err == nil {
		t.Fatalf("expected ctrl->mgmt listener access to fail, got status %d", code)
	}
}

func TestSwitchLabRangePassthroughZeroFlashWrites(t *testing.T) {
	cfg := loadSwitchLabConfig(t)
	filesBefore, bytesBefore := dirStats(t, cfg.flashDir)

	artClient := newVRFHTTPClient(cfg.artVRF, 5*time.Second)
	target := cfg.artURL + "/oversize-flash-80m.raw"

	headReq, err := http.NewRequest(http.MethodHead, target, nil)
	if err != nil {
		t.Fatalf("build HEAD request: %v", err)
	}
	headResp, err := artClient.Do(headReq)
	if err != nil {
		t.Fatalf("HEAD %s: %v", target, err)
	}
	_ = headResp.Body.Close()

	if headResp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD status=%d, want 200", headResp.StatusCode)
	}
	if headResp.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("Accept-Ranges=%q, want bytes", headResp.Header.Get("Accept-Ranges"))
	}
	etag := headResp.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("expected non-empty ETag header")
	}
	const wantSize int64 = 80 * 1024 * 1024
	if headResp.ContentLength != wantSize {
		t.Fatalf("Content-Length=%d, want %d", headResp.ContentLength, wantSize)
	}

	ranges := []struct {
		header string
		wantCR string
		want   []byte
	}{
		{
			header: "bytes=0-31",
			wantCR: fmt.Sprintf("bytes 0-31/%d", wantSize),
			want:   []byte("SHOAL-SWITCH-OVERSIZE-HEAD-0000\n"),
		},
		{
			header: fmt.Sprintf("bytes=%d-%d", 40*1024*1024, 40*1024*1024+31),
			wantCR: fmt.Sprintf("bytes %d-%d/%d", 40*1024*1024, 40*1024*1024+31, wantSize),
			want:   []byte("SHOAL-SWITCH-OVERSIZE-MID--40MB\n"),
		},
		{
			header: fmt.Sprintf("bytes=%d-%d", wantSize-2048, wantSize-2048+31),
			wantCR: fmt.Sprintf("bytes %d-%d/%d", wantSize-2048, wantSize-2048+31, wantSize),
			want:   []byte("SHOAL-SWITCH-OVERSIZE-TAIL-80MB\n"),
		},
	}

	for _, tc := range ranges {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatalf("build GET request: %v", err)
		}
		req.Header.Set("Range", tc.header)
		resp, err := artClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s (%s): %v", target, tc.header, err)
		}
		got, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			t.Fatalf("read body (%s): %v", tc.header, readErr)
		}
		if resp.StatusCode != http.StatusPartialContent {
			t.Fatalf("range %s status=%d, want 206", tc.header, resp.StatusCode)
		}
		if resp.Header.Get("ETag") != etag {
			t.Fatalf("range %s ETag=%q, want %q", tc.header, resp.Header.Get("ETag"), etag)
		}
		if resp.Header.Get("Content-Range") != tc.wantCR {
			t.Fatalf("range %s Content-Range=%q, want %q", tc.header, resp.Header.Get("Content-Range"), tc.wantCR)
		}
		if !bytes.Equal(got, tc.want) {
			t.Fatalf("range %s payload=%q, want %q", tc.header, string(got), string(tc.want))
		}
	}

	filesAfter, bytesAfter := dirStats(t, cfg.flashDir)
	if filesAfter != filesBefore || bytesAfter != bytesBefore {
		t.Fatalf("expected zero flash writes: before=(%d files, %d bytes) after=(%d files, %d bytes)", filesBefore, bytesBefore, filesAfter, bytesAfter)
	}
}
