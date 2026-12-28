// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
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
	for range 8 {
		wg.Go(func() {
			buf := make([]byte, 64)
			if _, err := viso.ReadAt(buf, 16*sectorSize); err != nil {
				errCh <- err
				return
			}
			rd := viso.NewReader()
			defer rd.Close()
			out := make([]byte, 2048)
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
	if err := viso.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := viso.ReadAt(make([]byte, 8), 0); err == nil {
		t.Fatal("expected read after Close to fail")
	}
}
