// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestBootEndpointsIPXEAndSymlinkAssets(t *testing.T) {
	ctx := context.Background()

	// Create a versioned live image directory and a symlink pointing to it.
	baseDir := t.TempDir()
	realLiveDir := filepath.Join(baseDir, "v1")
	if err := os.MkdirAll(realLiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	kernelData := []byte("VMLINUZ_KERNEL_BYTES")
	initrdData := []byte("INITRD_GZ_BYTES")
	squashData := []byte("0123456789SQUASHFS_ROOTFS_BYTES")
	_ = os.WriteFile(filepath.Join(realLiveDir, "vmlinuz"), kernelData, 0o644)
	_ = os.WriteFile(filepath.Join(realLiveDir, "initrd.gz"), initrdData, 0o644)
	_ = os.WriteFile(filepath.Join(realLiveDir, "filesystem.squashfs"), squashData, 0o644)

	liveLink := filepath.Join(baseDir, "current")
	if err := os.Symlink(realLiveDir, liveLink); err != nil {
		// On systems where symlink creation requires privilege, fall back to direct path.
		liveLink = realLiveDir
	}

	pin := strings.Repeat("a", 64)
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       t.TempDir(),
		Events:        eventlog.NewMemoryStore(64),
		LiveImageDir:  liveLink,
		GuestBaseURL:  "https://10.0.0.5:8080",
		GuestCASHA256: pin,
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	srv := New(config.Config{APIToken: "op-secret"}, slog.Default()).WithPrimitives(k)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Unmatched host gets `#!ipxe\nexit\n`.
	resp, err := http.Get(ts.URL + "/v1/boot/ipxe?mac=de:ad:be:ef:00:01")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "#!ipxe\nexit\n" {
		t.Fatalf("unmatched ipxe: status=%d body=%q", resp.StatusCode, string(body))
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", resp.Header.Get("Cache-Control"))
	}

	// 2. Arm a pending PXE boot on the broker.
	gtok, err := k.GuestBroker().MintBootstrap("job-pxe-1", "dev-pxe-1", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer k.GuestBroker().RevokeJob("job-pxe-1")
	if err := k.GuestBroker().ArmPXEBoot("job-pxe-1", primitives.PXEBootSpec{
		MACs:          []string{"AA:BB:CC:DD:EE:FF"},
		SMBIOSUUID:    "11111111-2222-3333-4444-555555555555",
		ReadOnlyDisks: true,
		Net: &agent.GuestNetConfig{
			Mode: "dhcp",
			VLAN: 200,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Match by MAC with '-' separators and mixed case.
	resp, err = http.Get(ts.URL + "/v1/boot/ipxe?mac=aa-BB-cc-dd-ee-ff")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	script := string(body)
	for _, want := range []string{
		"#!ipxe\n",
		"kernel https://10.0.0.5:8080/v1/boot/kernel ",
		"shoal.url=https://10.0.0.5:8080",
		"shoal.token=" + gtok,
		"shoal.rootfs=https://10.0.0.5:8080/v1/boot/squashfs",
		"shoal.ca_sha256=" + pin,
		"shoal.ro=1",
		"shoal.net=dhcp",
		"shoal.vlan=200",
		"initrd https://10.0.0.5:8080/v1/boot/initrd\n",
		"boot\n",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("iPXE script missing %q:\n%s", want, script)
		}
	}

	// 4. Match by SMBIOS UUID (case-insensitive).
	resp, err = http.Get(ts.URL + "/v1/boot/ipxe?uuid=11111111-2222-3333-4444-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "shoal.token="+gtok) {
		t.Fatalf("UUID match failed:\n%s", string(body))
	}

	// 5. After ExchangeReady burns the token, /v1/boot/ipxe returns exit.
	if _, _, _, err := k.GuestBroker().ExchangeReady(ctx, gtok, agent.GuestHello{OS: "linux", Arch: "amd64"}); err != nil {
		t.Fatal(err)
	}
	resp, err = http.Get(ts.URL + "/v1/boot/ipxe?mac=aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "#!ipxe\nexit\n" {
		t.Fatalf("expected exit after token burned, got %q", string(body))
	}

	// 6. Serve kernel, initrd, squashfs (with Range support) through symlink.
	for path, want := range map[string][]byte{
		"/v1/boot/kernel":   kernelData,
		"/v1/boot/initrd":   initrdData,
		"/v1/boot/squashfs": squashData,
	} {
		r, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK || !bytes.Equal(got, want) {
			t.Fatalf("%s: status=%d got=%q", path, r.StatusCode, string(got))
		}
	}
	rangeReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/boot/squashfs", nil)
	rangeReq.Header.Set("Range", "bytes=0-9")
	rResp, err := http.DefaultClient.Do(rangeReq)
	if err != nil {
		t.Fatal(err)
	}
	gotRange, _ := io.ReadAll(rResp.Body)
	_ = rResp.Body.Close()
	if rResp.StatusCode != http.StatusPartialContent || string(gotRange) != "0123456789" {
		t.Fatalf("squashfs Range: status=%d got=%q", rResp.StatusCode, string(gotRange))
	}

	// 7. Unconfigured LiveImageDir -> 404.
	kEmpty, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(16),
	})
	if err != nil {
		t.Fatal(err)
	}
	srvEmpty := New(config.Config{}, slog.Default()).WithPrimitives(kEmpty)
	rr := httptest.NewRecorder()
	srvEmpty.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/boot/kernel", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unconfigured LiveImageDir: want 404, got %d", rr.Code)
	}
}

func TestIPXEBootLiveEndToEnd(t *testing.T) {
	ctx := context.Background()
	jobsDir := t.TempDir()
	liveDir := t.TempDir()
	wantSquash := []byte("LIVE_SQUASHFS_E2E_PAYLOAD")
	_ = os.WriteFile(filepath.Join(liveDir, "vmlinuz"), []byte("VMLINUZ"), 0o644)
	_ = os.WriteFile(filepath.Join(liveDir, "initrd.gz"), []byte("INITRD"), 0o644)
	_ = os.WriteFile(filepath.Join(liveDir, "filesystem.squashfs"), wantSquash, 0o644)

	dirStore := directory.NewMemory()
	if _, err := dirStore.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "dev-ipxe-1",
		Serial:         "SN-IPXE-1",
		BMCIP:          "192.0.2.60",
		LifecycleState: models.StateAvailable,
		MACs:           []string{"52-54-00-12-34-56"},
	}); err != nil {
		t.Fatal(err)
	}

	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	evStore := eventlog.NewMemoryStore(256)
	fakeBMC := &redfish.Fake{
		Systems: []redfish.SystemInfo{{
			ID:         "1",
			UUID:       "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			PowerState: "Off",
		}},
		Boot:  map[string]redfish.BootInfo{"1": {OverrideEnabled: "Disabled", OverrideTarget: "None"}},
		Media: map[string]redfish.VirtualMedia{},
	}

	srv := New(config.Config{APIToken: "op-ipxe-token"}, slog.Default())
	ts := httptest.NewTLSServer(srv.Handler())
	defer ts.Close()

	pinSum := sha256.Sum256(ts.TLS.Certificates[0].Certificate[0])
	pinHex := hex.EncodeToString(pinSum[:])

	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       jobsDir,
		Events:        evStore,
		Directory:     dirStore,
		Blobs:         bs,
		LiveImageDir:  liveDir,
		GuestBaseURL:  ts.URL,
		GuestCASHA256: pinHex,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithPrimitives(k)

	started, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:        "dev-ipxe-1",
		BMCEndpoint:     "https://192.0.2.60",
		BMCUsername:     "admin",
		BMCPassword:     "pass",
		Intent:          "inspect",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID := started.Job.ID

	// Kick off GuestBootLive with BootDelivery="ipxe" (GuestTransport defaults to "http").
	bootDone := make(chan struct {
		res primitives.GuestBootLiveResult
		err error
	}, 1)
	go func() {
		res, berr := k.GuestBootLive(ctx, primitives.GuestBootLiveRequest{
			JobID:        jobID,
			BootDelivery: "ipxe",
		})
		bootDone <- struct {
			res primitives.GuestBootLiveResult
			err error
		}{res: res, err: berr}
	}()

	// Poll /v1/boot/ipxe?mac=52:54:00:12:34:56 until armed (simulating host iPXE ROM).
	pinnedClient, err := agent.NewPinnedHTTPClient(pinHex)
	if err != nil {
		t.Fatal(err)
	}
	var ipxeScript string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, gerr := pinnedClient.Get(ts.URL + "/v1/boot/ipxe?mac=52:54:00:12:34:56")
		if gerr == nil {
			b, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if strings.Contains(string(b), "shoal.token=") {
				ipxeScript = string(b)
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ipxeScript == "" {
		t.Fatal("timed out waiting for /v1/boot/ipxe to serve armed script")
	}

	// Verify Redfish BootSourceOverrideTarget was set to Pxe.
	if b := fakeBMC.Boot["1"]; b.OverrideEnabled != "Once" || b.OverrideTarget != "Pxe" {
		t.Fatalf("expected Redfish Once/Pxe override, got %+v", b)
	}

	// Parse shoal.* args from the kernel line.
	cmdline := map[string]string{}
	for _, line := range strings.Split(ipxeScript, "\n") {
		if strings.HasPrefix(line, "kernel ") {
			for _, tok := range strings.Fields(line) {
				if k, v, ok := strings.Cut(tok, "="); ok && strings.HasPrefix(k, "shoal.") {
					cmdline[k] = v
				}
			}
		}
	}
	if cmdline["shoal.url"] != ts.URL || cmdline["shoal.ca_sha256"] != pinHex || cmdline["shoal.ro"] != "1" {
		t.Fatalf("unexpected iPXE cmdline params: %+v", cmdline)
	}

	// Simulate initramfs fetching rootfs squashfs with pinned TLS.
	squashOut := filepath.Join(t.TempDir(), "rootfs.squashfs")
	if err := agent.FetchFilePinned(ctx, cmdline["shoal.rootfs"], cmdline["shoal.ca_sha256"], squashOut); err != nil {
		t.Fatalf("FetchFilePinned squashfs: %v", err)
	}
	gotSquash, _ := os.ReadFile(squashOut)
	if !bytes.Equal(gotSquash, wantSquash) {
		t.Fatalf("fetched squashfs mismatch")
	}

	// Launch real GuestDaemon.ServeHTTP using parsed cmdline params.
	guestCtx, guestCancel := context.WithCancel(ctx)
	guestDone := make(chan error, 1)
	gd := &agent.GuestDaemon{WorkDir: t.TempDir(), ReadOnlyDisks: true}
	go func() {
		guestDone <- gd.ServeHTTP(guestCtx, agent.HTTPTransportConfig{
			URL:      cmdline["shoal.url"],
			Token:    cmdline["shoal.token"],
			CASHA256: cmdline["shoal.ca_sha256"],
			PollWait: time.Second,
		})
	}()
	defer func() {
		guestCancel()
		select {
		case <-guestDone:
		case <-time.After(3 * time.Second):
		}
	}()

	select {
	case out := <-bootDone:
		if out.err != nil {
			t.Fatalf("GuestBootLive(ipxe): %v", out.err)
		}
		if out.res.Mount.MountID != "" {
			t.Fatalf("expected empty Mount for ipxe delivery, got %+v", out.res.Mount)
		}
		if out.res.Hello.OS == "" {
			t.Fatalf("expected populated Hello, got %+v", out.res.Hello)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for GuestBootLive(ipxe)")
	}

	// Execute an RPC + VerifyInband over HTTP.
	execReq := agent.GuestRPCRequest{Method: "exec", Command: "sh", Args: []string{"-c", "echo ipxe-ok"}}
	if runtime.GOOS == "windows" {
		execReq = agent.GuestRPCRequest{Method: "exec", Command: "cmd", Args: []string{"/C", "echo ipxe-ok"}}
	}
	resp, _, err := k.CallGuestRPC(ctx, jobID, execReq, false, "")
	if err != nil || !resp.OK || !strings.Contains(resp.Stdout, "ipxe-ok") {
		t.Fatalf("exec over ipxe HTTP failed: resp=%+v err=%v", resp, err)
	}

	rec, err := k.VerifyInband(ctx, jobID, []agent.InbandCheckSpec{
		{Kind: "file_exists", Path: squashOut},
	}, "")
	if err != nil || !rec.Passed {
		t.Fatalf("VerifyInband failed: rec=%+v err=%v", rec, err)
	}

	// Clear boot override & complete job.
	fakeBMC.Boot["1"] = redfish.BootInfo{OverrideEnabled: "Disabled", OverrideTarget: "None"}
	if _, err := k.VerifyBMCHygiene(ctx, jobID); err != nil {
		t.Fatalf("VerifyBMCHygiene: %v", err)
	}
	if _, err := k.CompleteJob(ctx, jobID, "ipxe done", false); err != nil {
		t.Fatalf("CompleteJob: %v", err)
	}

	select {
	case gerr := <-guestDone:
		if gerr != nil {
			t.Fatalf("ServeHTTP exited with error: %v", gerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeHTTP did not exit cleanly after CompleteJob")
	}

	// Zero token leakage in events or persisted job JSON.
	evRes, err := evStore.Since(ctx, eventlog.SinceFilter{AfterSeq: 0, JobID: jobID, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	evJSON, _ := json.Marshal(evRes.Events)
	if !bytes.Contains(evJSON, []byte("guest.pxe_boot_armed")) {
		t.Fatalf("expected guest.pxe_boot_armed event in eventlog")
	}
	if bytes.Contains(evJSON, []byte("gtok_")) || bytes.Contains(evJSON, []byte("gsess_")) {
		t.Fatalf("guest token leaked into eventlog")
	}
	jobJSON, err := os.ReadFile(filepath.Join(jobsDir, jobID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(jobJSON, []byte("gtok_")) || bytes.Contains(jobJSON, []byte("gsess_")) {
		t.Fatalf("guest token leaked into persisted job JSON")
	}
}
