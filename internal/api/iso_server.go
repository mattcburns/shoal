// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/seediso"
)

type ISOFileInfo struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time"`
	Virtual bool   `json:"virtual,omitempty"`
}

type registeredISO struct {
	iso    *seediso.VirtualISO
	onRead func(offset int64, n int)
}

type VirtualISORegistry struct {
	mu            sync.RWMutex
	isos          map[string]registeredISO
	blobs         *blobstore.Store
	activeStreams atomic.Int64
}

func NewVirtualISORegistry() *VirtualISORegistry {
	return &VirtualISORegistry{isos: map[string]registeredISO{}}
}

func (r *VirtualISORegistry) SetBlobStore(bs *blobstore.Store) {
	r.mu.Lock()
	r.blobs = bs
	r.mu.Unlock()
}

func (r *VirtualISORegistry) Register(name string, iso *seediso.VirtualISO) {
	r.RegisterObserved(name, iso, nil)
}

func (r *VirtualISORegistry) RegisterObserved(name string, iso *seediso.VirtualISO, onRead func(offset int64, n int)) {
	key := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, "\\", "/")), "/")
	r.mu.Lock()
	prev := r.isos[key]
	r.isos[key] = registeredISO{iso: iso, onRead: onRead}
	r.mu.Unlock()
	if prev.iso != nil && prev.iso != iso {
		_ = prev.iso.Close()
	}
}

func (r *VirtualISORegistry) Unregister(name string) {
	key := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, "\\", "/")), "/")
	r.mu.Lock()
	prev := r.isos[key]
	delete(r.isos, key)
	r.mu.Unlock()
	if prev.iso != nil {
		_ = prev.iso.Close()
	}
}

func (r *VirtualISORegistry) Close() {
	r.mu.Lock()
	isos := r.isos
	r.isos = map[string]registeredISO{}
	r.mu.Unlock()
	for _, ent := range isos {
		if ent.iso != nil {
			_ = ent.iso.Close()
		}
	}
}

func (r *VirtualISORegistry) ActiveCount() int {
	r.mu.RLock()
	n := len(r.isos)
	r.mu.RUnlock()
	return n
}

func (r *VirtualISORegistry) ActiveStreamCount() int64 {
	return r.activeStreams.Load()
}

func normalizeISORegKey(name string) string {
	return strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, "\\", "/")), "/")
}

func (r *VirtualISORegistry) Get(name string) (*seediso.VirtualISO, bool) {
	key := normalizeISORegKey(name)
	r.mu.RLock()
	ent, ok := r.isos[key]
	r.mu.RUnlock()
	return ent.iso, ok
}

func (r *VirtualISORegistry) getEntry(name string) (registeredISO, bool) {
	key := normalizeISORegKey(name)
	r.mu.RLock()
	ent, ok := r.isos[key]
	r.mu.RUnlock()
	return ent, ok
}

func (r *VirtualISORegistry) blobStore() *blobstore.Store {
	r.mu.RLock()
	bs := r.blobs
	r.mu.RUnlock()
	return bs
}

func (r *VirtualISORegistry) list() []ISOFileInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ISOFileInfo, 0, len(r.isos))
	for name, ent := range r.isos {
		out = append(out, ISOFileInfo{
			Name:    name,
			Size:    ent.iso.Size(),
			ModTime: ent.iso.ModTime().UTC().Format("2006-01-02T15:04:05Z"),
			Virtual: true,
		})
	}
	return out
}

type observedReadSeeker struct {
	inner  io.ReadSeekCloser
	pos    int64
	onRead func(offset int64, n int)
}

func (o *observedReadSeeker) Seek(offset int64, whence int) (int64, error) {
	pos, err := o.inner.Seek(offset, whence)
	if err == nil {
		o.pos = pos
	}
	return pos, err
}

func (o *observedReadSeeker) Read(p []byte) (int, error) {
	start := o.pos
	n, err := o.inner.Read(p)
	if n > 0 {
		o.pos += int64(n)
		if o.onRead != nil {
			o.onRead(start, n)
		}
	}
	return n, err
}

func (o *observedReadSeeker) Close() error { return o.inner.Close() }

func NewISOHandler(dir string) http.Handler {
	return NewISOHandlerWithVirtual(dir, nil)
}

type isoMetricsWriter struct {
	http.ResponseWriter
	code  int
	bytes uint64
}

func (w *isoMetricsWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

type countingReadSeeker struct {
	inner io.ReadSeeker
	bytes *uint64
}

func (c *countingReadSeeker) Read(p []byte) (int, error) {
	n, err := c.inner.Read(p)
	if n > 0 && c.bytes != nil {
		*c.bytes += uint64(n)
	}
	return n, err
}

func (c *countingReadSeeker) Seek(offset int64, whence int) (int64, error) {
	return c.inner.Seek(offset, whence)
}

func NewISOHandlerWithVirtual(dir string, reg *VirtualISORegistry) http.Handler {
	cleanDir := ""
	if strings.TrimSpace(dir) != "" {
		cleanDir = filepath.Clean(dir)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		raw := strings.TrimPrefix(r.URL.Path, "/")
		if raw == "" {
			serveISOIndex(w, r, cleanDir, reg)
			return
		}
		if strings.Contains(raw, "\\") || strings.Contains(raw, "\x00") {
			http.NotFound(w, r)
			return
		}
		cleaned := path.Clean("/" + raw)
		rel := strings.TrimPrefix(cleaned, "/")
		if rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
			http.NotFound(w, r)
			return
		}

		kind := "static"
		mw := &isoMetricsWriter{ResponseWriter: w, code: http.StatusOK}
		defer func() {
			observability.IncISORequest(kind, r.Method, fmt.Sprintf("%dxx", mw.code/100))
			observability.AddISOBytesServed(kind, mw.bytes)
		}()
		w = mw

		if reg != nil {
			if ent, ok := reg.getEntry(rel); ok {
				kind = "virtual"
				reg.activeStreams.Add(1)
				defer reg.activeStreams.Add(-1)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Content-Type", "application/octet-stream")
				rawReader := ent.iso.NewReader()
				defer func() { _ = rawReader.Close() }()
				var rs io.ReadSeeker = rawReader
				if r.Method == http.MethodGet {
					if ent.onRead != nil {
						rs = &observedReadSeeker{inner: rawReader, onRead: ent.onRead}
					}
					rs = &countingReadSeeker{inner: rs, bytes: &mw.bytes}
				}
				http.ServeContent(w, r, path.Base(rel), ent.iso.ModTime(), rs)
				return
			}

			if after, ok := strings.CutPrefix(rel, "blobs/"); ok {
				kind = "blob"
				if bs := reg.blobStore(); bs != nil {
					rest := after
					parts := strings.SplitN(rest, "/", 2)
					if len(parts) == 2 {
						if res, exp, ok := bs.LookupExposure(parts[0], parts[1]); ok {
							w.Header().Set("X-Content-Type-Options", "nosniff")
							w.Header().Set("Content-Type", "application/octet-stream")
							wrapRS := func(rs io.ReadSeeker) io.ReadSeeker {
								if r.Method == http.MethodGet {
									return &countingReadSeeker{inner: rs, bytes: &mw.bytes}
								}
								return rs
							}
							if res.ReaderAt != nil {
								http.ServeContent(w, r, exp.Filename, exp.CreatedAt, wrapRS(io.NewSectionReader(res.ReaderAt, 0, res.Meta.SizeBytes)))
								return
							}
							if res.DiskPath != "" {
								blobRoot, err := os.OpenRoot(filepath.Dir(res.DiskPath))
								if err != nil {
									http.NotFound(w, r)
									return
								}
								defer func() { _ = blobRoot.Close() }()
								f, err := blobRoot.Open(filepath.Base(res.DiskPath))
								if err != nil {
									http.NotFound(w, r)
									return
								}
								defer func() { _ = f.Close() }()
								http.ServeContent(w, r, exp.Filename, exp.CreatedAt, wrapRS(f))
								return
							}
							http.ServeContent(w, r, exp.Filename, exp.CreatedAt, wrapRS(bytes.NewReader(res.RAMData)))
							return
						}
					}
				}
			}
		}

		if cleanDir == "" {
			http.NotFound(w, r)
			return
		}
		root, err := os.OpenRoot(cleanDir)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = root.Close() }()

		f, err := root.Open(filepath.FromSlash(rel))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = f.Close() }()

		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "application/octet-stream")
		var rs io.ReadSeeker = f
		if r.Method == http.MethodGet {
			rs = &countingReadSeeker{inner: f, bytes: &mw.bytes}
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), rs)
	})
}

func serveISOIndex(w http.ResponseWriter, r *http.Request, dir string, reg *VirtualISORegistry) {
	files := make([]ISOFileInfo, 0)
	if reg != nil {
		files = append(files, reg.list()...)
	}
	if dir != "" {
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				info, err := e.Info()
				if err != nil {
					continue
				}
				files = append(files, ISOFileInfo{
					Name:    e.Name(),
					Size:    info.Size(),
					ModTime: info.ModTime().UTC().Format("2006-01-02T15:04:05Z"),
				})
			}
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
	_, _ = io.Discard.Write(nil)
}
