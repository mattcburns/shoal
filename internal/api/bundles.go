// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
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
			URL       string `json:"url"`
			Token     string `json:"token,omitempty"`
			SHA256    string `json:"sha256,omitempty"`
			Signature string `json:"signature,omitempty"`
			ID        string `json:"id,omitempty"`
			Version   string `json:"version,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
			return
		}
		if body.SHA256 != "" || body.Signature != "" || body.ID != "" || body.Version != "" {
			info, err := s.importSignedBundle(r, st, body.URL, body.ID, body.Version, body.SHA256, body.Signature)
			if err != nil {
				writeBundleErr(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, info)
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

func (s *Server) importSignedBundle(r *http.Request, st *bundle.Store, rawURL, id, version, sumHex, sig string) (bundle.Info, error) {
	id = strings.TrimSpace(id)
	version = strings.TrimSpace(version)
	sumHex = strings.TrimSpace(sumHex)
	sig = strings.TrimSpace(sig)
	rawURL = strings.TrimSpace(rawURL)
	if id == "" || version == "" || sumHex == "" || sig == "" || rawURL == "" {
		return bundle.Info{}, fmt.Errorf("%w: signed bundle fields are incomplete", bundle.ErrValidation)
	}
	if s.capPub == nil {
		return bundle.Info{}, fmt.Errorf("%w: capability public key is not configured", bundle.ErrValidation)
	}
	if err := federation.VerifyBundle(s.capPub, id, version, sumHex, rawURL, sig); err != nil {
		return bundle.Info{}, fmt.Errorf("%w: bundle signature", bundle.ErrValidation)
	}
	raw, err := fetchBundleURL(r.Context(), rawURL)
	if err != nil {
		return bundle.Info{}, err
	}
	got := sha256.Sum256(raw)
	if !strings.EqualFold(hex.EncodeToString(got[:]), sumHex) {
		return bundle.Info{}, fmt.Errorf("%w: bundle sha256", bundle.ErrValidation)
	}
	return st.Import(raw)
}

func fetchBundleURL(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("%w: bundle url", bundle.ErrValidation)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: bundle url", bundle.ErrValidation)
	}
	client := &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("stopped")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("stopped")
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: bundle fetch", bundle.ErrValidation)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: bundle fetch status %d", bundle.ErrValidation, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (32<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("%w: bundle fetch", bundle.ErrValidation)
	}
	if len(raw) > 32<<20 {
		return nil, fmt.Errorf("%w: bundle exceeds 32 MiB", bundle.ErrValidation)
	}
	return raw, nil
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
