// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

type fakeSOLMenuHarness struct {
	mu          sync.Mutex
	screenText  string
	highlighted string
	lastSent    []byte
	echoSecret  bool
	graphical   bool
}

func (h *fakeSOLMenuHarness) newTransport() sol.Transport {
	return &harnessSOLTransport{h: h}
}

type harnessSOLTransport struct {
	h        *fakeSOLMenuHarness
	mu       sync.Mutex
	ch       chan string
	observer func([]byte)
	filter   func([]byte) []byte
	closed   bool
}

func (t *harnessSOLTransport) SetRawObserver(fn func([]byte)) {
	t.mu.Lock()
	t.observer = fn
	t.mu.Unlock()
}
func (t *harnessSOLTransport) SetByteFilter(fn func([]byte) []byte) {
	t.mu.Lock()
	t.filter = fn
	t.mu.Unlock()
}

func (t *harnessSOLTransport) emit(raw string) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	f := t.filter
	obs := t.observer
	ch := t.ch
	t.mu.Unlock()

	data := []byte(raw)
	if f != nil {
		data = f(data)
	}
	if len(data) == 0 {
		return
	}
	if obs != nil {
		obs(data)
	}
	if ch != nil {
		for line := range strings.SplitSeq(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			select {
			case ch <- line:
			default:
			}
		}
	}
}

func (t *harnessSOLTransport) Open(context.Context, string) (<-chan string, error) {
	t.mu.Lock()
	t.ch = make(chan string, 64)
	ch := t.ch
	t.mu.Unlock()
	if !t.h.graphical {
		t.h.mu.Lock()
		init := fmt.Sprintf("\x1b[2J\x1b[1;1HBIOS Setup Menu\x1b[4;4H\x1b[7m%s\x1b[0m\r\n", t.h.highlighted)
		t.h.mu.Unlock()
		t.emit(init)
	}
	return ch, nil
}

func (t *harnessSOLTransport) Write(p []byte) (int, error) {
	t.h.mu.Lock()
	t.h.lastSent = append(t.h.lastSent, p...)
	echo := t.h.echoSecret
	switch {
	case string(p) == "\x1b[B":
		t.h.highlighted = "Delete Virtual Disk"
		t.h.screenText = "Confirm Delete VD0?"
	case string(p) == "\x1b[A":
		t.h.highlighted = "System BIOS"
		t.h.screenText = "BIOS Setup Menu"
	case string(p) == "\r" && t.h.screenText == "Confirm Delete VD0?":
		t.h.highlighted = "No Virtual Disks"
		t.h.screenText = "MegaRAID Main"
	}
	scr := t.h.screenText
	hl := t.h.highlighted
	t.h.mu.Unlock()

	if echo {
		for i := range p {
			t.emit(string(p[i : i+1]))
		}
	} else {
		t.emit(fmt.Sprintf("\x1b[2J\x1b[1;1H%s\x1b[4;4H\x1b[7m%s\x1b[0m\r\n", scr, hl))
	}
	return len(p), nil
}

func (t *harnessSOLTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.closed {
		t.closed = true
		if t.ch != nil {
			close(t.ch)
		}
	}
	return nil
}

func newMenuKernel(t *testing.T, opts ...func(*KernelOptions)) (*Kernel, *fakeSOLMenuHarness, *blobstore.Store, string) {
	t.Helper()
	jobsDir := t.TempDir()
	blobDir := t.TempDir()
	blobs, err := blobstore.New(blobstore.Options{Dir: blobDir})
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	fakeBMC := redfish.NewFake()
	fakeBMC.Screenshot = &redfish.Screenshot{
		Vendor:    redfish.VendorDell,
		MediaType: "image/png",
		Image:     []byte("\x89PNG\r\n\x1a\nMENU"),
	}
	h := &fakeSOLMenuHarness{
		screenText:  "BIOS Setup Menu",
		highlighted: "System BIOS",
	}
	ko := KernelOptions{
		JobsDir:              jobsDir,
		Events:               eventlog.NewMemoryStore(512),
		Blobs:                blobs,
		NewBMC:               func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
		NewSOLTransport:      func(models.WatchSession) sol.Transport { return h.newTransport() },
		ConsoleTraceMaxSteps: 8,
	}
	for _, fn := range opts {
		fn(&ko)
	}
	k, err := NewKernel(ko)
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	return k, h, blobs, jobsDir
}

func TestConsoleScreenSendExpectHashAndDestructiveGate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	k, h, _, _ := newMenuKernel(t)
	st, err := k.StartJob(ctx, StartJobInput{
		DeviceID:         "menu-dev-1",
		BMCEndpoint:      "https://10.0.0.10",
		Intent:           "BIOS menu test",
		AllowDisruptive:  true,
		AllowDestructive: false,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := st.Job.ID
	defer func() { _, _ = k.CancelJob(context.Background(), jobID, "done") }()

	scr, err := k.ConsoleScreen(ctx, jobID, 80, 25, "")
	if err != nil {
		t.Fatalf("ConsoleScreen: %v", err)
	}
	if !scr.NonEmpty || !scr.SOLConnected || scr.ScreenHash == "" {
		t.Fatalf("unexpected screen snapshot: %+v", scr)
	}
	if len(scr.Highlighted) == 0 || !strings.Contains(scr.Highlighted[0].Text, "System BIOS") {
		t.Fatalf("expected System BIOS highlight, got %+v", scr.Highlighted)
	}

	_, err = k.ConsoleSendWithOptions(ctx, jobID, ConsoleSendRequest{
		Keys:             []string{"DOWN"},
		ExpectScreenHash: "deadbeef",
	})
	if !errors.Is(err, ErrScreenChanged) {
		t.Fatalf("expected ErrScreenChanged, got %v", err)
	}
	h.mu.Lock()
	sentCount := len(h.lastSent)
	h.mu.Unlock()
	if sentCount != 0 {
		t.Fatalf("expected zero bytes sent on screen hash mismatch, sent %d", sentCount)
	}

	res, err := k.ConsoleSendWithOptions(ctx, jobID, ConsoleSendRequest{
		Keys:             []string{"DOWN"},
		DelayMS:          0,
		ExpectScreenHash: scr.ScreenHash,
		WaitSettleMS:     200,
	})
	if err != nil {
		t.Fatalf("ConsoleSendWithOptions DOWN: %v", err)
	}
	if !res.Changed || res.AfterScreenHash == scr.ScreenHash || res.Screen == nil {
		t.Fatalf("expected changed screen after DOWN, got %+v", res)
	}

	_, err = k.ConsoleSendWithOptions(ctx, jobID, ConsoleSendRequest{
		Keys:        []string{"ENTER"},
		Destructive: true,
	})
	if !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked for destructive send without allow_destructive, got %v", err)
	}

	_, _ = k.CancelJob(ctx, jobID, "switch to destructive")
	st2, err := k.StartJob(ctx, StartJobInput{
		DeviceID:         "menu-dev-1",
		BMCEndpoint:      "https://10.0.0.10",
		Intent:           "RAID delete",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatalf("StartJob 2: %v", err)
	}
	defer func() { _, _ = k.CancelJob(context.Background(), st2.Job.ID, "done") }()

	_, err = k.ConsoleSendWithOptions(ctx, st2.Job.ID, ConsoleSendRequest{
		Keys:        []string{"DOWN", "ENTER"},
		DelayMS:     0,
		Destructive: true,
	})
	if err != nil {
		t.Fatalf("expected destructive send allowed with allow_destructive=true, got %v", err)
	}
}

func TestConsoleSendSecretBlobRedactionAndEphemeralScreenshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	k, h, blobs, jobsDir := newMenuKernel(t)
	h.echoSecret = true

	st, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "sec-dev-1",
		BMCEndpoint:     "https://10.0.0.11",
		Intent:          "BIOS password entry",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := st.Job.ID
	defer func() { _, _ = k.CancelJob(context.Background(), jobID, "done") }()

	diskBlob, err := k.BlobPut(ctx, jobID, "disk.txt", []byte("NotSecretDisk1"), false)
	if err != nil {
		t.Fatalf("BlobPut disk: %v", err)
	}
	if _, err := k.ConsoleSendWithOptions(ctx, jobID, ConsoleSendRequest{SecretBlobID: diskBlob.ID}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected disk blob rejected as secret_blob_id, got %v", err)
	}

	secretText := "MegaBiosPass987!"
	secBlob, err := k.BlobPut(ctx, jobID, "bios-pass.txt", []byte(secretText), true)
	if err != nil {
		t.Fatalf("BlobPut secret: %v", err)
	}
	_, err = k.ConsoleSendWithOptions(ctx, jobID, ConsoleSendRequest{
		SecretBlobID: secBlob.ID,
		AppendEnter:  true,
		WaitSettleMS: 100,
	})
	if err != nil {
		t.Fatalf("ConsoleSendWithOptions secret: %v", err)
	}

	time.Sleep(50 * time.Millisecond)

	cread, err := k.ConsoleRead(ctx, jobID, 0, 50, "")
	if err != nil {
		t.Fatalf("ConsoleRead: %v", err)
	}
	if strings.Contains(cread.Text, secretText) {
		t.Fatalf("secret leaked in ConsoleRead: %q", cread.Text)
	}
	scr, err := k.ConsoleScreen(ctx, jobID, 80, 25, "")
	if err != nil {
		t.Fatalf("ConsoleScreen: %v", err)
	}
	if strings.Contains(scr.Text, secretText) {
		t.Fatalf("secret leaked in ConsoleScreen: %q", scr.Text)
	}
	rawPath := filepath.Join(jobsDir, jobID+".sol.raw")
	if rawBytes, err := os.ReadFile(rawPath); err == nil {
		if strings.Contains(string(rawBytes), secretText) {
			t.Fatalf("secret leaked in .sol.raw: %q", string(rawBytes))
		}
	}

	tr, err := k.ConsoleTrace(ctx, jobID, ConsoleTraceQuery{IncludeScreens: true})
	if err != nil {
		t.Fatalf("ConsoleTrace: %v", err)
	}
	md := RenderConsoleTraceMarkdown(tr)
	if strings.Contains(md, secretText) {
		t.Fatalf("secret leaked in ConsoleTrace markdown: %q", md)
	}

	beforeBlobs := len(blobs.List())
	ephem, err := k.ConsoleScreenshotWithOptions(ctx, jobID, redfish.ScreenshotCurrent, false, true)
	if err != nil {
		t.Fatalf("ConsoleScreenshotWithOptions ephemeral: %v", err)
	}
	if ephem.ImageBase64 == "" || ephem.Blob.ID != "" {
		t.Fatalf("expected inline-only ephemeral screenshot, got %+v", ephem)
	}
	if len(blobs.List()) != beforeBlobs {
		t.Fatalf("expected no blob persisted for ephemeral screenshot")
	}

	persisted, err := k.ConsoleScreenshotWithOptions(ctx, jobID, redfish.ScreenshotCurrent, false, false)
	if err != nil || persisted.Blob.ID == "" {
		t.Fatalf("expected persisted screenshot blob, got %+v err=%v", persisted, err)
	}
}

func TestConsoleTraceRingSQLitePersistenceAndSwitchMode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dbPath := filepath.Join(t.TempDir(), "shoal.db")
	db, err := sqlite.Open(ctx, sqlite.Options{Kind: sqlite.KindShoal, Path: dbPath})
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	traceStore, err := NewSQLiteConsoleTraceStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteConsoleTraceStore: %v", err)
	}
	jobStore, err := NewSQLiteJobStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteJobStore: %v", err)
	}

	k, _, _, _ := newMenuKernel(t, func(ko *KernelOptions) {
		ko.JobStore = jobStore
		ko.ConsoleTraceStore = traceStore
		ko.ConsoleTraceMaxSteps = 3
	})
	st, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "trace-dev-1",
		BMCEndpoint:     "https://10.0.0.12",
		Intent:          "trace test",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := st.Job.ID
	defer func() { _, _ = k.CancelJob(context.Background(), jobID, "done") }()

	for range 5 {
		if _, err := k.ConsoleScreen(ctx, jobID, 80, 25, ""); err != nil {
			t.Fatalf("ConsoleScreen: %v", err)
		}
	}

	doc, err := k.ConsoleTrace(ctx, jobID, ConsoleTraceQuery{IncludeScreens: false})
	if err != nil {
		t.Fatalf("ConsoleTrace: %v", err)
	}
	if !doc.Truncated || doc.DroppedSteps != 2 || len(doc.Steps) != 3 {
		t.Fatalf("expected truncated ring of 3 with 2 dropped, got %+v", doc)
	}
	if !strings.Contains(RenderConsoleTraceMarkdown(doc), "serial_tui") {
		t.Fatal("expected markdown trace to include access mode serial_tui")
	}

	k2, _, _, _ := newMenuKernel(t, func(ko *KernelOptions) {
		ko.JobStore = jobStore
		ko.ConsoleTraceStore = traceStore
		ko.ConsoleTraceMaxSteps = 10
	})
	reloaded, err := k2.ConsoleTrace(ctx, jobID, ConsoleTraceQuery{AfterStep: 2})
	if err != nil {
		t.Fatalf("ConsoleTrace reloaded: %v", err)
	}
	if len(reloaded.Steps) == 0 {
		t.Fatal("expected persisted trace steps reloaded from SQLite")
	}

	kSwitch, _, _, _ := newMenuKernel(t, func(ko *KernelOptions) {
		ko.JobStore = jobStore
		ko.ConsoleTraceStore = traceStore
		ko.StorageProfile = "switch"
		ko.ConsoleTraceMaxSteps = 10
	})
	stSw, err := kSwitch.StartJob(ctx, StartJobInput{
		DeviceID:        "switch-dev-1",
		BMCEndpoint:     "https://10.0.0.13",
		Intent:          "switch trace test",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob switch: %v", err)
	}
	defer func() { _, _ = kSwitch.CancelJob(context.Background(), stSw.Job.ID, "done") }()
	if _, err := kSwitch.ConsoleScreen(ctx, stSw.Job.ID, 80, 25, ""); err != nil {
		t.Fatalf("ConsoleScreen switch: %v", err)
	}
	var count int
	if err := db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM job_console_traces WHERE job_id = ?`, stSw.Job.ID).Scan(&count); err != nil {
		t.Fatalf("query job_console_traces: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected zero SQLite trace rows in switch profile, got %d", count)
	}
}

func TestConsoleDebugDirRedactsEchoedSecretAndConcurrentRace(t *testing.T) {
	dbgDir := t.TempDir()
	t.Setenv("SHOAL_SOL_DEBUG_DIR", dbgDir)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 256)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				_, _ = conn.Write(buf[:n])
			}
			if rerr != nil {
				return
			}
		}
	}()

	k, _, _, _ := newMenuKernel(t, func(ko *KernelOptions) {
		ko.NewSOLTransport = nil
		ko.SerialTransport = "tcp_sol"
	})

	st, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "race-dev-1",
		BMCEndpoint:     "https://10.0.0.14",
		SerialTarget:    ln.Addr().String(),
		Intent:          "race and debug dir test",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := st.Job.ID
	defer func() { _, _ = k.CancelJob(context.Background(), jobID, "done") }()

	secretText := "TopSecretDebugEcho77"
	secBlob, err := k.BlobPut(ctx, jobID, "dbg-pass.txt", []byte(secretText), true)
	if err != nil {
		t.Fatalf("BlobPut: %v", err)
	}
	if _, err := k.ConsoleSendWithOptions(ctx, jobID, ConsoleSendRequest{
		SecretBlobID: secBlob.ID,
		AppendEnter:  true,
		SerialTarget: ln.Addr().String(),
		WaitSettleMS: 150,
	}); err != nil {
		t.Fatalf("ConsoleSendWithOptions: %v", err)
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 5 {
				_, _ = k.ConsoleScreen(ctx, jobID, 80, 25, "")
				_, _ = k.ConsoleRead(ctx, jobID, 0, 10, "")
				_, _ = k.ConsoleTrace(ctx, jobID, ConsoleTraceQuery{})
			}
		})
	}
	wg.Wait()

	entries, err := os.ReadDir(dbgDir)
	if err != nil {
		t.Fatalf("ReadDir debug dir: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("expected at least one SOL debug file created in SHOAL_SOL_DEBUG_DIR")
	}
	sawRedacted := false
	for _, ent := range entries {
		data, err := os.ReadFile(filepath.Join(dbgDir, ent.Name()))
		if err != nil {
			t.Fatalf("ReadFile %s: %v", ent.Name(), err)
		}
		if strings.Contains(string(data), secretText) {
			t.Fatalf("secret leaked in debug file %s: %q", ent.Name(), string(data))
		}
		if strings.Contains(string(data), "[REDACTED]") {
			sawRedacted = true
		}
	}
	if !sawRedacted {
		t.Fatal("expected [REDACTED] marker in SOL debug file")
	}
}
