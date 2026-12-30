// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestVirtualISOConcurrentReadsReuseBackingFD(t *testing.T) {
	dir := t.TempDir()
	liveDir := filepath.Join(dir, "live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, payload := range map[string][]byte{
		"vmlinuz":     []byte("KERNEL-CONCURRENT-READ"),
		"initrd.gz":   []byte("INITRD-CONCURRENT-READ"),
		"efiboot.img": make([]byte, 4096),
	} {
		if err := os.WriteFile(filepath.Join(liveDir, name), payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	viso, err := ComposeVirtualISO(ComposeOptions{
		VolumeID:  "S1_FD",
		LiveImage: &LiveImageConfig{Dir: liveDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = viso.Close() }()

	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	var diskOff int64 = -1
	for _, ext := range viso.extents {
		if ext.path != "" && ext.end-ext.start >= 22 {
			diskOff = ext.start
			break
		}
	}
	if diskOff < 0 {
		t.Fatal("expected at least one disk-backed extent in VirtualISO")
	}
	for range 8 {
		wg.Go(func() {
			buf := make([]byte, 22)
			if _, err := viso.ReadAt(buf, diskOff); err != nil {
				errCh <- err
				return
			}
			rd := viso.NewReader()
			defer rd.Close()
			if _, err := rd.Seek(diskOff, 0); err != nil {
				errCh <- err
				return
			}
			out := make([]byte, 22)
			if _, err := rd.Read(out); err != nil {
				errCh <- err
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	viso.mu.RLock()
	openBefore := len(viso.files)
	viso.mu.RUnlock()
	if openBefore == 0 {
		t.Fatal("expected backing file FD to be cached in viso.files")
	}
	if err := viso.Close(); err != nil {
		t.Fatal(err)
	}
	viso.mu.RLock()
	openAfter := len(viso.files)
	viso.mu.RUnlock()
	if openAfter != 0 {
		t.Fatalf("expected backing FDs closed after Close, got %d", openAfter)
	}
	if _, err := viso.ReadAt(make([]byte, 8), 0); err == nil {
		t.Fatal("expected read after Close to fail")
	}
}

func TestVirtualISOCloseWaitsForActiveReader(t *testing.T) {
	dir := t.TempDir()
	liveDir := filepath.Join(dir, "live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("ACTIVE-READER-SURVIVES-CLOSE")
	for name, body := range map[string][]byte{
		"vmlinuz":     payload,
		"initrd.gz":   []byte("INITRD"),
		"efiboot.img": make([]byte, 4096),
	} {
		if err := os.WriteFile(filepath.Join(liveDir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	viso, err := ComposeVirtualISO(ComposeOptions{
		VolumeID:  "S1_ACTIVE",
		LiveImage: &LiveImageConfig{Dir: liveDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	var targetOff int64 = -1
	for _, ext := range viso.extents {
		if filepath.Base(ext.path) == "vmlinuz" {
			targetOff = ext.start
			break
		}
	}
	if targetOff < 0 {
		t.Fatal("missing vmlinuz extent")
	}
	rd := viso.NewReader()
	if _, err := rd.Seek(targetOff, 0); err != nil {
		t.Fatal(err)
	}
	if err := viso.Close(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(payload))
	n, err := rd.Read(buf)
	if err != nil || n != len(payload) || !bytes.Equal(buf, payload) {
		t.Fatalf("active reader failed after Close: n=%d err=%v got=%q", n, err, string(buf))
	}
	if err := rd.Close(); err != nil {
		t.Fatal(err)
	}
	viso.mu.RLock()
	left := len(viso.files)
	viso.mu.RUnlock()
	if left != 0 {
		t.Fatalf("expected backing FDs closed after last reader closed, got %d", left)
	}
}
