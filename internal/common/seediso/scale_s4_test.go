// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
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
		payload[i] = byte(i)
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

	const readers = 100
	var wg sync.WaitGroup
	errCh := make(chan error, readers)
	start := time.Now()
	for i := range readers {
		off := int64((i % 32) * 2048)
		wg.Go(func() {
			buf := make([]byte, 32<<10)
			if _, err := viso.ReadAt(buf, off); err != nil {
				errCh <- err
				return
			}
			rd := viso.NewReader()
			defer rd.Close()
			out := make([]byte, 64<<10)
			if _, err := rd.Read(out); err != nil {
				errCh <- err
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
}

func BenchmarkS4VirtualISOConcurrentRead(b *testing.B) {
	dir := b.TempDir()
	liveDir := filepath.Join(dir, "live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		b.Fatal(err)
	}
	payload := make([]byte, 256<<10)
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
	b.ResetTimer()
	for range b.N {
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				buf := make([]byte, 32<<10)
				_, _ = viso.ReadAt(buf, 16*sectorSize)
			})
		}
		wg.Wait()
	}
}
