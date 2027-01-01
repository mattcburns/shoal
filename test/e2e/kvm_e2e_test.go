//go:build e2e

// SPDX-License-Identifier: AGPL-3.0-or-later

package e2e_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type e2eConfig struct {
	bmcURL              string
	bmcUser             string
	bmcPass             string
	systemID            string
	serialTarget        string
	secbootSystemID     string
	secbootSerialTarget string
	liveImageDir        string
	shoalBin            string
	artifactDir         string
}

func loadE2EConfig(t *testing.T) e2eConfig {
	t.Helper()
	bmcURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SHOAL_E2E_BMC_URL")), "/")
	if bmcURL == "" {
		t.Skip("SHOAL_E2E_BMC_URL not set")
	}
	liveDir := strings.TrimSpace(os.Getenv("SHOAL_E2E_LIVE_IMAGE_DIR"))
	if liveDir == "" {
		t.Fatal("SHOAL_E2E_LIVE_IMAGE_DIR is required when SHOAL_E2E_BMC_URL is set")
	}
	serialTarget := strings.TrimSpace(os.Getenv("SHOAL_E2E_SERIAL_TARGET"))
	if serialTarget == "" {
		t.Fatal("SHOAL_E2E_SERIAL_TARGET is required when SHOAL_E2E_BMC_URL is set")
	}
	bin := strings.TrimSpace(os.Getenv("SHOAL_E2E_BIN"))
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "shoal")
		cmd := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../cmd/shoal")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build shoal: %v\n%s", err, string(out))
		}
	}
	return e2eConfig{
		bmcURL:              bmcURL,
		bmcUser:             os.Getenv("SHOAL_E2E_BMC_USER"),
		bmcPass:             os.Getenv("SHOAL_E2E_BMC_PASS"),
		systemID:            strings.TrimSpace(os.Getenv("SHOAL_E2E_SYSTEM_ID")),
		serialTarget:        serialTarget,
		secbootSystemID:     strings.TrimSpace(os.Getenv("SHOAL_E2E_SECBOOT_SYSTEM_ID")),
		secbootSerialTarget: strings.TrimSpace(os.Getenv("SHOAL_E2E_SECBOOT_SERIAL_TARGET")),
		liveImageDir:        liveDir,
		shoalBin:            bin,
		artifactDir:         strings.TrimSpace(os.Getenv("SHOAL_E2E_ARTIFACT_DIR")),
	}
}

type shoalProc struct {
	addr    string
	apiURL  string
	token   string
	dataDir string
	logFile *os.File
	cmd     *exec.Cmd
	cancel  context.CancelFunc
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func startShoalDaemon(t *testing.T, cfg e2eConfig, dataDir, addr, token string) *shoalProc {
	t.Helper()
	if addr == "" {
		addr = freeLoopbackAddr(t)
	}
	logPath := filepath.Join(dataDir, "shoal-serve.log")
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open daemon log: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, cfg.shoalBin, "serve", "-addr", addr)
	cmd.Stdout = lf
	cmd.Stderr = lf
	cmd.Env = append(os.Environ(),
		"SHOAL_DATA_DIR="+dataDir,
		"SHOAL_API_TOKEN="+token,
		"SHOAL_ISO_BASE_URL=http://"+addr+"/iso",
		"SHOAL_LIVE_IMAGE_DIR="+cfg.liveImageDir,
		"SHOAL_SERIAL_TRANSPORT=tcp_sol",
		"SHOAL_REDFISH_INSECURE=true",
		"SHOAL_MCP_ENABLED=true",
		"SHOAL_LOG_LEVEL=debug",
	)
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		cancel()
		t.Fatalf("start shoal serve: %v", err)
	}
	p := &shoalProc{
		addr:    addr,
		apiURL:  "http://" + addr,
		token:   token,
		dataDir: dataDir,
		logFile: lf,
		cmd:     cmd,
		cancel:  cancel,
	}
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, p.apiURL+"/readyz", http.NoBody)
		resp, rerr := client.Do(req)
		if rerr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return p
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	p.stop()
	t.Fatalf("shoal serve did not become ready at %s", p.apiURL)
	return nil
}

func (p *shoalProc) stop() {
	if p == nil {
		return
	}
	if p.cancel != nil {
		p.cancel()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Wait()
	}
	if p.logFile != nil {
		_ = p.logFile.Close()
	}
}

func (p *shoalProc) killHard() {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
	if p.logFile != nil {
		_ = p.logFile.Close()
	}
}

func dumpJobTraces(t *testing.T, apiURL, token, dstDir string) {
	t.Helper()
	if dstDir == "" || apiURL == "" {
		return
	}
	client := &http.Client{Timeout: 5 * time.Second}
	get := func(url string) ([]byte, int) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
		if err != nil {
			return nil, 0
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, 0
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return raw, resp.StatusCode
	}
	rawList, code := get(strings.TrimRight(apiURL, "/") + "/v1/agent/jobs?limit=50")
	if code != http.StatusOK {
		return
	}
	var listResp struct {
		Jobs []struct {
			ID string `json:"job_id"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(rawList, &listResp); err != nil {
		return
	}
	traceDir := filepath.Join(dstDir, "traces")
	if err := os.MkdirAll(traceDir, 0o750); err != nil {
		t.Logf("mkdir traces %s: %v", traceDir, err)
		return
	}
	for _, j := range listResp.Jobs {
		if j.ID == "" {
			continue
		}
		rawTrace, tcode := get(strings.TrimRight(apiURL, "/") + "/v1/agent/jobs/" + j.ID + "/trace")
		if tcode == http.StatusOK {
			_ = os.WriteFile(filepath.Join(traceDir, j.ID+".json"), rawTrace, 0o600)
		}
	}
}

func copyArtifacts(t *testing.T, dataDir, dstDir string) {
	t.Helper()
	if dstDir == "" {
		return
	}
	if err := os.MkdirAll(dstDir, 0o750); err != nil {
		t.Logf("mkdir artifacts %s: %v", dstDir, err)
		return
	}
	_ = filepath.WalkDir(dataDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dataDir, p)
		if rerr != nil {
			t.Logf("rel %s: %v", p, rerr)
			return rerr
		}
		target := filepath.Join(dstDir, rel)
		if mkErr := os.MkdirAll(filepath.Dir(target), 0o750); mkErr != nil {
			t.Logf("mkdir %s: %v", filepath.Dir(target), mkErr)
			return mkErr
		}
		data, rdErr := os.ReadFile(p)
		if rdErr == nil {
			_ = os.WriteFile(target, data, 0o600)
		}
		return nil
	})
}

func runShoalCtx(ctx context.Context, cfg e2eConfig, args ...string) (code int, stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, cfg.shoalBin, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), outBuf.String(), errBuf.String(), nil
		}
		return -1, outBuf.String(), errBuf.String(), err
	}
	return 0, outBuf.String(), errBuf.String(), nil
}

func runShoal(t *testing.T, cfg e2eConfig, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	code, out, errOut, err := runShoalCtx(t.Context(), cfg, args...)
	if err != nil {
		t.Fatalf("exec shoal %v: %v", args, err)
	}
	return code, out, errOut
}

func postMCPTool(t *testing.T, p *shoalProc, name string, args map[string]any) (text string, isErr bool) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 6 * time.Minute}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, p.apiURL+"/mcp", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp %s: %v", name, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp %s status=%d body=%s", name, resp.StatusCode, string(raw))
	}
	var rpc struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &rpc); err != nil {
		t.Fatalf("decode MCP %s: %v\n%s", name, err, string(raw))
	}
	if rpc.Error != nil {
		t.Fatalf("MCP %s rpc error: %+v", name, rpc.Error)
	}
	if len(rpc.Result.Content) == 0 {
		t.Fatalf("MCP %s empty content", name)
	}
	return rpc.Result.Content[0].Text, rpc.Result.IsError
}

func buildMiniGPTGzip(t *testing.T) []byte {
	t.Helper()
	const (
		sectorSize   = 512
		totalSectors = 4096
	)
	img := make([]byte, totalSectors*sectorSize)

	mbrPart := img[446:462]
	mbrPart[4] = 0xEE
	binary.LittleEndian.PutUint32(mbrPart[8:12], 1)
	binary.LittleEndian.PutUint32(mbrPart[12:16], totalSectors-1)
	img[510] = 0x55
	img[511] = 0xAA

	gpt := img[sectorSize : 2*sectorSize]
	copy(gpt[0:8], "EFI PART")
	binary.LittleEndian.PutUint32(gpt[8:12], 0x00010000)
	binary.LittleEndian.PutUint32(gpt[12:16], 92)
	binary.LittleEndian.PutUint64(gpt[24:32], 1)
	binary.LittleEndian.PutUint64(gpt[32:40], totalSectors-1)
	binary.LittleEndian.PutUint64(gpt[40:48], 34)
	binary.LittleEndian.PutUint64(gpt[48:56], totalSectors-34)
	binary.LittleEndian.PutUint64(gpt[72:80], 2)
	binary.LittleEndian.PutUint32(gpt[80:84], 128)
	binary.LittleEndian.PutUint32(gpt[84:88], 128)
	entCRC := crc32.ChecksumIEEE(img[2*sectorSize : 34*sectorSize])
	binary.LittleEndian.PutUint32(gpt[88:92], entCRC)
	hdrCRC := crc32.ChecksumIEEE(gpt[0:92])
	binary.LittleEndian.PutUint32(gpt[16:20], hdrCRC)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(img); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func checkVirtualMediaInserted(t *testing.T, cfg e2eConfig) bool {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	getJSON := func(path string) map[string]any {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, cfg.bmcURL+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.bmcUser != "" {
			req.SetBasicAuth(cfg.bmcUser, cfg.bmcPass)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		var doc map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return doc
	}
	managers := getJSON("/redfish/v1/Managers")
	members, _ := managers["Members"].([]any)
	for _, m := range members {
		mMap, _ := m.(map[string]any)
		mURI, _ := mMap["@odata.id"].(string)
		if mURI == "" {
			continue
		}
		mgrDoc := getJSON(mURI)
		vmLink, _ := mgrDoc["VirtualMedia"].(map[string]any)
		vmCollURI, _ := vmLink["@odata.id"].(string)
		if vmCollURI == "" {
			continue
		}
		vmColl := getJSON(vmCollURI)
		vmMembers, _ := vmColl["Members"].([]any)
		for _, v := range vmMembers {
			vMap, _ := v.(map[string]any)
			vURI, _ := vMap["@odata.id"].(string)
			if vURI == "" {
				continue
			}
			vmDoc := getJSON(vURI)
			if ins, _ := vmDoc["Inserted"].(bool); ins {
				return true
			}
		}
	}
	return false
}

func TestKVMVirtualBMCE2E(t *testing.T) {
	cfg := loadE2EConfig(t)
	dataDir := t.TempDir()
	token := "e2e-" + randomHex(12)
	daemon := startShoalDaemon(t, cfg, dataDir, "", token)
	defer func() {
		if t.Failed() {
			dumpJobTraces(t, daemon.apiURL, daemon.token, cfg.artifactDir)
		}
		daemon.stop()
		copyArtifacts(t, dataDir, cfg.artifactDir)
	}()

	const devID = "shoal-e2e-uefi"
	t.Run("scenario1_cli_inspect_hardware", func(t *testing.T) {
		code, out, errOut := runShoal(t, cfg, "guide", "-api", daemon.apiURL, "-token", daemon.token, "-json")
		if code != 0 {
			t.Fatalf("guide failed code=%d err=%s", code, errOut)
		}
		var guide struct {
			Mode    string `json:"mode"`
			Runtime struct {
				MCPEnabled          bool `json:"mcp_enabled"`
				LiveImageConfigured bool `json:"live_image_configured"`
			} `json:"runtime"`
		}
		if err := json.Unmarshal([]byte(out), &guide); err != nil {
			t.Fatalf("decode guide: %v\n%s", err, out)
		}
		if guide.Mode != "online" || !guide.Runtime.MCPEnabled || !guide.Runtime.LiveImageConfigured {
			t.Fatalf("unexpected guide runtime: %+v", guide)
		}

		code, out, errOut = runShoal(t, cfg, "device", "upsert", "-api", daemon.apiURL, "-token", daemon.token,
			"-name", devID, "-serial", "E2ESN001", "-vendor", "QEMU", "-model", "Standard PC", "-bmc-ip", "127.0.0.1")
		if code != 0 {
			t.Fatalf("device upsert failed code=%d err=%s out=%s", code, errOut, out)
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(out), &created); err != nil || created.ID == "" {
			t.Fatalf("decode device upsert: err=%v out=%s", err, out)
		}
		code, _, errOut = runShoal(t, cfg, "device", "credentials-put", "-api", daemon.apiURL, "-token", daemon.token,
			"-id", created.ID, "-username", cfg.bmcUser, "-password", cfg.bmcPass, "-bmc-ip", "127.0.0.1")
		if code != 0 {
			t.Fatalf("credentials-put failed code=%d err=%s", code, errOut)
		}

		startArgs := []string{"job", "start", "-api", daemon.apiURL, "-token", daemon.token,
			"-device", devID, "-bmc-url", cfg.bmcURL}
		if cfg.systemID != "" {
			startArgs = append(startArgs, "-system-id", cfg.systemID)
		}
		code, out, errOut = runShoal(t, cfg, startArgs...)
		if code != 0 {
			t.Fatalf("inspect job start failed code=%d err=%s out=%s", code, errOut, out)
		}
		var started struct {
			Job struct {
				ID string `json:"job_id"`
			} `json:"job"`
		}
		if err := json.Unmarshal([]byte(out), &started); err != nil || started.Job.ID == "" {
			t.Fatalf("decode inspect job start: err=%v out=%s", err, out)
		}
		code, _, errOut = runShoal(t, cfg, "redfish", "map", "-api", daemon.apiURL, "-token", daemon.token, "-job", started.Job.ID)
		if code != 0 {
			t.Fatalf("inspect redfish map failed code=%d err=%s", code, errOut)
		}
		code, out, errOut = runShoal(t, cfg, "verify", "bmc-hygiene", "-api", daemon.apiURL, "-token", daemon.token, "-job", started.Job.ID)
		if code != 0 {
			t.Fatalf("inspect bmc-hygiene failed code=%d err=%s out=%s", code, errOut, out)
		}
		code, out, errOut = runShoal(t, cfg, "job", "complete", "-api", daemon.apiURL, "-token", daemon.token, "-job", started.Job.ID, "-summary", "inspect-hardware")
		if code != 0 || !strings.Contains(out, `"completed"`) {
			t.Fatalf("inspect complete failed code=%d err=%s out=%s", code, errOut, out)
		}
	})

	t.Run("scenario2_uefi_boot_ro_and_hygiene_gates", func(t *testing.T) {
		args := []string{"job", "start", "-api", daemon.apiURL, "-token", daemon.token,
			"-device", devID, "-bmc-url", cfg.bmcURL, "-serial-target", cfg.serialTarget,
			"-intent", "e2e ro live boot", "-allow-disruptive"}
		if cfg.systemID != "" {
			args = append(args, "-system-id", cfg.systemID)
		}
		code, out, errOut := runShoal(t, cfg, args...)
		if code != 3 || !strings.Contains(errOut, "policy_blocked") {
			t.Fatalf("expected exit 3 policy_blocked without maintenance_mode, got code=%d err=%s out=%s", code, errOut, out)
		}
		code, out, errOut = runShoal(t, cfg, "device", "set-state", "-api", daemon.apiURL, "-token", daemon.token,
			"-id", "E2ESN001", "-maintenance", "true", "-maintenance-reason", "tier2 e2e")
		if code != 0 {
			t.Fatalf("device set-state maintenance failed code=%d err=%s out=%s", code, errOut, out)
		}
		code, out, errOut = runShoal(t, cfg, args...)
		if code != 0 {
			t.Fatalf("job start failed code=%d err=%s out=%s", code, errOut, out)
		}
		var started struct {
			Job struct {
				ID string `json:"job_id"`
			} `json:"job"`
		}
		if err := json.Unmarshal([]byte(out), &started); err != nil || started.Job.ID == "" {
			t.Fatalf("decode job start: err=%v out=%s", err, out)
		}
		jobID := started.Job.ID
		t.Cleanup(func() {
			if t.Failed() {
				cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_, _, _, _ = runShoalCtx(cctx, cfg, "job", "cancel", "-api", daemon.apiURL, "-token", daemon.token, "-job", jobID, "-reason", "e2e cleanup")
			}
		})

		code, out, errOut = runShoal(t, cfg, "guest", "boot-live", "-api", daemon.apiURL, "-token", daemon.token,
			"-job", jobID, "-serial-target", cfg.serialTarget, "-timeout", "4m")
		if code != 0 {
			t.Fatalf("guest boot-live failed code=%d err=%s out=%s", code, errOut, out)
		}

		code, evOut, errOut := runShoal(t, cfg, "events", "since", "-api", daemon.apiURL, "-token", daemon.token, "-job", jobID)
		if code != 0 || !strings.Contains(evOut, "media.first_byte_read") || !strings.Contains(evOut, "guest.ready") {
			t.Fatalf("expected media.first_byte_read & guest.ready events, code=%d err=%s out=%s", code, errOut, evOut)
		}

		var lsblkOut string
		if code, lsblkOut, errOut = runShoal(t, cfg, "guest", "exec", "-api", daemon.apiURL, "-token", daemon.token,
			"-job", jobID, "--", "lsblk", "-J"); code != 0 {
			t.Fatalf("guest exec lsblk failed code=%d err=%s", code, errOut)
		}
		var lsblkResp struct {
			Response struct {
				Stdout string `json:"stdout"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(lsblkOut), &lsblkResp); err != nil || !strings.Contains(lsblkResp.Response.Stdout, `"ro": true`) {
			t.Fatalf("expected ro: true in lsblk output, err=%v out=%s", err, lsblkOut)
		}
		if code, _, errOut = runShoal(t, cfg, "guest", "exec", "-api", daemon.apiURL, "-token", daemon.token,
			"-job", jobID, "--", "lspci", "-nn"); code != 0 {
			t.Fatalf("guest exec lspci failed code=%d err=%s", code, errOut)
		}
		if code, _, errOut = runShoal(t, cfg, "guest", "exec", "-api", daemon.apiURL, "-token", daemon.token,
			"-job", jobID, "--", "wipefs", "-a", "/dev/vda"); code != 3 || !strings.Contains(errOut, "policy_blocked") {
			t.Fatalf("expected exit 3 policy_blocked on wipefs without allow-destructive, got code=%d err=%s", code, errOut)
		}
		if code, _, _ = runShoal(t, cfg, "job", "complete", "-api", daemon.apiURL, "-token", daemon.token,
			"-job", jobID, "-summary", "premature"); code == 0 {
			t.Fatal("expected job complete blocked before verify bmc-hygiene")
		}
		if code, _, errOut = runShoal(t, cfg, "media", "eject", "-api", daemon.apiURL, "-token", daemon.token, "-job", jobID); code != 0 {
			t.Fatalf("media eject failed code=%d err=%s", code, errOut)
		}
		if code, _, errOut = runShoal(t, cfg, "verify", "bmc-hygiene", "-api", daemon.apiURL, "-token", daemon.token, "-job", jobID); code != 0 {
			t.Fatalf("verify bmc-hygiene failed code=%d err=%s", code, errOut)
		}
		if code, out, errOut = runShoal(t, cfg, "job", "complete", "-api", daemon.apiURL, "-token", daemon.token,
			"-job", jobID, "-summary", "ro e2e verified"); code != 0 || !strings.Contains(out, `"receipt"`) {
			t.Fatalf("job complete failed code=%d err=%s out=%s", code, errOut, out)
		}
	})

	t.Run("scenario3_mcp_destructive_stream_and_verify", func(t *testing.T) {
		mcpInput := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
			`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"shoal://guide"}}`,
		}, "\n") + "\n"
		cmd := exec.CommandContext(t.Context(), cfg.shoalBin, "mcp", "-api", daemon.apiURL, "-token", daemon.token)
		cmd.Stdin = strings.NewReader(mcpInput)
		var mcpOut, mcpErr bytes.Buffer
		cmd.Stdout = &mcpOut
		cmd.Stderr = &mcpErr
		if err := cmd.Run(); err != nil || !strings.Contains(mcpOut.String(), "# Shoal Agent Guide") {
			t.Fatalf("shoal mcp bridge failed err=%v stderr=%s stdout=%s", err, mcpErr.String(), mcpOut.String())
		}

		startArgs := map[string]any{
			"device_id":         devID,
			"bmc_endpoint":      cfg.bmcURL,
			"serial_target":     cfg.serialTarget,
			"intent":            "e2e mcp stream image",
			"allow_disruptive":  true,
			"allow_destructive": true,
		}
		if cfg.systemID != "" {
			startArgs["system_id"] = cfg.systemID
		}
		txt, isErr := postMCPTool(t, daemon, "job_start", startArgs)
		if isErr {
			t.Fatalf("MCP job_start failed: %s", txt)
		}
		var started struct {
			Job struct {
				ID string `json:"job_id"`
			} `json:"job"`
		}
		if err := json.Unmarshal([]byte(txt), &started); err != nil || started.Job.ID == "" {
			t.Fatalf("decode MCP job_start: err=%v txt=%s", err, txt)
		}
		jobID := started.Job.ID
		t.Cleanup(func() {
			if t.Failed() {
				cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_, _, _, _ = runShoalCtx(cctx, cfg, "job", "cancel", "-api", daemon.apiURL, "-token", daemon.token, "-job", jobID, "-reason", "e2e cleanup")
			}
		})

		gzData := buildMiniGPTGzip(t)
		txt, isErr = postMCPTool(t, daemon, "blob_stage", map[string]any{
			"action":         "put",
			"job_id":         jobID,
			"filename":       "mini-gpt.raw.gz",
			"content_base64": base64.StdEncoding.EncodeToString(gzData),
		})
		if isErr {
			t.Fatalf("MCP blob_stage put failed: %s", txt)
		}
		var putOut struct {
			Blob struct {
				ID string `json:"blob_id"`
			} `json:"blob"`
		}
		if err := json.Unmarshal([]byte(txt), &putOut); err != nil || putOut.Blob.ID == "" {
			t.Fatalf("decode MCP blob_stage put: err=%v txt=%s", err, txt)
		}

		if txt, isErr = postMCPTool(t, daemon, "guest_boot_live", map[string]any{
			"job_id":        jobID,
			"serial_target": cfg.serialTarget,
			"timeout":       "4m",
			"overlays": []map[string]any{
				{"iso_path": "images/mini-gpt.raw.gz", "blob_id": putOut.Blob.ID},
			},
		}); isErr {
			t.Fatalf("MCP guest_boot_live failed: %s", txt)
		}

		const testContent = "shoal-e2e-file-roundtrip\n"
		sum := sha256.Sum256([]byte(testContent))
		wantSHA := hex.EncodeToString(sum[:])

		if txt, isErr = postMCPTool(t, daemon, "guest_rpc", map[string]any{
			"job_id":  jobID,
			"method":  "put_file",
			"path":    "/tmp/e2e-check.txt",
			"content": testContent,
		}); isErr {
			t.Fatalf("MCP put_file failed: %s", txt)
		}
		if txt, isErr = postMCPTool(t, daemon, "guest_rpc", map[string]any{
			"job_id":    jobID,
			"method":    "get_file",
			"path":      "/tmp/e2e-check.txt",
			"max_bytes": 1024,
		}); isErr || !strings.Contains(txt, base64.StdEncoding.EncodeToString([]byte(testContent))) {
			t.Fatalf("MCP get_file failed isErr=%t txt=%s", isErr, txt)
		}
		if txt, isErr = postMCPTool(t, daemon, "guest_rpc", map[string]any{
			"job_id":  jobID,
			"method":  "stream_image",
			"source":  "/cdrom/images/mini-gpt.raw.gz",
			"target":  "/dev/vda",
			"timeout": "4m",
		}); isErr {
			t.Fatalf("MCP stream_image failed: %s", txt)
		}
		if txt, isErr = postMCPTool(t, daemon, "verify", map[string]any{
			"job_id": jobID,
			"kind":   "inband",
			"checks": []map[string]any{
				{"kind": "gpt_or_mbr", "path": "/dev/vda"},
				{"kind": "file_exists", "path": "/tmp/e2e-check.txt"},
				{"kind": "file_sha256", "path": "/tmp/e2e-check.txt", "expect": wantSHA},
			},
		}); isErr || !strings.Contains(txt, `"passed":true`) {
			t.Fatalf("MCP verify inband failed isErr=%t txt=%s", isErr, txt)
		}
		if txt, isErr = postMCPTool(t, daemon, "media_manage", map[string]any{
			"job_id": jobID,
			"action": "eject",
		}); isErr {
			t.Fatalf("MCP media eject failed: %s", txt)
		}
		if txt, isErr = postMCPTool(t, daemon, "verify", map[string]any{
			"job_id": jobID,
			"kind":   "bmc_hygiene",
		}); isErr || !strings.Contains(txt, `"passed":true`) {
			t.Fatalf("MCP verify bmc_hygiene failed isErr=%t txt=%s", isErr, txt)
		}
		if txt, isErr = postMCPTool(t, daemon, "job_complete", map[string]any{
			"job_id":  jobID,
			"summary": "mcp stream verified",
		}); isErr {
			t.Fatalf("MCP job_complete failed: %s", txt)
		}

		wipeStart := []string{"job", "start", "-api", daemon.apiURL, "-token", daemon.token,
			"-device", devID, "-bmc-url", cfg.bmcURL, "-serial-target", cfg.serialTarget,
			"-allow-disruptive", "-allow-destructive"}
		if cfg.systemID != "" {
			wipeStart = append(wipeStart, "-system-id", cfg.systemID)
		}
		code, out, errOut := runShoal(t, cfg, wipeStart...)
		if code != 0 {
			t.Fatalf("deprovision job start failed code=%d err=%s out=%s", code, errOut, out)
		}
		var wipeJob struct {
			Job struct {
				ID string `json:"job_id"`
			} `json:"job"`
		}
		if err := json.Unmarshal([]byte(out), &wipeJob); err != nil || wipeJob.Job.ID == "" {
			t.Fatalf("decode deprovision job: err=%v out=%s", err, out)
		}
		wipeID := wipeJob.Job.ID
		if code, _, errOut = runShoal(t, cfg, "guest", "boot-live", "-api", daemon.apiURL, "-token", daemon.token, "-job", wipeID, "-timeout", "3m"); code != 0 {
			t.Fatalf("deprovision boot-live failed code=%d err=%s", code, errOut)
		}
		if code, _, errOut = runShoal(t, cfg, "guest", "exec", "-api", daemon.apiURL, "-token", daemon.token, "-job", wipeID, "--",
			"sh", "-ceu", `for d in $(lsblk -dnbo PATH,TYPE | awk '$2=="disk"{print $1}'); do wipefs -a "$d" || true; sgdisk --zap-all "$d" || dd if=/dev/zero of="$d" bs=1M count=8 conv=fsync; done; sync`); code != 0 {
			t.Fatalf("deprovision wipe exec failed code=%d err=%s", code, errOut)
		}
		if code, _, errOut = runShoal(t, cfg, "media", "eject", "-api", daemon.apiURL, "-token", daemon.token, "-job", wipeID); code != 0 {
			t.Fatalf("deprovision media eject failed code=%d err=%s", code, errOut)
		}
		if code, _, errOut = runShoal(t, cfg, "redfish", "power", "-api", daemon.apiURL, "-token", daemon.token, "-job", wipeID, "-reset", "ForceOff"); code != 0 {
			t.Fatalf("deprovision power off failed code=%d err=%s", code, errOut)
		}
		if code, _, errOut = runShoal(t, cfg, "verify", "bmc-hygiene", "-api", daemon.apiURL, "-token", daemon.token, "-job", wipeID); code != 0 {
			t.Fatalf("deprovision hygiene failed code=%d err=%s", code, errOut)
		}
		if code, out, errOut = runShoal(t, cfg, "job", "complete", "-api", daemon.apiURL, "-token", daemon.token, "-job", wipeID, "-summary", "deprovision-wipe"); code != 0 || !strings.Contains(out, `"completed"`) {
			t.Fatalf("deprovision complete failed code=%d err=%s out=%s", code, errOut, out)
		}
	})

	t.Run("scenario4_crash_orphan_recovery_and_drain", func(t *testing.T) {
		args := []string{"job", "start", "-api", daemon.apiURL, "-token", daemon.token,
			"-device", devID, "-bmc-url", cfg.bmcURL, "-intent", "crash recovery", "-allow-disruptive"}
		if cfg.systemID != "" {
			args = append(args, "-system-id", cfg.systemID)
		}
		code, out, errOut := runShoal(t, cfg, args...)
		if code != 0 {
			t.Fatalf("job start failed code=%d err=%s out=%s", code, errOut, out)
		}
		var started struct {
			Job struct {
				ID string `json:"job_id"`
			} `json:"job"`
		}
		if err := json.Unmarshal([]byte(out), &started); err != nil || started.Job.ID == "" {
			t.Fatalf("decode job start: err=%v out=%s", err, out)
		}
		jobID := started.Job.ID

		code, isoOut, errOut := runShoal(t, cfg, "media", "compose-iso", "-api", daemon.apiURL, "-token", daemon.token,
			"-job", jobID, "-base", "empty", "-overlay", "CRASH.TXT=@orphan-test")
		if code != 0 {
			t.Fatalf("compose-iso failed code=%d err=%s out=%s", code, errOut, isoOut)
		}
		var composed struct {
			Mount struct {
				BMCURL string `json:"bmc_url"`
			} `json:"mount"`
		}
		if err := json.Unmarshal([]byte(isoOut), &composed); err != nil || composed.Mount.BMCURL == "" {
			t.Fatalf("decode compose-iso: err=%v out=%s", err, isoOut)
		}
		if code, _, errOut = runShoal(t, cfg, "media", "insert", "-api", daemon.apiURL, "-token", daemon.token,
			"-job", jobID, "-url", composed.Mount.BMCURL); code != 0 {
			t.Fatalf("media insert failed code=%d err=%s", code, errOut)
		}
		if !checkVirtualMediaInserted(t, cfg) {
			t.Fatal("expected VirtualMedia Inserted=true before SIGKILL")
		}

		savedAddr := daemon.addr
		daemon.killHard()
		daemon = startShoalDaemon(t, cfg, dataDir, savedAddr, token)

		code, statusOut, errOut := runShoal(t, cfg, "job", "status", "-api", daemon.apiURL, "-token", daemon.token, "-job", jobID)
		if code != 0 || !strings.Contains(statusOut, `"failed"`) {
			t.Fatalf("expected orphaned job state failed after restart, code=%d err=%s out=%s", code, errOut, statusOut)
		}
		if checkVirtualMediaInserted(t, cfg) {
			t.Fatal("expected ReconcileOrphans to eject VirtualMedia on sushy-emulator")
		}

		client := &http.Client{Timeout: 5 * time.Second}
		drainReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, daemon.apiURL+"/v1/admin/drain", http.NoBody)
		drainReq.Header.Set("Authorization", "Bearer "+daemon.token)
		drainResp, err := client.Do(drainReq)
		if err != nil {
			t.Fatalf("POST /v1/admin/drain: %v", err)
		}
		_ = drainResp.Body.Close()
		if drainResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on drain, got %d", drainResp.StatusCode)
		}
		readyReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, daemon.apiURL+"/readyz", http.NoBody)
		readyResp, err := client.Do(readyReq)
		if err != nil {
			t.Fatalf("GET /readyz: %v", err)
		}
		_ = readyResp.Body.Close()
		if readyResp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on /readyz while draining, got %d", readyResp.StatusCode)
		}
		newJobReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, daemon.apiURL+"/v1/agent/jobs",
			strings.NewReader(fmt.Sprintf(`{"device_id":%q,"intent":"blocked by drain"}`, devID)))
		newJobReq.Header.Set("Authorization", "Bearer "+daemon.token)
		newJobReq.Header.Set("Content-Type", "application/json")
		newJobResp, err := client.Do(newJobReq)
		if err != nil {
			t.Fatalf("POST /v1/agent/jobs during drain: %v", err)
		}
		_ = newJobResp.Body.Close()
		if newJobResp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on new job during drain, got %d", newJobResp.StatusCode)
		}
	})

	t.Run("scenario5_secboot_measured_boot_and_sanitize", func(t *testing.T) {
		if cfg.secbootSystemID == "" {
			t.Skip("SHOAL_E2E_SECBOOT_SYSTEM_ID not set")
		}
		sbDataDir := t.TempDir()
		sbToken := "e2e-sb-" + randomHex(12)
		sbDaemon := startShoalDaemon(t, cfg, sbDataDir, "", sbToken)
		t.Cleanup(func() {
			if t.Failed() {
				dumpJobTraces(t, sbDaemon.apiURL, sbDaemon.token, filepath.Join(cfg.artifactDir, "scenario5"))
				copyArtifacts(t, sbDataDir, filepath.Join(cfg.artifactDir, "scenario5"))
			}
			sbDaemon.stop()
		})

		sbDev := "e2e-secboot-" + randomHex(4)
		if code, out, errOut := runShoal(t, cfg, "redfish", "map", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-device", sbDev, "-system-id", cfg.secbootSystemID, "-bmc-url", cfg.bmcURL, "-bmc-user", cfg.bmcUser, "-bmc-pass", cfg.bmcPass); code != 0 {
			t.Fatalf("ephemeral redfish map -device failed code=%d err=%s out=%s", code, errOut, out)
		}
		polFile := filepath.Join(t.TempDir(), "sb-pol.json")
		polJSON := `{"id":"e2e-sb-policy","pcr_bank":"sha256","require_secure_boot":true,"require_ek_cert":false}`
		if err := os.WriteFile(polFile, []byte(polJSON), 0o600); err != nil {
			t.Fatalf("write policy: %v", err)
		}
		if code, out, errOut := runShoal(t, cfg, "attest", "policy", "put", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-id", "e2e-sb-policy", "-file", polFile); code != 0 {
			t.Fatalf("attest policy put failed code=%d err=%s out=%s", code, errOut, out)
		}

		startArgs := []string{"job", "start", "-api", sbDaemon.apiURL, "-token", sbDaemon.token,
			"-device", sbDev, "-system-id", cfg.secbootSystemID, "-bmc-url", cfg.bmcURL,
			"-bmc-user", cfg.bmcUser, "-bmc-pass", cfg.bmcPass,
			"-serial-target", cfg.secbootSerialTarget, "-intent", "secboot measured boot e2e",
			"-allow-disruptive", "-allow-destructive", "-allow-sanitize"}
		code, out, errOut := runShoal(t, cfg, startArgs...)
		if code != 0 {
			t.Fatalf("secboot job start failed code=%d err=%s out=%s", code, errOut, out)
		}
		var started struct {
			Job struct {
				ID string `json:"job_id"`
			} `json:"job"`
		}
		if err := json.Unmarshal([]byte(out), &started); err != nil || started.Job.ID == "" {
			t.Fatalf("decode secboot job start: err=%v out=%s", err, out)
		}
		jobID := started.Job.ID
		defer func() {
			_, _, _, _ = runShoalCtx(context.Background(), cfg, "job", "cancel", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID, "-reason", "cleanup")
		}()

		if code, out, errOut = runShoal(t, cfg, "guest", "boot-live", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID, "-timeout", "4m"); code != 0 {
			t.Fatalf("secboot guest boot-live failed code=%d err=%s out=%s", code, errOut, out)
		}
		if code, out, errOut = runShoal(t, cfg, "redfish", "secure-boot", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID, "-action", "status"); code != 0 {
			t.Fatalf("secboot redfish status failed code=%d err=%s out=%s", code, errOut, out)
		}
		var sbStatus struct {
			SecureBootEnable bool   `json:"secure_boot_enable"`
			CurrentBoot      string `json:"current_boot"`
		}
		if err := json.Unmarshal([]byte(out), &sbStatus); err != nil || (!sbStatus.SecureBootEnable && sbStatus.CurrentBoot != "Enabled") {
			t.Fatalf("secboot redfish status unexpected err=%v status=%+v out=%s", err, sbStatus, out)
		}
		if code, out, errOut = runShoal(t, cfg, "verify", "inband", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID, "-check", "secure_boot_state:enabled"); code != 0 {
			t.Fatalf("secboot verify inband failed code=%d err=%s out=%s", code, errOut, out)
		}
		var inbandOut struct {
			Assertion struct {
				Passed bool `json:"passed"`
			} `json:"assertion"`
		}
		if err := json.Unmarshal([]byte(out), &inbandOut); err != nil || !inbandOut.Assertion.Passed || !strings.Contains(out, "dm_verity=active") {
			t.Fatalf("secboot verify inband unexpected err=%v out=%s", err, out)
		}
		if code, out, errOut = runShoal(t, cfg, "attest", "tpm", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID, "-policy", "e2e-sb-policy", "-pcr-bank", "sha256"); code != 0 {
			t.Fatalf("secboot attest tpm failed code=%d err=%s out=%s", code, errOut, out)
		}
		var attOut struct {
			Receipt struct {
				Passed             bool `json:"passed"`
				SecureBootVerified bool `json:"secure_boot_verified"`
				EventLogReplayed   bool `json:"event_log_replayed"`
				EventLogCount      int  `json:"event_log_count"`
			} `json:"receipt"`
		}
		if err := json.Unmarshal([]byte(out), &attOut); err != nil {
			t.Fatalf("decode attest tpm: %v out=%s", err, out)
		}
		if !attOut.Receipt.Passed || !attOut.Receipt.SecureBootVerified || !attOut.Receipt.EventLogReplayed || attOut.Receipt.EventLogCount == 0 {
			t.Fatalf("expected enforcing measured-boot attestation pass, got %+v raw=%s", attOut.Receipt, out)
		}
		if code, out, errOut = runShoal(t, cfg, "sanitize", "run", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID, "-level", "clear", "-include-platform", "-sample-count", "4"); code != 0 {
			t.Fatalf("secboot sanitize run failed code=%d err=%s out=%s", code, errOut, out)
		}
		var sanOut struct {
			Certificate struct {
				Passed bool `json:"passed"`
				Media  []struct {
					SamplesChecked int `json:"samples_checked"`
					NonZeroSamples int `json:"non_zero_samples"`
				} `json:"media"`
			} `json:"certificate"`
		}
		if err := json.Unmarshal([]byte(out), &sanOut); err != nil {
			t.Fatalf("decode sanitize run: %v out=%s", err, out)
		}
		if !sanOut.Certificate.Passed || len(sanOut.Certificate.Media) == 0 || sanOut.Certificate.Media[0].SamplesChecked == 0 || sanOut.Certificate.Media[0].NonZeroSamples != 0 {
			t.Fatalf("expected clean sanitization certificate, got %+v raw=%s", sanOut.Certificate, out)
		}
		if code, out, errOut = runShoal(t, cfg, "media", "eject", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID); code != 0 {
			t.Fatalf("secboot media eject failed code=%d err=%s out=%s", code, errOut, out)
		}
		if code, out, errOut = runShoal(t, cfg, "verify", "bmc-hygiene", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID); code != 0 {
			t.Fatalf("secboot bmc-hygiene failed code=%d err=%s out=%s", code, errOut, out)
		}
		var hygieneOut struct {
			Assertion struct {
				Passed bool `json:"passed"`
			} `json:"assertion"`
		}
		if err := json.Unmarshal([]byte(out), &hygieneOut); err != nil || !hygieneOut.Assertion.Passed {
			t.Fatalf("secboot bmc-hygiene unexpected err=%v out=%s", err, out)
		}
		if code, out, errOut = runShoal(t, cfg, "job", "complete", "-api", sbDaemon.apiURL, "-token", sbDaemon.token, "-job", jobID, "-summary", "secboot measured boot verified"); code != 0 {
			t.Fatalf("secboot job complete failed code=%d err=%s out=%s", code, errOut, out)
		}
		var completeOut struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal([]byte(out), &completeOut); err != nil || completeOut.State != "completed" {
			t.Fatalf("secboot job complete unexpected err=%v out=%s", err, out)
		}
	})
}
