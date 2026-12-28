// SPDX-License-Identifier: AGPL-3.0-or-later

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
	"sync"
	"time"
)

const sectorSize = 2048

type LiveImageConfig struct {
	Dir string
}

type isoExtent struct {
	start      int64
	end        int64
	data       []byte
	path       string
	readerAt   io.ReaderAt
	fileOffset int64
	label      string
}

type VirtualISO struct {
	totalSize int64
	modTime   time.Time
	extents   []isoExtent
	layout    string

	mu            sync.RWMutex
	files         map[string]*os.File
	activeReaders int
	closed        bool
}

func (v *VirtualISO) Size() int64 { return v.totalSize }

func (v *VirtualISO) ModTime() time.Time { return v.modTime }

func (v *VirtualISO) LayoutSummary() string { return v.layout }

func (v *VirtualISO) isClosed() bool {
	if v == nil {
		return true
	}
	v.mu.RLock()
	c := v.closed
	v.mu.RUnlock()
	return c
}

func (v *VirtualISO) NewReader() io.ReadSeekCloser {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return &virtualISOReader{iso: v, closed: true}
	}
	v.activeReaders++
	v.mu.Unlock()
	return &virtualISOReader{iso: v}
}

func (v *VirtualISO) closeFilesLocked() error {
	var first error
	for path, f := range v.files {
		if f == nil {
			continue
		}
		if err := f.Close(); err != nil && first == nil {
			first = err
		}
		delete(v.files, path)
	}
	v.files = nil
	return first
}

func (v *VirtualISO) Close() error {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil
	}
	v.closed = true
	if v.activeReaders > 0 {
		return nil
	}
	return v.closeFilesLocked()
}

func (v *VirtualISO) backingFile(path string) (*os.File, error) {
	v.mu.RLock()
	if v.closed && v.activeReaders == 0 {
		v.mu.RUnlock()
		return nil, fmt.Errorf("seediso: virtual iso closed")
	}
	if f, ok := v.files[path]; ok && f != nil {
		v.mu.RUnlock()
		return f, nil
	}
	v.mu.RUnlock()

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed && v.activeReaders == 0 {
		return nil, fmt.Errorf("seediso: virtual iso closed")
	}
	if v.files == nil {
		v.files = make(map[string]*os.File)
	}
	if f, ok := v.files[path]; ok && f != nil {
		return f, nil
	}
	f, err := openRootFile(path)
	if err != nil {
		return nil, err
	}
	v.files[path] = f
	return f, nil
}

func (v *VirtualISO) WriteToFile(dstPath string) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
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
	iso    *VirtualISO
	pos    int64
	closed bool
}

func (r *virtualISOReader) Close() error {
	if r == nil || r.iso == nil {
		return nil
	}
	r.iso.mu.Lock()
	defer r.iso.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if r.iso.activeReaders > 0 {
		r.iso.activeReaders--
	}
	if r.iso.closed && r.iso.activeReaders == 0 {
		return r.iso.closeFilesLocked()
	}
	return nil
}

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
	if r.closed {
		return 0, fmt.Errorf("seediso: virtual iso reader closed")
	}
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
		n := min(int64(len(p)), r.iso.totalSize-r.pos)
		for i := range n {
			p[i] = 0
		}
		r.pos += n
		return int(n), nil
	}
	ext := r.iso.extents[idx]
	if r.pos < ext.start {
		n := min(int64(len(p)), ext.start-r.pos)
		for i := range n {
			p[i] = 0
		}
		r.pos += n
		return int(n), nil
	}

	avail := ext.end - r.pos
	want := min(int64(len(p)), avail)
	rel := r.pos - ext.start

	if ext.readerAt != nil {
		n, rerr := ext.readerAt.ReadAt(p[:want], ext.fileOffset+rel)
		r.pos += int64(n)
		if rerr != nil && rerr != io.EOF {
			return n, rerr
		}
		if n == 0 && rerr == io.EOF {
			return 0, io.ErrUnexpectedEOF
		}
		return n, nil
	}
	if ext.path != "" {
		f, err := r.iso.backingFile(ext.path)
		if err != nil {
			return 0, fmt.Errorf("seediso: open backing file %s: %w", ext.path, err)
		}
		n, rerr := f.ReadAt(p[:want], ext.fileOffset+rel)
		r.pos += int64(n)
		if rerr != nil && rerr != io.EOF {
			return n, rerr
		}
		if n == 0 && rerr == io.EOF {
			return 0, io.ErrUnexpectedEOF
		}
		return n, nil
	}

	n := copy(p[:want], ext.data[rel:rel+want])
	r.pos += int64(n)
	return n, nil
}

func writePathTableEntry(buf *bytes.Buffer, name []byte, lba uint32, parent uint16, bigEndian bool) {
	buf.WriteByte(byte(len(name) & 0xff))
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

func patchBootInfoTable(raw []byte, pvdLBA, fileLBA uint32) []byte {
	out := make([]byte, len(raw))
	copy(out, raw)
	if len(out) < 64 {
		return out
	}
	binary.LittleEndian.PutUint32(out[8:12], pvdLBA)
	binary.LittleEndian.PutUint32(out[12:16], fileLBA)
	binary.LittleEndian.PutUint32(out[16:20], uint32(len(out)&0xffffffff))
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
	b[0] = byte(recLen & 0xff)
	b[1] = 0
	putBoth32(b[2:10], lba)
	putBoth32(b[10:18], size)
	b[18] = byte((t.Year() - 1900) & 0xff)
	b[19] = byte(int(t.Month()) & 0xff)
	b[20] = byte(t.Day() & 0xff)
	b[21] = byte(t.Hour() & 0xff)
	b[22] = byte(t.Minute() & 0xff)
	b[23] = byte(t.Second() & 0xff)
	b[24] = 0
	b[25] = flags
	b[26] = 0
	b[27] = 0
	putBoth16(b[28:32], 1)
	b[32] = byte(len(id) & 0xff)
	copy(b[33:], id)
	return b
}

func putBoth16(dst []byte, v uint16) {
	binary.LittleEndian.PutUint16(dst[0:2], v)
	binary.BigEndian.PutUint16(dst[2:4], v)
}

func putBoth32(dst []byte, v uint32) {
	binary.LittleEndian.PutUint32(dst[0:4], v)
	binary.BigEndian.PutUint32(dst[4:8], v)
}

func copyPadded(dst []byte, s string) {
	for i := range dst {
		dst[i] = ' '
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
