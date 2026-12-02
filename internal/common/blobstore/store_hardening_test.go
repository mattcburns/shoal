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

func TestIsPinnedByAcrossPutFetchAndRelease(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "img.raw"), []byte("RAW_IMAGE"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := New(Options{Dir: t.TempDir(), ISODir: localDir})
	if err != nil {
		t.Fatal(err)
	}

	casMeta, err := st.Put(ctx, PutRequest{JobID: "job-a", Filename: "a.bin", Data: []byte("aaa")})
	if err != nil {
		t.Fatal(err)
	}
	ramMeta, err := st.Put(ctx, PutRequest{JobID: "job-a", Filename: "sec.cfg", Data: []byte("secret"), Secret: true})
	if err != nil {
		t.Fatal(err)
	}
	locMeta, err := st.Fetch(ctx, FetchRequest{JobID: "job-a", Source: "img.raw"})
	if err != nil {
		t.Fatal(err)
	}
	unpinnedMeta, err := st.Put(ctx, PutRequest{Filename: "global.bin", Data: []byte("ggg")})
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{casMeta.ID, ramMeta.ID, locMeta.ID} {
		if !st.IsPinnedBy("job-a", id) {
			t.Fatalf("expected %s to be pinned by job-a", id)
		}
		if st.IsPinnedBy("job-b", id) {
			t.Fatalf("expected %s NOT to be pinned by job-b", id)
		}
	}
	if st.IsPinnedBy("job-a", unpinnedMeta.ID) {
		t.Fatalf("expected unpinned blob not to be pinned by job-a")
	}

	st.ReleaseJob("job-a")
	for _, id := range []string{casMeta.ID, ramMeta.ID, locMeta.ID} {
		if st.IsPinnedBy("job-a", id) {
			t.Fatalf("expected %s unpinned after ReleaseJob", id)
		}
	}
}
