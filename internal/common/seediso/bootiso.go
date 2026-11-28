package seediso

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// LiveImageConfig points to the extracted shoal-live-image-amd64 files on disk.
// A single shared copy on disk backs any number of concurrent per-job VirtualISOs.
type LiveImageConfig struct {
	Dir string // directory containing vmlinuz, initrd.gz, efiboot.img, isolinux.bin, ldlinux.c32, [filesystem.squashfs]
}

type isoExtent struct {
	start      int64
	end        int64
	data       []byte // in-memory bytes (metadata, plan.json, patched isolinux.bin, isolinux.cfg)
	path       string // disk file path (vmlinuz, initrd.gz, efiboot.img, filesystem.squashfs, img-*.tar)
	fileOffset int64  // byte offset inside path (enables zero-copy slices of a base ISO)
	label      string // human-readable debug label
}

// VirtualISO is a zero-copy, thread-safe El Torito (UEFI + BIOS) ISO9660 image
// backed by shared files on disk plus a small in-memory metadata header.
// Call NewReader() per HTTP request to serve via http.ServeContent (GET/HEAD/Range).
type VirtualISO struct {
	totalSize int64
	modTime   time.Time
	extents   []isoExtent
	layout    string
}

// Size returns the total byte size of the virtual ISO image.
func (v *VirtualISO) Size() int64 { return v.totalSize }

// ModTime returns the creation timestamp for HTTP Last-Modified / Range validation.
func (v *VirtualISO) ModTime() time.Time { return v.modTime }

// LayoutSummary returns a human-readable sector/extent map for debugging.
func (v *VirtualISO) LayoutSummary() string { return v.layout }

// NewReader returns an independent io.ReadSeekCloser over the virtual ISO.
// Safe for concurrent HTTP Range requests from a BMC.
func (v *VirtualISO) NewReader() io.ReadSeekCloser {
	return &virtualISOReader{iso: v}
}

// WriteToFile materializes the entire virtual ISO to dstPath (used only when
// debug ISO dumping is explicitly enabled via SHOAL_ISO_DEBUG_DIR or -debug-save-iso).
func (v *VirtualISO) WriteToFile(dstPath string) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("seediso: mkdir debug dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "debug-iso-*.tmp")
	if err != nil {
		return fmt.Errorf("seediso: temp debug iso: %w", err)
	}
	tmpName := tmp.Name()
	r := v.NewReader()
	_, copyErr := io.Copy(tmp, r)
	_ = r.Close()
	closeErr := tmp.Close()
	if copyErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("seediso: write debug iso: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("seediso: close debug iso: %w", closeErr)
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("seediso: rename debug iso: %w", err)
	}
	return nil
}

type virtualISOReader struct {
	iso *VirtualISO
	pos int64
}

func (r *virtualISOReader) Close() error { return nil }

func (r *virtualISOReader) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.pos + offset
	case io.SeekEnd:
		next = r.iso.totalSize + offset
	default:
		return 0, fmt.Errorf("seediso: invalid whence %d", whence)
	}
	if next < 0 {
		return 0, fmt.Errorf("seediso: negative seek position")
	}
	r.pos = next
	return r.pos, nil
}

func (r *virtualISOReader) Read(p []byte) (int, error) {
	if r.pos >= r.iso.totalSize {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	// Binary search for the extent containing r.pos.
	idx := sort.Search(len(r.iso.extents), func(i int) bool {
		return r.iso.extents[i].end > r.pos
	})
	if idx >= len(r.iso.extents) {
		// Trailing sector padding after the final file up to totalSize reads as zeros.
		n := r.iso.totalSize - r.pos
		if int64(len(p)) < n {
			n = int64(len(p))
		}
		for i := int64(0); i < n; i++ {
			p[i] = 0
		}
		r.pos += n
		return int(n), nil
	}
	ext := r.iso.extents[idx]
	// Gap between extents (sector padding) reads as zeros.
	if r.pos < ext.start {
		n := ext.start - r.pos
		if int64(len(p)) < n {
			n = int64(len(p))
		}
		for i := int64(0); i < n; i++ {
			p[i] = 0
		}
		r.pos += n
		return int(n), nil
	}

	avail := ext.end - r.pos
	want := int64(len(p))
	if want > avail {
		want = avail
	}
	rel := r.pos - ext.start

	if ext.path != "" {
		f, err := os.Open(ext.path)
		if err != nil {
			return 0, fmt.Errorf("seediso: open backing file %s: %w", ext.path, err)
		}
		n, rerr := f.ReadAt(p[:want], ext.fileOffset+rel)
		_ = f.Close()
		r.pos += int64(n)
		if rerr != nil && rerr != io.EOF {
			return n, rerr
		}
		return n, nil
	}

	n := copy(p[:want], ext.data[rel:rel+want])
	r.pos += int64(n)
	return n, nil
}

// BuildBootableVirtualISO constructs a zero-copy dual-boot (UEFI + BIOS El Torito)
// ISO9660 VirtualISO from a shared live-image directory plus per-job root files
// (such as plan.json and pulled OCI container img-*.tar archives).
func BuildBootableVirtualISO(volumeID string, liveImage LiveImageConfig, rootFiles []FileSource) (*VirtualISO, error) {
	if strings.TrimSpace(liveImage.Dir) == "" {
		return nil, fmt.Errorf("seediso: live-image directory required")
	}
	volID := sanitizeISOString(volumeID, 32)
	if volID == "" {
		volID = "SHOAL_LIVE"
	}

	reqFile := func(name string) (string, int64, error) {
		p := filepath.Join(liveImage.Dir, name)
		st, err := os.Stat(p)
		if err != nil {
			return "", 0, fmt.Errorf("seediso: live-image missing %s: %w", name, err)
		}
		return p, st.Size(), nil
	}

	vmlinuzPath, vmlinuzSize, err := reqFile("vmlinuz")
	if err != nil {
		return nil, err
	}
	initrdPath, initrdSize, err := reqFile("initrd.gz")
	if err != nil {
		return nil, err
	}
	efibootPath, efibootSize, err := reqFile("efiboot.img")
	if err != nil {
		return nil, err
	}
	isolinuxPath, _, err := reqFile("isolinux.bin")
	if err != nil {
		return nil, err
	}
	isolinuxRaw, err := os.ReadFile(isolinuxPath)
	if err != nil {
		return nil, fmt.Errorf("seediso: read isolinux.bin: %w", err)
	}
	ldlinuxPath, ldlinuxSize, err := reqFile("ldlinux.c32")
	if err != nil {
		return nil, err
	}

	// Optional containers squashfs rootfs.
	squashPath := filepath.Join(liveImage.Dir, "filesystem.squashfs")
	var squashSize int64
	hasSquash := false
	if st, err := os.Stat(squashPath); err == nil && !st.IsDir() {
		hasSquash = true
		squashSize = st.Size()
	}

	isolinuxCfg := []byte("DEFAULT shoal\nTIMEOUT 10\nPROMPT 0\nLABEL shoal\n  KERNEL /boot/vmlinuz\n  APPEND initrd=/boot/initrd.gz console=tty0 console=ttyS0,115200n8 console=ttyS1,115200n8 quiet\n")

	// Fixed metadata sector map:
	//   0..15 : System Area (zeros)
	//   16    : Primary Volume Descriptor (PVD)
	//   17    : El Torito Boot Record Volume Descriptor
	//   18    : Volume Descriptor Set Terminator
	//   19    : L-Type Path Table
	//   20    : M-Type Path Table
	//   21    : El Torito Boot Catalog
	//   22    : Root Directory (/)
	//   23    : /BOOT Directory
	//   24    : /BOOT/ISOLINUX Directory
	//   25    : /LIVE Directory (if hasSquash, else first data sector)
	const (
		bPVDSector       = 16
		bBootRecSector   = 17
		bTermSector      = 18
		bPathLSector     = 19
		bPathMSector     = 20
		bCatalogSector   = 21
		bRootDirSector   = 22
		bBootDirSector   = 23
		bIsolinuxDirSect = 24
		bLiveDirSector   = 25
	)

	nextLBA := uint32(25)
	if hasSquash {
		nextLBA = 26
	}

	type placedFile struct {
		isoName string
		lba     uint32
		size    uint32
		sectors uint32
		data    []byte
		path    string
		label   string
	}
	var allExtents []isoExtent
	var layoutBuf bytes.Buffer

	place := func(isoName string, size int64, data []byte, diskPath, label string) placedFile {
		lba := nextLBA
		nSec := sectorsFor(int(size))
		if nSec == 0 {
			nSec = 1
		}
		nextLBA += nSec
		start := int64(lba) * sectorSize
		allExtents = append(allExtents, isoExtent{
			start: start,
			end:   start + size,
			data:  data,
			path:  diskPath,
			label: label,
		})
		fmt.Fprintf(&layoutBuf, "LBA %-8d (%8d sectors, %10d bytes) %s\n", lba, nSec, size, label)
		return placedFile{
			isoName: isoName,
			lba:     lba,
			size:    uint32(size),
			sectors: nSec,
			data:    data,
			path:    diskPath,
			label:   label,
		}
	}

	// Place boot files.
	pVmlinuz := place("VMLINUZ;1", vmlinuzSize, nil, vmlinuzPath, "/boot/vmlinuz")
	pInitrd := place("INITRD.GZ;1", initrdSize, nil, initrdPath, "/boot/initrd.gz")
	pEfiboot := place("EFIBOOT.IMG;1", efibootSize, nil, efibootPath, "/boot/efiboot.img")

	// Patch isolinux.bin Boot Info Table (offset 8..63) before placing.
	isolinuxLBA := nextLBA
	isolinuxPatched := patchBootInfoTable(isolinuxRaw, bPVDSector, isolinuxLBA)
	pIsolinux := place("ISOLINUX.BIN;1", int64(len(isolinuxPatched)), isolinuxPatched, "", "/boot/isolinux/isolinux.bin")
	pLdlinux := place("LDLINUX.C32;1", ldlinuxSize, nil, ldlinuxPath, "/boot/isolinux/ldlinux.c32")
	pIsolinuxCfg := place("ISOLINUX.CFG;1", int64(len(isolinuxCfg)), isolinuxCfg, "", "/boot/isolinux/isolinux.cfg")

	var pSquash placedFile
	if hasSquash {
		pSquash = place("FILESYSTEM.SQUASHFS;1", squashSize, nil, squashPath, "/live/filesystem.squashfs")
	}

	// Place per-job root files (plan.json, img-*.tar, etc.).
	sortedRoot := make([]FileSource, len(rootFiles))
	copy(sortedRoot, rootFiles)
	sort.Slice(sortedRoot, func(i, j int) bool { return sortedRoot[i].Name < sortedRoot[j].Name })

	var placedRoot []placedFile
	seenRoot := map[string]struct{}{}
	for _, rf := range sortedRoot {
		isoName := normalizeFileName(rf.Name)
		if isoName == "" {
			return nil, fmt.Errorf("seediso: invalid root filename %q", rf.Name)
		}
		if _, dup := seenRoot[isoName]; dup {
			return nil, fmt.Errorf("seediso: duplicate root filename %q", rf.Name)
		}
		seenRoot[isoName] = struct{}{}
		var sz int64
		if rf.Path != "" {
			st, err := os.Stat(rf.Path)
			if err != nil {
				return nil, fmt.Errorf("seediso: stat %s: %w", rf.Path, err)
			}
			sz = st.Size()
		} else {
			sz = int64(len(rf.Data))
		}
		placedRoot = append(placedRoot, place(isoName, sz, rf.Data, rf.Path, "/"+rf.Name))
	}

	totalSectors := nextLBA
	now := time.Now().UTC()

	// Build directory sectors.
	var rootBuf bytes.Buffer
	writeDirRecord(&rootBuf, []byte{0x00}, bRootDirSector, sectorSize, 0x02, now)
	writeDirRecord(&rootBuf, []byte{0x01}, bRootDirSector, sectorSize, 0x02, now)
	writeDirRecord(&rootBuf, []byte("BOOT"), bBootDirSector, sectorSize, 0x02, now)
	if hasSquash {
		writeDirRecord(&rootBuf, []byte("LIVE"), bLiveDirSector, sectorSize, 0x02, now)
	}
	for _, pf := range placedRoot {
		writeDirRecord(&rootBuf, []byte(pf.isoName), pf.lba, pf.size, 0x00, now)
	}
	if rootBuf.Len() > sectorSize {
		return nil, fmt.Errorf("seediso: root directory exceeds single sector")
	}

	var bootBuf bytes.Buffer
	writeDirRecord(&bootBuf, []byte{0x00}, bBootDirSector, sectorSize, 0x02, now)
	writeDirRecord(&bootBuf, []byte{0x01}, bRootDirSector, sectorSize, 0x02, now)
	writeDirRecord(&bootBuf, []byte("ISOLINUX"), bIsolinuxDirSect, sectorSize, 0x02, now)
	writeDirRecord(&bootBuf, []byte(pEfiboot.isoName), pEfiboot.lba, pEfiboot.size, 0x00, now)
	writeDirRecord(&bootBuf, []byte(pInitrd.isoName), pInitrd.lba, pInitrd.size, 0x00, now)
	writeDirRecord(&bootBuf, []byte(pVmlinuz.isoName), pVmlinuz.lba, pVmlinuz.size, 0x00, now)

	var isoDirBuf bytes.Buffer
	writeDirRecord(&isoDirBuf, []byte{0x00}, bIsolinuxDirSect, sectorSize, 0x02, now)
	writeDirRecord(&isoDirBuf, []byte{0x01}, bBootDirSector, sectorSize, 0x02, now)
	writeDirRecord(&isoDirBuf, []byte(pIsolinux.isoName), pIsolinux.lba, pIsolinux.size, 0x00, now)
	writeDirRecord(&isoDirBuf, []byte(pIsolinuxCfg.isoName), pIsolinuxCfg.lba, pIsolinuxCfg.size, 0x00, now)
	writeDirRecord(&isoDirBuf, []byte(pLdlinux.isoName), pLdlinux.lba, pLdlinux.size, 0x00, now)

	var liveBuf bytes.Buffer
	if hasSquash {
		writeDirRecord(&liveBuf, []byte{0x00}, bLiveDirSector, sectorSize, 0x02, now)
		writeDirRecord(&liveBuf, []byte{0x01}, bRootDirSector, sectorSize, 0x02, now)
		writeDirRecord(&liveBuf, []byte(pSquash.isoName), pSquash.lba, pSquash.size, 0x00, now)
	}

	// Build Path Tables (L-type LE and M-type BE).
	type ptEntry struct {
		name   []byte
		lba    uint32
		parent uint16
	}
	ptEntries := []ptEntry{
		{[]byte{0x00}, bRootDirSector, 1},
		{[]byte("BOOT"), bBootDirSector, 1},
	}
	if hasSquash {
		ptEntries = append(ptEntries, ptEntry{[]byte("LIVE"), bLiveDirSector, 1})
	}
	ptEntries = append(ptEntries, ptEntry{[]byte("ISOLINUX"), bIsolinuxDirSect, 2})

	var pathL, pathM bytes.Buffer
	for _, e := range ptEntries {
		writePathTableEntry(&pathL, e.name, e.lba, e.parent, false)
		writePathTableEntry(&pathM, e.name, e.lba, e.parent, true)
	}

	// Build El Torito Boot Catalog (sector 21).
	catalog := make([]byte, sectorSize)
	// 1. Validation entry (bytes 0..31)
	catalog[0] = 0x01 // Header ID
	catalog[1] = 0x00 // Platform ID: 80x86
	copy(catalog[4:28], "SHOAL")
	catalog[30] = 0x55
	catalog[31] = 0xAA
	// Compute 16-bit LE checksum so sum of all 16 words == 0.
	var sum uint16
	for i := 0; i < 32; i += 2 {
		if i == 28 {
			continue
		}
		sum += binary.LittleEndian.Uint16(catalog[i : i+2])
	}
	binary.LittleEndian.PutUint16(catalog[28:30], uint16(0)-sum)

	// 2. Initial/Default Entry (BIOS isolinux.bin, bytes 32..63)
	catalog[32] = 0x88                               // Bootable
	catalog[33] = 0x00                               // No emulation
	binary.LittleEndian.PutUint16(catalog[38:40], 4) // Load 4 virtual (512B) sectors
	binary.LittleEndian.PutUint32(catalog[40:44], pIsolinux.lba)

	// 3. Section Header Entry (UEFI, bytes 64..95)
	catalog[64] = 0x91                               // Final section header
	catalog[65] = 0xEF                               // Platform ID: UEFI
	binary.LittleEndian.PutUint16(catalog[66:68], 1) // 1 section entry follows

	// 4. Section Entry (UEFI efiboot.img, bytes 96..127)
	catalog[96] = 0x88 // Bootable
	catalog[97] = 0x00 // No emulation
	efiSectors512 := uint16((efibootSize + 511) / 512)
	binary.LittleEndian.PutUint16(catalog[102:104], efiSectors512)
	binary.LittleEndian.PutUint32(catalog[104:108], pEfiboot.lba)

	// Build Primary Volume Descriptor (sector 16).
	pvd := make([]byte, sectorSize)
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	copyPadded(pvd[8:40], "LINUX", ' ')
	copyPadded(pvd[40:72], volID, ' ')
	putBoth32(pvd[80:88], totalSectors)
	putBoth16(pvd[120:124], 1)
	putBoth16(pvd[124:128], 1)
	putBoth16(pvd[128:132], sectorSize)
	putBoth32(pvd[132:140], uint32(pathL.Len()))
	binary.LittleEndian.PutUint32(pvd[140:144], bPathLSector)
	binary.BigEndian.PutUint32(pvd[148:152], bPathMSector)
	copy(pvd[156:190], makeDirRecord([]byte{0x00}, bRootDirSector, sectorSize, 0x02, now))
	copyPadded(pvd[190:318], "", ' ')
	copyPadded(pvd[318:446], "SHOAL", ' ')
	copyPadded(pvd[446:574], "SHOAL", ' ')
	copyPadded(pvd[574:702], "SHOAL VIRTUAL ISO", ' ')
	copyPadded(pvd[702:739], "", ' ')
	copyPadded(pvd[739:776], "", ' ')
	copyPadded(pvd[776:813], "", ' ')
	copy(pvd[813:830], formatPVDTime(now))
	copy(pvd[830:847], formatPVDTime(now))
	copy(pvd[847:864], "0000000000000000\x00")
	copy(pvd[864:881], "0000000000000000\x00")
	pvd[881] = 1

	// Build El Torito Boot Record Volume Descriptor (sector 17).
	bootRec := make([]byte, sectorSize)
	bootRec[0] = 0 // Boot Record
	copy(bootRec[1:6], "CD001")
	bootRec[6] = 1
	copy(bootRec[7:39], "EL TORITO SPECIFICATION")
	binary.LittleEndian.PutUint32(bootRec[71:75], bCatalogSector)

	// Build Volume Descriptor Set Terminator (sector 18).
	term := make([]byte, sectorSize)
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1

	// Pack sectors 0..firstDataSector-1 into a single small in-memory header extent.
	metaSectors := int(bLiveDirSector)
	if hasSquash {
		metaSectors = int(bLiveDirSector) + 1
	}
	headerBytes := make([]byte, metaSectors*sectorSize)
	copy(headerBytes[bPVDSector*sectorSize:], pvd)
	copy(headerBytes[bBootRecSector*sectorSize:], bootRec)
	copy(headerBytes[bTermSector*sectorSize:], term)
	copy(headerBytes[bPathLSector*sectorSize:], padSector(pathL.Bytes()))
	copy(headerBytes[bPathMSector*sectorSize:], padSector(pathM.Bytes()))
	copy(headerBytes[bCatalogSector*sectorSize:], catalog)
	copy(headerBytes[bRootDirSector*sectorSize:], padSector(rootBuf.Bytes()))
	copy(headerBytes[bBootDirSector*sectorSize:], padSector(bootBuf.Bytes()))
	copy(headerBytes[bIsolinuxDirSect*sectorSize:], padSector(isoDirBuf.Bytes()))
	if hasSquash {
		copy(headerBytes[bLiveDirSector*sectorSize:], padSector(liveBuf.Bytes()))
	}

	extents := make([]isoExtent, 0, 1+len(allExtents))
	extents = append(extents, isoExtent{
		start: 0,
		end:   int64(len(headerBytes)),
		data:  headerBytes,
		label: "ISO9660 + El Torito Metadata",
	})
	extents = append(extents, allExtents...)

	headerSummary := fmt.Sprintf("Shoal VirtualISO (%s)\nTotal sectors: %d (%d bytes)\nEl Torito catalog: LBA %d (BIOS isolinux LBA %d, UEFI efiboot LBA %d)\n\nExtents:\n%s",
		volID, totalSectors, int64(totalSectors)*sectorSize, bCatalogSector, pIsolinux.lba, pEfiboot.lba, layoutBuf.String())

	return &VirtualISO{
		totalSize: int64(totalSectors) * sectorSize,
		modTime:   now,
		extents:   extents,
		layout:    headerSummary,
	}, nil
}

func writePathTableEntry(buf *bytes.Buffer, name []byte, lba uint32, parent uint16, bigEndian bool) {
	buf.WriteByte(byte(len(name)))
	buf.WriteByte(0)
	var b4 [4]byte
	var b2 [2]byte
	if bigEndian {
		binary.BigEndian.PutUint32(b4[:], lba)
		binary.BigEndian.PutUint16(b2[:], parent)
	} else {
		binary.LittleEndian.PutUint32(b4[:], lba)
		binary.LittleEndian.PutUint16(b2[:], parent)
	}
	buf.Write(b4[:])
	buf.Write(b2[:])
	buf.Write(name)
	if len(name)%2 == 1 {
		buf.WriteByte(0)
	}
}

// patchBootInfoTable writes the 56-byte isolinux Boot Info Table at bytes 8..63
// (matching `xorriso -boot-info-table`).
func patchBootInfoTable(raw []byte, pvdLBA, fileLBA uint32) []byte {
	out := make([]byte, len(raw))
	copy(out, raw)
	if len(out) < 64 {
		return out
	}
	binary.LittleEndian.PutUint32(out[8:12], pvdLBA)
	binary.LittleEndian.PutUint32(out[12:16], fileLBA)
	binary.LittleEndian.PutUint32(out[16:20], uint32(len(out)))
	var checksum uint32
	for i := 64; i+4 <= len(out); i += 4 {
		checksum += binary.LittleEndian.Uint32(out[i : i+4])
	}
	binary.LittleEndian.PutUint32(out[20:24], checksum)
	return out
}
