// SPDX-License-Identifier: AGPL-3.0-or-later

// Package seediso composes zero-copy ISO9660 (+ El Torito UEFI/BIOS) VirtualISOs
// and indexes existing vendor ISOs in pure Go (stdlib only, zero external tools).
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

const sectorSize = 2048

// LiveImageConfig points to the extracted shoal-live-image-amd64 files on disk.
// A single shared copy on disk backs any number of concurrent per-job VirtualISOs.
type LiveImageConfig struct {
	Dir string // directory containing vmlinuz, initrd.gz, efiboot.img, isolinux.bin, ldlinux.c32, [filesystem.squashfs]
}

type isoExtent struct {
	start      int64
	end        int64
	data       []byte // in-memory bytes (metadata, guestd.json, patched isolinux.bin, isolinux.cfg)
	path       string // disk file path (vmlinuz, initrd.gz, efiboot.img, filesystem.squashfs, overlays)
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
// debug ISO dumping is explicitly enabled via SHOAL_ISO_DEBUG_DIR).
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
	idx := sort.Search(len(r.iso.extents), func(i int) bool {
		return r.iso.extents[i].end > r.pos
	})
	if idx >= len(r.iso.extents) {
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

func makeDirRecord(id []byte, lba, size uint32, flags byte, t time.Time) []byte {
	recLen := 33 + len(id)
	if recLen%2 == 1 {
		recLen++
	}
	b := make([]byte, recLen)
	b[0] = byte(recLen)
	b[1] = 0
	putBoth32(b[2:10], lba)
	putBoth32(b[10:18], size)
	b[18] = byte(t.Year() - 1900)
	b[19] = byte(t.Month())
	b[20] = byte(t.Day())
	b[21] = byte(t.Hour())
	b[22] = byte(t.Minute())
	b[23] = byte(t.Second())
	b[24] = 0
	b[25] = flags
	b[26] = 0
	b[27] = 0
	putBoth16(b[28:32], 1)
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
