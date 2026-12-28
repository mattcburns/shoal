//go:build e2e_switch && linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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
	artSWIP      string
	ctrlProbeURL string
	mgmtProbeURL string
	artURL       string
	flashDir     string
	tmpfsDir     string
	shoalBin     string
	bmcURL       string
	bmcUser      string
	bmcPass      string
	systemID     string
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
		artSWIP:      envOrDefault("SHOAL_SWITCH_ART_SW_IP", "10.60.3.2"),
		ctrlProbeURL: envOrDefault("SHOAL_SWITCH_CTRL_PROBE_URL", "http://10.60.1.1:19081"),
		mgmtProbeURL: envOrDefault("SHOAL_SWITCH_MGMT_PROBE_URL", "http://10.60.2.1:19082"),
		artURL:       strings.TrimRight(artURL, "/"),
		flashDir:     envOrDefault("SHOAL_SWITCH_FLASH_DIR", "/var/lib/shoal-switch-lab/flash/shoal"),
		tmpfsDir:     envOrDefault("SHOAL_SWITCH_TMPFS_DIR", "/var/lib/shoal-switch-lab/run/shoal"),
		shoalBin:     strings.TrimSpace(os.Getenv("SHOAL_SWITCH_BIN")),
		bmcURL:       strings.TrimSpace(os.Getenv("SHOAL_SWITCH_BMC_URL")),
		bmcUser:      strings.TrimSpace(os.Getenv("SHOAL_SWITCH_BMC_USER")),
		bmcPass:      os.Getenv("SHOAL_SWITCH_BMC_PASS"),
		systemID:     envOrDefault("SHOAL_SWITCH_SYSTEM_ID", "shoal-uefi-1"),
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

func postJSONSwitch(t *testing.T, client *http.Client, url string, payload any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("build POST %s: %v", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read POST %s: %v", url, err)
	}
	return resp.StatusCode, body
}

func rangeGetSwitch(t *testing.T, client *http.Client, url, rng string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build GET %s: %v", url, err)
	}
	req.Header.Set("Range", rng)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s (%s): %v", url, rng, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET %s: %v", url, err)
	}
	return resp.StatusCode, body
}

func parseLayoutLBA(summary, wantPath string) (int64, bool) {
	for line := range strings.SplitSeq(summary, "\n") {
		if !strings.HasPrefix(line, "LBA ") || !strings.HasSuffix(strings.TrimSpace(line), wantPath) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		lba, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return 0, false
		}
		return lba * 2048, true
	}
	return 0, false
}

func TestSwitchLabShoalServeSplitVRFAndPassthrough(t *testing.T) {
	cfg := loadSwitchLabConfig(t)
	if cfg.shoalBin == "" {
		t.Skip("SHOAL_SWITCH_BIN not set; build cmd/shoal and pass SHOAL_SWITCH_BIN to run live daemon test")
	}

	dataDir, err := os.MkdirTemp(cfg.flashDir, "shoal-e2e-data-")
	if err != nil {
		t.Fatalf("mkdir flash data dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(dataDir) }()

	ephDir, err := os.MkdirTemp(cfg.tmpfsDir, "shoal-e2e-run-")
	if err != nil {
		t.Fatalf("mkdir tmpfs dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(ephDir) }()

	var logBuf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := exec.CommandContext(ctx, cfg.shoalBin, "serve")
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	cmd.Env = append(os.Environ(),
		"SHOAL_DATA_DIR="+dataDir,
		"SHOAL_EPHEMERAL_DIR="+ephDir,
		"SHOAL_STORAGE_PROFILE=switch",
		"SHOAL_PASSTHROUGH_BUFFER_MB=2",
		"SHOAL_HTTP_ADDR=:18090",
		"SHOAL_HTTP_VRF="+cfg.ctrlVRF,
		"SHOAL_ISO_HTTP_ADDR=:18091",
		"SHOAL_ISO_HTTP_VRF="+cfg.mgmtVRF,
		"SHOAL_ISO_BASE_URL="+fmt.Sprintf("http://%s:18091/iso", cfg.mgmtSWIP),
		"SHOAL_BMC_VRF="+cfg.mgmtVRF,
		"SHOAL_ARTIFACT_VRF="+cfg.artVRF,
		"SHOAL_BMC_USERNAME="+cfg.bmcUser,
		"SHOAL_BMC_PASSWORD="+cfg.bmcPass,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start shoal serve: %v", err)
	}
	defer func() {
		cancel()
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
	}()

	ctrlClient := newVRFHTTPClient(cfg.ctrlVRF, 5*time.Second)
	mgmtClient := newVRFHTTPClient(cfg.mgmtVRF, 5*time.Second)

	apiBase := fmt.Sprintf("http://%s:18090", cfg.ctrlSWIP)
	isoBase := fmt.Sprintf("http://%s:18091", cfg.mgmtSWIP)

	ready := false
	for range 50 {
		if code, _, err := httpGetBody(ctrlClient, apiBase+"/healthz"); err == nil && code == http.StatusOK {
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("shoal serve failed to become ready; logs:\n%s", logBuf.String())
	}

	code, body, err := httpGetBody(ctrlClient, apiBase+"/v1/guide?sections=runtime")
	if err != nil || code != http.StatusOK {
		t.Fatalf("ctrl /v1/guide failed: code=%d err=%v body=%s", code, err, body)
	}
	var guide struct {
		Runtime struct {
			StorageProfile   string `json:"storage_profile"`
			TelemetryStore   string `json:"telemetry_store"`
			SplitISOListener bool   `json:"split_iso_listener"`
			HTTPVRF          string `json:"http_vrf"`
			ISOHTTPVRF       string `json:"iso_http_vrf"`
			BMCVRF           string `json:"bmc_vrf"`
			ArtifactVRF      string `json:"artifact_vrf"`
		} `json:"runtime"`
	}
	if err := json.Unmarshal([]byte(body), &guide); err != nil {
		t.Fatalf("decode guide: %v", err)
	}
	rt := guide.Runtime
	if rt.StorageProfile != "switch" || rt.TelemetryStore != "sqlite" || !rt.SplitISOListener ||
		rt.HTTPVRF != cfg.ctrlVRF || rt.ISOHTTPVRF != cfg.mgmtVRF || rt.BMCVRF != cfg.mgmtVRF || rt.ArtifactVRF != cfg.artVRF {
		t.Fatalf("unexpected switch runtime guide: %+v", rt)
	}

	if code, _, err := httpGetBody(ctrlClient, apiBase+"/iso/"); err != nil || code != http.StatusNotFound {
		t.Fatalf("expected /iso/ hidden on northbound listener, got code=%d err=%v", code, err)
	}
	if code, _, err := httpGetBody(mgmtClient, isoBase+"/iso/"); err != nil || code != http.StatusOK {
		t.Fatalf("expected /iso/ served on mgmt listener, got code=%d err=%v", code, err)
	}
	if code, _, err := httpGetBody(mgmtClient, isoBase+"/v1/guide"); err != nil || code != http.StatusNotFound {
		t.Fatalf("expected /v1/guide hidden on mgmt iso listener, got code=%d err=%v", code, err)
	}
	if code, _, err := httpGetBody(mgmtClient, apiBase+"/healthz"); err == nil {
		t.Fatalf("expected mgmt->ctrl API dial blocked, got status %d", code)
	}
	if code, _, err := httpGetBody(ctrlClient, isoBase+"/iso/"); err == nil {
		t.Fatalf("expected ctrl->mgmt ISO dial blocked, got status %d", code)
	}

	code, raw := postJSONSwitch(t, ctrlClient, apiBase+"/v1/agent/blobs/fetch", map[string]any{
		"source": "sparse-64m-test.raw.gz",
	})
	if code != http.StatusForbidden {
		t.Fatalf("expected local fetch rejected with 403 under switch profile, got %d: %s", code, string(raw))
	}

	bmcTarget := cfg.bmcURL
	if bmcTarget == "" {
		bmcTarget = cfg.mgmtProbeURL
	}
	code, raw = postJSONSwitch(t, ctrlClient, apiBase+"/v1/agent/jobs", map[string]any{
		"device_id":        "switch-lab-node",
		"system_id":        cfg.systemID,
		"bmc_endpoint":     bmcTarget,
		"intent":           "Switch VRF pass-through VirtualISO E2E",
		"allow_disruptive": true,
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("job start failed: code=%d body=%s", code, string(raw))
	}
	var startResp struct {
		Job struct {
			ID string `json:"job_id"`
		} `json:"job"`
	}
	if err := json.Unmarshal(raw, &startResp); err != nil || startResp.Job.ID == "" {
		t.Fatalf("decode job start: err=%v body=%s", err, string(raw))
	}
	jobID := startResp.Job.ID
	defer func() {
		postJSONSwitch(t, ctrlClient, apiBase+"/v1/agent/jobs/"+jobID+"/cancel", map[string]any{
			"reason": "switch lab e2e cleanup",
		})
	}()

	code, raw = postJSONSwitch(t, ctrlClient, apiBase+"/v1/agent/blobs/fetch", map[string]any{
		"job_id":      jobID,
		"source":      cfg.artURL + "/oversize-flash-80m.raw",
		"passthrough": true,
	})
	if code != http.StatusOK {
		t.Fatalf("pass-through blob fetch failed: code=%d body=%s", code, string(raw))
	}
	var fetchResp struct {
		Blob struct {
			ID          string `json:"blob_id"`
			SizeBytes   int64  `json:"size_bytes"`
			Passthrough bool   `json:"passthrough"`
			ETag        string `json:"etag"`
		} `json:"blob"`
	}
	if err := json.Unmarshal(raw, &fetchResp); err != nil {
		t.Fatalf("decode fetch response: %v", err)
	}
	if !fetchResp.Blob.Passthrough || fetchResp.Blob.SizeBytes != 80*1024*1024 || fetchResp.Blob.ETag == "" {
		t.Fatalf("unexpected pass-through blob meta: %+v", fetchResp.Blob)
	}

	code, raw = postJSONSwitch(t, ctrlClient, apiBase+"/v1/agent/jobs/"+jobID+"/media/compose-iso", map[string]any{
		"base": "empty",
		"overlays": []map[string]any{
			{"iso_path": "images/oversize.raw", "blob_id": fetchResp.Blob.ID},
		},
		"volume_label": "SWITCH_PT",
	})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("compose-iso failed: code=%d body=%s", code, string(raw))
	}
	var compResp struct {
		Mount struct {
			BMCURL string `json:"bmc_url"`
		} `json:"mount"`
		LayoutSummary string `json:"layout_summary"`
	}
	if err := json.Unmarshal(raw, &compResp); err != nil {
		t.Fatalf("decode compose response: %v", err)
	}
	baseOff, ok := parseLayoutLBA(compResp.LayoutSummary, "/images/oversize.raw")
	if !ok {
		t.Fatalf("could not locate /images/oversize.raw LBA in layout:\n%s", compResp.LayoutSummary)
	}

	status, pvd := rangeGetSwitch(t, mgmtClient, compResp.Mount.BMCURL, "bytes=32769-32773")
	if status != http.StatusPartialContent || string(pvd) != "CD001" {
		t.Fatalf("VirtualISO PVD check failed: status=%d got=%q", status, string(pvd))
	}
	checks := []struct {
		off  int64
		want string
	}{
		{0, "SHOAL-SWITCH-OVERSIZE-HEAD-0000\n"},
		{40 * 1024 * 1024, "SHOAL-SWITCH-OVERSIZE-MID--40MB\n"},
		{80*1024*1024 - 2048, "SHOAL-SWITCH-OVERSIZE-TAIL-80MB\n"},
	}
	for _, tc := range checks {
		start := baseOff + tc.off
		end := start + int64(len(tc.want)) - 1
		st, got := rangeGetSwitch(t, mgmtClient, compResp.Mount.BMCURL, fmt.Sprintf("bytes=%d-%d", start, end))
		if st != http.StatusPartialContent || string(got) != tc.want {
			t.Fatalf("VirtualISO overlay range offset=%d failed: status=%d got=%q want=%q", tc.off, st, string(got), tc.want)
		}
	}

	if _, err := os.Stat(filepath.Join(dataDir, "blobs")); !os.IsNotExist(err) {
		t.Fatalf("expected no blobs/ directory on flash under switch profile, stat err=%v", err)
	}
	_, dataBytes := dirStats(t, dataDir)
	if dataBytes > 1<<20 {
		t.Fatalf("expected <1 MiB metadata on flash under switch profile, got %d bytes", dataBytes)
	}

	if cfg.bmcURL != "" {
		code, body, err := httpGetBody(ctrlClient, apiBase+"/v1/agent/jobs/"+jobID+"/redfish/map")
		if err != nil || code != http.StatusOK {
			t.Fatalf("live Redfish map over BMC VRF %q failed: code=%d err=%v body=%s", cfg.mgmtVRF, code, err, body)
		}
	}

	payload := bytes.Repeat([]byte("M"), 5*1024*1024)
	var etag atomic.Value
	etag.Store(`"mutable-v1"`)
	upLn := listenVRF(t, cfg.artVRF, cfg.artSWIP+":19085")
	upSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cur, _ := etag.Load().(string)
			w.Header().Set("ETag", cur)
			w.Header().Set("Accept-Ranges", "bytes")
			http.ServeContent(w, r, "drift.bin", time.Unix(1700000000, 0).UTC(), bytes.NewReader(payload))
		}),
		ReadHeaderTimeout: 2 * time.Second,
	}
	go func() { _ = upSrv.Serve(upLn) }()
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = upSrv.Shutdown(shutCtx)
	}()

	code, raw = postJSONSwitch(t, ctrlClient, apiBase+"/v1/agent/blobs/fetch", map[string]any{
		"job_id":      jobID,
		"source":      fmt.Sprintf("http://%s:19085/drift.bin", cfg.artSWIP),
		"passthrough": true,
	})
	if code != http.StatusOK {
		t.Fatalf("mutable pass-through fetch failed: code=%d body=%s", code, string(raw))
	}
	var driftFetch struct {
		Blob struct {
			ID string `json:"blob_id"`
		} `json:"blob"`
	}
	if err := json.Unmarshal(raw, &driftFetch); err != nil {
		t.Fatalf("decode drift fetch: %v", err)
	}
	code, raw = postJSONSwitch(t, ctrlClient, apiBase+"/v1/agent/jobs/"+jobID+"/media/compose-iso", map[string]any{
		"base": "empty",
		"overlays": []map[string]any{
			{"iso_path": "images/drift.bin", "blob_id": driftFetch.Blob.ID},
		},
		"volume_label": "DRIFT_PT",
	})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("compose drift iso failed: code=%d body=%s", code, string(raw))
	}
	var driftComp struct {
		Mount struct {
			BMCURL string `json:"bmc_url"`
		} `json:"mount"`
		LayoutSummary string `json:"layout_summary"`
	}
	if err := json.Unmarshal(raw, &driftComp); err != nil {
		t.Fatalf("decode drift compose: %v", err)
	}
	driftOff, ok := parseLayoutLBA(driftComp.LayoutSummary, "/images/drift.bin")
	if !ok {
		t.Fatalf("missing /images/drift.bin LBA in layout:\n%s", driftComp.LayoutSummary)
	}
	if st, got := rangeGetSwitch(t, mgmtClient, driftComp.Mount.BMCURL, fmt.Sprintf("bytes=%d-%d", driftOff, driftOff+15)); st != http.StatusPartialContent || !bytes.Equal(got, payload[:16]) {
		t.Fatalf("initial drift read failed: status=%d got=%q", st, string(got))
	}
	etag.Store(`"mutable-v2"`)
	req, err := http.NewRequest(http.MethodGet, driftComp.Mount.BMCURL, nil)
	if err != nil {
		t.Fatalf("build drift GET: %v", err)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", driftOff+3*1024*1024, driftOff+3*1024*1024+15))
	resp, err := mgmtClient.Do(req)
	if err == nil {
		got, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr == nil && resp.StatusCode == http.StatusPartialContent && len(got) == 16 {
			t.Fatalf("expected ETag drift to fail loudly, got 206 with 16 bytes")
		}
	}
}
