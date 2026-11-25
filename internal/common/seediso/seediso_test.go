package seediso_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/seediso"
)

func TestBuildAndVerifyISO9660Layout(t *testing.T) {
	planBytes := []byte(`{"job_id":"j1","steps":[{"phase":"IMAGE_WRITE","builtin":"simulate"}]}`)
	img, err := seediso.Build("SHOAL_SEED", map[string][]byte{
		"plan.json": planBytes,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(img)%2048 != 0 {
		t.Fatalf("image size %d not sector-aligned", len(img))
	}

	// Verify PVD at sector 16.
	pvd := img[16*2048 : 17*2048]
	if pvd[0] != 1 || string(pvd[1:6]) != "CD001" || pvd[6] != 1 {
		t.Fatalf("invalid PVD header: type=%d id=%q ver=%d", pvd[0], string(pvd[1:6]), pvd[6])
	}
	if got := string(bytes.TrimSpace(pvd[40:72])); got != "SHOAL_SEED" {
		t.Fatalf("volume id=%q want SHOAL_SEED", got)
	}
	volSectors := binary.LittleEndian.Uint32(pvd[80:84])
	if int(volSectors)*2048 != len(img) {
		t.Fatalf("PVD sectors=%d image bytes=%d", volSectors, len(img))
	}

	// Verify Volume Descriptor Set Terminator at sector 17.
	term := img[17*2048 : 18*2048]
	if term[0] != 255 || string(term[1:6]) != "CD001" {
		t.Fatalf("invalid terminator: type=%d id=%q", term[0], string(term[1:6]))
	}

	// Walk root directory at sector 20 and locate PLAN.JSON;1.
	root := img[20*2048 : 21*2048]
	off := 0
	found := false
	for off < len(root) && root[off] != 0 {
		recLen := int(root[off])
		idLen := int(root[off+32])
		name := string(root[off+33 : off+33+idLen])
		if name == "PLAN.JSON;1" {
			lba := binary.LittleEndian.Uint32(root[off+2 : off+6])
			size := binary.LittleEndian.Uint32(root[off+10 : off+14])
			data := img[int(lba)*2048 : int(lba)*2048+int(size)]
			if !bytes.Equal(data, planBytes) {
				t.Fatalf("file data=%q want %q", data, planBytes)
			}
			found = true
			break
		}
		off += recLen
	}
	if !found {
		t.Fatal("PLAN.JSON;1 not found in root directory")
	}
}

func TestWriteFile(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "seeds", "job1.iso")
	if err := seediso.WriteFile(dst, "SHOAL_SEED", map[string][]byte{"plan.json": []byte(`{"steps":[]}`)}); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	st, err := os.Stat(dst)
	if err != nil || st.Size() == 0 {
		t.Fatalf("stat: %v size=%v", err, st)
	}
}
