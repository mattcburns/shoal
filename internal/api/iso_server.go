// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/seediso"
)

// ISOFileInfo describes one file exposed by the built-in HTTP ISO server.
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

// VirtualISORegistry holds active zero-copy per-job VirtualISOs served over /iso/
// (plus optional capability-scoped blob exposures).
type VirtualISORegistry struct {
	mu    sync.RWMutex
	isos  map[string]registeredISO
	blobs *blobstore.Store
}

// NewVirtualISORegistry constructs an empty VirtualISORegistry.
func NewVirtualISORegistry() *VirtualISORegistry {
	return &VirtualISORegistry{isos: map[string]registeredISO{}}
}

// SetBlobStore enables serving capability-exposed blobs at /iso/blobs/<token>/<filename>.
func (r *VirtualISORegistry) SetBlobStore(bs *blobstore.Store) {
	r.mu.Lock()
	r.blobs = bs
	r.mu.Unlock()
}

// Register exposes iso at /iso/<name> (e.g. "jobs/<jobID>.iso").
func (r *VirtualISORegistry) Register(name string, iso *seediso.VirtualISO) {
	r.RegisterObserved(name, iso, nil)
}

// RegisterObserved exposes iso at /iso/<name> and invokes onRead whenever HTTP GET bytes are served.
func (r *VirtualISORegistry) RegisterObserved(name string, iso *seediso.VirtualISO, onRead func(offset int64, n int)) {
	key := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, "\\", "/")), "/")
	r.mu.Lock()
	r.isos[key] = registeredISO{iso: iso, onRead: onRead}
	r.mu.Unlock()
}

// Unregister removes a virtual ISO once a job terminates and media is ejected.
func (r *VirtualISORegistry) Unregister(name string) {
	key := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, "\\", "/")), "/")
	r.mu.Lock()
	delete(r.isos, key)
	r.mu.Unlock()
}

// Get returns a registered VirtualISO by relative path.
func (r *VirtualISORegistry) Get(name string) (*seediso.VirtualISO, bool) {
	r.mu.RLock()
	ent, ok := r.isos[name]
	r.mu.RUnlock()
	return ent.iso, ok
}

func (r *VirtualISORegistry) getEntry(name string) (registeredISO, bool) {
	r.mu.RLock()
	ent, ok := r.isos[name]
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

// NewISOHandler serves static media files from dir with full HTTP Range / HEAD support.
func NewISOHandler(dir string) http.Handler {
	return NewISOHandlerWithVirtual(dir, nil)
}

// NewISOHandlerWithVirtual serves registered zero-copy VirtualISOs and capability-scoped
// blobs first, falling back to static media files in dir (when dir is non-empty).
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

		// 1. Zero-copy VirtualISO registry lookup.
		if reg != nil {
			if ent, ok := reg.getEntry(rel); ok {
				w.Header().Set("Content-Type", "application/octet-stream")
				rawReader := ent.iso.NewReader()
				defer rawReader.Close()
				var rs io.ReadSeeker = rawReader
				if r.Method == http.MethodGet && ent.onRead != nil {
					rs = &observedReadSeeker{inner: rawReader, onRead: ent.onRead}
				}
				http.ServeContent(w, r, path.Base(rel), ent.iso.ModTime(), rs)
				return
			}

			// 2. Capability-exposed blob lookup (/iso/blobs/<token>/<filename>).
			if strings.HasPrefix(rel, "blobs/") {
				if bs := reg.blobStore(); bs != nil {
					rest := strings.TrimPrefix(rel, "blobs/")
					parts := strings.SplitN(rest, "/", 2)
					if len(parts) == 2 {
						if res, exp, ok := bs.LookupExposure(parts[0], parts[1]); ok {
							w.Header().Set("Content-Type", "application/octet-stream")
							if res.DiskPath != "" {
								f, err := os.Open(res.DiskPath)
								if err != nil {
									http.NotFound(w, r)
									return
								}
								defer f.Close()
								http.ServeContent(w, r, exp.Filename, exp.CreatedAt, f)
								return
							}
							http.ServeContent(w, r, exp.Filename, exp.CreatedAt, bytes.NewReader(res.RAMData))
							return
						}
					}
				}
			}
		}

		// 3. Fallback to static file on disk.
		if cleanDir == "" {
			http.NotFound(w, r)
			return
		}
		fullPath := filepath.Join(cleanDir, filepath.FromSlash(rel))
		absBase, err1 := filepath.Abs(cleanDir)
		absTarget, err2 := filepath.Abs(fullPath)
		if err1 != nil || err2 != nil {
			http.NotFound(w, r)
			return
		}
		if absTarget != absBase && !strings.HasPrefix(absTarget, absBase+string(filepath.Separator)) {
			http.NotFound(w, r)
			return
		}

		f, err := os.Open(absTarget)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()

		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}

		ext := strings.ToLower(filepath.Ext(info.Name()))
		if ext == ".iso" || ext == ".img" {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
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
