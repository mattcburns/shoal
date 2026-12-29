// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const maxSingleExtentBytes int64 = 0xFFFFF800

type IndexedFile struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
}

type BootEntry struct {
	PlatformID    byte   `json:"platform_id"`
	LoadSectors   uint16 `json:"load_sectors"`
	LoadRBA       uint32 `json:"load_rba"`
	MatchedPath   string `json:"matched_path,omitempty"`
	ImageByteSize int64  `json:"image_byte_size"`
}

type BaseISOIndex struct {
	Path             string        `json:"path"`
	VolumeID         string        `json:"volume_id"`
	Size             int64         `json:"size"`
	BIOSBoot         *BootEntry    `json:"bios_boot,omitempty"`
	UEFIBoot         *BootEntry    `json:"uefi_boot,omitempty"`
	EmbeddedEFICfg   bool          `json:"embedded_efi_cfg,omitempty"`
	IsUDF            bool          `json:"is_udf,omitempty"`
	NoPromptBootPath string        `json:"no_prompt_boot_path,omitempty"`
	UDF              *UDFMetadata  `json:"udf,omitempty"`
	Files            []IndexedFile `json:"files"`
	ReaderAt         io.ReaderAt   `json:"-"`
}

func openRootFile(p string) (*os.File, error) {
	clean := filepath.Clean(p)
	root, err := os.OpenRoot(filepath.Dir(clean))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Open(filepath.Base(clean))
}

func statRootFile(p string) (os.FileInfo, error) {
	clean := filepath.Clean(p)
	root, err := os.OpenRoot(filepath.Dir(clean))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Stat(filepath.Base(clean))
}

func IndexISO(isoPath string) (*BaseISOIndex, error) {
	f, err := openRootFile(isoPath)
	if err != nil {
		return nil, fmt.Errorf("seediso: open iso: %w", err)
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("seediso: stat iso: %w", err)
	}
	idx, err := IndexReaderAt(f, st.Size(), isoPath)
	if err != nil {
		return nil, err
	}
	idx.ReaderAt = nil
	return idx, nil
}

func IndexReaderAt(r io.ReaderAt, totalSize int64, sourcePath string) (*BaseISOIndex, error) {
	if totalSize < 17*sectorSize {
		return nil, fmt.Errorf("seediso: image too small to be ISO9660 (%d bytes)", totalSize)
	}

	var volID string
	var rootLBA, rootSize uint32
	var catalogLBA uint32
	foundPVD := false

	buf := make([]byte, sectorSize)
	for sec := int64(16); sec < 32 && sec*sectorSize < totalSize; sec++ {
		if _, err := r.ReadAt(buf, sec*sectorSize); err != nil {
			return nil, fmt.Errorf("seediso: read descriptor sector %d: %w", sec, err)
		}
		if string(buf[1:6]) != "CD001" {
			if sec == 16 {
				return nil, fmt.Errorf("seediso: missing CD001 signature at sector 16")
			}
			break
		}
		typ := buf[0]
		switch typ {
		case 1:
			foundPVD = true
			volID = strings.TrimSpace(string(buf[40:72]))
			rootRec := buf[156:190]
			rootLBA = binary.LittleEndian.Uint32(rootRec[2:6])
			rootSize = binary.LittleEndian.Uint32(rootRec[10:14])
		case 0:
			if strings.HasPrefix(string(buf[7:39]), "EL TORITO SPECIFICATION") {
				catalogLBA = binary.LittleEndian.Uint32(buf[71:75])
			}
		case 255:
			sec = 32
		}
	}
	if !foundPVD {
		return nil, fmt.Errorf("seediso: no Primary Volume Descriptor found")
	}

	var files []IndexedFile
	visitedDirs := map[uint32]bool{}
	if err := walkISODir(r, totalSize, rootLBA, rootSize, "", visitedDirs, &files); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	idx := &BaseISOIndex{
		Path:     sourcePath,
		VolumeID: volID,
		Size:     totalSize,
		Files:    files,
		ReaderAt: r,
	}

	if catalogLBA > 0 && int64(catalogLBA)*sectorSize+sectorSize <= totalSize {
		cat := make([]byte, sectorSize)
		if _, err := r.ReadAt(cat, int64(catalogLBA)*sectorSize); err == nil {
			parseElToritoCatalog(cat, totalSize, files, idx)
		}
	}
	detectAndIndexUDF(r, totalSize, catalogLBA, idx)
	if idx.UEFIBoot != nil && idx.UEFIBoot.LoadRBA > 0 && idx.UEFIBoot.ImageByteSize > 0 {
		idx.EmbeddedEFICfg = detectEmbeddedEFICfg(r, totalSize, idx.UEFIBoot)
	}
	return idx, nil
}

func detectEmbeddedEFICfg(r io.ReaderAt, totalSize int64, boot *BootEntry) bool {
	offset := int64(boot.LoadRBA) * sectorSize
	if offset < 0 || offset >= totalSize {
		return false
	}
	const maxScanBytes int64 = 16 << 20
	scanLen := min(boot.ImageByteSize, maxScanBytes, totalSize-offset)
	if scanLen <= 0 {
		return false
	}
	img := make([]byte, scanLen)
	n, _ := r.ReadAt(img, offset)
	if n <= 0 {
		return false
	}
	img = img[:n]
	return bytes.Contains(img, []byte("BOOT    CFG")) || bytes.Contains(img, []byte("GRUB    CFG"))
}

func walkISODir(r io.ReaderAt, isoSize int64, dirLBA, dirSize uint32, prefix string, visited map[uint32]bool, out *[]IndexedFile) error {
	if dirSize == 0 || visited[dirLBA] {
		return nil
	}
	visited[dirLBA] = true
	start := int64(dirLBA) * sectorSize
	if start+int64(dirSize) > isoSize {
		return fmt.Errorf("seediso: directory at LBA %d exceeds ISO size", dirLBA)
	}
	raw := make([]byte, dirSize)
	if _, err := r.ReadAt(raw, start); err != nil {
		return fmt.Errorf("seediso: read dir LBA %d: %w", dirLBA, err)
	}

	type multiAccum struct {
		offset int64
		size   int64
	}
	multi := map[string]*multiAccum{}

	pos := 0
	for pos < len(raw) {
		recLen := int(raw[pos])
		if recLen == 0 {
			nextSec := ((pos / sectorSize) + 1) * sectorSize
			if nextSec <= pos {
				break
			}
			pos = nextSec
			continue
		}
		if pos+recLen > len(raw) || recLen < 34 {
			break
		}
		rec := raw[pos : pos+recLen]
		pos += recLen

		extLBA := binary.LittleEndian.Uint32(rec[2:6])
		extLen := binary.LittleEndian.Uint32(rec[10:14])
		flags := rec[25]
		idLen := int(rec[32])
		if 33+idLen > len(rec) {
			continue
		}
		idBytes := rec[33 : 33+idLen]
		if idLen == 1 && (idBytes[0] == 0x00 || idBytes[0] == 0x01) {
			continue
		}

		name := cleanISOIdentifier(rec, idBytes)
		if name == "" {
			continue
		}
		relPath := name
		if prefix != "" {
			relPath = prefix + "/" + name
		}

		isDir := (flags & 0x02) != 0
		isMultiCont := (flags & 0x80) != 0
		if isDir {
			if err := walkISODir(r, isoSize, extLBA, extLen, relPath, visited, out); err != nil {
				return err
			}
			continue
		}

		byteOff := int64(extLBA) * sectorSize
		if acc, ok := multi[relPath]; ok {
			acc.size += int64(extLen)
			if !isMultiCont {
				*out = append(*out, IndexedFile{Path: relPath, Offset: acc.offset, Size: acc.size})
				delete(multi, relPath)
			}
		} else if isMultiCont {
			multi[relPath] = &multiAccum{offset: byteOff, size: int64(extLen)}
		} else {
			*out = append(*out, IndexedFile{Path: relPath, Offset: byteOff, Size: int64(extLen)})
		}
	}
	return nil
}

func cleanISOIdentifier(rec, idBytes []byte) string {
	idLen := int(rec[32])
	suaStart := 33 + idLen
	if idLen%2 == 0 {
		suaStart++
	}
	if suaStart < len(rec) {
		if rr := parseRockRidgeNM(rec[suaStart:]); rr != "" {
			return rr
		}
	}
	s := string(idBytes)
	if idx := strings.IndexByte(s, ';'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimSuffix(s, ".")
	return s
}

func parseRockRidgeNM(sua []byte) string {
	var name strings.Builder
	pos := 0
	for pos+4 <= len(sua) {
		sig0, sig1 := sua[pos], sua[pos+1]
		length := int(sua[pos+2])
		if length < 4 || pos+length > len(sua) {
			break
		}
		if sig0 == 'N' && sig1 == 'M' && length > 5 {
			flags := sua[pos+4]
			if flags&0x06 == 0 {
				name.Write(sua[pos+5 : pos+length])
				if flags&0x01 == 0 {
					break
				}
			}
		}
		pos += length
	}
	return strings.TrimSpace(name.String())
}

func parseElToritoCatalog(cat []byte, isoSize int64, files []IndexedFile, idx *BaseISOIndex) {
	if cat[0] != 0x01 || cat[30] != 0x55 || cat[31] != 0xAA {
		return
	}
	byOffset := map[int64]IndexedFile{}
	for _, f := range files {
		byOffset[f.Offset] = f
	}
	makeEntry := func(platform byte, entry []byte) *BootEntry {
		if entry[0] != 0x88 {
			return nil
		}
		loadSectors := binary.LittleEndian.Uint16(entry[6:8])
		rba := binary.LittleEndian.Uint32(entry[8:12])
		if rba == 0 {
			return nil
		}
		byteOff := int64(rba) * sectorSize
		if byteOff >= isoSize {
			return nil
		}
		be := &BootEntry{
			PlatformID:  platform,
			LoadSectors: loadSectors,
			LoadRBA:     rba,
		}
		if mf, ok := byOffset[byteOff]; ok {
			be.MatchedPath = mf.Path
			be.ImageByteSize = mf.Size
		} else {
			sz := int64(loadSectors) * 512
			if sz <= 0 {
				sz = sectorSize
			}
			if byteOff+sz > isoSize {
				sz = isoSize - byteOff
			}
			be.ImageByteSize = sz
		}
		return be
	}

	valPlatform := cat[1]
	if initEntry := makeEntry(valPlatform, cat[32:64]); initEntry != nil {
		if valPlatform == 0xEF {
			idx.UEFIBoot = initEntry
		} else {
			idx.BIOSBoot = initEntry
		}
	}

	pos := 64
	for pos+32 <= len(cat) {
		hdrID := cat[pos]
		if hdrID != 0x90 && hdrID != 0x91 {
			break
		}
		plat := cat[pos+1]
		numEntries := int(binary.LittleEndian.Uint16(cat[pos+2 : pos+4]))
		pos += 32
		for e := 0; e < numEntries && pos+32 <= len(cat); e++ {
			if be := makeEntry(plat, cat[pos:pos+32]); be != nil {
				if plat == 0xEF && idx.UEFIBoot == nil {
					idx.UEFIBoot = be
				} else if plat == 0x00 && idx.BIOSBoot == nil {
					idx.BIOSBoot = be
				}
			}
			pos += 32
		}
		if hdrID == 0x91 {
			break
		}
	}
}

func ReadIndexedFile(idx *BaseISOIndex, wantPath string, maxBytes int64) ([]byte, error) {
	if idx == nil || (idx.Path == "" && idx.ReaderAt == nil) {
		return nil, fmt.Errorf("seediso: BaseISOIndex has no backing source")
	}
	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(wantPath, "\\", "/")), "/")
	var matched *IndexedFile
	for i := range idx.Files {
		if idx.Files[i].Path == clean {
			matched = &idx.Files[i]
			break
		}
		if matched == nil && strings.EqualFold(idx.Files[i].Path, clean) {
			matched = &idx.Files[i]
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("seediso: path %q not found in ISO", clean)
	}
	if matched.Size > maxBytes {
		return nil, fmt.Errorf("seediso: file %q (%d bytes) exceeds max read limit (%d bytes)", matched.Path, matched.Size, maxBytes)
	}
	out := make([]byte, matched.Size)
	if idx.ReaderAt != nil {
		if _, err := io.ReadFull(io.NewSectionReader(idx.ReaderAt, matched.Offset, matched.Size), out); err != nil {
			return nil, err
		}
		return out, nil
	}
	f, err := openRootFile(idx.Path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if _, err := io.ReadFull(io.NewSectionReader(f, matched.Offset, matched.Size), out); err != nil {
		return nil, err
	}
	return out, nil
}

type OverlayFile struct {
	ISOPath    string
	Data       []byte
	DiskPath   string
	ReaderAt   io.ReaderAt
	FileOffset int64
	Size       int64
}

type ComposeOptions struct {
	VolumeID           string
	LiveImage          *LiveImageConfig
	BaseISO            *BaseISOIndex
	Overlays           []OverlayFile
	PreserveBootPrompt bool
}

type composeTreeFile struct {
	relPath    string
	dirPath    string
	isoFileID  string
	data       []byte
	diskPath   string
	readerAt   io.ReaderAt
	fileOffset int64
	size       int64
	isBIOSBoot bool
	isUEFIBoot bool
	patchBIT   bool
}

type composeDirNode struct {
	path       string
	name       string
	parentPath string
	depth      int
	ptIndex    uint16
	childDirs  []*composeDirNode
	files      []*composeTreeFile
	lba        uint32
	sectors    uint32
	dirBytes   []byte
}

func (v *VirtualISO) ReadAt(p []byte, off int64) (int, error) {
	if v.isClosed() {
		return 0, fmt.Errorf("seediso: virtual iso closed")
	}
	rd := v.NewReader()
	defer func() { _ = rd.Close() }()
	if _, err := rd.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	total := 0
	for total < len(p) {
		n, err := rd.Read(p[total:])
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			break
		}
	}
	return total, nil
}

func ComposeVirtualISO(opts ComposeOptions) (*VirtualISO, error) {
	if opts.LiveImage != nil && opts.BaseISO != nil {
		return nil, fmt.Errorf("seediso: LiveImage and BaseISO are mutually exclusive")
	}
	if opts.BaseISO != nil && opts.BaseISO.IsUDF {
		return composeUDFOverlay(opts)
	}

	fileMap := map[string]*composeTreeFile{}
	putFile := func(tf composeTreeFile) error {
		clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(tf.relPath, "\\", "/")), "/")
		if clean == "" || clean == "." || strings.HasPrefix(clean, "..") {
			return fmt.Errorf("seediso: invalid ISO path %q", tf.relPath)
		}
		parts := strings.Split(clean, "/")
		var dirParts []string
		for _, d := range parts[:len(parts)-1] {
			nd := sanitizeISOString(d, 31)
			if nd == "" {
				return fmt.Errorf("seediso: invalid directory segment %q in %q", d, tf.relPath)
			}
			dirParts = append(dirParts, nd)
		}
		fileID := normalizeFileName(parts[len(parts)-1])
		if fileID == "" {
			return fmt.Errorf("seediso: invalid filename in %q", tf.relPath)
		}
		dirKey := strings.Join(dirParts, "/")
		fullKey := fileID
		if dirKey != "" {
			fullKey = dirKey + "/" + fileID
		}
		tf.relPath = clean
		tf.dirPath = dirKey
		tf.isoFileID = fileID
		if existing, ok := fileMap[fullKey]; ok {
			tf.isBIOSBoot = tf.isBIOSBoot || existing.isBIOSBoot
			tf.isUEFIBoot = tf.isUEFIBoot || existing.isUEFIBoot
			tf.patchBIT = tf.patchBIT || existing.patchBIT
		}
		cp := tf
		fileMap[fullKey] = &cp
		return nil
	}

	volID := sanitizeISOString(opts.VolumeID, 32)
	var biosLoadSectors uint16 = 4
	var uefiLoadSectors uint16
	var rawBIOSUnmatched *BootEntry
	var rawUEFIUnmatched *BootEntry

	if opts.LiveImage != nil {
		if volID == "" {
			volID = "SHOAL_LIVE"
		}
		dir := strings.TrimSpace(opts.LiveImage.Dir)
		if dir == "" {
			return nil, fmt.Errorf("seediso: live-image directory required")
		}
		req := func(name string) (string, int64, error) {
			p := filepath.Join(dir, name)
			st, err := os.Stat(p)
			if err != nil {
				return "", 0, fmt.Errorf("seediso: live-image missing %s: %w", name, err)
			}
			return p, st.Size(), nil
		}
		vmlinuzP, vmlinuzSz, err := req("vmlinuz")
		if err != nil {
			return nil, err
		}
		initrdP, initrdSz, err := req("initrd.gz")
		if err != nil {
			return nil, err
		}
		efiP, efiSz, err := req("efiboot.img")
		if err != nil {
			return nil, err
		}
		_ = putFile(composeTreeFile{relPath: "boot/vmlinuz", diskPath: vmlinuzP, size: vmlinuzSz})
		_ = putFile(composeTreeFile{relPath: "boot/initrd.gz", diskPath: initrdP, size: initrdSz})
		_ = putFile(composeTreeFile{relPath: "boot/efiboot.img", diskPath: efiP, size: efiSz, isUEFIBoot: true})
		if isolinuxP, _, ierr := req("isolinux.bin"); ierr == nil {
			if isolinuxRaw, rerr := os.ReadFile(isolinuxP); rerr == nil {
				_ = putFile(composeTreeFile{relPath: "boot/isolinux/isolinux.bin", data: isolinuxRaw, size: int64(len(isolinuxRaw)), isBIOSBoot: true, patchBIT: true})
				if ldlinuxP, ldlinuxSz, lerr := req("ldlinux.c32"); lerr == nil {
					_ = putFile(composeTreeFile{relPath: "boot/isolinux/ldlinux.c32", diskPath: ldlinuxP, size: ldlinuxSz})
				}
				isolinuxCfg := []byte("DEFAULT shoal\nTIMEOUT 10\nPROMPT 0\nLABEL shoal\n  KERNEL /boot/vmlinuz\n  APPEND initrd=/boot/initrd.gz console=tty0 console=ttyS0,115200n8 console=ttyS1,115200n8 quiet\n")
				_ = putFile(composeTreeFile{relPath: "boot/isolinux/isolinux.cfg", data: isolinuxCfg, size: int64(len(isolinuxCfg))})
			}
		}
		efiSectors := (efiSz + 511) / 512
		if efiSectors < 0 || efiSectors > 0xFFFF {
			return nil, fmt.Errorf("seediso: efiboot.img sector count %d out of uint16 range", efiSectors)
		}
		uefiLoadSectors = uint16(efiSectors)

		squashP := filepath.Join(dir, "filesystem.squashfs")
		if st, err := os.Stat(squashP); err == nil && !st.IsDir() {
			_ = putFile(composeTreeFile{relPath: "live/filesystem.squashfs", diskPath: squashP, size: st.Size()})
		}
		verityP := filepath.Join(dir, "filesystem.squashfs.verity")
		if st, err := os.Stat(verityP); err == nil && !st.IsDir() {
			_ = putFile(composeTreeFile{relPath: "live/filesystem.squashfs.verity", diskPath: verityP, size: st.Size()})
		}
		grubCfgP := filepath.Join(dir, "grub.cfg")
		if st, err := os.Stat(grubCfgP); err == nil && !st.IsDir() {
			_ = putFile(composeTreeFile{relPath: "boot/grub/grub.cfg", diskPath: grubCfgP, size: st.Size()})
			_ = putFile(composeTreeFile{relPath: "EFI/debian/grub.cfg", diskPath: grubCfgP, size: st.Size()})
			_ = putFile(composeTreeFile{relPath: "EFI/BOOT/grub.cfg", diskPath: grubCfgP, size: st.Size()})
		}
	}

	if opts.BaseISO != nil {
		if volID == "" {
			volID = sanitizeISOString(opts.BaseISO.VolumeID, 32)
		}
		for _, bf := range opts.BaseISO.Files {
			tf := composeTreeFile{
				relPath:    bf.Path,
				diskPath:   opts.BaseISO.Path,
				readerAt:   opts.BaseISO.ReaderAt,
				fileOffset: bf.Offset,
				size:       bf.Size,
			}
			if opts.BaseISO.BIOSBoot != nil && opts.BaseISO.BIOSBoot.MatchedPath == bf.Path {
				tf.isBIOSBoot = true
				biosLoadSectors = opts.BaseISO.BIOSBoot.LoadSectors
				if strings.HasSuffix(strings.ToLower(bf.Path), "isolinux.bin") && (opts.BaseISO.Path != "" || opts.BaseISO.ReaderAt != nil) {
					if raw, rerr := ReadIndexedFile(opts.BaseISO, bf.Path, 1<<20); rerr == nil {
						tf.data = raw
						tf.diskPath = ""
						tf.readerAt = nil
						tf.fileOffset = 0
						tf.patchBIT = true
					}
				}
			}
			if opts.BaseISO.UEFIBoot != nil && opts.BaseISO.UEFIBoot.MatchedPath == bf.Path {
				tf.isUEFIBoot = true
				uefiLoadSectors = opts.BaseISO.UEFIBoot.LoadSectors
			}
			if err := putFile(tf); err != nil {
				return nil, err
			}
		}
		if opts.BaseISO.BIOSBoot != nil && opts.BaseISO.BIOSBoot.MatchedPath == "" {
			rawBIOSUnmatched = opts.BaseISO.BIOSBoot
			biosLoadSectors = rawBIOSUnmatched.LoadSectors
		}
		if opts.BaseISO.UEFIBoot != nil && opts.BaseISO.UEFIBoot.MatchedPath == "" {
			rawUEFIUnmatched = opts.BaseISO.UEFIBoot
			uefiLoadSectors = rawUEFIUnmatched.LoadSectors
		}
	}

	for _, ov := range opts.Overlays {
		var sz int64
		switch {
		case ov.Size > 0:
			sz = ov.Size
		case ov.DiskPath != "":
			st, err := statRootFile(ov.DiskPath)
			if err != nil {
				return nil, fmt.Errorf("seediso: stat overlay %s: %w", ov.DiskPath, err)
			}
			sz = st.Size() - ov.FileOffset
		default:
			sz = int64(len(ov.Data))
		}
		if sz < 0 {
			return nil, fmt.Errorf("seediso: negative overlay size for %q", ov.ISOPath)
		}
		if err := putFile(composeTreeFile{
			relPath:    ov.ISOPath,
			data:       ov.Data,
			diskPath:   ov.DiskPath,
			readerAt:   ov.ReaderAt,
			fileOffset: ov.FileOffset,
			size:       sz,
		}); err != nil {
			return nil, err
		}
	}

	if len(fileMap) == 0 && rawBIOSUnmatched == nil && rawUEFIUnmatched == nil {
		return nil, fmt.Errorf("seediso: compose requires at least one file or base image")
	}
	if volID == "" {
		volID = "SHOAL_ISO"
	}

	dirs := map[string]*composeDirNode{
		"": {path: "", name: "", depth: 0},
	}
	ensureDir := func(dirPath string) *composeDirNode {
		if n, ok := dirs[dirPath]; ok {
			return n
		}
		parts := strings.Split(dirPath, "/")
		cur := ""
		for i, seg := range parts {
			parent := cur
			if cur == "" {
				cur = seg
			} else {
				cur = cur + "/" + seg
			}
			if _, exists := dirs[cur]; !exists {
				node := &composeDirNode{
					path:       cur,
					name:       seg,
					parentPath: parent,
					depth:      i + 1,
				}
				dirs[cur] = node
				dirs[parent].childDirs = append(dirs[parent].childDirs, node)
			}
		}
		return dirs[dirPath]
	}

	allKeys := make([]string, 0, len(fileMap))
	for k := range fileMap {
		allKeys = append(allKeys, k)
	}
	sort.Strings(allKeys)
	for _, k := range allKeys {
		tf := fileMap[k]
		dn := ensureDir(tf.dirPath)
		dn.files = append(dn.files, tf)
	}

	orderedDirs := make([]*composeDirNode, 0, len(dirs))
	for _, dn := range dirs {
		sort.Slice(dn.childDirs, func(i, j int) bool { return dn.childDirs[i].name < dn.childDirs[j].name })
		sort.Slice(dn.files, func(i, j int) bool { return dn.files[i].isoFileID < dn.files[j].isoFileID })
		orderedDirs = append(orderedDirs, dn)
	}
	sort.Slice(orderedDirs, func(i, j int) bool {
		if orderedDirs[i].depth != orderedDirs[j].depth {
			return orderedDirs[i].depth < orderedDirs[j].depth
		}
		if orderedDirs[i].parentPath != orderedDirs[j].parentPath {
			return orderedDirs[i].parentPath < orderedDirs[j].parentPath
		}
		return orderedDirs[i].name < orderedDirs[j].name
	})
	for i, dn := range orderedDirs {
		dn.ptIndex = uint16(i + 1)
	}

	hasBIOS := rawBIOSUnmatched != nil
	hasUEFI := rawUEFIUnmatched != nil
	for _, tf := range fileMap {
		if tf.isBIOSBoot {
			hasBIOS = true
		}
		if tf.isUEFIBoot {
			hasUEFI = true
		}
	}
	bootable := hasBIOS || hasUEFI

	buildPathTables := func() ([]byte, []byte) {
		var pL, pM bytes.Buffer
		for _, dn := range orderedDirs {
			id := []byte{0x00}
			parentIdx := uint16(1)
			if dn.path != "" {
				id = []byte(dn.name)
				parentIdx = dirs[dn.parentPath].ptIndex
			}
			writePathTableEntry(&pL, id, dn.lba, parentIdx, false)
			writePathTableEntry(&pM, id, dn.lba, parentIdx, true)
		}
		return pL.Bytes(), pM.Bytes()
	}
	prelimL, _ := buildPathTables()
	ptSectors := sectorsFor64(int64(len(prelimL)))
	if ptSectors == 0 {
		ptSectors = 1
	}

	const cPVDSector = uint32(16)
	curLBA := uint32(17)
	var bootRecSector, catalogSector uint32
	if bootable {
		bootRecSector = curLBA
		curLBA++
	}
	termSec := curLBA
	curLBA++
	pathLSector := curLBA
	curLBA += ptSectors
	pathMSector := curLBA
	curLBA += ptSectors
	if bootable {
		catalogSector = curLBA
		curLBA++
	}

	now := time.Now().UTC()
	for _, dn := range orderedDirs {
		dn.sectors = 1
	}
	for _, dn := range orderedDirs {
		parent := dn
		if dn.path != "" {
			parent = dirs[dn.parentPath]
		}
		dummy := encodeComposeDirSectors(dn, parent, map[*composeTreeFile]uint32{}, now)
		dn.sectors = uint32((len(dummy) / sectorSize) & 0xffffffff)
		dn.lba = curLBA
		curLBA += dn.sectors
	}
	firstFileLBA := curLBA

	var fileExtents []isoExtent
	var layoutBuf bytes.Buffer
	fileLBAs := map[*composeTreeFile]uint32{}
	var biosRBA, uefiRBA uint32

	placeExtent := func(size int64, data []byte, diskPath string, readerAt io.ReaderAt, fileOffset int64, label string) uint32 {
		lba := curLBA
		nSec := sectorsFor64(size)
		if nSec == 0 {
			nSec = 1
		}
		curLBA += nSec
		start := int64(lba) * sectorSize
		fileExtents = append(fileExtents, isoExtent{
			start:      start,
			end:        start + size,
			data:       data,
			path:       diskPath,
			readerAt:   readerAt,
			fileOffset: fileOffset,
			label:      label,
		})
		fmt.Fprintf(&layoutBuf, "LBA %-8d (%8d sectors, %10d bytes) %s\n", lba, nSec, size, label)
		return lba
	}

	if rawBIOSUnmatched != nil {
		biosRBA = placeExtent(rawBIOSUnmatched.ImageByteSize, nil, opts.BaseISO.Path, opts.BaseISO.ReaderAt, int64(rawBIOSUnmatched.LoadRBA)*sectorSize, "<eltorito-bios-image>")
	}
	if rawUEFIUnmatched != nil {
		uefiRBA = placeExtent(rawUEFIUnmatched.ImageByteSize, nil, opts.BaseISO.Path, opts.BaseISO.ReaderAt, int64(rawUEFIUnmatched.LoadRBA)*sectorSize, "<eltorito-uefi-image>")
	}

	for _, dn := range orderedDirs {
		for _, tf := range dn.files {
			data := tf.data
			if tf.patchBIT && len(data) >= 64 {
				data = patchBootInfoTable(data, cPVDSector, curLBA)
			}
			lba := placeExtent(tf.size, data, tf.diskPath, tf.readerAt, tf.fileOffset, "/"+tf.relPath)
			fileLBAs[tf] = lba
			if tf.isBIOSBoot {
				biosRBA = lba
			}
			if tf.isUEFIBoot {
				uefiRBA = lba
				if uefiLoadSectors == 0 {
					n512 := (tf.size + 511) / 512
					if n512 < 0 || n512 > 0xFFFF {
						uefiLoadSectors = 1
					} else {
						uefiLoadSectors = uint16(n512)
					}
				}
			}
		}
	}

	totalSectors := curLBA

	for _, dn := range orderedDirs {
		parent := dn
		if dn.path != "" {
			parent = dirs[dn.parentPath]
		}
		dn.dirBytes = encodeComposeDirSectors(dn, parent, fileLBAs, now)
	}
	pathLBytes, pathMBytes := buildPathTables()

	headerBytes := make([]byte, int(firstFileLBA)*sectorSize)

	pvd := headerBytes[int(cPVDSector)*sectorSize : int(cPVDSector+1)*sectorSize]
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	copyPadded(pvd[8:40], "LINUX")
	copyPadded(pvd[40:72], volID)
	putBoth32(pvd[80:88], totalSectors)
	putBoth16(pvd[120:124], 1)
	putBoth16(pvd[124:128], 1)
	putBoth16(pvd[128:132], sectorSize)
	putBoth32(pvd[132:140], uint32(len(pathLBytes)&0xffffffff))
	binary.LittleEndian.PutUint32(pvd[140:144], pathLSector)
	binary.BigEndian.PutUint32(pvd[148:152], pathMSector)
	rootNode := orderedDirs[0]
	copy(pvd[156:190], makeDirRecord([]byte{0x00}, rootNode.lba, uint32(len(rootNode.dirBytes)&0xffffffff), 0x02, now))
	copyPadded(pvd[318:446], "SHOAL")
	copyPadded(pvd[446:574], "SHOAL")
	copyPadded(pvd[574:702], "SHOAL VIRTUAL ISO")
	copy(pvd[813:830], formatPVDTime(now))
	copy(pvd[830:847], formatPVDTime(now))
	copy(pvd[847:864], "0000000000000000\x00")
	copy(pvd[864:881], "0000000000000000\x00")
	pvd[881] = 1

	if bootable {
		bootRec := headerBytes[int(bootRecSector)*sectorSize : int(bootRecSector+1)*sectorSize]
		bootRec[0] = 0
		copy(bootRec[1:6], "CD001")
		bootRec[6] = 1
		copy(bootRec[7:39], "EL TORITO SPECIFICATION")
		binary.LittleEndian.PutUint32(bootRec[71:75], catalogSector)

		cat := headerBytes[int(catalogSector)*sectorSize : int(catalogSector+1)*sectorSize]
		writeElToritoCatalog(cat, hasBIOS, biosRBA, biosLoadSectors, hasUEFI, uefiRBA, uefiLoadSectors)
	}

	term := headerBytes[int(termSec)*sectorSize : int(termSec+1)*sectorSize]
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1

	copy(headerBytes[int(pathLSector)*sectorSize:], pathLBytes)
	copy(headerBytes[int(pathMSector)*sectorSize:], pathMBytes)
	for _, dn := range orderedDirs {
		copy(headerBytes[int(dn.lba)*sectorSize:], dn.dirBytes)
	}

	extents := make([]isoExtent, 0, 1+len(fileExtents))
	extents = append(extents, isoExtent{
		start: 0,
		end:   int64(len(headerBytes)),
		data:  headerBytes,
		label: "ISO9660 + El Torito Metadata",
	})
	extents = append(extents, fileExtents...)

	summary := fmt.Sprintf("Shoal Composed VirtualISO (%s)\nTotal sectors: %d (%d bytes)\nBootable: %v (BIOS RBA %d, UEFI RBA %d)\n\nExtents:\n%s",
		volID, totalSectors, int64(totalSectors)*sectorSize, bootable, biosRBA, uefiRBA, layoutBuf.String())

	return &VirtualISO{
		totalSize: int64(totalSectors) * sectorSize,
		modTime:   now,
		extents:   extents,
		layout:    summary,
	}, nil
}

func encodeComposeDirSectors(dn, parent *composeDirNode, fileLBAs map[*composeTreeFile]uint32, now time.Time) []byte {
	var out []byte
	curSec := make([]byte, sectorSize)
	used := 0
	emit := func(rec []byte) {
		if used+len(rec) > sectorSize {
			out = append(out, curSec...)
			curSec = make([]byte, sectorSize)
			used = 0
		}
		copy(curSec[used:], rec)
		used += len(rec)
	}

	selfBytes := dn.sectors * sectorSize
	if selfBytes == 0 {
		selfBytes = sectorSize
	}
	parentBytes := parent.sectors * sectorSize
	if parentBytes == 0 {
		parentBytes = sectorSize
	}

	emit(makeDirRecord([]byte{0x00}, dn.lba, selfBytes, 0x02, now))
	emit(makeDirRecord([]byte{0x01}, parent.lba, parentBytes, 0x02, now))

	for _, child := range dn.childDirs {
		childBytes := child.sectors * sectorSize
		if childBytes == 0 {
			childBytes = sectorSize
		}
		emit(makeDirRecord([]byte(child.name), child.lba, childBytes, 0x02, now))
	}

	for _, tf := range dn.files {
		lba := fileLBAs[tf]
		rem := tf.size
		if rem <= maxSingleExtentBytes {
			emit(makeDirRecord([]byte(tf.isoFileID), lba, uint32(rem&0xffffffff), 0x00, now))
			continue
		}
		curExtLBA := lba
		for rem > 0 {
			chunk := rem
			flags := byte(0x00)
			if chunk > maxSingleExtentBytes {
				chunk = maxSingleExtentBytes
				flags = 0x80
			}
			emit(makeDirRecord([]byte(tf.isoFileID), curExtLBA, uint32(chunk&0xffffffff), flags, now))
			curExtLBA += uint32((chunk / sectorSize) & 0xffffffff)
			rem -= chunk
		}
	}

	out = append(out, curSec...)
	return out
}

func writeElToritoCatalog(catalog []byte, hasBIOS bool, biosRBA uint32, biosLoadSectors uint16, hasUEFI bool, uefiRBA uint32, uefiLoadSectors uint16) {
	defaultPlatform := byte(0x00)
	if !hasBIOS && hasUEFI {
		defaultPlatform = 0xEF
	}
	catalog[0] = 0x01
	catalog[1] = defaultPlatform
	copy(catalog[4:28], "SHOAL")
	catalog[30] = 0x55
	catalog[31] = 0xAA
	var sum uint16
	for i := 0; i < 32; i += 2 {
		if i == 28 {
			continue
		}
		sum += binary.LittleEndian.Uint16(catalog[i : i+2])
	}
	binary.LittleEndian.PutUint16(catalog[28:30], uint16(0)-sum)

	if hasBIOS {
		if biosLoadSectors == 0 {
			biosLoadSectors = 4
		}
		catalog[32] = 0x88
		catalog[33] = 0x00
		binary.LittleEndian.PutUint16(catalog[38:40], biosLoadSectors)
		binary.LittleEndian.PutUint32(catalog[40:44], biosRBA)
		if hasUEFI {
			catalog[64] = 0x91
			catalog[65] = 0xEF
			binary.LittleEndian.PutUint16(catalog[66:68], 1)
			catalog[96] = 0x88
			catalog[97] = 0x00
			binary.LittleEndian.PutUint16(catalog[102:104], uefiLoadSectors)
			binary.LittleEndian.PutUint32(catalog[104:108], uefiRBA)
		}
	} else if hasUEFI {
		catalog[32] = 0x88
		catalog[33] = 0x00
		binary.LittleEndian.PutUint16(catalog[38:40], uefiLoadSectors)
		binary.LittleEndian.PutUint32(catalog[40:44], uefiRBA)
	}
}

func sectorsFor64(n int64) uint32 {
	if n <= 0 {
		return 0
	}
	return uint32(((n + sectorSize - 1) / sectorSize) & 0xffffffff)
}
