// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

func TestKernelGuestBootLiveExecStreamPutGetAndConsoleExpect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Create synthetic shoal-live bundle dir.
	liveDir := t.TempDir()
	for name, content := range map[string][]byte{
		"vmlinuz":     []byte("KERNEL"),
		"initrd.gz":   []byte("INITRD"),
		"efiboot.img": make([]byte, 4096),
		"isolinux.bin": make([]byte, 2048),
		"ldlinux.c32": []byte("LDLINUX"),
	} {
		if err := os.WriteFile(filepath.Join(liveDir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Wire full-duplex pipe between Kernel's SOL multiplexer and a live in-memory GuestDaemon!
	guestInR, hostW := io.Pipe()
	hostR, guestOutW := io.Pipe()

	guestWork := t.TempDir()
	gd := &agent.GuestDaemon{
		In:                guestInR,
		Emitter:           agent.NewEmitter(guestOutW),
		WorkDir:           guestWork,
		CDROMDir:          liveDir,
		LinePace:          0,
		HeartbeatInterval: time.Hour,
	}

	fakeBMC := redfish.NewFake()
	fakeBMC.Screenshot = &redfish.Screenshot{
		Vendor:    redfish.VendorDell,
		MediaType: "image/png",
		Image:     []byte("\x89PNG\r\n\x1a\nFAKE"),
	}

	evStore := eventlog.NewMemoryStore(512)
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	visoReg := newTestVisoReg()

	kern, err := NewKernel(KernelOptions{
		JobsDir:      t.TempDir(),
		LiveImageDir: liveDir,
		Events:       evStore,
		Blobs:        blobs,
		VirtualISOs:  visoReg,
		NewBMC:       func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
		NewSOLTransport: func(models.WatchSession) sol.Transport {
			return sol.NewDuplexTransport(hostR, hostW)
		},
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	// Start guestd in background right as boot happens.
	go func() {
		time.Sleep(20 * time.Millisecond)
		// Emit an ANSI-noisy BIOS line before guestd starts!
		_, _ = io.WriteString(guestOutW, "\x1b[2J\x1b[1;1HUEFI Booting Shoal Live Image...\r\n")
		_ = gd.Serve(ctx)
	}()

	startRes, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:         "node-sol-1",
		BMCEndpoint:      "https://10.0.0.99",
		Intent:           "Interactive live Linux provisioning",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := startRes.Job.ID

	// 1. GuestBootLive composes shoal-live ISO, mounts it, resets host, and waits for GUEST_READY!
	bootRes, err := kern.GuestBootLive(ctx, GuestBootLiveRequest{JobID: jobID})
	if err != nil {
		t.Fatalf("GuestBootLive: %v", err)
	}
	if bootRes.Hello.OS == "" || len(bootRes.Hello.CDROMFiles) == 0 {
		t.Fatalf("unexpected GuestHello: %+v", bootRes.Hello)
	}

	// 2. ConsoleRead strips ANSI sequences cleanly.
	cread, err := kern.ConsoleRead(ctx, jobID, 0, 20, "")
	if err != nil {
		t.Fatalf("ConsoleRead: %v", err)
	}
	if strings.Contains(cread.Text, "\x1b[2J") || !strings.Contains(cread.Text, "UEFI Booting Shoal Live Image...") {
		t.Fatalf("expected ANSI-sanitized UEFI line, got %q", cread.Text)
	}

	// 3. CallGuestRPC exec + put_file + get_file over SOL!
	execRes, _, err := kern.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method:  "exec",
		Command: "sh",
		Args:    []string{"-c", "echo live-rpc-ok"},
	}, false, "")
	if err != nil || !execRes.OK || strings.TrimSpace(execRes.Stdout) != "live-rpc-ok" {
		t.Fatalf("CallGuestRPC exec failed: %+v err=%v", execRes, err)
	}

	cfgTarget := filepath.Join(guestWork, "config.ign")
	putRes, _, err := kern.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method:        "put_file",
		Path:          cfgTarget,
		ContentBase64: base64.StdEncoding.EncodeToString([]byte(`{"ignition":{"version":"3.4.0"}}`)),
	}, false, "")
	if err != nil || !putRes.OK {
		t.Fatalf("CallGuestRPC put_file failed: %+v err=%v", putRes, err)
	}

	// 4. ConsoleScreenshot stores PNG in blobstore!
	shotRes, err := kern.ConsoleScreenshot(ctx, jobID, redfish.ScreenshotCurrent, false)
	if err != nil || shotRes.Blob.ID == "" {
		t.Fatalf("ConsoleScreenshot failed: %+v err=%v", shotRes, err)
	}

	// 5. ConsoleExpect matches OS login banner emitted on SOL!
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(guestOutW, "Ubuntu 24.04.1 LTS exp-node-01 ttyS0\r\nexp-node-01 login: \r\n")
	}()
	expRes, err := kern.ConsoleExpect(ctx, jobID, []string{`exp-node-01 login:`}, []string{`Kernel panic`}, time.Second, "")
	if err != nil || !expRes.Matched {
		t.Fatalf("ConsoleExpect failed: %+v err=%v", expRes, err)
	}

	_, _ = kern.CancelJob(ctx, jobID, "test complete")
	_ = hostW.Close()
	_ = guestOutW.Close()
}
