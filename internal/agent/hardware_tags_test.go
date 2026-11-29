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
	// Avoid colons in synthetic directory names so the test works on Windows too.
	nicDir := filepath.Join(sysRoot, "bus", "pci", "devices", "pci_0000_00_03_0")
	if err := os.MkdirAll(nicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nicDir, "class"), []byte("0x020000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nicDir, "vendor"), []byte("0x1af4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nicDir, "device"), []byte("0x1000\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	nvmeDir := filepath.Join(sysRoot, "block", "nvme0n1")
	_ = os.MkdirAll(nvmeDir, 0o755)

	tags := discoverHardwareTags(sysRoot)
	for _, want := range []string{"pci:1af4:1000", "nic:pci:1af4", "storage:nvme"} {
		if !slices.Contains(tags, want) {
			t.Fatalf("expected hardware tag %q in %v", want, tags)
		}
	}
}
