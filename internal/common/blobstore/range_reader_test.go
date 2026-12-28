// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRangeReaderCoalescingAndDrift(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 16384)
	var etag atomic.Value
	etag.Store(`"v1"`)
	var getCalls atomic.Int32
	var disableAcceptRanges atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		curETag, _ := etag.Load().(string)
		w.Header().Set("ETag", curETag)
		if !disableAcceptRanges.Load() {
			w.Header().Set("Accept-Ranges", "bytes")
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", itoa64(int64(len(payload))))
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet {
			getCalls.Add(1)
			http.ServeContent(w, r, "artifact.raw", time.Unix(1700000000, 0).UTC(), bytes.NewReader(payload))
		}
	}))
	defer ts.Close()

	rr, err := NewRangeReader(context.Background(), RangeReaderOptions{
		Client:      ts.Client(),
		URL:         ts.URL + "/artifact.raw",
		BufferBytes: 64 << 10,
	})
	if err != nil {
		t.Fatalf("NewRangeReader: %v", err)
	}
	if rr.Size() != int64(len(payload)) || rr.ETag() != `"v1"` {
		t.Fatalf("unexpected metadata: size=%d etag=%q", rr.Size(), rr.ETag())
	}

	buf1 := make([]byte, 128)
	n, err := rr.ReadAt(buf1, 0)
	if err != nil || n != 128 || !bytes.Equal(buf1, payload[:128]) {
		t.Fatalf("first ReadAt: n=%d err=%v", n, err)
	}
	buf2 := make([]byte, 128)
	n, err = rr.ReadAt(buf2, 1024)
	if err != nil || n != 128 || !bytes.Equal(buf2, payload[1024:1152]) {
		t.Fatalf("cached ReadAt: n=%d err=%v", n, err)
	}
	if getCalls.Load() != 1 {
		t.Fatalf("expected read-ahead coalescing (1 GET), got %d", getCalls.Load())
	}

	bufSpan := make([]byte, 90000)
	n, err = rr.ReadAt(bufSpan, 100000)
	if err != nil || n != len(bufSpan) || !bytes.Equal(bufSpan, payload[100000:190000]) {
		t.Fatalf("spanning ReadAt: n=%d err=%v", n, err)
	}

	eofBuf := make([]byte, 64)
	n, err = rr.ReadAt(eofBuf, int64(len(payload))-16)
	if !errors.Is(err, io.EOF) || n != 16 || !bytes.Equal(eofBuf[:16], payload[len(payload)-16:]) {
		t.Fatalf("tail EOF ReadAt: n=%d err=%v", n, err)
	}

	etag.Store(`"v2"`)
	if _, err := rr.ReadAt(make([]byte, 32), 0); !errors.Is(err, ErrUpstreamMutated) {
		t.Fatalf("expected ErrUpstreamMutated on ETag change, got %v", err)
	}

	disableAcceptRanges.Store(true)
	rrProbe, err := NewRangeReader(context.Background(), RangeReaderOptions{
		Client: ts.Client(),
		URL:    ts.URL + "/artifact.raw",
	})
	if err != nil || rrProbe.Size() != int64(len(payload)) {
		t.Fatalf("probe fallback failed: err=%v", err)
	}
}

func TestRangeReaderMultiOffsetCoalescing(t *testing.T) {
	payload := bytes.Repeat([]byte("abcdefghij"), 500000)
	var getCalls atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"multi"`)
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", itoa64(int64(len(payload))))
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet {
			getCalls.Add(1)
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
			http.ServeContent(w, r, "artifact.raw", time.Unix(1700000000, 0).UTC(), bytes.NewReader(payload))
			inFlight.Add(-1)
		}
	}))
	defer ts.Close()

	rr, err := NewRangeReader(context.Background(), RangeReaderOptions{
		Client:      ts.Client(),
		URL:         ts.URL + "/artifact.raw",
		BufferBytes: 4 << 20,
	})
	if err != nil {
		t.Fatalf("NewRangeReader: %v", err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	readAt := func(off int64) {
		defer wg.Done()
		buf := make([]byte, 128)
		n, rerr := rr.ReadAt(buf, off)
		if rerr != nil || n != 128 || !bytes.Equal(buf, payload[off:off+128]) {
			errCh <- fmt.Errorf("range mismatch off=%d n=%d: %w", off, n, rerr)
		}
	}
	wg.Add(2)
	go readAt(0)
	go readAt(3 << 20)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent block fetches, max_in_flight=%d gets=%d", maxInFlight.Load(), getCalls.Load())
	}

	before := getCalls.Load()
	buf := make([]byte, 64)
	if _, err := rr.ReadAt(buf, 32); err != nil {
		t.Fatal(err)
	}
	if _, err := rr.ReadAt(buf, (3<<20)+16); err != nil {
		t.Fatal(err)
	}
	if getCalls.Load() != before {
		t.Fatalf("expected cached multi-slot hits, gets before=%d after=%d", before, getCalls.Load())
	}
}

func TestRangeReaderUnsupported(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(bytes.Repeat([]byte("a"), 1024))
		}
	}))
	defer ts.Close()

	_, err := NewRangeReader(context.Background(), RangeReaderOptions{
		Client: ts.Client(),
		URL:    ts.URL + "/norange.raw",
	})
	if !errors.Is(err, ErrRangeUnsupported) {
		t.Fatalf("expected ErrRangeUnsupported, got %v", err)
	}
}

func TestSwitchProfileRefusesLocalCachingZeroDiskWrites(t *testing.T) {
	payload := bytes.Repeat([]byte("SW"), 65536)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"sw-etag-1"`)
		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(w, r, "big.raw", time.Unix(1700000000, 0).UTC(), bytes.NewReader(payload))
	}))
	defer ts.Close()

	dir := t.TempDir()
	isoDir := t.TempDir()
	st, err := New(Options{
		Dir:                 dir,
		ISODir:              isoDir,
		StorageProfile:      "switch",
		PassthroughBufferMB: 1,
		AllowedHosts:        []string{"127.0.0.1"},
		HTTPClient:          ts.Client(),
	})
	if err != nil {
		t.Fatalf("New switch store: %v", err)
	}

	if _, err := st.Fetch(context.Background(), FetchRequest{Source: "local.iso"}); !errors.Is(err, ErrSwitchStorageForbidden) {
		t.Fatalf("expected local source refused under switch profile, got %v", err)
	}
	if _, err := st.Fetch(context.Background(), FetchRequest{Source: ts.URL + "/big.raw", ExpectedSHA256: strings.Repeat("a", 64)}); !errors.Is(err, ErrSwitchStorageForbidden) {
		t.Fatalf("expected ExpectedSHA256 refused under switch profile, got %v", err)
	}
	if _, err := st.Put(context.Background(), PutRequest{Filename: "huge.bin", Data: make([]byte, defaultPassthroughBufBytes+1)}); !errors.Is(err, ErrSwitchStorageForbidden) {
		t.Fatalf("expected huge inline Put refused under switch profile, got %v", err)
	}
	if _, err := st.RegisterDiskFile(dir, "x", "local"); !errors.Is(err, ErrSwitchStorageForbidden) {
		t.Fatalf("expected RegisterDiskFile refused under switch profile, got %v", err)
	}

	meta, err := st.Fetch(context.Background(), FetchRequest{JobID: "j1", Source: ts.URL + "/big.raw"})
	if err != nil {
		t.Fatalf("switch Fetch pass-through: %v", err)
	}
	if !meta.Passthrough || meta.ETag != `"sw-etag-1"` || meta.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected passthrough meta: %+v", meta)
	}
	res, err := st.Resolve(meta.ID)
	if err != nil || res.ReaderAt == nil || res.DiskPath != "" {
		t.Fatalf("expected ReaderAt with empty DiskPath, got %+v err=%v", res, err)
	}
	buf := make([]byte, 16)
	if _, err := res.ReaderAt.ReadAt(buf, 100); err != nil || !bytes.Equal(buf, payload[100:116]) {
		t.Fatalf("ReaderAt mismatch: err=%v got=%q", err, buf)
	}

	if err := st.Evict(meta.ID); !errors.Is(err, ErrBlobPinned) {
		t.Fatalf("expected ErrBlobPinned, got %v", err)
	}
	st.ReleaseJob("j1")
	if _, err := st.Resolve(meta.ID); err == nil {
		t.Fatal("expected ReleaseJob to evict unpinned passthrough ref")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 files written to flash dir under switch profile, found %d", len(entries))
	}

	if _, err := st.Fetch(context.Background(), FetchRequest{Source: "http://example.invalid/big.raw"}); !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("expected SSRF allowlist error, got %v", err)
	}
}

func itoa64(v int64) string {
	var buf [32]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
