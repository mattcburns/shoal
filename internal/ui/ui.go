// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ui embeds and serves the zero-build Shoal web UI (demo & diagnostics console).
package ui

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed all:assets
var embeddedAssets embed.FS

// Options controls non-sensitive bootstrap metadata returned by /ui/config.json.
type Options struct {
	Version      string
	VersionFunc  func() string
	AuthRequired bool
	ReadOnly     bool
	DemoEnabled  bool
}

const cspHeader = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

// Mount registers the embedded web UI routes on mux:
//   - GET /{$}            -> index.html (exact root; does not shadow API or 404 routes)
//   - GET /ui/config.json -> non-sensitive UI runtime config
//   - GET /ui/            -> static ES modules, CSS, and assets
func Mount(mux *http.ServeMux, opts Options) {
	sub, err := fs.Sub(embeddedAssets, "assets")
	if err != nil {
		panic("ui: embedded assets sub-fs: " + err.Error())
	}
	indexHTML, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		panic("ui: missing embedded index.html: " + err.Error())
	}

	fileServer := http.StripPrefix("/ui/", http.FileServer(http.FS(sub)))

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(indexHTML)
	})

	mux.HandleFunc("GET /ui/config.json", func(w http.ResponseWriter, r *http.Request) {
		version := strings.TrimSpace(opts.Version)
		if opts.VersionFunc != nil {
			if v := strings.TrimSpace(opts.VersionFunc()); v != "" {
				version = v
			}
		}
		if version == "" {
			version = "dev"
		}
		setSecurityHeaders(w)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":       version,
			"auth_required": opts.AuthRequired,
			"readonly":      opts.ReadOnly,
			"demo_enabled":  opts.DemoEnabled,
		})
	})

	mux.Handle("GET /ui/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		if r.URL.Path == "/ui/" || r.URL.Path == "/ui/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(indexHTML)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		fileServer.ServeHTTP(w, r)
	}))
}

func setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", cspHeader)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
}
