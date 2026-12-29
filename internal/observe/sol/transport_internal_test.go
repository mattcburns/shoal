// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSolDebugFileCapturesRawBytes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SHOAL_SOL_DEBUG_DIR", dir)

	dbg := solDebugFile("redfish", "https://172.16.21.202")
	if dbg == nil {
		t.Fatal("expected debug file when SHOAL_SOL_DEBUG_DIR set")
	}
	ar := &activityReader{r: strings.NewReader("\x1b[12;34Hpartial-no-newline"), tee: dbg}
	buf := make([]byte, 64)
	for {
		if _, err := ar.Read(buf); err != nil {
			break
		}
	}
	closeIfSet(dbg)

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ReadDir: %v entries=%d", err, len(entries))
	}
	name := entries[0].Name()
	if !strings.HasPrefix(name, "sol-redfish-https___172.16.21.202-") {
		t.Fatalf("unexpected capture name %q", name)
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "\x1b[12;34Hpartial-no-newline" {
		t.Fatalf("capture = %q", got)
	}
}

func TestSolDebugFileDisabledByDefault(t *testing.T) {
	t.Setenv("SHOAL_SOL_DEBUG_DIR", "")
	if dbg := solDebugFile("redfish", "x"); dbg != nil {
		t.Fatal("expected nil debug file when env empty")
	}
}

func TestScanLinesWithIdleFlushEmitsPrompt(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	defer func() { _ = pr.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch := make(chan string, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanLinesWithIdleFlush(ctx, pr, ch, 40*time.Millisecond)
	}()

	if _, err := pw.Write([]byte("ubuntu-sol login: ")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ch:
		if got != "ubuntu-sol login: " {
			t.Fatalf("got %q, want %q", got, "ubuntu-sol login: ")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for non-newline prompt flush")
	}

	cancel()
	_ = pw.Close()
	_ = pr.Close()
	<-done
}

func TestScanLinesWithIdleFlushHoldsIncompleteShoalMarker(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	defer func() { _ = pr.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch := make(chan string, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanLinesWithIdleFlush(ctx, pr, ch, 40*time.Millisecond)
	}()

	if _, err := pw.Write([]byte("SHOAL_DATA|req-1|0|1|abc")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ch:
		t.Fatalf("prematurely flushed incomplete marker: %q", got)
	case <-time.After(120 * time.Millisecond):
	}

	if _, err := pw.Write([]byte("def\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ch:
		if got != "SHOAL_DATA|req-1|0|1|abcdef" {
			t.Fatalf("got %q, want complete marker", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for completed marker line")
	}

	cancel()
	_ = pw.Close()
	_ = pr.Close()
	<-done
}
