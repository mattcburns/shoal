// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPutSecretRAMAndReleaseJob(t *testing.T) {
	ctx := context.Background()
	st, err := New(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	m, err := st.Put(ctx, PutRequest{
		JobID:           "job-sec",
		Filename:        "KS.CFG",
		Data:            []byte("rootpw --iscrypted {{secret:esx_hash}}\n"),
		Secret:          true,
		TemplateSecrets: map[string]string{"esx_hash": "$6$rounds$hashed"},
	})
	if err != nil {
		t.Fatalf("Put secret: %v", err)
	}
	if !m.EphemeralRAM || !strings.HasPrefix(m.ID, "ram:") {
		t.Fatalf("expected ram: ephemeral blob, got %+v", m)
	}
	templateSum := sha256.Sum256([]byte("rootpw --iscrypted {{secret:esx_hash}}\n"))
	if m.SHA256 != hex.EncodeToString(templateSum[:]) {
		t.Fatalf("secret blob digest = %s, want template content digest", m.SHA256)
	}
	if m.SizeBytes != int64(len("rootpw --iscrypted $6$rounds$hashed\n")) {
		t.Fatalf("secret blob size = %d, want rendered length", m.SizeBytes)
	}
	res, err := st.Resolve(m.ID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.DiskPath != "" || string(res.RAMData) != "rootpw --iscrypted $6$rounds$hashed\n" {
		t.Fatalf("unexpected resolved secret payload: %+v", res)
	}

	exp, err := st.Expose("job-sec", m.ID, "KS.CFG")
	if err != nil {
		t.Fatalf("Expose: %v", err)
	}
	if _, _, ok := st.LookupExposure(exp.Token, "KS.CFG"); !ok {
		t.Fatalf("expected active exposure before ReleaseJob")
	}

	st.ReleaseJob("job-sec")
	if _, err := st.Resolve(m.ID); err == nil {
		t.Fatalf("expected secret RAM blob purged after ReleaseJob")
	}
	if _, _, ok := st.LookupExposure(exp.Token, "KS.CFG"); ok {
		t.Fatalf("expected exposure revoked after ReleaseJob")
	}
}

func TestFetchHTTPAndLocalISOWithContainment(t *testing.T) {
	ctx := context.Background()
	casDir := t.TempDir()
	isoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(isoDir, "ubuntu.iso"), []byte("ISO_BYTES"), 0o644); err != nil {
		t.Fatal(err)
	}

	payload := []byte("FIRMWARE_IMAGE_PAYLOAD_V1")
	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	st, err := New(Options{Dir: casDir, ISODir: isoDir})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.Fetch(ctx, FetchRequest{Source: "../etc/passwd"}); err == nil {
		t.Fatalf("expected path traversal rejection")
	}

	locMeta, err := st.Fetch(ctx, FetchRequest{Source: "ubuntu.iso"})
	if err != nil {
		t.Fatalf("Fetch local: %v", err)
	}
	if locMeta.Source != "local_iso" || locMeta.SizeBytes != 9 {
		t.Fatalf("unexpected local meta: %+v", locMeta)
	}

	httpMeta, err := st.Fetch(ctx, FetchRequest{
		Source:         srv.URL + "/fw.fwpkg?sig=secret",
		ExpectedSHA256: wantHex,
		Filename:       "ilo6.fwpkg",
	})
	if err != nil {
		t.Fatalf("Fetch HTTP: %v", err)
	}
	if httpMeta.ID != "sha256:"+wantHex || httpMeta.Filename != "ilo6.fwpkg" {
		t.Fatalf("unexpected HTTP meta: %+v", httpMeta)
	}

	if _, err := st.Fetch(ctx, FetchRequest{
		Source:         srv.URL + "/other.bin",
		ExpectedSHA256: strings.Repeat("0", 64),
	}); err == nil {
		t.Fatalf("expected sha256 mismatch error")
	}
}

func TestPutReaderStreamingAndMaxBytes(t *testing.T) {
	ctx := context.Background()
	st, err := New(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("A"), 16<<20)
	sum := sha256.Sum256(data)
	meta, err := st.PutReader(ctx, PutReaderRequest{
		JobID:    "job-stream",
		Filename: "evidence.bin",
		Reader:   bytes.NewReader(data),
		MaxBytes: 16 << 20,
		Source:   "guest_upload",
		Labels:   map[string]string{"upload_id": "u1"},
	})
	if err != nil {
		t.Fatalf("PutReader 16MiB: %v", err)
	}
	if meta.SizeBytes != int64(len(data)) || meta.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if _, err := st.PutReader(ctx, PutReaderRequest{
		JobID:    "job-stream",
		Filename: "too-big.bin",
		Reader:   bytes.NewReader(data),
		MaxBytes: 1024,
	}); !errors.Is(err, ErrBlobTooLarge) {
		t.Fatalf("expected ErrBlobTooLarge, got %v", err)
	}
}

func TestH5MinFreeBytesReserve(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("small-payload"))
	}))
	defer srv.Close()

	st, err := New(Options{
		Dir:          t.TempDir(),
		MinFreeBytes: 1 << 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Fetch(t.Context(), FetchRequest{
		Source: srv.URL + "/reserve-test.bin",
	}); !errors.Is(err, ErrInsufficientSpace) {
		t.Fatalf("expected ErrInsufficientSpace, got %v", err)
	}
}
