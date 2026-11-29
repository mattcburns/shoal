// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDiscoverHardwareTags(t *testing.T) {
	sysRoot := t.TempDir()
	// Create fake PCI network & storage devices + block devices.
	nicDir := filepath.Join(sysRoot, "bus", "pci", "devices", "0000:00:03.0")
	_ = os.MkdirAll(nicDir, 0o755)
	_ = os.WriteFile(filepath.Join(nicDir, "class"), []byte("0x020000\n"), 0o644)
	_ = os.WriteFile(filepath.Join(nicDir, "vendor"), []byte("0x1af4\n"), 0o644)
	_ = os.WriteFile(filepath.Join(nicDir, "device"), []byte("0x1000\n"), 0o644)

	nvmeDir := filepath.Join(sysRoot, "block", "nvme0n1")
	_ = os.MkdirAll(nvmeDir, 0o755)

	tags := discoverHardwareTags(sysRoot)
	for _, want := range []string{"pci:1af4:1000", "nic:pci:1af4", "storage:nvme"} {
		if !slices.Contains(tags, want) {
			t.Fatalf("expected hardware tag %q in %v", want, tags)
		}
	}
}
