// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
)

func (s *Server) registerGuestRoutes() {
	s.mux.HandleFunc("POST /v1/guest/ready", s.handleGuestReady)
	s.mux.HandleFunc("GET /v1/guest/poll", s.handleGuestPoll)
	s.mux.HandleFunc("POST /v1/guest/rpc/{id}/result", s.handleGuestRPCResult)
	s.mux.HandleFunc("GET /v1/guest/blobs/{blob_id}", s.handleGuestBlobGet)
	s.mux.HandleFunc("PUT /v1/guest/blobs/{upload_id}", s.handleGuestBlobPut)
}

func (s *Server) handleGuestReady(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	if tok == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing guest bootstrap token", "code": "unauthorized"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var hello agent.GuestHello
	if err := json.NewDecoder(r.Body).Decode(&hello); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	res, err := k.GuestSessionReady(r.Context(), tok, hello)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGuestPoll(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	if tok == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing guest session token", "code": "unauthorized"})
		return
	}
	req, ok, err := k.PollGuestRPC(r.Context(), tok, k.GuestPollTimeout())
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (s *Server) handleGuestRPCResult(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	if tok == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing guest session token", "code": "unauthorized"})
		return
	}
	maxBytes := k.GuestRPCMaxBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	var resp agent.GuestRPCResponse
	if err := json.NewDecoder(r.Body).Decode(&resp); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "guest RPC response exceeds SHOAL_GUEST_RPC_MAX_BYTES", "code": "payload_too_large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	if err := k.SubmitGuestRPCResult(r.Context(), tok, r.PathValue("id"), resp); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGuestBlobGet(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	if tok == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing guest session token", "code": "unauthorized"})
		return
	}
	blobID := r.PathValue("blob_id")
	res, err := k.ResolveGuestBlob(tok, blobID)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if res.Meta.Filename != "" {
		w.Header().Set("X-Shoal-Filename", res.Meta.Filename)
	}
	if res.ReaderAt != nil {
		http.ServeContent(w, r, res.Meta.Filename, res.Meta.CreatedAt, io.NewSectionReader(res.ReaderAt, 0, res.Meta.SizeBytes))
		return
	}
	if res.DiskPath != "" {
		root, err := os.OpenRoot(filepath.Dir(res.DiskPath))
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "blob file unavailable", "code": "not_found"})
			return
		}
		defer func() { _ = root.Close() }()
		f, err := root.Open(filepath.Base(res.DiskPath))
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "blob file missing", "code": "not_found"})
			return
		}
		defer func() { _ = f.Close() }()
		http.ServeContent(w, r, res.Meta.Filename, res.Meta.CreatedAt, f)
		return
	}
	http.ServeContent(w, r, res.Meta.Filename, res.Meta.CreatedAt, bytes.NewReader(res.RAMData))
}

func (s *Server) handleGuestBlobPut(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	if tok == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing guest session token", "code": "unauthorized"})
		return
	}
	uploadID := r.PathValue("upload_id")
	filename := strings.TrimSpace(r.Header.Get("X-Shoal-Filename"))
	if filename == "" {
		filename = uploadID
	}
	meta, err := k.UploadGuestBlob(r.Context(), tok, uploadID, filename, r.Body, k.GuestUploadMaxBytes())
	if err != nil {
		if errors.Is(err, blobstore.ErrBlobTooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": err.Error(), "code": "payload_too_large"})
			return
		}
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"blob":      meta,
		"upload_id": uploadID,
	})
}
