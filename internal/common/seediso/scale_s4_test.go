// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestS4VirtualISOConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	liveDir := filepath.Join(dir, "live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 256<<10)
	for i := range payload {
		payload[i] = byte(i*13 + 7)
	}
	for name, body := range map[string][]byte{
		"vmlinuz":     payload,
		"initrd.gz":   payload[:64<<10],
		"efiboot.img": make([]byte, 4096),
	} {
		if err := os.WriteFile(filepath.Join(liveDir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	viso, err := ComposeVirtualISO(ComposeOptions{
		VolumeID:  "S4_VISO",
		LiveImage: &LiveImageConfig{Dir: liveDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = viso.Close() }()

	var kernelExt isoExtent
	for _, ext := range viso.extents {
		if filepath.Base(ext.path) == "vmlinuz" {
			kernelExt = ext
			break
		}
	}
	if kernelExt.path == "" {
		t.Fatal("missing disk-backed vmlinuz extent")
	}

	const readers = 100
	var wg sync.WaitGroup
	errCh := make(chan error, readers)
	start := time.Now()
	for i := range readers {
		rel := int64((i % 8) * 16384)
		off := kernelExt.start + rel
		want := payload[rel : rel+(32<<10)]
		wg.Go(func() {
			buf := make([]byte, 32<<10)
			n, err := viso.ReadAt(buf, off)
			if err != nil || n != len(buf) || !bytes.Equal(buf, want) {
				errCh <- os.ErrInvalid
				return
			}
			rd := viso.NewReader()
			defer rd.Close()
			if _, err := rd.Seek(off, io.SeekStart); err != nil {
				errCh <- err
				return
			}
			out := make([]byte, 32<<10)
			n2, err := io.ReadFull(rd, out)
			if err != nil || n2 != len(out) || !bytes.Equal(out, want) {
				errCh <- os.ErrInvalid
			}
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("100 concurrent VirtualISO readers stalled")
	}
	if time.Since(start) > 20*time.Second {
		t.Fatal("VirtualISO concurrent reads exceeded stall budget")
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	viso.mu.RLock()
	cachedFDs := len(viso.files)
	viso.mu.RUnlock()
	if cachedFDs == 0 {
		t.Fatal("expected disk-backed FD to be cached")
	}
}

func BenchmarkS4VirtualISOConcurrentRead(b *testing.B) {
	dir := b.TempDir()
	liveDir := filepath.Join(dir, "live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		b.Fatal(err)
	}
	payload := make([]byte, 256<<10)
	for i := range payload {
		payload[i] = byte(i)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "vmlinuz"), payload, 0o644); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "initrd.gz"), payload[:4096], 0o644); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "efiboot.img"), make([]byte, 4096), 0o644); err != nil {
		b.Fatal(err)
	}
	viso, err := ComposeVirtualISO(ComposeOptions{
		VolumeID:  "S4_BENCH",
		LiveImage: &LiveImageConfig{Dir: liveDir},
	})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = viso.Close() }()
	var readOff int64
	for _, ext := range viso.extents {
		if filepath.Base(ext.path) == "vmlinuz" {
			readOff = ext.start
			break
		}
	}
	b.ResetTimer()
	for range b.N {
		var wg sync.WaitGroup
		errCh := make(chan error, 100)
		for range 100 {
			wg.Go(func() {
				buf := make([]byte, 32<<10)
				if _, err := viso.ReadAt(buf, readOff); err != nil {
					errCh <- err
				}
			})
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			b.Fatal(err)
		}
	}
}
