// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIndexAndOverlayVirtualISO_DualAndUEFIOnly(t *testing.T) {
	dir := t.TempDir()
	// Create a synthetic dual-boot base ISO on disk via BuildBootableVirtualISO.
	liveDir := filepath.Join(dir, "live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(liveDir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("vmlinuz", []byte("FAKE_KERNEL_PAYLOAD_1234567890"))
	mustWrite("initrd.gz", []byte("FAKE_INITRD_PAYLOAD"))
	mustWrite("efiboot.img", make([]byte, 4096))
	mustWrite("isolinux.bin", make([]byte, 2048))
	mustWrite("ldlinux.c32", []byte("LDLINUX"))

	baseVirt, err := ComposeVirtualISO(ComposeOptions{
		VolumeID:  "VENDOR_ESX",
		LiveImage: &LiveImageConfig{Dir: liveDir},
		Overlays: []OverlayFile{
			{ISOPath: "boot.cfg", Data: []byte("kernelopt=runweasel\n")},
		},
	})
	if err != nil {
		t.Fatalf("ComposeVirtualISO: %v", err)
	}
	baseISOPath := filepath.Join(dir, "vendor.iso")
	if err := baseVirt.WriteToFile(baseISOPath); err != nil {
		t.Fatalf("WriteToFile: %v", err)
	}

	idx, err := IndexISO(baseISOPath)
	if err != nil {
		t.Fatalf("IndexISO: %v", err)
	}
	if idx.VolumeID != "VENDOR_ESX" {
		t.Fatalf("VolumeID = %q, want VENDOR_ESX", idx.VolumeID)
	}
	if idx.BIOSBoot == nil || idx.UEFIBoot == nil {
		t.Fatalf("expected both BIOSBoot and UEFIBoot, got bios=%+v uefi=%+v", idx.BIOSBoot, idx.UEFIBoot)
	}

	origCfg, err := ReadIndexedFile(idx, "BOOT.CFG", 4096)
	if err != nil {
		t.Fatalf("ReadIndexedFile: %v", err)
	}
	if string(origCfg) != "kernelopt=runweasel\n" {
		t.Fatalf("origCfg = %q", string(origCfg))
	}

	// Overlay patched boot.cfg + nested /efi/boot/boot.cfg + /KS.CFG zero-copy!
	overlaid, err := ComposeVirtualISO(ComposeOptions{
		BaseISO: idx,
		Overlays: []OverlayFile{
			{ISOPath: "BOOT.CFG", Data: []byte("kernelopt=runweasel ks=cdrom:/KS.CFG\n")},
			{ISOPath: "efi/boot/boot.cfg", Data: []byte("kernelopt=ks=cdrom:/KS.CFG\n")},
			{ISOPath: "KS.CFG", Data: []byte("vmaccepteula\nreboot\n")},
		},
	})
	if err != nil {
		t.Fatalf("ComposeVirtualISO: %v", err)
	}

	// Re-index the in-memory VirtualISO directly via ReadAt!
	ovIdx, err := IndexReaderAt(overlaid, overlaid.Size(), "")
	if err != nil {
		t.Fatalf("IndexReaderAt overlaid: %v", err)
	}
	if ovIdx.BIOSBoot == nil || ovIdx.UEFIBoot == nil {
		t.Fatalf("overlaid lost boot entries: bios=%+v uefi=%+v", ovIdx.BIOSBoot, ovIdx.UEFIBoot)
	}

	// Verify unchanged kernel payload still reads accurately via fileOffset slice from base ISO.
	var foundKS, foundNested, foundKernel bool
	for _, f := range ovIdx.Files {
		buf := make([]byte, f.Size)
		if _, err := overlaid.ReadAt(buf, f.Offset); err != nil {
			t.Fatalf("ReadAt %s: %v", f.Path, err)
		}
		switch f.Path {
		case "KS.CFG":
			foundKS = true
			if string(buf) != "vmaccepteula\nreboot\n" {
				t.Fatalf("KS.CFG = %q", string(buf))
			}
		case "EFI/BOOT/BOOT.CFG":
			foundNested = true
			if string(buf) != "kernelopt=ks=cdrom:/KS.CFG\n" {
				t.Fatalf("EFI/BOOT/BOOT.CFG = %q", string(buf))
			}
		case "BOOT/VMLINUZ":
			foundKernel = true
			if string(buf) != "FAKE_KERNEL_PAYLOAD_1234567890" {
				t.Fatalf("VMLINUZ payload mismatch: %q", string(buf))
			}
		}
	}
	if !foundKS || !foundNested || !foundKernel {
		t.Fatalf("missing expected files in overlaid ISO: ks=%v nested=%v kernel=%v (files=%+v)", foundKS, foundNested, foundKernel, ovIdx.Files)
	}
}

func TestComposeVirtualISO_Level3MultiExtentOver4GiB(t *testing.T) {
	// Verify >4 GiB file produces ISO9660 Level 3 multi-extent directory records without allocating 5 GB on disk.
	const fiveGiB int64 = 5 * (1 << 30)
	viso, err := ComposeVirtualISO(ComposeOptions{
		VolumeID: "WIN_STREAM",
		Overlays: []OverlayFile{
			{ISOPath: "images/windows.raw.gz", DiskPath: "/nonexistent/mock.raw.gz", Size: fiveGiB},
			{ISOPath: "shoal/meta.json", Data: []byte(`{"hostname":"win-01"}`)},
		},
	})
	if err != nil {
		t.Fatalf("ComposeVirtualISO >4GiB: %v", err)
	}
	idx, err := IndexReaderAt(viso, viso.Size(), "")
	if err != nil {
		t.Fatalf("IndexReaderAt >4GiB: %v", err)
	}
	var gotSize int64
	for _, f := range idx.Files {
		if f.Path == "IMAGES/WINDOWS.RAW.GZ" {
			gotSize = f.Size
		}
	}
	if gotSize != fiveGiB {
		t.Fatalf("multi-extent indexed size = %d, want %d", gotSize, fiveGiB)
	}
}
