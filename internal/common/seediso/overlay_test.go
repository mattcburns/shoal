// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestIndexAndOverlayVirtualISO_DualAndUEFIOnly(t *testing.T) {
	dir := t.TempDir()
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
	defer func() { _ = baseVirt.Close() }()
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
	defer func() { _ = overlaid.Close() }()

	ovIdx, err := IndexReaderAt(overlaid, overlaid.Size(), "")
	if err != nil {
		t.Fatalf("IndexReaderAt overlaid: %v", err)
	}
	if ovIdx.BIOSBoot == nil || ovIdx.UEFIBoot == nil {
		t.Fatalf("overlaid lost boot entries: bios=%+v uefi=%+v", ovIdx.BIOSBoot, ovIdx.UEFIBoot)
	}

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
	defer func() { _ = viso.Close() }()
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

func TestComposeVirtualISO_ReaderAtOnly(t *testing.T) {
	dir := t.TempDir()
	liveDir := filepath.Join(dir, "live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(liveDir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("vmlinuz", []byte("READERAT_KERNEL_PAYLOAD"))
	mustWrite("initrd.gz", []byte("READERAT_INITRD"))
	mustWrite("efiboot.img", make([]byte, 4096))
	mustWrite("isolinux.bin", make([]byte, 2048))
	mustWrite("ldlinux.c32", []byte("LDLINUX"))

	baseVirt, err := ComposeVirtualISO(ComposeOptions{
		VolumeID:  "PT_BASE",
		LiveImage: &LiveImageConfig{Dir: liveDir},
	})
	if err != nil {
		t.Fatalf("ComposeVirtualISO base: %v", err)
	}
	defer func() { _ = baseVirt.Close() }()

	idx, err := IndexReaderAt(baseVirt, baseVirt.Size(), "")
	if err != nil {
		t.Fatalf("IndexReaderAt: %v", err)
	}
	if idx.Path != "" || idx.ReaderAt == nil {
		t.Fatalf("expected ReaderAt-only index, got path=%q readerAt=%v", idx.Path, idx.ReaderAt)
	}

	overlayData := []byte("STREAMED_BY_READERAT_OVERLAY")
	composed, err := ComposeVirtualISO(ComposeOptions{
		BaseISO: idx,
		Overlays: []OverlayFile{
			{ISOPath: "images/pt.bin", ReaderAt: &bytesReaderAt{data: overlayData}, Size: int64(len(overlayData))},
		},
	})
	if err != nil {
		t.Fatalf("ComposeVirtualISO ReaderAt-only: %v", err)
	}
	defer func() { _ = composed.Close() }()
	outIdx, err := IndexReaderAt(composed, composed.Size(), "")
	if err != nil {
		t.Fatalf("IndexReaderAt composed: %v", err)
	}
	gotKernel, err := ReadIndexedFile(outIdx, "BOOT/VMLINUZ", 4096)
	if err != nil || string(gotKernel) != "READERAT_KERNEL_PAYLOAD" {
		t.Fatalf("kernel mismatch: got=%q err=%v", string(gotKernel), err)
	}
	gotOverlay, err := ReadIndexedFile(outIdx, "IMAGES/PT.BIN", 4096)
	if err != nil || !bytes.Equal(gotOverlay, overlayData) {
		t.Fatalf("overlay mismatch: got=%q err=%v", string(gotOverlay), err)
	}
}

type bytesReaderAt struct {
	data []byte
}

func (b *bytesReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(b.data)) {
		return 0, os.ErrNotExist
	}
	return copy(p, b.data[off:]), nil
}

func TestComposeVirtualISO_UEFIOnlyLiveImage(t *testing.T) {
	dir := t.TempDir()
	for name, b := range map[string][]byte{
		"vmlinuz":     []byte("ARM64_KERNEL"),
		"initrd.gz":   []byte("ARM64_INITRD"),
		"efiboot.img": make([]byte, 4096),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	viso, err := ComposeVirtualISO(ComposeOptions{
		VolumeID:  "SHOAL_ARM64",
		LiveImage: &LiveImageConfig{Dir: dir},
	})
	if err != nil {
		t.Fatalf("ComposeVirtualISO UEFI-only: %v", err)
	}
	defer func() { _ = viso.Close() }()
	idx, err := IndexReaderAt(viso, viso.Size(), "")
	if err != nil {
		t.Fatalf("IndexReaderAt UEFI-only: %v", err)
	}
	if idx.BIOSBoot != nil {
		t.Fatalf("expected nil BIOSBoot for UEFI-only live image, got %+v", idx.BIOSBoot)
	}
	if idx.UEFIBoot == nil {
		t.Fatalf("expected non-nil UEFIBoot for UEFI-only live image")
	}
}

func TestH5EmbeddedEFICfgDetection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
		want   bool
	}{
		{name: "boot_cfg", marker: "BOOT    CFG", want: true},
		{name: "grub_cfg", marker: "GRUB    CFG", want: true},
		{name: "plain_efi", marker: "EFIBOOTX64", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			efiImg := make([]byte, 4096)
			copy(efiImg[128:], tc.marker)
			for name, b := range map[string][]byte{
				"vmlinuz":     []byte("KERNEL"),
				"initrd.gz":   []byte("INITRD"),
				"efiboot.img": efiImg,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			viso, err := ComposeVirtualISO(ComposeOptions{
				VolumeID:  "EFI_DETECT",
				LiveImage: &LiveImageConfig{Dir: dir},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = viso.Close() }()
			idx, err := IndexReaderAt(viso, viso.Size(), "")
			if err != nil {
				t.Fatal(err)
			}
			if idx.EmbeddedEFICfg != tc.want {
				t.Fatalf("EmbeddedEFICfg=%t, want %t", idx.EmbeddedEFICfg, tc.want)
			}
		})
	}
}
