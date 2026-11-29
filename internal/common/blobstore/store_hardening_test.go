// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestAllowedHostsSSRFGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello artifact"))
	}))
	defer srv.Close()

	st, err := New(Options{
		Dir:          t.TempDir(),
		AllowedHosts: []string{"releases.example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Fetch(context.Background(), FetchRequest{
		Source: srv.URL + "/image.iso",
	})
	if !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("expected ErrHostNotAllowed, got %v", err)
	}
}

func TestPinEvictAndLRUBound(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			_, _ = w.Write(bytes.Repeat([]byte("a"), 60))
		case "/b":
			_, _ = w.Write(bytes.Repeat([]byte("b"), 60))
		case "/c":
			_, _ = w.Write(bytes.Repeat([]byte("c"), 60))
		}
	}))
	defer srv.Close()

	localDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(localDir, "local.iso"), []byte("local"), 0o644)

	st, err := New(Options{
		Dir:           t.TempDir(),
		ISODir:        localDir,
		MaxCacheBytes: 120,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Local ISOs cannot be evicted.
	localMeta, err := st.Fetch(ctx, FetchRequest{Source: "local.iso"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Evict(localMeta.ID); !errors.Is(err, ErrNotEvictable) {
		t.Fatalf("expected ErrNotEvictable for local ISO, got %v", err)
	}

	// Fetch A pinned to job-1, and B unpinned.
	mA, err := st.Fetch(ctx, FetchRequest{JobID: "job-1", Source: srv.URL + "/a"})
	if err != nil {
		t.Fatal(err)
	}
	mB, err := st.Fetch(ctx, FetchRequest{Source: srv.URL + "/b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Evict(mA.ID); !errors.Is(err, ErrBlobPinned) {
		t.Fatalf("expected ErrBlobPinned for pinned blob A, got %v", err)
	}

	// Fetch C (60 bytes) -> exceeds 120 byte cap -> should evict unpinned B, keeping pinned A.
	_, err = st.Fetch(ctx, FetchRequest{Source: srv.URL + "/c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Resolve(mB.ID); err == nil {
		t.Fatalf("expected unpinned blob B to be LRU-evicted")
	}
	if _, err := st.Resolve(mA.ID); err != nil {
		t.Fatalf("expected pinned blob A to remain cached: %v", err)
	}

	// Releasing job-1 unpins A so explicit Evict succeeds.
	st.ReleaseJob("job-1")
	if err := st.Evict(mA.ID); err != nil {
		t.Fatalf("Evict after ReleaseJob failed: %v", err)
	}
}
