// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/mattcburns/shoal/internal/common/blobstore"
)

func (s *Server) registerBootRoutes() {
	s.mux.HandleFunc("GET /v1/boot/ipxe", s.handleBootIPXE)
	s.mux.HandleFunc("GET /v1/boot/kernel", s.handleBootKernel)
	s.mux.HandleFunc("GET /v1/boot/initrd", s.handleBootInitrd)
}

func (s *Server) handleBootIPXE(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if s.primitives == nil {
		_, _ = w.Write([]byte("#!ipxe\nexit\n"))
		return
	}
	mac := r.URL.Query().Get("mac")
	uuid := r.URL.Query().Get("uuid")
	cfg, ok := s.primitives.LookupIPXEBoot(mac, uuid)
	if !ok {
		_, _ = w.Write([]byte("#!ipxe\nexit\n"))
		return
	}
	base := strings.TrimRight(cfg.GuestBaseURL, "/")
	args := []string{
		"shoal.url=" + base,
		"shoal.token=" + cfg.BootstrapToken,
	}
	if cfg.CASHA256 != "" {
		args = append(args, "shoal.ca_sha256="+cfg.CASHA256)
	}
	if cfg.Transport != "" {
		args = append(args, "shoal.transport="+cfg.Transport)
	}
	if cfg.ReadOnlyDisks {
		args = append(args, "shoal.ro=1")
	}
	args = append(args, "console=tty0", "console=ttyS1,115200n8", "console=ttyS0,115200n8")
	script := fmt.Sprintf("#!ipxe\nkernel %s/v1/boot/kernel %s\ninitrd %s/v1/boot/initrd\nboot\n",
		base, strings.Join(args, " "), base)
	_, _ = w.Write([]byte(script))
}

func (s *Server) handleBootKernel(w http.ResponseWriter, r *http.Request) {
	s.serveLiveBootAsset(w, r, "vmlinuz")
}

func (s *Server) handleBootInitrd(w http.ResponseWriter, r *http.Request) {
	s.serveLiveBootAsset(w, r, "initrd.gz")
}

func (s *Server) serveLiveBootAsset(w http.ResponseWriter, r *http.Request, name string) {
	dir := strings.TrimSpace(s.cfg.LiveImageDir)
	if dir == "" {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(dir, "http://") || strings.HasPrefix(dir, "https://") {
		if s.primitives == nil || s.primitives.Blobs() == nil {
			http.NotFound(w, r)
			return
		}
		base := strings.TrimRight(dir, "/")
		if strings.HasSuffix(strings.ToLower(base), ".iso") {
			base = path.Dir(base)
		}
		assetURL := base + "/" + name
		meta, err := s.primitives.Blobs().Fetch(r.Context(), blobstore.FetchRequest{
			Source:      assetURL,
			Filename:    name,
			Passthrough: true,
		})
		if err != nil {
			writeErrorEnvelope(w, r, http.StatusBadGateway, ErrorEnvelope{
				Code:      "upstream_error",
				Error:     "upstream boot asset unavailable: " + err.Error(),
				Retryable: true,
			})
			return
		}
		res, err := s.primitives.Blobs().Resolve(meta.ID)
		if err != nil || res.ReaderAt == nil {
			writeErrorEnvelope(w, r, http.StatusBadGateway, ErrorEnvelope{
				Code:      "upstream_error",
				Error:     "resolve upstream boot asset failed",
				Retryable: true,
			})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, name, res.Meta.CreatedAt, io.NewSectionReader(res.ReaderAt, 0, res.Meta.SizeBytes))
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(name)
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
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, name, info.ModTime(), f)
}
