// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestZeroFileRegionsAndVerifySamples(t *testing.T) {
	p := filepath.Join(t.TempDir(), "disk.img")
	const sz = 1 << 20
	dirty := make([]byte, sz)
	for i := range dirty {
		dirty[i] = 0xAA
	}
	if err := os.WriteFile(p, dirty, 0o600); err != nil {
		t.Fatal(err)
	}
	checked, nonZero, _, err := VerifyZeroSamples(p, sz, 6, 4096)
	if err != nil || checked != 6 || nonZero == 0 {
		t.Fatalf("expected non-zero samples on dirty image: checked=%d nonZero=%d err=%v", checked, nonZero, err)
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := zeroFileRegions(f, sz, true); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	checked, nonZero, offsets, err := VerifyZeroSamples(p, sz, 8, 4096)
	if err != nil || checked != 8 || nonZero != 0 || len(offsets) != 8 {
		t.Fatalf("expected all-zero samples: checked=%d nonZero=%d offsets=%v err=%v", checked, nonZero, offsets, err)
	}
}
