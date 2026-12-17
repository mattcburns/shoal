// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/primitives/bundle"
)

// WithBundles attaches the unextracted bundle store to the API server.
func (s *Server) WithBundles(st *bundle.Store) *Server {
	s.bundleStore = st
	return s
}

func (s *Server) registerBundleRoutes() {
	s.mux.HandleFunc("GET /v1/agent/bundles", s.handleBundleList)
	s.mux.HandleFunc("GET /v1/agent/bundles/schema", s.handleBundleSchema)
	s.mux.HandleFunc("GET /v1/agent/bundles/export", s.handleBundleExport)
	s.mux.HandleFunc("POST /v1/agent/bundles/import", s.handleBundleImport)
	s.mux.HandleFunc("DELETE /v1/agent/bundles/{ref}", s.handleBundleRemove)
}

func (s *Server) requireBundleStore(w http.ResponseWriter) *bundle.Store {
	if s.bundleStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "bundle store is not enabled on this server",
			"code":  "unavailable",
		})
		return nil
	}
	return s.bundleStore
}

func (s *Server) handleBundleList(w http.ResponseWriter, _ *http.Request) {
	st := s.requireBundleStore(w)
	if st == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bundles": st.List(),
	})
}

func (s *Server) handleBundleSchema(w http.ResponseWriter, _ *http.Request) {
	st := s.requireBundleStore(w)
	if st == nil {
		return
	}
	w.Header().Set("Content-Type", "application/schema+json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(st.Schema()))
}

func (s *Server) handleBundleExport(w http.ResponseWriter, r *http.Request) {
	st := s.requireBundleStore(w)
	if st == nil {
		return
	}
	q := r.URL.Query()
	var tags []string
	if rawTags := strings.TrimSpace(q.Get("tags")); rawTags != "" {
		for _, t := range strings.Split(rawTags, ",") {
			if t = strings.TrimSpace(t); t != "" {
				tags = append(tags, t)
			}
		}
	}
	data, manifest, err := st.Export(bundle.ExportOptions{
		ID:          q.Get("id"),
		Version:     q.Get("version"),
		Description: q.Get("description"),
		Tags:        tags,
	})
	if err != nil {
		writeBundleErr(w, err)
		return
	}
	filename := fmt.Sprintf("%s@%s.tar.gz", manifest.ID, manifest.Version)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleBundleImport(w http.ResponseWriter, r *http.Request) {
	st := s.requireBundleStore(w)
	if st == nil {
		return
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		var body struct {
			URL   string `json:"url"`
			Token string `json:"token,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
			return
		}
		info, err := st.ImportURL(r.Context(), body.URL, body.Token)
		if err != nil {
			writeBundleErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, info)
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, (32<<20)+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
		return
	}
	info, err := st.Import(raw)
	if err != nil {
		writeBundleErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

func (s *Server) handleBundleRemove(w http.ResponseWriter, r *http.Request) {
	st := s.requireBundleStore(w)
	if st == nil {
		return
	}
	removed, err := st.Remove(r.PathValue("ref"))
	if err != nil {
		writeBundleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
}

func writeBundleErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, bundle.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "not_found"})
	case errors.Is(err, bundle.ErrIncompatible):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "incompatible"})
	case errors.Is(err, bundle.ErrValidation):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "code": "bundle_error"})
	}
}
