// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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

	go func() {
		time.Sleep(20 * time.Millisecond)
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
	defer func() {
		_, _ = kern.CancelJob(context.Background(), jobID, "test complete")
		_ = hostW.Close()
		_ = guestOutW.Close()
	}()

	bootRes, err := kern.GuestBootLive(ctx, GuestBootLiveRequest{JobID: jobID})
	if err != nil {
		t.Fatalf("GuestBootLive: %v", err)
	}
	if bootRes.Hello.OS == "" || len(bootRes.Hello.CDROMFiles) == 0 {
		t.Fatalf("unexpected GuestHello: %+v", bootRes.Hello)
	}

	cread, err := kern.ConsoleRead(ctx, jobID, 0, 20, "")
	if err != nil {
		t.Fatalf("ConsoleRead: %v", err)
	}
	if strings.Contains(cread.Text, "\x1b[2J") || !strings.Contains(cread.Text, "UEFI Booting Shoal Live Image...") {
		t.Fatalf("expected ANSI-sanitized UEFI line, got %q", cread.Text)
	}

	execCmd := "sh"
	execArgs := []string{"-c", "echo live-rpc-ok"}
	if runtime.GOOS == "windows" {
		execCmd = "cmd"
		execArgs = []string{"/C", "echo live-rpc-ok"}
	}
	execRes, _, err := kern.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method:  "exec",
		Command: execCmd,
		Args:    execArgs,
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

	shotRes, err := kern.ConsoleScreenshot(ctx, jobID, redfish.ScreenshotCurrent, false)
	if err != nil || shotRes.Blob.ID == "" {
		t.Fatalf("ConsoleScreenshot failed: %+v err=%v", shotRes, err)
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(guestOutW, "Ubuntu 24.04.1 LTS exp-node-01 ttyS0\r\nexp-node-01 login: \r\n")
	}()
	expRes, err := kern.ConsoleExpect(ctx, jobID, []string{`exp-node-01 login:`}, []string{`Kernel panic`}, time.Second, "")
	if err != nil || !expRes.Matched {
		t.Fatalf("ConsoleExpect failed: %+v err=%v", expRes, err)
	}
}

func TestWaitForGuestReadyDoesNotTransmitDuringBoot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	guestInR, hostW := io.Pipe()
	hostR, guestOutW := io.Pipe()
	defer func() {
		_ = hostW.Close()
		_ = guestOutW.Close()
		_ = guestInR.Close()
		_ = hostR.Close()
	}()

	var written atomic.Int64
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := guestInR.Read(buf)
			if n > 0 {
				written.Add(int64(n))
			}
			if err != nil {
				return
			}
		}
	}()

	evStore := eventlog.NewMemoryStore(64)
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	kern, err := NewKernel(KernelOptions{
		JobsDir:     t.TempDir(),
		Events:      evStore,
		Blobs:       blobs,
		VirtualISOs: newTestVisoReg(),
		NewBMC:      func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
		NewSOLTransport: func(models.WatchSession) sol.Transport {
			return sol.NewDuplexTransport(hostR, hostW)
		},
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	startRes, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:        "node-grub-1",
		BMCEndpoint:     "https://10.0.0.88",
		Intent:          "boot without interrupting grub",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := startRes.Job.ID
	defer func() { _, _ = kern.CancelJob(context.Background(), jobID, "test complete") }()

	sess, err := kern.ensureSOLSession(ctx, startRes.Job, "")
	if err != nil {
		t.Fatalf("ensureSOLSession: %v", err)
	}

	go func() {
		_, _ = io.WriteString(guestOutW, "Welcome to GRUB!\r\nGNU GRUB version 2.06\r\n")
		time.Sleep(3300 * time.Millisecond)
		em := agent.NewEmitter(guestOutW)
		_ = em.EmitStructured("GUEST_READY", 100, "OK", base64.StdEncoding.EncodeToString([]byte(`{"os":"linux","arch":"amd64"}`)))
	}()

	hello, err := kern.waitForGuestReady(ctx, sess, startRes.Job, "")
	if err != nil {
		t.Fatalf("waitForGuestReady: %v", err)
	}
	if hello.OS != "linux" {
		t.Fatalf("unexpected hello: %+v", hello)
	}
	if got := written.Load(); got != 0 {
		t.Fatalf("expected 0 bytes written to SOL before first SHOAL marker, got %d", got)
	}
}

func TestCallGuestRPCBlocksDestructiveExecWithoutCapability(t *testing.T) {
	cases := []struct {
		cmd     string
		args    []string
		blocked bool
	}{
		{"wipefs", []string{"-a", "/dev/vda"}, true},
		{"/usr/sbin/wipefs", []string{"-a", "/dev/vda"}, true},
		{"sgdisk", []string{"--zap-all", "/dev/vda"}, true},
		{"blkdiscard", []string{"/dev/nvme0n1"}, true},
		{"sfdisk", []string{"/dev/vda"}, true},
		{"mkfs.ext4", []string{"/dev/vda1"}, true},
		{"mkfs", []string{"-t", "xfs", "/dev/vda1"}, true},
		{"mke2fs", []string{"/dev/vda1"}, true},
		{"mkswap", []string{"/dev/vda2"}, true},
		{"shred", []string{"/dev/vda"}, true},
		{"dd", []string{"if=/dev/zero", "of=/dev/vda", "bs=1M"}, true},
		{"dd", []string{"if=/dev/zero", "of=/tmp/test.img", "bs=1M"}, false},
		{"parted", []string{"/dev/vda", "mklabel", "gpt"}, true},
		{"parted", []string{"-l"}, false},
		{"parted", []string{"-s", "/dev/vda", "print"}, false},
		{"fdisk", []string{"/dev/vda"}, true},
		{"fdisk", []string{"-l"}, false},
		{"fdisk", []string{"-l", "/dev/vda"}, false},
		{"nvme", []string{"format", "/dev/nvme0n1"}, true},
		{"nvme", []string{"list"}, false},
		{"mdadm", []string{"--zero-superblock", "/dev/sda"}, true},
		{"mdadm", []string{"-C", "/dev/md0", "--level=1"}, true},
		{"mdadm", []string{"--detail", "/dev/md0"}, false},
		{"sh", []string{"-c", "wipefs -a /dev/vda"}, true},
		{"bash", []string{"-ceu", "dd if=/dev/zero of=/dev/vda bs=1M count=1"}, true},
		{"sh", []string{"-c", "echo ok"}, false},
		{"lsblk", []string{"-J"}, false},
		{"lspci", []string{"-nn"}, false},
		{"blkid", nil, false},
		{"cat", []string{"/proc/cmdline"}, false},
	}
	for _, tc := range cases {
		if got := isDestructiveGuestExec(tc.cmd, tc.args); got != tc.blocked {
			t.Errorf("isDestructiveGuestExec(%q, %v) = %t, want %t", tc.cmd, tc.args, got, tc.blocked)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	evStore := eventlog.NewMemoryStore(64)
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	kern, err := NewKernel(KernelOptions{
		JobsDir:     t.TempDir(),
		Events:      evStore,
		Blobs:       blobs,
		VirtualISOs: newTestVisoReg(),
		NewBMC:      func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	startRes, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:         "node-ro-1",
		BMCEndpoint:      "https://10.0.0.77",
		Intent:           "ro exec policy check",
		AllowDisruptive:  true,
		AllowDestructive: false,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	defer func() { _, _ = kern.CancelJob(context.Background(), startRes.Job.ID, "test complete") }()

	if _, _, err := kern.CallGuestRPC(ctx, startRes.Job.ID, agent.GuestRPCRequest{
		Method:  "exec",
		Command: "wipefs",
		Args:    []string{"-a", "/dev/vda"},
	}, false, ""); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked for wipefs without allow_destructive, got %v", err)
	}
}
