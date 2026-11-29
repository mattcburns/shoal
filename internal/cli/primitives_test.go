// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/cli"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/observe/sol"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	origOut, origErr := os.Stdout, os.Stderr
	rOut, wOut, _ := os.Pipe()
	rErr, wErr, _ := os.Pipe()
	os.Stdout = wOut
	os.Stderr = wErr

	code := cli.Run(args)

	_ = wOut.Close()
	_ = wErr.Close()
	os.Stdout = origOut
	os.Stderr = origErr

	var outBuf, errBuf bytes.Buffer
	_, _ = io.Copy(&outBuf, rOut)
	_, _ = io.Copy(&errBuf, rErr)
	_ = rOut.Close()
	_ = rErr.Close()
	return code, outBuf.String(), errBuf.String()
}

func TestCLIPrimitivesEndToEndAgentFlow(t *testing.T) {
	// 1. Offline self-discovery works even without a server.
	code, out, errOut := runCLI(t, "primitives", "list", "-group", "media")
	if code != 0 || !strings.Contains(out, "media.compose-iso") {
		t.Fatalf("primitives list code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, "primitives", "describe", "media.compose-iso")
	if code != 0 || !strings.Contains(out, "/v1/agent/jobs/{id}/media/compose-iso") {
		t.Fatalf("primitives describe code=%d out=%s err=%s", code, out, errOut)
	}

	// 2. Spin up API + /iso/ server wired to primitives.Kernel + Fake BMC.
	fakeBMC := redfish.NewFake()
	fakeBMC.Systems[0].Manufacturer = "HPE"
	fakeBMC.Systems[0].Model = "ProLiant DL380 Gen11"

	evStore, err := eventlog.NewFileStore(eventlog.FileOptions{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer evStore.Close()

	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	guid, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	virtISOs := api.NewVirtualISORegistry()
	virtISOs.SetBlobStore(blobs)

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	srvAPI := api.New(cfg, nil)
	topMux := http.NewServeMux()
	topMux.Handle("/", srvAPI.Handler())
	topMux.Handle("/iso/", http.StripPrefix("/iso/", api.NewISOHandlerWithVirtual("", virtISOs)))
	ts := httptest.NewServer(topMux)
	defer ts.Close()

	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:     t.TempDir(),
		Events:      evStore,
		Blobs:       blobs,
		Guidance:    guid,
		VirtualISOs: virtISOs,
		ISOBaseURL:  ts.URL + "/iso",
		NewBMC:      func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAPI.WithPrimitives(kern)

	t.Setenv("SHOAL_API_URL", ts.URL)

	// 3. Start job -> acquire lease.
	code, out, errOut = runCLI(t, "job", "start",
		"-device", "dl380-01",
		"-bmc-url", "https://10.1.1.20",
		"-intent", "Overlay kickstart and boot HPE server",
		"-allow-disruptive",
		"-allow-destructive",
	)
	if code != 0 {
		t.Fatalf("job start failed (%d): %s / %s", code, out, errOut)
	}
	var startResp primitives.StartJobResult
	if err := json.Unmarshal([]byte(out), &startResp); err != nil {
		t.Fatalf("decode startResp: %v\n%s", err, out)
	}
	jobID := startResp.Job.ID

	// Competing lease returns exit code 4 (lease_conflict).
	code, _, _ = runCLI(t, "job", "start", "-device", "dl380-01", "-bmc-url", "https://10.1.1.20", "-intent", "conflict")
	if code != 4 {
		t.Fatalf("expected exit code 4 on lease conflict, got %d", code)
	}

	// 4. Plan set & checkpoint.
	code, _, errOut = runCLI(t, "plan", "set", "-job", jobID,
		"-rationale", "initial plan",
		"-tasks-json", `[{"id":"t1","title":"Compose overlay ISO","destructive":true},{"id":"t2","title":"Verify hygiene"}]`)
	if code != 0 {
		t.Fatalf("plan set failed (%d): %s", code, errOut)
	}
	code, _, errOut = runCLI(t, "plan", "checkpoint", "-job", jobID, "-task", "t1", "-status", "in_progress", "-evidence", "building ISO")
	if code != 0 {
		t.Fatalf("plan checkpoint failed (%d): %s", code, errOut)
	}

	// 5. Put secret kickstart blob + compose VirtualISO + insert media + power reset.
	code, out, errOut = runCLI(t, "blob", "put", "-job", jobID, "-name", "KS.CFG", "-secret", "-data", "vmaccepteula\nreboot\n")
	if code != 0 {
		t.Fatalf("blob put failed (%d): %s", code, errOut)
	}
	var blobPutResp struct {
		Blob struct {
			BlobID string `json:"blob_id"`
		} `json:"blob"`
	}
	_ = json.Unmarshal([]byte(out), &blobPutResp)

	code, out, errOut = runCLI(t, "media", "compose-iso", "-job", jobID,
		"-base", "empty",
		"-label", "ESX_BOOT",
		"-overlay", "KS.CFG="+blobPutResp.Blob.BlobID,
		"-overlay", "efi/boot/boot.cfg=@kernelopt=ks=cdrom:/KS.CFG",
	)
	if code != 0 {
		t.Fatalf("media compose-iso failed (%d): %s", code, errOut)
	}
	var compResp primitives.ComposeISOResult
	_ = json.Unmarshal([]byte(out), &compResp)

	code, _, errOut = runCLI(t, "media", "insert", "-job", jobID, "-url", compResp.Mount.BMCURL)
	if code != 0 {
		t.Fatalf("media insert failed (%d): %s", code, errOut)
	}
	code, _, errOut = runCLI(t, "redfish", "request", "-job", jobID,
		"-method", "POST",
		"-path", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		"-body", `{"ResetType":"ForceRestart"}`)
	if code != 0 {
		t.Fatalf("redfish request reset failed (%d): %s", code, errOut)
	}

	// Simulate BMC performing an HTTP Range GET on sector 16 of the mounted VirtualISO!
	req, _ := http.NewRequest(http.MethodGet, compResp.Mount.BMCURL, nil)
	req.Header.Set("Range", "bytes=32768-34815")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("BMC Range GET on VirtualISO failed: status=%v err=%v", resp, err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	// Wait on media.first_byte_read via CLI!
	code, out, errOut = runCLI(t, "events", "wait",
		"-job", jobID,
		"-after-seq", "1",
		"-until", "media.first_byte_read",
		"-timeout", "2s")
	if code != 0 || !strings.Contains(out, `"matched": true`) {
		t.Fatalf("events wait failed (%d): out=%s err=%s", code, out, errOut)
	}

	// 6. Premature job complete returns exit code 3 (policy_blocked).
	code, _, _ = runCLI(t, "job", "complete", "-job", jobID, "-summary", "too early")
	if code != 3 {
		t.Fatalf("expected exit code 3 on premature complete, got %d", code)
	}

	// 7. Eject media, run OOB verifications, save runbook, complete job.
	if code, _, errOut = runCLI(t, "media", "eject", "-job", jobID); code != 0 {
		t.Fatalf("media eject failed (%d): %s", code, errOut)
	}
	if code, _, errOut = runCLI(t, "verify", "redfish", "-job", jobID, "-path", "/redfish/v1/Systems/1", "-expect", "PowerState=On"); code != 0 {
		t.Fatalf("verify redfish failed (%d): %s", code, errOut)
	}
	if code, _, errOut = runCLI(t, "verify", "bmc-hygiene", "-job", jobID); code != 0 {
		t.Fatalf("verify bmc-hygiene failed (%d): %s", code, errOut)
	}
	if code, _, errOut = runCLI(t, "guidance", "save",
		"-job", jobID,
		"-id", "hpe-dl380-gen11-overlay",
		"-kind", "runbook",
		"-tags", "vendor:hpe,model:proliant dl380 gen11",
		"-body", "# HPE DL380 Gen11 Overlay Boot\nCompose overlay ISO and verify media.first_byte_read."); code != 0 {
		t.Fatalf("guidance save failed (%d): %s", code, errOut)
	}
	if code, _, errOut = runCLI(t, "job", "complete", "-job", jobID, "-summary", "provisioned and verified"); code != 0 {
		t.Fatalf("job complete failed (%d): %s", code, errOut)
	}

	// 8. Start a second run on the same hardware model -> verify runbook is returned in matched_guidance!
	code, out, errOut = runCLI(t, "job", "start",
		"-device", "dl380-01",
		"-bmc-url", "https://10.1.1.20",
		"-intent", "Overlay kickstart on second node")
	if code != 0 || !strings.Contains(out, "hpe-dl380-gen11-overlay") {
		t.Fatalf("expected saved runbook in second job's matched_guidance (%d): out=%s err=%s", code, out, errOut)
	}
}

func TestCLIGuestAndConsoleInteractiveSOLFlow(t *testing.T) {
	liveDir := t.TempDir()
	for name, content := range map[string][]byte{
		"vmlinuz":      []byte("KERNEL"),
		"initrd.gz":    []byte("INITRD"),
		"efiboot.img":  make([]byte, 4096),
		"isolinux.bin": make([]byte, 2048),
		"ldlinux.c32":  []byte("LDLINUX"),
	} {
		if err := os.WriteFile(filepath.Join(liveDir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	guestInR, hostW := io.Pipe()
	hostR, guestOutW := io.Pipe()
	defer hostW.Close()
	defer guestOutW.Close()

	workDir := t.TempDir()
	gd := &agent.GuestDaemon{
		In:                guestInR,
		Emitter:           agent.NewEmitter(guestOutW),
		WorkDir:           workDir,
		CDROMDir:          liveDir,
		LinePace:          0,
		HeartbeatInterval: time.Hour,
	}

	fakeBMC := redfish.NewFake()
	fakeBMC.Screenshot = &redfish.Screenshot{
		Vendor:    redfish.VendorDell,
		MediaType: "image/png",
		Image:     []byte("\x89PNG\r\n\x1a\nFRAME"),
	}

	evStore := eventlog.NewMemoryStore(256)
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	guid, _ := guidance.New(t.TempDir())
	virtISOs := api.NewVirtualISORegistry()

	cfg, _ := config.Load()
	srvAPI := api.New(cfg, nil)
	topMux := http.NewServeMux()
	topMux.Handle("/", srvAPI.Handler())
	topMux.Handle("/iso/", http.StripPrefix("/iso/", api.NewISOHandlerWithVirtual("", virtISOs)))
	ts := httptest.NewServer(topMux)
	defer ts.Close()

	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:      t.TempDir(),
		LiveImageDir: liveDir,
		Events:       evStore,
		Blobs:        blobs,
		Guidance:     guid,
		VirtualISOs:  virtISOs,
		ISOBaseURL:   ts.URL + "/iso",
		NewBMC:       func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
		NewSOLTransport: func(models.WatchSession) sol.Transport {
			return sol.NewDuplexTransport(hostR, hostW)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAPI.WithPrimitives(kern)
	t.Setenv("SHOAL_API_URL", ts.URL)

	go func() {
		time.Sleep(20 * time.Millisecond)
		_ = gd.Serve(t.Context())
	}()

	code, out, errOut := runCLI(t, "job", "start",
		"-device", "kvm-node-1",
		"-bmc-url", "https://10.2.2.10",
		"-intent", "Boot live Linux and inspect via CLI",
		"-allow-disruptive",
		"-allow-destructive")
	if code != 0 {
		t.Fatalf("job start (%d): %s", code, errOut)
	}
	var startResp primitives.StartJobResult
	_ = json.Unmarshal([]byte(out), &startResp)
	jobID := startResp.Job.ID
	defer func() {
		// Run before defer ts.Close() (LIFO) so the HTTP cancel closes SOL + .sol.raw before TempDir RemoveAll (Windows).
		_, _, _ = runCLI(t, "job", "cancel", "-job", jobID)
	}()

	// 1. shoal guest boot-live
	code, out, errOut = runCLI(t, "guest", "boot-live", "-job", jobID, "-timeout", "5s")
	if code != 0 || !strings.Contains(out, "vmlinuz") {
		t.Fatalf("guest boot-live (%d): out=%s err=%s", code, out, errOut)
	}

	// 2. shoal guest exec -- sh -c ...
	code, out, errOut = runCLI(t, "guest", "exec", "-job", jobID, "--", "sh", "-c", "echo cli-guest-exec-works")
	if code != 0 || !strings.Contains(out, "cli-guest-exec-works") {
		t.Fatalf("guest exec (%d): out=%s err=%s", code, out, errOut)
	}

	// 3. shoal guest put-file & get-file & verify inband
	dstFile := filepath.Join(workDir, "meta_data.json")
	code, _, errOut = runCLI(t, "guest", "put-file", "-job", jobID, "-path", dstFile, "-data", `{"hostname":"cli-exp-01"}`)
	if code != 0 {
		t.Fatalf("guest put-file (%d): %s", code, errOut)
	}
	code, out, errOut = runCLI(t, "guest", "get-file", "-job", jobID, "-path", dstFile)
	if code != 0 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("guest get-file (%d): out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, "verify", "inband", "-job", jobID,
		"-check", "json_valid:"+dstFile,
		"-check", "file_contains:"+dstFile+":cli-exp-01")
	if code != 0 || !strings.Contains(out, `"passed": true`) {
		t.Fatalf("verify inband (%d): out=%s err=%s", code, out, errOut)
	}

	// 4. shoal console screenshot & console read
	code, out, errOut = runCLI(t, "console", "screenshot", "-job", jobID)
	if code != 0 || !strings.Contains(out, `"blob_id"`) {
		t.Fatalf("console screenshot (%d): out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, "console", "read", "-job", jobID, "-tail", "10")
	if code != 0 || !strings.Contains(out, "GUEST_READY") {
		t.Fatalf("console read (%d): out=%s err=%s", code, out, errOut)
	}
}
