// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCloudbaseVirtualDiskDetectionAndConvert(t *testing.T) {
	for _, tc := range []struct {
		name  string
		magic []byte
		file  string
		want  string
	}{
		{"qcow2_magic", []byte{'Q', 'F', 'I', 0xfb, 0, 0, 0, 3}, "windows.img", "qcow2"},
		{"vhdx_magic", []byte("vhdxfile"), "windows.img", "vhdx"},
		{"vhd_magic", []byte("conectix"), "windows.img", "vhd"},
		{"vmdk_magic", []byte("KDMV0000"), "windows.img", "vmdk"},
		{"qcow2_gz_ext", []byte{0, 0, 0, 0}, "windows-2022.qcow2.gz", "qcow2"},
		{"vhdx_xz_ext", []byte{0, 0, 0, 0}, "windows-2022.vhdx.xz", "vhdx"},
		{"raw_file", []byte{0xeb, 0x3c, 0x90, 0x4d}, "ubuntu.raw", ""},
	} {
		if got := detectVirtualDiskFormat(tc.magic, tc.file); got != tc.want {
			t.Fatalf("%s: detectVirtualDiskFormat=%q, want %q", tc.name, got, tc.want)
		}
	}

	orig := qemuImgConvert
	defer func() { qemuImgConvert = orig }()
	var gotSrc, gotDst string
	qemuImgConvert = func(_ context.Context, src, dst string) error {
		gotSrc = src
		gotDst = dst
		return os.WriteFile(dst, []byte("CONVERTED-RAW-WINDOWS-DISK"), 0o600)
	}

	dir := t.TempDir()
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte{'Q', 'F', 'I', 0xfb, 0, 0, 0, 3, 'X', 'Y'})
	_ = gw.Close()
	srcPath := filepath.Join(dir, "win.img")
	dstPath := filepath.Join(dir, "disk.raw")
	if err := os.WriteFile(srcPath, gzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	d := &GuestDaemon{Emitter: NewEmitter(bytes.NewBuffer(nil))}
	resp := d.streamImage(t.Context(), GuestRPCRequest{
		Method: "stream_image",
		Source: srcPath,
		Target: dstPath,
	})
	if !resp.OK || resp.BytesWritten != int64(len("CONVERTED-RAW-WINDOWS-DISK")) {
		t.Fatalf("unexpected qcow2.gz streamImage resp: %+v", resp)
	}
	if gotDst != dstPath || gotSrc == "" || gotSrc == srcPath {
		t.Fatalf("expected temp converted source, got src=%q dst=%q", gotSrc, gotDst)
	}
	if _, err := os.Stat(gotSrc); !os.IsNotExist(err) {
		t.Fatalf("expected temp vdisk file removed, stat err=%v", err)
	}
}
