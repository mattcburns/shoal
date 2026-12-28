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
	payload := make([]byte, 6<<20)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xff)
	}
	var getCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"s4-pt"`)
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodGet {
			time.Sleep(15 * time.Millisecond)
			getCalls.Add(1)
		}
		http.ServeContent(w, r, "artifact.raw", time.Unix(1700000000, 0).UTC(), bytes.NewReader(payload))
	}))
	defer ts.Close()

	dir := t.TempDir()
	st, err := New(Options{
		Dir:                 dir,
		StorageProfile:      "switch",
		PassthroughBufferMB: 2,
		AllowedHosts:        []string{"127.0.0.1"},
		HTTPClient:          ts.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	meta1, err := st.Fetch(context.Background(), FetchRequest{JobID: "s4-job-1", Source: ts.URL + "/artifact.raw"})
	if err != nil {
		t.Fatal(err)
	}
	meta2, err := st.Fetch(context.Background(), FetchRequest{JobID: "s4-job-2", Source: ts.URL + "/artifact.raw"})
	if err != nil {
		t.Fatal(err)
	}
	if meta1.ID != meta2.ID {
		t.Fatalf("expected shared passthrough blob ID, got %q vs %q", meta1.ID, meta2.ID)
	}
	res1, err := st.Resolve(meta1.ID)
	if err != nil || res1.ReaderAt == nil {
		t.Fatalf("resolve1: %v %+v", err, res1)
	}
	res2, err := st.Resolve(meta2.ID)
	if err != nil || res2.ReaderAt == nil {
		t.Fatalf("resolve2: %v %+v", err, res2)
	}
	if res1.ReaderAt != res2.ReaderAt {
		t.Fatal("expected concurrent jobs to share the same RangeReader")
	}

	const clients = 16
	var wg sync.WaitGroup
	errCh := make(chan error, clients)
	for i := range clients {
		off := int64(i * 4096)
		reader := res1.ReaderAt
		if i%2 == 1 {
			reader = res2.ReaderAt
		}
		wg.Go(func() {
			buf := make([]byte, 4096)
			n, err := reader.ReadAt(buf, off)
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
	if got := getCalls.Load(); got != 1 {
		t.Fatalf("expected strict singleflight coalescing on block 0: gets=%d, want 1", got)
	}

	for _, blk := range []int64{1, 2, 3, 4} {
		off := blk << 20
		buf := make([]byte, 4096)
		if n, err := res1.ReaderAt.ReadAt(buf, off); err != nil || n != 4096 || !bytes.Equal(buf, payload[off:off+4096]) {
			t.Fatalf("block %d read failed: n=%d err=%v", blk, n, err)
		}
	}
	if rr, ok := res1.ReaderAt.(*RangeReader); ok {
		rr.mu.Lock()
		slotLen := len(rr.slots)
		rr.mu.Unlock()
		if slotLen != 2 {
			t.Fatalf("expected 2 slots for 2 MiB buffer, got %d", slotLen)
		}
	}

	st.ReleaseJob("s4-job-1")
	if _, err := st.Resolve(meta2.ID); err != nil {
		t.Fatalf("releasing job 1 evicted shared passthrough blob still pinned by job 2: %v", err)
	}
	st.ReleaseJob("s4-job-2")
	if _, err := st.Resolve(meta1.ID); err == nil {
		t.Fatal("expected passthrough blob to be evicted after all jobs released")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("switch profile wrote %d files", len(entries))
	}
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
		errCh := make(chan error, 16)
		for i := range 16 {
			off := int64((i * 32 << 10) % (len(payload) - 2048))
			wg.Go(func() {
				buf := make([]byte, 2048)
				if _, err := rr.ReadAt(buf, off); err != nil {
					errCh <- err
				}
			})
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			b.Fatal(err)
		}
	}
}
