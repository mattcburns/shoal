// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func buildSyntheticUDFWindowsISO(t *testing.T) (isoBytes []byte, efisysNoPromptRBA uint32) {
	t.Helper()
	const (
		totalSectors = 275
		pvdSec       = 16
		elToritoSec  = 17
		beaSec       = 18
		nsrSec       = 19
		teaSec       = 20
		catSec       = 21
		mainVDSStart = 32
		partStart    = 200
		avdpSec      = 256
		tagSerial    = uint16(1)
	)
	img := make([]byte, totalSectors*sectorSize)
	putSec := func(sec uint32, b []byte) {
		copy(img[int(sec)*sectorSize:int(sec+1)*sectorSize], b)
	}

	pvd := make([]byte, sectorSize)
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	copy(pvd[40:72], "CCCOMA_X64FRE_EN-US_DV9         ")
	binary.LittleEndian.PutUint32(pvd[156+2:156+6], 22)
	binary.LittleEndian.PutUint32(pvd[156+10:156+14], sectorSize)
	putSec(pvdSec, pvd)

	br := make([]byte, sectorSize)
	br[0] = 0
	copy(br[1:6], "CD001")
	br[6] = 1
	copy(br[7:39], "EL TORITO SPECIFICATION")
	binary.LittleEndian.PutUint32(br[71:75], catSec)
	putSec(elToritoSec, br)

	bea := make([]byte, sectorSize)
	copy(bea[1:6], "BEA01")
	bea[6] = 1
	putSec(beaSec, bea)

	nsr := make([]byte, sectorSize)
	copy(nsr[1:6], "NSR02")
	nsr[6] = 1
	putSec(nsrSec, nsr)

	tea := make([]byte, sectorSize)
	copy(tea[1:6], "TEA01")
	tea[6] = 1
	putSec(teaSec, tea)

	efiSysLBN := uint32(10)
	efiNoPromptLBN := uint32(11)
	wimLBN := uint32(12)
	efiSysRBA := partStart + efiSysLBN
	efisysNoPromptRBA = partStart + efiNoPromptLBN

	cat := make([]byte, sectorSize)
	cat[0] = 0x01
	cat[1] = 0xEF
	cat[30] = 0x55
	cat[31] = 0xAA
	cat[32] = 0x88
	binary.LittleEndian.PutUint16(cat[38:40], 4)
	binary.LittleEndian.PutUint32(cat[40:44], efiSysRBA)
	putSec(catSec, cat)

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	putSec(partStart+efiSysLBN, []byte("EFI-PROMPT-IMAGE"))
	putSec(partStart+efiNoPromptLBN, []byte("EFI-NOPROMPT-IMG"))
	wimData := []byte("MSWIM-ORIGINAL-INSTALL-PAYLOAD-0123456789")
	putSec(partStart+wimLBN, wimData)

	putSec(partStart+13, encodeUDFFE(5, 16, []udfShortAD{{length: 16, pos: efiSysLBN}}, tagSerial, 13, now))
	putSec(partStart+14, encodeUDFFE(5, 16, []udfShortAD{{length: 16, pos: efiNoPromptLBN}}, tagSerial, 14, now))
	putSec(partStart+15, encodeUDFFE(5, uint64(len(wimData)), []udfShortAD{{length: uint32(len(wimData)), pos: wimLBN}}, tagSerial, 15, now))

	bootFIDs := encodeUDFFID(udfFIDEntry{name: "efisys.bin", fileChar: 0, icb: udfLongAD{length: sectorSize, lbn: 13}}, tagSerial, 16)
	bootFIDs = append(bootFIDs, encodeUDFFID(udfFIDEntry{name: "efisys_noprompt.bin", fileChar: 0, icb: udfLongAD{length: sectorSize, lbn: 14}}, tagSerial, 16)...)
	putSec(partStart+16, bootFIDs)
	putSec(partStart+17, encodeUDFFE(4, uint64(len(bootFIDs)), []udfShortAD{{length: uint32(len(bootFIDs)), pos: 16}}, tagSerial, 17, now))

	msFIDs := encodeUDFFID(udfFIDEntry{name: "boot", fileChar: 0x02, icb: udfLongAD{length: sectorSize, lbn: 17}}, tagSerial, 18)
	putSec(partStart+18, msFIDs)
	putSec(partStart+19, encodeUDFFE(4, uint64(len(msFIDs)), []udfShortAD{{length: uint32(len(msFIDs)), pos: 18}}, tagSerial, 19, now))

	efiFIDs := encodeUDFFID(udfFIDEntry{name: "microsoft", fileChar: 0x02, icb: udfLongAD{length: sectorSize, lbn: 19}}, tagSerial, 20)
	putSec(partStart+20, efiFIDs)
	putSec(partStart+21, encodeUDFFE(4, uint64(len(efiFIDs)), []udfShortAD{{length: uint32(len(efiFIDs)), pos: 20}}, tagSerial, 21, now))

	srcFIDs := encodeUDFFID(udfFIDEntry{name: "install.wim", fileChar: 0, icb: udfLongAD{length: sectorSize, lbn: 15}}, tagSerial, 22)
	putSec(partStart+22, srcFIDs)
	putSec(partStart+23, encodeUDFFE(4, uint64(len(srcFIDs)), []udfShortAD{{length: uint32(len(srcFIDs)), pos: 22}}, tagSerial, 23, now))

	rootFIDs := encodeUDFFID(udfFIDEntry{name: "efi", fileChar: 0x02, icb: udfLongAD{length: sectorSize, lbn: 21}}, tagSerial, 2)
	rootFIDs = append(rootFIDs, encodeUDFFID(udfFIDEntry{name: "sources", fileChar: 0x02, icb: udfLongAD{length: sectorSize, lbn: 23}}, tagSerial, 2)...)
	putSec(partStart+2, rootFIDs)
	putSec(partStart+1, encodeUDFFE(4, uint64(len(rootFIDs)), []udfShortAD{{length: uint32(len(rootFIDs)), pos: 2}}, tagSerial, 1, now))

	fsd := make([]byte, sectorSize)
	putUDFLongAD(fsd[400:416], udfLongAD{length: sectorSize, lbn: 1})
	finalizeUDFTag(fsd, udfTagFSD, tagSerial, 0)
	putSec(partStart+0, fsd)

	udfPVD := make([]byte, sectorSize)
	copy(udfPVD[24:56], encodeOSTADString("WIN_SETUP_UDF"))
	finalizeUDFTag(udfPVD, udfTagPVD, tagSerial, mainVDSStart)
	putSec(mainVDSStart, udfPVD)

	pd := make([]byte, sectorSize)
	binary.LittleEndian.PutUint16(pd[22:24], 0)
	binary.LittleEndian.PutUint32(pd[188:192], partStart)
	binary.LittleEndian.PutUint32(pd[192:196], avdpSec-partStart)
	finalizeUDFTag(pd, udfTagPD, tagSerial, mainVDSStart+1)
	putSec(mainVDSStart+1, pd)

	lvd := make([]byte, sectorSize)
	binary.LittleEndian.PutUint32(lvd[212:216], sectorSize)
	putUDFLongAD(lvd[248:264], udfLongAD{length: sectorSize, lbn: 0})
	finalizeUDFTag(lvd, udfTagLVD, tagSerial, mainVDSStart+2)
	putSec(mainVDSStart+2, lvd)

	avdp := make([]byte, sectorSize)
	binary.LittleEndian.PutUint32(avdp[16:20], 4*sectorSize)
	binary.LittleEndian.PutUint32(avdp[20:24], mainVDSStart)
	finalizeUDFTag(avdp, udfTagAVDP, tagSerial, avdpSec)
	putSec(avdpSec, avdp)

	return img, efisysNoPromptRBA
}

func TestD4UDF102OverlayAndNoPromptPatch(t *testing.T) {
	baseBytes, wantNoPromptRBA := buildSyntheticUDFWindowsISO(t)
	basePath := filepath.Join(t.TempDir(), "winsetup.iso")
	if err := os.WriteFile(basePath, baseBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	idx, err := IndexISO(basePath)
	if err != nil {
		t.Fatalf("IndexISO: %v", err)
	}
	if !idx.IsUDF || idx.UDF == nil {
		t.Fatalf("expected IsUDF=true, got %+v", idx)
	}
	if idx.NoPromptBootPath != "efi/microsoft/boot/efisys_noprompt.bin" {
		t.Fatalf("unexpected NoPromptBootPath=%q", idx.NoPromptBootPath)
	}

	autounattend := []byte(`<?xml version="1.0"?><unattend><settings pass="windowsPE"/></unattend>`)
	customData := []byte("CUSTOM-NESTED-PAYLOAD")
	viso, err := ComposeVirtualISO(ComposeOptions{
		BaseISO: idx,
		Overlays: []OverlayFile{
			{ISOPath: "autounattend.xml", Data: autounattend},
			{ISOPath: "sources/custom.txt", Data: customData},
		},
	})
	if err != nil {
		t.Fatalf("ComposeVirtualISO UDF: %v", err)
	}
	defer func() { _ = viso.Close() }()

	reIdx, err := IndexReaderAt(viso, viso.Size(), "")
	if err != nil {
		t.Fatalf("IndexReaderAt composed UDF: %v", err)
	}
	if !reIdx.IsUDF || reIdx.UEFIBoot == nil {
		t.Fatalf("re-indexed UDF missing metadata: %+v", reIdx)
	}
	if reIdx.UEFIBoot.LoadRBA != wantNoPromptRBA {
		t.Fatalf("UEFIBoot.LoadRBA=%d, want efisys_noprompt.bin RBA %d", reIdx.UEFIBoot.LoadRBA, wantNoPromptRBA)
	}

	gotXML, err := ReadIndexedFile(reIdx, "autounattend.xml", 4096)
	if err != nil || !bytes.Equal(gotXML, autounattend) {
		t.Fatalf("autounattend.xml mismatch: got=%q err=%v", string(gotXML), err)
	}
	gotCustom, err := ReadIndexedFile(reIdx, "sources/custom.txt", 4096)
	if err != nil || !bytes.Equal(gotCustom, customData) {
		t.Fatalf("sources/custom.txt mismatch: got=%q err=%v", string(gotCustom), err)
	}
	gotWIM, err := ReadIndexedFile(reIdx, "sources/install.wim", 4096)
	if err != nil || string(gotWIM) != "MSWIM-ORIGINAL-INSTALL-PAYLOAD-0123456789" {
		t.Fatalf("install.wim corrupted: got=%q err=%v", string(gotWIM), err)
	}

	pdBuf := make([]byte, sectorSize)
	if _, err := viso.ReadAt(pdBuf, int64(reIdx.UDF.MainPDSector)*sectorSize); err != nil {
		t.Fatal(err)
	}
	if tagID, ok := validUDFTag(pdBuf); !ok || tagID != udfTagPD {
		t.Fatalf("patched PD tag/CRC invalid: tag=%d ok=%t", tagID, ok)
	}
	lvdBuf := make([]byte, sectorSize)
	if _, err := viso.ReadAt(lvdBuf, int64(reIdx.UDF.MainLVDSector)*sectorSize); err != nil {
		t.Fatal(err)
	}
	if tagID, ok := validUDFTag(lvdBuf); !ok || tagID != udfTagLVD {
		t.Fatalf("patched LVD tag/CRC invalid: tag=%d ok=%t", tagID, ok)
	}
}
