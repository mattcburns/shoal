// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	udfTagPVD  uint16 = 1
	udfTagAVDP uint16 = 2
	udfTagPD   uint16 = 5
	udfTagLVD  uint16 = 6
	udfTagFSD  uint16 = 256
	udfTagFID  uint16 = 257
	udfTagFE   uint16 = 261
	udfTagEFE  uint16 = 266
)

const (
	udfMaxShortADLen uint32 = 0x3FFFF800
)

type UDFMetadata struct {
	PartitionStart    uint32 `json:"partition_start"`
	PartitionLen      uint32 `json:"partition_len"`
	PartitionNum      uint16 `json:"partition_num"`
	BlockSize         uint32 `json:"block_size"`
	MainVDSSector     uint32 `json:"main_vds_sector"`
	MainVDSLen        uint32 `json:"main_vds_len"`
	ReserveVDSSector  uint32 `json:"reserve_vds_sector,omitempty"`
	ReserveVDSLen     uint32 `json:"reserve_vds_len,omitempty"`
	AVDPSector        uint32 `json:"avdp_sector"`
	MainPDSector      uint32 `json:"main_pd_sector"`
	ReservePDSector   uint32 `json:"reserve_pd_sector,omitempty"`
	MainLVDSector     uint32 `json:"main_lvd_sector"`
	ReserveLVDSector  uint32 `json:"reserve_lvd_sector,omitempty"`
	FSDSector         uint32 `json:"fsd_sector"`
	RootDirLBN        uint32 `json:"root_dir_lbn"`
	ElToritoCatSector uint32 `json:"el_torito_catalog_sector,omitempty"`
	TagSerial         uint16 `json:"tag_serial"`
	VolumeID          string `json:"volume_id,omitempty"`
}

type udfLongAD struct {
	length  uint32
	lbn     uint32
	partRef uint16
}

type udfShortAD struct {
	length uint32
	pos    uint32
}

type udfFIDEntry struct {
	name     string
	fileChar byte
	icb      udfLongAD
	implUse  []byte
	version  uint16
}

func udfCRC16(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if (crc & 0x8000) != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func safeUint16(v int) uint16 {
	if v <= 0 {
		return 0
	}
	if v > math.MaxUint16 {
		return math.MaxUint16
	}
	return uint16(v)
}

func safeByte(v int) byte {
	if v <= 0 {
		return 0
	}
	if v > math.MaxUint8 {
		return math.MaxUint8
	}
	return byte(v)
}

func safeUint32(v int64) uint32 {
	if v <= 0 {
		return 0
	}
	if v > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(v)
}

func safeUint16From64(v int64) uint16 {
	if v <= 0 {
		return 0
	}
	if v > math.MaxUint16 {
		return math.MaxUint16
	}
	return uint16(v)
}

func finalizeUDFTag(buf []byte, tagID, tagSerial uint16, tagLoc uint32) {
	if len(buf) < 16 {
		return
	}
	binary.LittleEndian.PutUint16(buf[0:2], tagID)
	binary.LittleEndian.PutUint16(buf[2:4], 2)
	buf[4] = 0
	buf[5] = 0
	binary.LittleEndian.PutUint16(buf[6:8], tagSerial)
	crcLen := len(buf) - 16
	binary.LittleEndian.PutUint16(buf[8:10], udfCRC16(buf[16:16+crcLen]))
	binary.LittleEndian.PutUint16(buf[10:12], safeUint16(crcLen))
	binary.LittleEndian.PutUint32(buf[12:16], tagLoc)
	var sum byte
	for i := range 4 {
		sum += buf[i]
	}
	for i := 5; i < 16; i++ {
		sum += buf[i]
	}
	buf[4] = sum
}

func recomputeUDFTag(buf []byte) {
	if len(buf) < 16 {
		return
	}
	crcLen := int(binary.LittleEndian.Uint16(buf[10:12]))
	if 16+crcLen > len(buf) {
		crcLen = len(buf) - 16
		binary.LittleEndian.PutUint16(buf[10:12], safeUint16(crcLen))
	}
	binary.LittleEndian.PutUint16(buf[8:10], udfCRC16(buf[16:16+crcLen]))
	buf[4] = 0
	var sum byte
	for i := range 4 {
		sum += buf[i]
	}
	for i := 5; i < 16; i++ {
		sum += buf[i]
	}
	buf[4] = sum
}

func validUDFTag(buf []byte) (uint16, bool) {
	if len(buf) < 16 {
		return 0, false
	}
	var sum byte
	for i := range 4 {
		sum += buf[i]
	}
	for i := 5; i < 16; i++ {
		sum += buf[i]
	}
	if sum != buf[4] {
		return 0, false
	}
	tagID := binary.LittleEndian.Uint16(buf[0:2])
	crcLen := int(binary.LittleEndian.Uint16(buf[10:12]))
	if crcLen > 0 && 16+crcLen <= len(buf) {
		want := binary.LittleEndian.Uint16(buf[8:10])
		if udfCRC16(buf[16:16+crcLen]) != want {
			return tagID, false
		}
	}
	return tagID, true
}

func decodeOSTADString(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	compID := raw[0]
	payload := raw[1:]
	if compID == 8 {
		return string(payload)
	}
	if compID == 16 && len(payload)%2 == 0 {
		var b strings.Builder
		for i := 0; i+1 < len(payload); i += 2 {
			r := rune(binary.BigEndian.Uint16(payload[i : i+2]))
			b.WriteRune(r)
		}
		return b.String()
	}
	return string(bytes.TrimRight(raw, "\x00"))
}

func encodeOSTADString(s string) []byte {
	out := make([]byte, 1+len(s))
	out[0] = 8
	copy(out[1:], s)
	return out
}

func parseUDFLongAD(b []byte) udfLongAD {
	return udfLongAD{
		length:  binary.LittleEndian.Uint32(b[0:4]),
		lbn:     binary.LittleEndian.Uint32(b[4:8]),
		partRef: binary.LittleEndian.Uint16(b[8:10]),
	}
}

func putUDFLongAD(b []byte, ad udfLongAD) {
	clear(b[:16])
	binary.LittleEndian.PutUint32(b[0:4], ad.length)
	binary.LittleEndian.PutUint32(b[4:8], ad.lbn)
	binary.LittleEndian.PutUint16(b[8:10], ad.partRef)
}

func parseUDFShortADs(b []byte) []udfShortAD {
	var out []udfShortAD
	for i := 0; i+8 <= len(b); i += 8 {
		rawLen := binary.LittleEndian.Uint32(b[i : i+4])
		pos := binary.LittleEndian.Uint32(b[i+4 : i+8])
		l := rawLen & 0x3FFFFFFF
		if l == 0 {
			continue
		}
		out = append(out, udfShortAD{length: l, pos: pos})
	}
	return out
}

func hasUDFRecognition(r io.ReaderAt, totalSize int64) bool {
	buf := make([]byte, sectorSize)
	foundNSR := false
	for sec := int64(16); sec < 64 && (sec+1)*sectorSize <= totalSize; sec++ {
		if _, err := r.ReadAt(buf, sec*sectorSize); err != nil {
			break
		}
		sig := string(buf[1:6])
		switch sig {
		case "NSR02", "NSR03":
			foundNSR = true
		case "TEA01":
			return foundNSR
		case "CD001", "BEA01", "BOOT2":
		default:
			if sec > 18 {
				return foundNSR
			}
		}
	}
	return foundNSR
}

func detectAndIndexUDF(r io.ReaderAt, totalSize int64, catalogLBA uint32, idx *BaseISOIndex) bool {
	if !hasUDFRecognition(r, totalSize) {
		return false
	}
	totalSectors := totalSize / sectorSize
	if totalSectors <= 256 {
		return false
	}

	var avdpSec uint32
	avdpBuf := make([]byte, sectorSize)
	for _, cand := range []uint32{256, uint32(totalSectors - 1)} {
		if int64(cand+1)*sectorSize > totalSize {
			continue
		}
		if _, err := r.ReadAt(avdpBuf, int64(cand)*sectorSize); err != nil {
			continue
		}
		if tagID, ok := validUDFTag(avdpBuf); ok && tagID == udfTagAVDP {
			avdpSec = cand
			break
		}
	}
	if avdpSec == 0 {
		return false
	}

	mainVDSLen := binary.LittleEndian.Uint32(avdpBuf[16:20])
	mainVDSSec := binary.LittleEndian.Uint32(avdpBuf[20:24])
	resVDSLen := binary.LittleEndian.Uint32(avdpBuf[24:28])
	resVDSSec := binary.LittleEndian.Uint32(avdpBuf[28:32])
	tagSerial := binary.LittleEndian.Uint16(avdpBuf[6:8])

	meta := &UDFMetadata{
		AVDPSector:        avdpSec,
		MainVDSSector:     mainVDSSec,
		MainVDSLen:        mainVDSLen,
		ReserveVDSSector:  resVDSSec,
		ReserveVDSLen:     resVDSLen,
		BlockSize:         sectorSize,
		ElToritoCatSector: catalogLBA,
		TagSerial:         tagSerial,
	}

	var fsdAD udfLongAD
	secBuf := make([]byte, sectorSize)
	scanVDS := func(startSec, length uint32, isReserve bool) {
		if startSec == 0 || length == 0 {
			return
		}
		nSec := length / sectorSize
		for i := range nSec {
			sec := startSec + i
			if int64(sec+1)*sectorSize > totalSize {
				break
			}
			if _, err := r.ReadAt(secBuf, int64(sec)*sectorSize); err != nil {
				break
			}
			tagID, ok := validUDFTag(secBuf)
			if !ok {
				continue
			}
			switch tagID {
			case udfTagPVD:
				if !isReserve && meta.VolumeID == "" {
					vid := strings.TrimRight(decodeOSTADString(secBuf[24:56]), "\x00 ")
					meta.VolumeID = vid
				}
			case udfTagPD:
				if isReserve {
					meta.ReservePDSector = sec
				} else {
					meta.MainPDSector = sec
					meta.PartitionNum = binary.LittleEndian.Uint16(secBuf[22:24])
					meta.PartitionStart = binary.LittleEndian.Uint32(secBuf[188:192])
					meta.PartitionLen = binary.LittleEndian.Uint32(secBuf[192:196])
				}
			case udfTagLVD:
				if isReserve {
					meta.ReserveLVDSector = sec
				} else {
					meta.MainLVDSector = sec
					if bs := binary.LittleEndian.Uint32(secBuf[212:216]); bs > 0 {
						meta.BlockSize = bs
					}
					fsdAD = parseUDFLongAD(secBuf[248:264])
				}
			}
		}
	}
	scanVDS(mainVDSSec, mainVDSLen, false)
	scanVDS(resVDSSec, resVDSLen, true)

	if meta.MainPDSector == 0 || meta.MainLVDSector == 0 || meta.BlockSize != sectorSize {
		return false
	}

	fsdSec := meta.PartitionStart + fsdAD.lbn
	if int64(fsdSec+1)*sectorSize > totalSize {
		return false
	}
	if _, err := r.ReadAt(secBuf, int64(fsdSec)*sectorSize); err != nil {
		return false
	}
	if tagID, ok := validUDFTag(secBuf); !ok || tagID != udfTagFSD {
		return false
	}
	meta.FSDSector = fsdSec
	rootAD := parseUDFLongAD(secBuf[400:416])
	meta.RootDirLBN = rootAD.lbn

	var udfFiles []IndexedFile
	visitedDirs := map[uint32]bool{}
	if err := walkUDFDir(r, totalSize, meta.PartitionStart, rootAD.lbn, "", visitedDirs, &udfFiles); err != nil {
		return false
	}
	sort.Slice(udfFiles, func(i, j int) bool { return udfFiles[i].Path < udfFiles[j].Path })

	idx.IsUDF = true
	idx.UDF = meta
	if idx.VolumeID == "" && meta.VolumeID != "" {
		idx.VolumeID = meta.VolumeID
	}
	idx.Files = udfFiles
	for _, f := range udfFiles {
		if strings.EqualFold(f.Path, "efi/microsoft/boot/efisys_noprompt.bin") {
			idx.NoPromptBootPath = f.Path
			break
		}
	}
	if catalogLBA > 0 && int64(catalogLBA+1)*sectorSize <= totalSize {
		cat := make([]byte, sectorSize)
		if _, err := r.ReadAt(cat, int64(catalogLBA)*sectorSize); err == nil {
			parseElToritoCatalog(cat, totalSize, udfFiles, idx)
		}
	}
	return true
}

type udfFEInfo struct {
	fileType byte
	infoLen  uint64
	firstOff int64
	data     []byte
	isInline bool
}

func readUDFFEData(r io.ReaderAt, totalSize int64, partStart, lbn uint32) (udfFEInfo, error) {
	sec := partStart + lbn
	if int64(sec+1)*sectorSize > totalSize {
		return udfFEInfo{}, fmt.Errorf("seediso: UDF FE sector %d out of range", sec)
	}
	buf := make([]byte, sectorSize)
	if _, err := r.ReadAt(buf, int64(sec)*sectorSize); err != nil {
		return udfFEInfo{}, err
	}
	tagID, ok := validUDFTag(buf)
	if !ok || (tagID != udfTagFE && tagID != udfTagEFE) {
		return udfFEInfo{}, fmt.Errorf("seediso: invalid UDF FE tag %d at sector %d", tagID, sec)
	}
	fe := udfFEInfo{
		fileType: buf[27],
		infoLen:  binary.LittleEndian.Uint64(buf[56:64]),
	}
	flags := binary.LittleEndian.Uint16(buf[34:36])
	eaOff := 176
	lEA := int(binary.LittleEndian.Uint32(buf[168:172]))
	lAD := int(binary.LittleEndian.Uint32(buf[172:176]))
	if tagID == udfTagEFE {
		eaOff = 216
		lEA = int(binary.LittleEndian.Uint32(buf[208:212]))
		lAD = int(binary.LittleEndian.Uint32(buf[212:216]))
	}
	adStart := eaOff + lEA
	adEnd := adStart + lAD
	if adEnd > len(buf) {
		return udfFEInfo{}, fmt.Errorf("seediso: UDF FE AD bounds overflow")
	}
	adBytes := buf[adStart:adEnd]
	allocType := flags & 7
	switch allocType {
	case 3:
		cp := make([]byte, len(adBytes))
		copy(cp, adBytes)
		fe.data = cp
		fe.isInline = true
		return fe, nil
	case 0:
		ads := parseUDFShortADs(adBytes)
		if len(ads) == 0 {
			return fe, nil
		}
		fe.firstOff = int64(partStart+ads[0].pos) * sectorSize
		if fe.fileType == 4 {
			raw := make([]byte, fe.infoLen)
			var written uint64
			for _, ad := range ads {
				take := min(uint64(ad.length), fe.infoLen-written)
				off := int64(partStart+ad.pos) * sectorSize
				if _, rerr := r.ReadAt(raw[written:written+take], off); rerr != nil {
					return udfFEInfo{}, rerr
				}
				written += take
				if written >= fe.infoLen {
					break
				}
			}
			fe.data = raw
		}
		return fe, nil
	default:
		return udfFEInfo{}, fmt.Errorf("seediso: unsupported UDF alloc descriptor type %d", allocType)
	}
}

func parseUDFFIDs(raw []byte) []udfFIDEntry {
	var out []udfFIDEntry
	pos := 0
	for pos+38 <= len(raw) {
		tagID, ok := validUDFTag(raw[pos:])
		if !ok || tagID != udfTagFID {
			break
		}
		ver := binary.LittleEndian.Uint16(raw[pos+16 : pos+18])
		fc := raw[pos+18]
		lFI := int(raw[pos+19])
		icb := parseUDFLongAD(raw[pos+20 : pos+36])
		lIU := int(binary.LittleEndian.Uint16(raw[pos+36 : pos+38]))
		recLen := 4 * ((38 + lIU + lFI + 3) / 4)
		if pos+recLen > len(raw) {
			break
		}
		var iu []byte
		if lIU > 0 {
			iu = append([]byte(nil), raw[pos+38:pos+38+lIU]...)
		}
		name := decodeOSTADString(raw[pos+38+lIU : pos+38+lIU+lFI])
		out = append(out, udfFIDEntry{
			name:     name,
			fileChar: fc,
			icb:      icb,
			implUse:  iu,
			version:  ver,
		})
		pos += recLen
	}
	return out
}

func walkUDFDir(r io.ReaderAt, totalSize int64, partStart, dirLBN uint32, prefix string, visited map[uint32]bool, out *[]IndexedFile) error {
	if visited[dirLBN] {
		return nil
	}
	visited[dirLBN] = true
	fe, err := readUDFFEData(r, totalSize, partStart, dirLBN)
	if err != nil {
		return err
	}
	for _, fid := range parseUDFFIDs(fe.data) {
		if (fid.fileChar&0x08) != 0 || (fid.fileChar&0x04) != 0 || fid.name == "" {
			continue
		}
		rel := fid.name
		if prefix != "" {
			rel = prefix + "/" + fid.name
		}
		if (fid.fileChar & 0x02) != 0 {
			if err := walkUDFDir(r, totalSize, partStart, fid.icb.lbn, rel, visited, out); err != nil {
				return err
			}
			continue
		}
		child, ferr := readUDFFEData(r, totalSize, partStart, fid.icb.lbn)
		if ferr != nil {
			continue
		}
		firstOff := child.firstOff
		if child.isInline {
			firstOff = int64(partStart+fid.icb.lbn)*sectorSize + 176
		}
		if child.infoLen > 0x7FFFFFFFFFFFFFFF {
			continue
		}
		*out = append(*out, IndexedFile{Path: rel, Offset: firstOff, Size: int64(child.infoLen)})
	}
	return nil
}

func encodeUDFFID(e udfFIDEntry, tagSerial uint16, tagLoc uint32) []byte {
	nameBytes := encodeOSTADString(e.name)
	if (e.fileChar & 0x08) != 0 {
		nameBytes = nil
	}
	lFI := len(nameBytes)
	lIU := len(e.implUse)
	recLen := 4 * ((38 + lIU + lFI + 3) / 4)
	buf := make([]byte, recLen)
	ver := e.version
	if ver == 0 {
		ver = 1
	}
	binary.LittleEndian.PutUint16(buf[16:18], ver)
	buf[18] = e.fileChar
	buf[19] = safeByte(lFI)
	putUDFLongAD(buf[20:36], e.icb)
	binary.LittleEndian.PutUint16(buf[36:38], safeUint16(lIU))
	if lIU > 0 {
		copy(buf[38:38+lIU], e.implUse)
	}
	if lFI > 0 {
		copy(buf[38+lIU:38+lIU+lFI], nameBytes)
	}
	finalizeUDFTag(buf, udfTagFID, tagSerial, tagLoc)
	return buf
}

func encodeUDFFE(fileType byte, infoLen uint64, ads []udfShortAD, tagSerial uint16, tagLoc uint32, now time.Time) []byte {
	buf := make([]byte, sectorSize)
	adBytes := make([]byte, len(ads)*8)
	for i, ad := range ads {
		binary.LittleEndian.PutUint32(adBytes[i*8:i*8+4], ad.length)
		binary.LittleEndian.PutUint32(adBytes[i*8+4:i*8+8], ad.pos)
	}
	binary.LittleEndian.PutUint32(buf[16:20], 0)
	binary.LittleEndian.PutUint16(buf[20:22], 4)
	binary.LittleEndian.PutUint16(buf[22:24], 0)
	binary.LittleEndian.PutUint32(buf[24:28], 0)
	buf[27] = fileType
	binary.LittleEndian.PutUint16(buf[34:36], 0)
	binary.LittleEndian.PutUint32(buf[36:40], 0xFFFFFFFF)
	binary.LittleEndian.PutUint32(buf[40:44], 0xFFFFFFFF)
	binary.LittleEndian.PutUint32(buf[44:48], 0x000010A5)
	binary.LittleEndian.PutUint16(buf[48:50], 1)
	var blocks uint64
	if infoLen > 0 {
		blocks = (infoLen + sectorSize - 1) / sectorSize
	}
	binary.LittleEndian.PutUint64(buf[56:64], infoLen)
	binary.LittleEndian.PutUint64(buf[64:72], blocks)
	encodeUDFTimestamp(buf[72:84], now)
	encodeUDFTimestamp(buf[84:96], now)
	encodeUDFTimestamp(buf[96:108], now)
	binary.LittleEndian.PutUint32(buf[108:112], 1)
	copy(buf[128:150], "*Shoal UDF Overlay")
	binary.LittleEndian.PutUint32(buf[168:172], 0)
	binary.LittleEndian.PutUint32(buf[172:176], safeUint32(int64(len(adBytes))))
	copy(buf[176:], adBytes)
	finalizeUDFTag(buf, udfTagFE, tagSerial, tagLoc)
	return buf
}

func encodeUDFTimestamp(dst []byte, t time.Time) {
	t = t.UTC()
	binary.LittleEndian.PutUint16(dst[0:2], 0x1000)
	binary.LittleEndian.PutUint16(dst[2:4], safeUint16(t.Year()))
	dst[4] = safeByte(int(t.Month()))
	dst[5] = safeByte(t.Day())
	dst[6] = safeByte(t.Hour())
	dst[7] = safeByte(t.Minute())
	dst[8] = safeByte(t.Second())
	dst[9] = 0
	dst[10] = 0
	dst[11] = 0
}

type udfPendingFile struct {
	data       []byte
	diskPath   string
	readerAt   io.ReaderAt
	fileOffset int64
	size       int64
}

func composeUDFOverlay(opts ComposeOptions) (*VirtualISO, error) {
	base := opts.BaseISO
	if base == nil || !base.IsUDF || base.UDF == nil {
		return nil, fmt.Errorf("seediso: base ISO is missing UDF metadata")
	}
	meta := base.UDF
	baseReader := base.ReaderAt
	var baseFile *os.File
	if baseReader == nil {
		f, err := openRootFile(base.Path)
		if err != nil {
			return nil, fmt.Errorf("seediso: open UDF base ISO: %w", err)
		}
		baseFile = f
		baseReader = f
		defer func() { _ = baseFile.Close() }()
	}

	origSectors := safeUint32(base.Size / sectorSize)
	if base.Size%sectorSize != 0 {
		origSectors++
	}
	now := time.Now().UTC()

	type dirState struct {
		path      string
		origLBN   uint32
		fids      []udfFIDEntry
		children  map[string]*dirState
		newLBN    uint32
		parentLBN uint32
		dirty     bool
	}

	loadDir := func(dirPath string, lbn uint32) (*dirState, error) {
		fe, err := readUDFFEData(baseReader, base.Size, meta.PartitionStart, lbn)
		if err != nil {
			return nil, err
		}
		return &dirState{
			path:     dirPath,
			origLBN:  lbn,
			fids:     parseUDFFIDs(fe.data),
			children: make(map[string]*dirState),
		}, nil
	}

	rootDir, err := loadDir("", meta.RootDirLBN)
	if err != nil {
		return nil, fmt.Errorf("seediso: read UDF root dir: %w", err)
	}
	allDirs := map[string]*dirState{"": rootDir}

	ensureUDFDir := func(dirPath string) (*dirState, error) {
		if dirPath == "" {
			return rootDir, nil
		}
		if d, ok := allDirs[dirPath]; ok {
			return d, nil
		}
		parts := strings.Split(dirPath, "/")
		cur := rootDir
		curPath := ""
		for _, seg := range parts {
			nextPath := seg
			if curPath != "" {
				nextPath = curPath + "/" + seg
			}
			if existing, ok := allDirs[nextPath]; ok {
				cur = existing
				curPath = nextPath
				continue
			}
			var foundFID *udfFIDEntry
			for i := range cur.fids {
				if (cur.fids[i].fileChar&0x02) != 0 && strings.EqualFold(cur.fids[i].name, seg) {
					foundFID = &cur.fids[i]
					break
				}
			}
			var nextDir *dirState
			if foundFID != nil {
				nd, lerr := loadDir(nextPath, foundFID.icb.lbn)
				if lerr != nil {
					return nil, lerr
				}
				nd.parentLBN = cur.origLBN
				nextDir = nd
			} else {
				nextDir = &dirState{
					path:      nextPath,
					children:  make(map[string]*dirState),
					dirty:     true,
					parentLBN: cur.origLBN,
					fids: []udfFIDEntry{
						{fileChar: 0x0A, version: 1},
					},
				}
				cur.fids = append(cur.fids, udfFIDEntry{
					name:     seg,
					fileChar: 0x02,
					version:  1,
				})
				cur.dirty = true
			}
			cur.children[strings.ToLower(seg)] = nextDir
			allDirs[nextPath] = nextDir
			cur = nextDir
			curPath = nextPath
		}
		return cur, nil
	}

	var appendedExtents []isoExtent
	appendSector := origSectors
	appendDataExtent := func(pf udfPendingFile) (startLBN uint32, ads []udfShortAD) {
		if pf.size <= 0 {
			return appendSector - meta.PartitionStart, nil
		}
		startLBN = appendSector - meta.PartitionStart
		nSec := sectorsFor64(pf.size)
		byteStart := int64(appendSector) * sectorSize
		byteEnd := byteStart + pf.size
		paddedEnd := byteStart + int64(nSec)*sectorSize
		appendedExtents = append(appendedExtents, isoExtent{
			start:      byteStart,
			end:        byteEnd,
			data:       pf.data,
			path:       pf.diskPath,
			readerAt:   pf.readerAt,
			fileOffset: pf.fileOffset,
			label:      "udf-overlay",
		})
		if paddedEnd > byteEnd {
			pad := make([]byte, paddedEnd-byteEnd)
			appendedExtents = append(appendedExtents, isoExtent{
				start: byteEnd,
				end:   paddedEnd,
				data:  pad,
				label: "udf-pad",
			})
		}
		rem := pf.size
		pos := startLBN
		for rem > 0 {
			chunk := min(rem, int64(udfMaxShortADLen))
			ads = append(ads, udfShortAD{length: uint32(chunk), pos: pos})
			pos += sectorsFor64(chunk)
			rem -= chunk
		}
		appendSector += nSec
		return startLBN, ads
	}

	appendRAMBlock := func(block []byte, label string) {
		sec := appendSector
		nSec := sectorsFor64(int64(len(block)))
		if nSec == 0 {
			nSec = 1
		}
		padded := block
		if want := int(nSec) * sectorSize; len(padded) < want {
			padded = make([]byte, want)
			copy(padded, block)
		}
		byteStart := int64(sec) * sectorSize
		appendedExtents = append(appendedExtents, isoExtent{
			start: byteStart,
			end:   byteStart + int64(len(padded)),
			data:  padded,
			label: label,
		})
		appendSector += nSec
	}

	for _, ov := range opts.Overlays {
		clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(ov.ISOPath, "\\", "/")), "/")
		if clean == "" || clean == "." || strings.HasPrefix(clean, "..") {
			return nil, fmt.Errorf("seediso: invalid UDF overlay path %q", ov.ISOPath)
		}
		sz := ov.Size
		switch {
		case sz > 0:
		case ov.DiskPath != "":
			st, serr := statRootFile(ov.DiskPath)
			if serr != nil {
				return nil, fmt.Errorf("seediso: stat overlay %s: %w", ov.DiskPath, serr)
			}
			sz = st.Size() - ov.FileOffset
		default:
			sz = int64(len(ov.Data))
		}
		if sz < 0 {
			return nil, fmt.Errorf("seediso: negative overlay size for %q", ov.ISOPath)
		}
		dirPath := path.Dir(clean)
		if dirPath == "." {
			dirPath = ""
		}
		baseName := path.Base(clean)
		ds, derr := ensureUDFDir(dirPath)
		if derr != nil {
			return nil, derr
		}
		_, ads := appendDataExtent(udfPendingFile{
			data:       ov.Data,
			diskPath:   ov.DiskPath,
			readerAt:   ov.ReaderAt,
			fileOffset: ov.FileOffset,
			size:       sz,
		})
		feLBN := appendSector - meta.PartitionStart
		feBuf := encodeUDFFE(5, uint64(sz), ads, meta.TagSerial, feLBN, now)
		appendRAMBlock(feBuf, "udf-file-fe")
		icb := udfLongAD{length: sectorSize, lbn: feLBN, partRef: 0}
		replaced := false
		for i := range ds.fids {
			if (ds.fids[i].fileChar&0x02) == 0 && (ds.fids[i].fileChar&0x08) == 0 && strings.EqualFold(ds.fids[i].name, baseName) {
				ds.fids[i].name = baseName
				ds.fids[i].icb = icb
				replaced = true
				break
			}
		}
		if !replaced {
			ds.fids = append(ds.fids, udfFIDEntry{
				name:     baseName,
				fileChar: 0x00,
				icb:      icb,
				version:  1,
			})
		}
		ds.dirty = true
		p := dirPath
		for p != "" {
			if parent, ok := allDirs[p]; ok {
				parent.dirty = true
			}
			next := path.Dir(p)
			if next == "." {
				next = ""
			}
			p = next
		}
		rootDir.dirty = true
	}

	dirList := make([]*dirState, 0, len(allDirs))
	for _, ds := range allDirs {
		if ds.dirty {
			dirList = append(dirList, ds)
		}
	}
	sort.Slice(dirList, func(i, j int) bool {
		di := strings.Count(dirList[i].path, "/")
		dj := strings.Count(dirList[j].path, "/")
		if dirList[i].path == "" {
			di = -1
		}
		if dirList[j].path == "" {
			dj = -1
		}
		if di != dj {
			return di > dj
		}
		return dirList[i].path > dirList[j].path
	})

	for _, ds := range dirList {
		for i := range ds.fids {
			if (ds.fids[i].fileChar&0x02) != 0 && (ds.fids[i].fileChar&0x08) == 0 {
				if child, ok := ds.children[strings.ToLower(ds.fids[i].name)]; ok && child.newLBN > 0 {
					ds.fids[i].icb = udfLongAD{length: sectorSize, lbn: child.newLBN, partRef: 0}
				}
			}
		}
		var fidStream bytes.Buffer
		for _, f := range ds.fids {
			loc := uint32(0)
			fidStream.Write(encodeUDFFID(f, meta.TagSerial, loc))
		}
		fidBytes := fidStream.Bytes()
		dataStartLBN := appendSector - meta.PartitionStart
		nDataSec := sectorsFor64(int64(len(fidBytes)))
		if nDataSec == 0 {
			nDataSec = 1
		}
		paddedFID := make([]byte, int(nDataSec)*sectorSize)
		copy(paddedFID, fidBytes)
		appendRAMBlock(paddedFID, "udf-dir-fids")
		feLBN := appendSector - meta.PartitionStart
		var ads []udfShortAD
		if len(fidBytes) > 0 {
			ads = []udfShortAD{{length: safeUint32(int64(len(fidBytes))), pos: dataStartLBN}}
		}
		feBuf := encodeUDFFE(4, uint64(len(fidBytes)), ads, meta.TagSerial, feLBN, now)
		appendRAMBlock(feBuf, "udf-dir-fe")
		ds.newLBN = feLBN
	}

	newRootLBN := meta.RootDirLBN
	if rootDir.newLBN > 0 {
		newRootLBN = rootDir.newLBN
	}

	origFSDBuf := make([]byte, sectorSize)
	if _, err := baseReader.ReadAt(origFSDBuf, int64(meta.FSDSector)*sectorSize); err != nil {
		return nil, fmt.Errorf("seediso: read UDF FSD: %w", err)
	}
	newFSDLBN := appendSector - meta.PartitionStart
	putUDFLongAD(origFSDBuf[400:416], udfLongAD{length: sectorSize, lbn: newRootLBN, partRef: 0})
	finalizeUDFTag(origFSDBuf, udfTagFSD, meta.TagSerial, newFSDLBN)
	appendRAMBlock(origFSDBuf, "udf-fsd")

	newPartLen := appendSector - meta.PartitionStart
	newAVDPSec := appendSector
	newAVDP := make([]byte, sectorSize)
	if _, err := baseReader.ReadAt(newAVDP, int64(meta.AVDPSector)*sectorSize); err == nil {
		finalizeUDFTag(newAVDP, udfTagAVDP, meta.TagSerial, newAVDPSec)
		appendRAMBlock(newAVDP, "udf-trailing-avdp")
	}

	patched := make(map[uint32][]byte)
	patchSector := func(sec uint32, fn func([]byte)) error {
		if sec == 0 {
			return nil
		}
		buf := make([]byte, sectorSize)
		if _, err := baseReader.ReadAt(buf, int64(sec)*sectorSize); err != nil {
			return err
		}
		fn(buf)
		patched[sec] = buf
		return nil
	}

	for _, pdSec := range []uint32{meta.MainPDSector, meta.ReservePDSector} {
		if pdSec == 0 {
			continue
		}
		_ = patchSector(pdSec, func(b []byte) {
			binary.LittleEndian.PutUint32(b[192:196], newPartLen)
			recomputeUDFTag(b)
		})
	}
	for _, lvdSec := range []uint32{meta.MainLVDSector, meta.ReserveLVDSector} {
		if lvdSec == 0 {
			continue
		}
		_ = patchSector(lvdSec, func(b []byte) {
			putUDFLongAD(b[248:264], udfLongAD{length: sectorSize, lbn: newFSDLBN, partRef: 0})
			recomputeUDFTag(b)
		})
	}

	if !opts.PreserveBootPrompt && meta.ElToritoCatSector > 0 && base.NoPromptBootPath != "" {
		var noPrompt *IndexedFile
		for i := range base.Files {
			if strings.EqualFold(base.Files[i].Path, base.NoPromptBootPath) {
				noPrompt = &base.Files[i]
				break
			}
		}
		if noPrompt != nil && noPrompt.Offset > 0 && noPrompt.Offset%sectorSize == 0 {
			newRBA := safeUint32(noPrompt.Offset / sectorSize)
			newLoadSectors := safeUint16From64((noPrompt.Size + 511) / 512)
			_ = patchSector(meta.ElToritoCatSector, func(cat []byte) {
				patchElToritoUEFIEntry(cat, newRBA, newLoadSectors)
			})
		}
	}

	var patchedSecs []uint32
	for sec := range patched {
		patchedSecs = append(patchedSecs, sec)
	}
	slices.Sort(patchedSecs)

	var extents []isoExtent
	var cursor int64
	baseTotal := int64(origSectors) * sectorSize
	for _, sec := range patchedSecs {
		off := int64(sec) * sectorSize
		if off > cursor {
			extents = append(extents, isoExtent{
				start:      cursor,
				end:        off,
				path:       base.Path,
				readerAt:   base.ReaderAt,
				fileOffset: cursor,
				label:      "udf-base",
			})
		}
		extents = append(extents, isoExtent{
			start: off,
			end:   off + sectorSize,
			data:  patched[sec],
			label: "udf-patched",
		})
		cursor = off + sectorSize
	}
	if cursor < baseTotal {
		extents = append(extents, isoExtent{
			start:      cursor,
			end:        baseTotal,
			path:       base.Path,
			readerAt:   base.ReaderAt,
			fileOffset: cursor,
			label:      "udf-base",
		})
	}
	extents = append(extents, appendedExtents...)

	totalSize := int64(appendSector) * sectorSize
	return &VirtualISO{
		totalSize: totalSize,
		modTime:   now,
		extents:   extents,
		layout:    fmt.Sprintf("udf102 overlay: %d overlays, %d patched sectors, total=%d bytes", len(opts.Overlays), len(patchedSecs), totalSize),
	}, nil
}

func patchElToritoUEFIEntry(cat []byte, newRBA uint32, newLoadSectors uint16) {
	if len(cat) < 64 || cat[0] != 0x01 || cat[30] != 0x55 || cat[31] != 0xAA {
		return
	}
	if cat[1] == 0xEF && cat[32] == 0x88 {
		binary.LittleEndian.PutUint16(cat[38:40], newLoadSectors)
		binary.LittleEndian.PutUint32(cat[40:44], newRBA)
		return
	}
	pos := 64
	for pos+32 <= len(cat) {
		hdrID := cat[pos]
		if hdrID != 0x90 && hdrID != 0x91 {
			break
		}
		platform := cat[pos+1]
		numEntries := int(binary.LittleEndian.Uint16(cat[pos+2 : pos+4]))
		pos += 32
		for range numEntries {
			if pos+32 > len(cat) {
				break
			}
			if platform == 0xEF && cat[pos] == 0x88 {
				binary.LittleEndian.PutUint16(cat[pos+6:pos+8], newLoadSectors)
				binary.LittleEndian.PutUint32(cat[pos+8:pos+12], newRBA)
				return
			}
			pos += 32
		}
	}
}
