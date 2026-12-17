// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/core/ai"
	"github.com/mattcburns/shoal/internal/core/ocr"
	"github.com/mattcburns/shoal/internal/observe/sol"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

var validTinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde, 0x00, 0x00, 0x00,
	0x0c, 0x49, 0x44, 0x41, 0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
	0x00, 0x00, 0x03, 0x00, 0x01, 0x00, 0x05, 0xfe, 0xd4, 0xef, 0x00, 0x00,
	0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

// buildMockGPTImage creates a 2 KiB raw disk image with protective MBR (0x55AA at 510..511)
// and GPT Primary Header ("EFI PART" at 512..519), gzip-compressed for stream_image testing.
func buildMockGPTImageGz(t *testing.T) []byte {
	t.Helper()
	raw := make([]byte, 2048)
	raw[510] = 0x55
	raw[511] = 0xAA
	copy(raw[512:520], "EFI PART")

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMultiRunColdDiscoveryToGuidedReplayWithInbandAndKVMOCR(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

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

	isoDir := t.TempDir()
	osGzPath := filepath.Join(isoDir, "ubuntu-24.04-cloudimg.raw.gz")
	if err := os.WriteFile(osGzPath, buildMockGPTImageGz(t), 0o644); err != nil {
		t.Fatal(err)
	}

	// Shared durable stores across Run #1 and Run #2.
	evStore, err := eventlog.NewFileStore(eventlog.FileOptions{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer evStore.Close()

	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir(), ISODir: isoDir})
	if err != nil {
		t.Fatal(err)
	}
	guid, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	visoReg := newTestVisoReg()

	// Vision OCR service simulating BMC virtual KVM screen showing booted hostname/IP.
	currentScreenText := "VMware ESXi 9.0.0\nHostname: node-01.corp\nIPv4: 10.40.12.11"
	fakeAI := &ai.Fake{
		VisionFn: func(_ ai.VisionRequest) (ai.CompletionResponse, error) {
			return ai.CompletionResponse{Content: currentScreenText, Model: "vision-test"}, nil
		},
		ResponseFn: func(_ ai.CompletionRequest) (ai.CompletionResponse, error) {
			return ai.CompletionResponse{
				Content: `{"raw_text":"` + currentScreenText + `","summary":"System console up","category":"unknown","confidence":0.95}`,
			}, nil
		},
	}
	ocrSvc, err := ocr.New(fakeAI, nil)
	if err != nil {
		t.Fatal(err)
	}

	fakeBMC := redfish.NewFake()
	fakeBMC.Systems[0].Manufacturer = "Supermicro"
	fakeBMC.Systems[0].Model = "SYS-120U-TNR"
	fakeBMC.Screenshot = &redfish.Screenshot{
		Vendor:    redfish.VendorSupermicro,
		MediaType: "image/png",
		Image:     validTinyPNG,
	}

	// Per-session SOL harness spawning a fresh GuestDaemon for each job boot.
	newDuplex := func(_ models.WatchSession) sol.Transport {
		guestInR, hostW := io.Pipe()
		hostR, guestOutW := io.Pipe()
		gd := &agent.GuestDaemon{
			In:                guestInR,
			Emitter:           agent.NewEmitter(guestOutW),
			WorkDir:           t.TempDir(),
			CDROMDir:          isoDir,
			LinePace:          0,
			HeartbeatInterval: time.Hour,
		}
		go func() {
			time.Sleep(10 * time.Millisecond)
			_ = gd.Serve(ctx)
		}()
		return sol.NewDuplexTransport(hostR, hostW)
	}

	kern, err := NewKernel(KernelOptions{
		JobsDir:         t.TempDir(),
		LiveImageDir:    liveDir,
		Events:          evStore,
		Blobs:           blobs,
		Guidance:        guid,
		OCRService:      ocrSvc,
		VirtualISOs:     visoReg,
		NewBMC:          func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
		NewSOLTransport: newDuplex,
	})
	if err != nil {
		t.Fatal(err)
	}

	// =========================================================================
	// RUN #1: Cold Discovery on Node #1 (0 prior guidance entries in knowledge/)
	// =========================================================================
	run1, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:         "smci-node-1",
		BMCEndpoint:      "https://10.10.0.11",
		Intent:           "Provision Ubuntu 24.04 cloud image with config-2 metadata",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatalf("Run #1 StartJob: %v", err)
	}
	if len(run1.MatchedGuidance) != 0 {
		t.Fatalf("expected 0 guidance entries on cold Run #1, got %d", len(run1.MatchedGuidance))
	}
	j1 := run1.Job.ID

	osBlob, err := kern.BlobFetch(ctx, j1, "ubuntu-24.04-cloudimg.raw.gz", "", "")
	if err != nil {
		t.Fatalf("BlobFetch: %v", err)
	}
	if _, err := kern.GuestBootLive(ctx, GuestBootLiveRequest{
		JobID:    j1,
		Overlays: []OverlaySpec{{ISOPath: "images/ubuntu.raw.gz", BlobID: osBlob.ID}},
	}); err != nil {
		t.Fatalf("GuestBootLive: %v", err)
	}

	// Stream compressed GPT image onto simulated target disk and write config-2 meta_data.json.
	disk1 := filepath.Join(t.TempDir(), "nvme0n1.raw")
	cfg1 := filepath.Join(t.TempDir(), "config-2", "openstack", "latest", "meta_data.json")
	if resp, _, err := kern.CallGuestRPC(ctx, j1, agent.GuestRPCRequest{
		Method: "stream_image",
		Source: osGzPath,
		Target: disk1,
	}, false, ""); err != nil || !resp.OK {
		t.Fatalf("stream_image failed: %+v err=%v", resp, err)
	}
	if resp, _, err := kern.CallGuestRPC(ctx, j1, agent.GuestRPCRequest{
		Method:        "put_file",
		Path:          cfg1,
		ContentBase64: base64.StdEncoding.EncodeToString([]byte(`{"uuid":"u-1","hostname":"node-01.corp"}`)),
	}, false, ""); err != nil || !resp.OK {
		t.Fatalf("put_file failed: %+v err=%v", resp, err)
	}

	// Run pre-reboot in-band verification (`gpt_or_mbr` + `json_valid` + `file_contains`)!
	inbandAssert, err := kern.VerifyInband(ctx, j1, []agent.InbandCheckSpec{
		{Kind: "gpt_or_mbr", Path: disk1},
		{Kind: "json_valid", Path: cfg1},
		{Kind: "file_contains", Path: cfg1, Expect: `node-01\.corp`},
	}, "")
	if err != nil || !inbandAssert.Passed {
		t.Fatalf("VerifyInband failed: %+v err=%v", inbandAssert, err)
	}

	// Eject media, verify KVM OCR boot evidence + BMC hygiene, save Quirk & Runbook, complete Run #1!
	if _, err := kern.MediaEject(ctx, j1); err != nil {
		t.Fatalf("MediaEject: %v", err)
	}
	kvmAssert, err := kern.VerifyBootEvidence(ctx, j1, SchemeOOBKVM, "", map[string]any{
		"kvm_ocr_pattern": `node-01\.corp`,
	})
	if err != nil || !kvmAssert.Passed {
		t.Fatalf("VerifyBootEvidence (oob.kvm) failed: %+v err=%v", kvmAssert, err)
	}
	hyg1, err := kern.VerifyBMCHygiene(ctx, j1)
	if err != nil || !hyg1.Passed {
		t.Fatalf("VerifyBMCHygiene: %+v err=%v", hyg1, err)
	}

	if _, err := kern.SaveGuidance(ctx, j1, guidance.Entry{
		ID:   "smci-x12-oob-bios-lic",
		Kind: guidance.KindQuirk,
		Tags: []string{"vendor:supermicro", "model:sys-120u-tnr"},
		Body: "# Supermicro SYS-120U-TNR\nRequires SFT-OOB-LIC for Redfish BIOS flash; use shoal-guestd in-band tools when unlicensed.",
	}); err != nil {
		t.Fatalf("SaveGuidance quirk: %v", err)
	}
	if _, err := kern.SaveGuidance(ctx, j1, guidance.Entry{
		ID:   "smci-120u-ubuntu24-cloud",
		Kind: guidance.KindRunbook,
		Tags: []string{"vendor:supermicro", "model:sys-120u-tnr", "os:ubuntu"},
		Body: "# Proven Runbook: Ubuntu 24.04 on SYS-120U-TNR\n1. Boot shoal-live\n2. stream-image + put-file meta_data.json\n3. verify inband (gpt_or_mbr + json_valid)\n4. eject + verify bmc-hygiene",
	}); err != nil {
		t.Fatalf("SaveGuidance runbook: %v", err)
	}

	done1, err := kern.CompleteJob(ctx, j1, "Run #1 cold discovery provisioned and verified", false)
	if err != nil || done1.Receipt == nil || len(done1.Receipt.Assertions) != 3 {
		t.Fatalf("CompleteJob Run #1 unexpected receipt: %+v err=%v", done1, err)
	}

	// =========================================================================
	// RUN #2: Guided Adaptive Run on Node #2 (Different Hostname/IP, Same Hardware)
	// =========================================================================
	currentScreenText = "Ubuntu 24.04 LTS\nHostname: node-02.corp\nIPv4: 10.40.12.12"
	run2, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:         "smci-node-2",
		BMCEndpoint:      "https://10.10.0.12",
		Intent:           "Provision Ubuntu 24.04 cloud image with hostname node-02.corp",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatalf("Run #2 StartJob: %v", err)
	}
	// Both the hardware quirk AND the verified runbook are immediately injected into context!
	if len(run2.MatchedGuidance) != 2 {
		t.Fatalf("expected 2 matched guidance entries on Run #2, got %+v", run2.MatchedGuidance)
	}
	j2 := run2.Job.ID

	if _, err := kern.GuestBootLive(ctx, GuestBootLiveRequest{JobID: j2}); err != nil {
		t.Fatalf("Run #2 GuestBootLive: %v", err)
	}
	cfg2 := filepath.Join(t.TempDir(), "meta_data_node2.json")
	_, _, _ = kern.CallGuestRPC(ctx, j2, agent.GuestRPCRequest{
		Method:        "put_file",
		Path:          cfg2,
		ContentBase64: base64.StdEncoding.EncodeToString([]byte(`{"uuid":"u-2","hostname":"node-02.corp"}`)),
	}, false, "")
	if a, err := kern.VerifyInband(ctx, j2, []agent.InbandCheckSpec{
		{Kind: "json_valid", Path: cfg2},
		{Kind: "file_contains", Path: cfg2, Expect: `node-02\.corp`},
	}, ""); err != nil || !a.Passed {
		t.Fatalf("Run #2 VerifyInband: %+v err=%v", a, err)
	}
	_, _ = kern.MediaEject(ctx, j2)
	if a, err := kern.VerifyBootEvidence(ctx, j2, SchemeOOBKVM, "", map[string]any{
		"kvm_ocr_pattern": `node-02\.corp`,
	}); err != nil || !a.Passed {
		t.Fatalf("Run #2 KVM OCR verify: %+v err=%v", a, err)
	}
	_, _ = kern.VerifyBMCHygiene(ctx, j2)

	// Agent records positive feedback on the runbook -> verified_count increments to 2!
	fb, err := kern.Guidance().Feedback("smci-120u-ubuntu24-cloud", j2, "helped", "")
	if err != nil || fb.VerifiedCount != 2 {
		t.Fatalf("expected VerifiedCount=2 after Run #2 feedback, got %+v err=%v", fb, err)
	}
	if _, err := kern.CompleteJob(ctx, j2, "Run #2 guided adaptive provision complete", false); err != nil {
		t.Fatalf("CompleteJob Run #2: %v", err)
	}

	// Device history across jobs remains queryable via eventlog.History!
	hist, err := evStore.History(ctx, eventlog.HistoryFilter{DeviceID: "smci-node-1", Limit: 50})
	if err != nil || len(hist) < 6 {
		t.Fatalf("expected rich causal history for smci-node-1, got %d events (err=%v)", len(hist), err)
	}
}
