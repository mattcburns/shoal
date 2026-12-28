// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestS4SwitchPassthroughConcurrentRange(t *testing.T) {
	payload := bytes.Repeat([]byte("S4RANGE-"), 256<<10)
	var getCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"s4-pt"`)
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodGet {
			getCalls.Add(1)
		}
		http.ServeContent(w, r, "artifact.raw", time.Unix(1700000000, 0).UTC(), bytes.NewReader(payload))
	}))
	defer ts.Close()

	dir := t.TempDir()
	st, err := New(Options{
		Dir:                 dir,
		StorageProfile:      "switch",
		PassthroughBufferMB: 4,
		AllowedHosts:        []string{"127.0.0.1"},
		HTTPClient:          ts.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Fetch(context.Background(), FetchRequest{JobID: "s4-job", Source: ts.URL + "/artifact.raw"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.Resolve(meta.ID)
	if err != nil || res.ReaderAt == nil {
		t.Fatalf("resolve: %v %+v", err, res)
	}

	const clients = 16
	var wg sync.WaitGroup
	errCh := make(chan error, clients)
	for i := range clients {
		off := int64((i * 64 << 10) % (len(payload) - 4096))
		wg.Go(func() {
			buf := make([]byte, 4096)
			n, err := res.ReaderAt.ReadAt(buf, off)
			if err != nil || n != 4096 || !bytes.Equal(buf, payload[off:off+4096]) {
				errCh <- fmt.Errorf("range mismatch off=%d n=%d: %w", off, n, err)
			}
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("switch pass-through readers stalled")
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if getCalls.Load() == 0 {
		t.Fatal("expected upstream range fetches")
	}
	if getCalls.Load() > int32(clients*4) {
		t.Fatalf("poor block coalescing: gets=%d clients=%d", getCalls.Load(), clients)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("switch profile wrote %d files", len(entries))
	}
	st.ReleaseJob("s4-job")
}

func BenchmarkS4PassthroughRange(b *testing.B) {
	payload := bytes.Repeat([]byte("S4BENCH-"), 128<<10)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"s4-bench"`)
		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(w, r, "artifact.raw", time.Unix(1700000000, 0).UTC(), bytes.NewReader(payload))
	}))
	defer ts.Close()
	rr, err := NewRangeReader(context.Background(), RangeReaderOptions{
		Client:      ts.Client(),
		URL:         ts.URL + "/artifact.raw",
		BufferBytes: 4 << 20,
	})
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		var wg sync.WaitGroup
		for i := range 16 {
			off := int64((i * 32 << 10) % (len(payload) - 2048))
			wg.Go(func() {
				buf := make([]byte, 2048)
				_, _ = rr.ReadAt(buf, off)
			})
		}
		wg.Wait()
	}
}
