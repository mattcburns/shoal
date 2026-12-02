// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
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
	"github.com/mattcburns/shoal/internal/common/seediso"
	"github.com/mattcburns/shoal/internal/primitives"
)

func makeFakeLiveImageDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string][]byte{
		"vmlinuz":      bytes.Repeat([]byte("K"), 4096),
		"initrd.gz":    bytes.Repeat([]byte("I"), 4096),
		"efiboot.img":  bytes.Repeat([]byte("E"), 4096),
		"isolinux.bin": bytes.Repeat([]byte("B"), 4096),
		"ldlinux.c32":  bytes.Repeat([]byte("L"), 4096),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatalf("write fake live file %s: %v", name, err)
		}
	}
	return dir
}

func TestHybridVirtualMediaHTTPGuestEndToEnd(t *testing.T) {
	ctx := context.Background()
	jobsDir := t.TempDir()
	liveDir := makeFakeLiveImageDir(t)

	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	dirStore := directory.NewMemory()
	// Pre-register a device with default static GuestNet to verify automatic inheritance.
	if _, err := dirStore.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "dev-hybrid-1",
		Serial:         "SN-HYBRID-1",
		BMCIP:          "192.0.2.50",
		LifecycleState: models.StateAvailable,
		GuestNet: &models.GuestNetConfig{
			Mode:    "static",
			Address: "10.20.30.40/24",
			Gateway: "10.20.30.1",
			DNS:     []string{"1.1.1.1"},
			VLAN:    100,
		},
	}); err != nil {
		t.Fatalf("directory UpsertDevice: %v", err)
	}

	evStore := eventlog.NewMemoryStore(512)
	reg := NewVirtualISORegistry()
	reg.SetBlobStore(bs)

	fakeBMC := &redfish.Fake{
		Systems: []redfish.SystemInfo{{ID: "1", PowerState: "Off"}},
		Boot:    map[string]redfish.BootInfo{"1": {OverrideEnabled: "Disabled", OverrideTarget: "None"}},
		Media: map[string]redfish.VirtualMedia{
			"/redfish/v1/Managers/1/VirtualMedia/CD": {
				URI:        "/redfish/v1/Managers/1/VirtualMedia/CD",
				MediaTypes: []string{"CD", "DVD"},
				SupportsCD: true,
				Inserted:   false,
			},
		},
		InsertedImage: map[string]string{},
		// Notice: NO SOLStream configured — proving HTTP transport needs zero SOL!
	}

	// Start TLS server first so we know its URL & SHA-256 certificate pin.
	srv := New(config.Config{APIToken: "operator-e2e-token"}, slog.Default())
	ts := httptest.NewTLSServer(srv.Handler())
	defer ts.Close()

	pinSum := sha256.Sum256(ts.TLS.Certificates[0].Certificate[0])
	pinHex := hex.EncodeToString(pinSum[:])

	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       jobsDir,
		Events:        evStore,
		Directory:     dirStore,
		Blobs:         bs,
		VirtualISOs:   reg,
		ISOBaseURL:    ts.URL + "/iso",
		LiveImageDir:  liveDir,
		GuestBaseURL:  ts.URL,
		GuestCASHA256: pinHex,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	srv.WithPrimitives(k)

	started, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:         "dev-hybrid-1",
		BMCEndpoint:      "https://192.0.2.50",
		BMCUsername:      "admin",
		BMCPassword:      "pass",
		Intent:           "deploy",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := started.Job.ID

	// Boot in hybrid virtual_media + http mode (no SOL, inheriting device's static GuestNet).
	bootDone := make(chan struct {
		res primitives.GuestBootLiveResult
		err error
	}, 1)
	go func() {
		res, berr := k.GuestBootLive(ctx, primitives.GuestBootLiveRequest{
			JobID:          jobID,
			BootDelivery:   "virtual_media",
			GuestTransport: "http",
		})
		bootDone <- struct {
			res primitives.GuestBootLiveResult
			err error
		}{res: res, err: berr}
	}()

	// Wait for the VirtualISO to be registered, extract shoal/guestd.json from it,
	// verify the static Net config + gtok_ + TLS pin, and launch real GuestDaemon.ServeHTTP.
	var viso *seediso.VirtualISO
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j, jerr := k.GetJob(jobID); jerr == nil && len(j.Mounts) > 0 {
			if v, ok := reg.Get(j.Mounts[len(j.Mounts)-1].RelPath); ok {
				viso = v
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if viso == nil {
		t.Fatalf("timed out waiting for VirtualISO registration")
	}

	rdr := viso.NewReader()
	isoBytes, err := io.ReadAll(rdr)
	_ = rdr.Close()
	if err != nil {
		t.Fatalf("read VirtualISO: %v", err)
	}
	isoPath := filepath.Join(t.TempDir(), "virtual.iso")
	if err := os.WriteFile(isoPath, isoBytes, 0o600); err != nil {
		t.Fatalf("write virtual.iso: %v", err)
	}
	idx, err := seediso.IndexISO(isoPath)
	if err != nil {
		t.Fatalf("IndexISO VirtualISO: %v", err)
	}
	rawCfg, err := seediso.ReadIndexedFile(idx, "shoal/guestd.json", 64<<10)
	if err != nil {
		t.Fatalf("ReadIndexedFile shoal/guestd.json: %v", err)
	}
	var bootCfg agent.GuestBootConfig
	if err := json.Unmarshal(rawCfg, &bootCfg); err != nil {
		t.Fatalf("unmarshal guestd.json: %v", err)
	}
	if bootCfg.Transport != "http" || bootCfg.URL != ts.URL || bootCfg.CASHA256 != pinHex || !strings.HasPrefix(bootCfg.Token, "gtok_") {
		t.Fatalf("unexpected guestd.json config: %+v", bootCfg)
	}
	if bootCfg.Net == nil || bootCfg.Net.Mode != "static" || bootCfg.Net.Address != "10.20.30.40/24" || bootCfg.Net.VLAN != 100 {
		t.Fatalf("expected inherited device static GuestNet in guestd.json, got %+v", bootCfg.Net)
	}

	// Launch real GuestDaemon.ServeHTTP against the live TLS server.
	guestCtx, guestCancel := context.WithCancel(ctx)
	guestDone := make(chan error, 1)
	gd := &agent.GuestDaemon{
		WorkDir:       t.TempDir(),
		ReadOnlyDisks: bootCfg.ReadOnlyDisks,
	}
	go func() {
		guestDone <- gd.ServeHTTP(guestCtx, agent.HTTPTransportConfig{
			URL:      bootCfg.URL,
			Token:    bootCfg.Token,
			CASHA256: bootCfg.CASHA256,
			PollWait: time.Second,
		})
	}()
	// Ensure guest goroutine exits before ts.Close() (LIFO defer registered after defer ts.Close()).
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
			t.Fatalf("GuestBootLive(http): %v", out.err)
		}
		if out.res.Hello.OS == "" || out.res.Mount.MountID == "" {
			t.Fatalf("unexpected GuestBootLive result: %+v", out.res)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for GuestBootLive")
	}

	// 1. put_file + get_file over HTTP
	workFile := filepath.Join(t.TempDir(), "hello.txt")
	putResp, _, err := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method:        "put_file",
		Path:          workFile,
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("hello-hybrid-http")),
	}, false, "")
	if err != nil || !putResp.OK {
		t.Fatalf("put_file failed: resp=%+v err=%v", putResp, err)
	}
	getResp, _, err := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method: "get_file",
		Path:   workFile,
	}, false, "")
	if err != nil || !getResp.OK {
		t.Fatalf("get_file failed: resp=%+v err=%v", getResp, err)
	}
	decoded, _ := base64.StdEncoding.DecodeString(getResp.ContentBase64)
	if string(decoded) != "hello-hybrid-http" {
		t.Fatalf("get_file mismatch: got %q", string(decoded))
	}

	// 2. exec over HTTP (cross-platform command)
	execReq := agent.GuestRPCRequest{Method: "exec", Command: "sh", Args: []string{"-c", "echo shoal-e2e-ok"}}
	if runtime.GOOS == "windows" {
		execReq = agent.GuestRPCRequest{Method: "exec", Command: "cmd", Args: []string{"/C", "echo shoal-e2e-ok"}}
	}
	execResp, _, err := k.CallGuestRPC(ctx, jobID, execReq, false, "")
	if err != nil || !execResp.OK || !strings.Contains(execResp.Stdout, "shoal-e2e-ok") {
		t.Fatalf("exec failed: resp=%+v err=%v", execResp, err)
	}

	// 3. stream_image with blob:// (gzipped OS image) over HTTP
	rawImage := bytes.Repeat([]byte("SHOAL_OS_BLOCK_"), 2048)
	rawSum := sha256.Sum256(rawImage)
	rawHex := hex.EncodeToString(rawSum[:])
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write(rawImage)
	_ = gzw.Close()

	imgBlob, err := k.BlobPut(ctx, jobID, "ubuntu.img.gz", gzBuf.Bytes(), false)
	if err != nil {
		t.Fatalf("BlobPut image: %v", err)
	}
	targetDisk := filepath.Join(t.TempDir(), "vda.img")
	streamResp, _, err := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method: "stream_image",
		Source: "blob://" + imgBlob.ID,
		Target: targetDisk,
	}, false, "")
	if err != nil || !streamResp.OK || streamResp.SHA256 != rawHex || streamResp.BytesWritten != int64(len(rawImage)) {
		t.Fatalf("stream_image blob:// failed: resp=%+v err=%v", streamResp, err)
	}

	// 4. VerifyInband over HTTP
	verifyRec, err := k.VerifyInband(ctx, jobID, []agent.InbandCheckSpec{
		{Kind: "file_exists", Path: targetDisk},
		{Kind: "file_sha256", Path: targetDisk, Expect: rawHex},
	}, "")
	if err != nil || !verifyRec.Passed {
		t.Fatalf("VerifyInband failed: rec=%+v err=%v", verifyRec, err)
	}

	// 5. Eject media, verify BMC hygiene, complete job -> ServeHTTP must receive 401 and exit cleanly!
	if _, err := k.MediaEject(ctx, jobID); err != nil {
		t.Fatalf("MediaEject: %v", err)
	}
	if _, err := k.VerifyBMCHygiene(ctx, jobID); err != nil {
		t.Fatalf("VerifyBMCHygiene: %v", err)
	}
	if _, err := k.CompleteJob(ctx, jobID, "hybrid e2e done", false); err != nil {
		t.Fatalf("CompleteJob: %v", err)
	}

	select {
	case gerr := <-guestDone:
		if gerr != nil {
			t.Fatalf("ServeHTTP exited with error after CompleteJob: %v", gerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeHTTP did not exit cleanly after CompleteJob revoked session")
	}

	// 6. Assert zero token leakage in eventlog and persisted jobs/*.json!
	evRes, err := evStore.Since(ctx, eventlog.SinceFilter{AfterSeq: 0, JobID: jobID, Limit: 500})
	if err != nil {
		t.Fatalf("evStore.Since: %v", err)
	}
	evJSON, _ := json.Marshal(evRes.Events)
	if bytes.Contains(evJSON, []byte("gtok_")) || bytes.Contains(evJSON, []byte("gsess_")) {
		t.Fatalf("guest token leaked into eventlog: %s", string(evJSON))
	}
	jobJSON, err := os.ReadFile(filepath.Join(jobsDir, jobID+".json"))
	if err != nil {
		t.Fatalf("read persisted job JSON: %v", err)
	}
	if bytes.Contains(jobJSON, []byte("gtok_")) || bytes.Contains(jobJSON, []byte("gsess_")) {
		t.Fatalf("guest token leaked into persisted job JSON: %s", string(jobJSON))
	}
}
