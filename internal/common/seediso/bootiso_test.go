package seediso_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/seediso"
)

func TestBuildBootableVirtualISOElToritoAndSeek(t *testing.T) {
	bkDir := t.TempDir()
	mustWrite := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bkDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("vmlinuz", []byte("FAKE-VMLINUZ-KERNEL-DATA"))
	mustWrite("initrd.gz", []byte("FAKE-INITRD-GZ-DATA"))
	mustWrite("efiboot.img", make([]byte, 4096))
	mustWrite("isolinux.bin", make([]byte, 2048))
	mustWrite("ldlinux.c32", []byte("FAKE-LDLINUX"))
	mustWrite("filesystem.squashfs", []byte("FAKE-SQUASHFS-ROOTFS"))

	tarPath := filepath.Join(t.TempDir(), "perccli.tar")
	tarPayload := []byte("FAKE-CONTAINER-TARBALL-BYTES")
	if err := os.WriteFile(tarPath, tarPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	planBytes := []byte(`{"steps":[{"phase":"RAID","image":"nexus/perccli:1"}]}`)

	viso, err := seediso.BuildBootableVirtualISO("SHOAL_LIVE", seediso.LiveImageConfig{Dir: bkDir}, []seediso.FileSource{
		{Name: "plan.json", Data: planBytes},
		{Name: "img-0.tar", Path: tarPath},
	})
	if err != nil {
		t.Fatalf("BuildBootableVirtualISO: %v", err)
	}
	if viso.Size()%2048 != 0 {
		t.Fatalf("size %d not sector-aligned", viso.Size())
	}

	// Read entire VirtualISO via NewReader and verify El Torito descriptors.
	r := viso.NewReader()
	defer r.Close()
	full, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if int64(len(full)) != viso.Size() {
		t.Fatalf("read %d != Size() %d", len(full), viso.Size())
	}

	// Sector 16: PVD
	pvd := full[16*2048 : 17*2048]
	if pvd[0] != 1 || string(pvd[1:6]) != "CD001" {
		t.Fatalf("bad PVD")
	}
	// Sector 17: El Torito Boot Record
	bootRec := full[17*2048 : 18*2048]
	if bootRec[0] != 0 || string(bootRec[1:6]) != "CD001" || !strings.HasPrefix(string(bootRec[7:39]), "EL TORITO SPECIFICATION") {
		t.Fatalf("bad El Torito Boot Record: type=%d id=%q", bootRec[0], string(bootRec[7:30]))
	}
	catLBA := binary.LittleEndian.Uint32(bootRec[71:75])
	if catLBA != 21 {
		t.Fatalf("catalog LBA=%d want 21", catLBA)
	}
	// Sector 21: El Torito Boot Catalog (Validation + BIOS + UEFI section)
	cat := full[21*2048 : 22*2048]
	if cat[0] != 0x01 || cat[30] != 0x55 || cat[31] != 0xAA {
		t.Fatalf("bad El Torito validation entry")
	}
	var sum uint16
	for i := 0; i < 32; i += 2 {
		sum += binary.LittleEndian.Uint16(cat[i : i+2])
	}
	if sum != 0 {
		t.Fatalf("El Torito validation checksum non-zero: 0x%x", sum)
	}
	if cat[32] != 0x88 || cat[64] != 0x91 || cat[65] != 0xEF || cat[96] != 0x88 {
		t.Fatalf("missing BIOS (0x88) or UEFI (0x91/0xEF/0x88) catalog entries")
	}

	// Verify random-access Seek (as http.ServeContent does for Range requests).
	if !bytes.Contains(full, planBytes) || !bytes.Contains(full, tarPayload) || !bytes.Contains(full, []byte("FAKE-SQUASHFS-ROOTFS")) {
		t.Fatal("missing expected file payloads in virtual ISO")
	}
	idx := int64(bytes.Index(full, tarPayload))
	if _, err := r.Seek(idx, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	gotSlice := make([]byte, len(tarPayload))
	if _, err := io.ReadFull(r, gotSlice); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotSlice, tarPayload) {
		t.Fatalf("seek read=%q want %q", gotSlice, tarPayload)
	}

	// Verify debug dump WriteToFile works.
	dbgOut := filepath.Join(t.TempDir(), "debug.iso")
	if err := viso.WriteToFile(dbgOut); err != nil {
		t.Fatalf("WriteToFile: %v", err)
	}
	if st, err := os.Stat(dbgOut); err != nil || st.Size() != viso.Size() {
		t.Fatalf("debug dump stat: err=%v size=%v", err, st)
	}
	if !strings.Contains(viso.LayoutSummary(), "/boot/vmlinuz") || !strings.Contains(viso.LayoutSummary(), "/plan.json") {
		t.Fatalf("unexpected layout summary:\n%s", viso.LayoutSummary())
	}
}
