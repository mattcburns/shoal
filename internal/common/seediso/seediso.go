// Package seediso generates minimal, ECMA-119 (ISO9660) bootless data images in
// pure Go (stdlib only, zero external tools) for attaching per-job plan.json or
// cloud-init/NoCloud seed files over Redfish Virtual Media.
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

const (
	sectorSize = 2048

	pvdSector        = 16
	termSector       = 17
	pathTableLSector = 18
	pathTableMSector = 19
	rootDirSector    = 20
	firstDataSector  = 21
)

// Build creates an ISO9660 image in memory containing the given root-level files.
// Filenames are normalized to ISO9660 uppercase identifiers with ";1" version
// suffixes (Linux isofs mounts these as lowercase by default, e.g. "plan.json").
func Build(volumeID string, files map[string][]byte) ([]byte, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("seediso: at least one file is required")
	}

	volID := sanitizeISOString(volumeID, 32)
	if volID == "" {
		volID = "SHOAL_SEED"
	}

	type fileEntry struct {
		isoName string
		data    []byte
		lba     uint32
		sectors uint32
	}

	names := make([]string, 0, len(files))
	for k := range files {
		names = append(names, k)
	}
	sort.Strings(names)

	entries := make([]fileEntry, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	nextLBA := uint32(firstDataSector)
	for _, rawName := range names {
		isoName := normalizeFileName(rawName)
		if isoName == "" {
			return nil, fmt.Errorf("seediso: invalid filename %q", rawName)
		}
		if _, dup := seen[isoName]; dup {
			return nil, fmt.Errorf("seediso: duplicate normalized filename %q", isoName)
		}
		seen[isoName] = struct{}{}
		data := files[rawName]
		nSec := sectorsFor(len(data))
		if nSec == 0 {
			nSec = 1
		}
		entries = append(entries, fileEntry{
			isoName: isoName,
			data:    data,
			lba:     nextLBA,
			sectors: nSec,
		})
		nextLBA += nSec
	}

	now := time.Now().UTC()

	// Build root directory sector ('.', '..', and file records).
	var rootBuf bytes.Buffer
	writeDirRecord(&rootBuf, []byte{0x00}, rootDirSector, sectorSize, 0x02, now)
	writeDirRecord(&rootBuf, []byte{0x01}, rootDirSector, sectorSize, 0x02, now)
	for _, e := range entries {
		rec := makeDirRecord([]byte(e.isoName), e.lba, uint32(len(e.data)), 0x00, now)
		if rootBuf.Len()+len(rec) > sectorSize {
			return nil, fmt.Errorf("seediso: too many root directory entries for single-sector root")
		}
		rootBuf.Write(rec)
	}
	rootSectorBytes := padSector(rootBuf.Bytes())

	// Build L-type (little-endian) and M-type (big-endian) path tables (root only, 10 bytes).
	pathL := make([]byte, 10)
	pathL[0] = 1 // len of dir id
	pathL[1] = 0 // ext attr
	binary.LittleEndian.PutUint32(pathL[2:6], rootDirSector)
	binary.LittleEndian.PutUint16(pathL[6:8], 1) // parent dir #1
	pathL[8] = 0x00                              // root id
	pathL[9] = 0x00                              // pad

	pathM := make([]byte, 10)
	pathM[0] = 1
	pathM[1] = 0
	binary.BigEndian.PutUint32(pathM[2:6], rootDirSector)
	binary.BigEndian.PutUint16(pathM[6:8], 1)
	pathM[8] = 0x00
	pathM[9] = 0x00

	totalSectors := nextLBA

	// Build Primary Volume Descriptor (sector 16).
	pvd := make([]byte, sectorSize)
	pvd[0] = 1 // Primary Volume Descriptor
	copy(pvd[1:6], "CD001")
	pvd[6] = 1 // version
	copyPadded(pvd[8:40], "LINUX", ' ')
	copyPadded(pvd[40:72], volID, ' ')
	putBoth32(pvd[80:88], totalSectors)
	putBoth16(pvd[120:124], 1) // volume set size
	putBoth16(pvd[124:128], 1) // volume sequence number
	putBoth16(pvd[128:132], sectorSize)
	putBoth32(pvd[132:140], uint32(len(pathL)))
	binary.LittleEndian.PutUint32(pvd[140:144], pathTableLSector)
	binary.BigEndian.PutUint32(pvd[148:152], pathTableMSector)
	// Root directory record (34 bytes at offset 156).
	rootRec := makeDirRecord([]byte{0x00}, rootDirSector, sectorSize, 0x02, now)
	copy(pvd[156:190], rootRec)
	copyPadded(pvd[190:318], "", ' ')
	copyPadded(pvd[318:446], "SHOAL", ' ')
	copyPadded(pvd[446:574], "SHOAL", ' ')
	copyPadded(pvd[574:702], "SHOAL SEEDISO", ' ')
	copyPadded(pvd[702:739], "", ' ')
	copyPadded(pvd[739:776], "", ' ')
	copyPadded(pvd[776:813], "", ' ')
	copy(pvd[813:830], formatPVDTime(now))
	copy(pvd[830:847], formatPVDTime(now))
	copy(pvd[847:864], "0000000000000000\x00")
	copy(pvd[864:881], "0000000000000000\x00")
	pvd[881] = 1 // file structure version

	// Build Volume Descriptor Set Terminator (sector 17).
	term := make([]byte, sectorSize)
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1

	// Assemble complete ISO image.
	img := make([]byte, int(totalSectors)*sectorSize)
	copy(img[pvdSector*sectorSize:], pvd)
	copy(img[termSector*sectorSize:], term)
	copy(img[pathTableLSector*sectorSize:], padSector(pathL))
	copy(img[pathTableMSector*sectorSize:], padSector(pathM))
	copy(img[rootDirSector*sectorSize:], rootSectorBytes)
	for _, e := range entries {
		copy(img[int(e.lba)*sectorSize:], e.data)
	}
	return img, nil
}

// FileSource describes a file to include in the root of a seed ISO, either from
// in-memory Data or streamed directly from a file on disk at Path.
type FileSource struct {
	Name string
	Data []byte
	Path string
}

// WriteFile generates an ISO9660 seed image and writes it atomically to dstPath.
func WriteFile(dstPath, volumeID string, files map[string][]byte) error {
	sources := make([]FileSource, 0, len(files))
	for k, v := range files {
		sources = append(sources, FileSource{Name: k, Data: v})
	}
	return WriteSources(dstPath, volumeID, sources)
}

// WriteSources generates an ISO9660 seed image and streams file payloads
// directly to dstPath (atomically via temp file + rename), avoiding buffering
// large container tarballs in memory.
func WriteSources(dstPath, volumeID string, sources []FileSource) error {
	if len(sources) == 0 {
		return fmt.Errorf("seediso: at least one file is required")
	}

	volID := sanitizeISOString(volumeID, 32)
	if volID == "" {
		volID = "SHOAL_SEED"
	}

	type fileEntry struct {
		isoName string
		data    []byte
		path    string
		size    uint32
		lba     uint32
		sectors uint32
	}

	sorted := make([]FileSource, len(sources))
	copy(sorted, sources)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	entries := make([]fileEntry, 0, len(sorted))
	seen := make(map[string]struct{}, len(sorted))
	nextLBA := uint32(firstDataSector)
	for _, s := range sorted {
		isoName := normalizeFileName(s.Name)
		if isoName == "" {
			return fmt.Errorf("seediso: invalid filename %q", s.Name)
		}
		if _, dup := seen[isoName]; dup {
			return fmt.Errorf("seediso: duplicate normalized filename %q", isoName)
		}
		seen[isoName] = struct{}{}

		var sz int64
		if s.Path != "" {
			st, err := os.Stat(s.Path)
			if err != nil {
				return fmt.Errorf("seediso: stat %s: %w", s.Path, err)
			}
			sz = st.Size()
		} else {
			sz = int64(len(s.Data))
		}
		if sz > int64(^uint32(0)) {
			return fmt.Errorf("seediso: file %q exceeds 4 GiB ISO9660 single-extent limit", s.Name)
		}
		nSec := sectorsFor(int(sz))
		if nSec == 0 {
			nSec = 1
		}
		entries = append(entries, fileEntry{
			isoName: isoName,
			data:    s.Data,
			path:    s.Path,
			size:    uint32(sz),
			lba:     nextLBA,
			sectors: nSec,
		})
		nextLBA += nSec
	}

	now := time.Now().UTC()

	var rootBuf bytes.Buffer
	writeDirRecord(&rootBuf, []byte{0x00}, rootDirSector, sectorSize, 0x02, now)
	writeDirRecord(&rootBuf, []byte{0x01}, rootDirSector, sectorSize, 0x02, now)
	for _, e := range entries {
		rec := makeDirRecord([]byte(e.isoName), e.lba, e.size, 0x00, now)
		if rootBuf.Len()+len(rec) > sectorSize {
			return fmt.Errorf("seediso: too many root directory entries for single-sector root")
		}
		rootBuf.Write(rec)
	}
	rootSectorBytes := padSector(rootBuf.Bytes())

	pathL := make([]byte, 10)
	pathL[0] = 1
	binary.LittleEndian.PutUint32(pathL[2:6], rootDirSector)
	binary.LittleEndian.PutUint16(pathL[6:8], 1)

	pathM := make([]byte, 10)
	pathM[0] = 1
	binary.BigEndian.PutUint32(pathM[2:6], rootDirSector)
	binary.BigEndian.PutUint16(pathM[6:8], 1)

	totalSectors := nextLBA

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
	putBoth32(pvd[132:140], uint32(len(pathL)))
	binary.LittleEndian.PutUint32(pvd[140:144], pathTableLSector)
	binary.BigEndian.PutUint32(pvd[148:152], pathTableMSector)
	rootRec := makeDirRecord([]byte{0x00}, rootDirSector, sectorSize, 0x02, now)
	copy(pvd[156:190], rootRec)
	copyPadded(pvd[190:318], "", ' ')
	copyPadded(pvd[318:446], "SHOAL", ' ')
	copyPadded(pvd[446:574], "SHOAL", ' ')
	copyPadded(pvd[574:702], "SHOAL SEEDISO", ' ')
	copyPadded(pvd[702:739], "", ' ')
	copyPadded(pvd[739:776], "", ' ')
	copyPadded(pvd[776:813], "", ' ')
	copy(pvd[813:830], formatPVDTime(now))
	copy(pvd[830:847], formatPVDTime(now))
	copy(pvd[847:864], "0000000000000000\x00")
	copy(pvd[864:881], "0000000000000000\x00")
	pvd[881] = 1

	term := make([]byte, sectorSize)
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1

	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("seediso: mkdir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "seed-*.iso.tmp")
	if err != nil {
		return fmt.Errorf("seediso: temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	// Write system area (16 zero sectors) + PVD + Terminator + Path Tables + Root Dir.
	if _, err := tmp.Write(make([]byte, pvdSector*sectorSize)); err != nil {
		cleanup()
		return fmt.Errorf("seediso: write header: %w", err)
	}
	for _, sec := range [][]byte{pvd, term, padSector(pathL), padSector(pathM), rootSectorBytes} {
		if _, err := tmp.Write(sec); err != nil {
			cleanup()
			return fmt.Errorf("seediso: write metadata: %w", err)
		}
	}

	// Stream each file payload padded to sector boundaries.
	zeroPad := make([]byte, sectorSize)
	for _, e := range entries {
		var written int64
		if e.path != "" {
			f, err := os.Open(e.path)
			if err != nil {
				cleanup()
				return fmt.Errorf("seediso: open %s: %w", e.path, err)
			}
			n, err := io.Copy(tmp, f)
			_ = f.Close()
			if err != nil {
				cleanup()
				return fmt.Errorf("seediso: copy %s: %w", e.path, err)
			}
			written = n
		} else {
			n, err := tmp.Write(e.data)
			if err != nil {
				cleanup()
				return fmt.Errorf("seediso: write %s: %w", e.isoName, err)
			}
			written = int64(n)
		}
		targetBytes := int64(e.sectors) * sectorSize
		if rem := targetBytes - written; rem > 0 {
			if _, err := tmp.Write(zeroPad[:rem]); err != nil {
				cleanup()
				return fmt.Errorf("seediso: pad %s: %w", e.isoName, err)
			}
		}
	}

	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("seediso: close: %w", err)
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("seediso: rename: %w", err)
	}
	return nil
}

func makeDirRecord(id []byte, lba, size uint32, flags byte, t time.Time) []byte {
	recLen := 33 + len(id)
	if recLen%2 == 1 {
		recLen++
	}
	b := make([]byte, recLen)
	b[0] = byte(recLen)
	b[1] = 0 // ext attr len
	putBoth32(b[2:10], lba)
	putBoth32(b[10:18], size)
	b[18] = byte(t.Year() - 1900)
	b[19] = byte(t.Month())
	b[20] = byte(t.Day())
	b[21] = byte(t.Hour())
	b[22] = byte(t.Minute())
	b[23] = byte(t.Second())
	b[24] = 0 // UTC offset
	b[25] = flags
	b[26] = 0
	b[27] = 0
	putBoth16(b[28:32], 1) // volume seq num
	b[32] = byte(len(id))
	copy(b[33:], id)
	return b
}

func writeDirRecord(buf *bytes.Buffer, id []byte, lba, size uint32, flags byte, t time.Time) {
	buf.Write(makeDirRecord(id, lba, size, flags, t))
}

func putBoth16(dst []byte, v uint16) {
	binary.LittleEndian.PutUint16(dst[0:2], v)
	binary.BigEndian.PutUint16(dst[2:4], v)
}

func putBoth32(dst []byte, v uint32) {
	binary.LittleEndian.PutUint32(dst[0:4], v)
	binary.BigEndian.PutUint32(dst[4:8], v)
}

func padSector(b []byte) []byte {
	if len(b) >= sectorSize {
		return b[:sectorSize]
	}
	out := make([]byte, sectorSize)
	copy(out, b)
	return out
}

func sectorsFor(n int) uint32 {
	if n <= 0 {
		return 0
	}
	return uint32((n + sectorSize - 1) / sectorSize)
}

func copyPadded(dst []byte, s string, pad byte) {
	for i := range dst {
		dst[i] = pad
	}
	copy(dst, s)
}

func formatPVDTime(t time.Time) string {
	return t.UTC().Format("20060102150405") + "00\x00"
}

func sanitizeISOString(s string, maxLen int) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else if r == '-' || r == ' ' {
			b.WriteByte('_')
		}
		if b.Len() >= maxLen {
			break
		}
	}
	return b.String()
}

func normalizeFileName(name string) string {
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	if name == "" || name == "." || name == "/" {
		return ""
	}
	name = strings.ToUpper(name)
	var b strings.Builder
	for _, r := range name {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' {
			b.WriteRune(r)
		} else if r == '-' {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return ""
	}
	if !strings.HasSuffix(out, ";1") {
		out += ";1"
	}
	return out
}
