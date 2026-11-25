package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// ISOFileInfo describes one file exposed by the built-in HTTP ISO server.
type ISOFileInfo struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time"`
}

// NewISOHandler returns an http.Handler that serves bootable media files from dir
// with full HTTP Range / HEAD support (required by Redfish Virtual Media BMCs).
//
// Mount with http.StripPrefix("/iso/", api.NewISOHandler(dir)).
// Requests for "/" return a JSON list of regular files in dir; requests for
// individual files stream via http.ServeContent.
func NewISOHandler(dir string) http.Handler {
	cleanDir := filepath.Clean(dir)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Clean URL path (always forward-slash based) and reject traversal.
		raw := strings.TrimPrefix(r.URL.Path, "/")
		if raw == "" {
			serveISOIndex(w, r, cleanDir)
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

func serveISOIndex(w http.ResponseWriter, r *http.Request, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{"files": []ISOFileInfo{}})
			return
		}
		http.Error(w, "failed to list iso directory", http.StatusInternalServerError)
		return
	}
	files := make([]ISOFileInfo, 0, len(entries))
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
