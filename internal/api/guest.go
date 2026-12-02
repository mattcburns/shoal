// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/primitives"
)

const (
	maxGuestReadyBodyBytes  = 256 << 10 // 256 KiB
	maxGuestResultBodyBytes = 4 << 20   // 4 MiB
	minGuestPollWait        = time.Second
)

func (s *Server) registerGuestRoutes() {
	s.mux.HandleFunc("POST /v1/guest/ready", s.handleGuestReady)
	s.mux.HandleFunc("GET /v1/guest/poll", s.handleGuestPoll)
	s.mux.HandleFunc("POST /v1/guest/rpc/{id}/result", s.handleGuestRPCResult)
	s.mux.HandleFunc("GET /v1/guest/blobs/{blob_id}", s.handleGuestBlob)
}

// handleGuestReady exchanges a single-use gtok_ bootstrap token + GuestHello
// for an in-memory gsess_ session token.
func (s *Server) handleGuestReady(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	if !strings.HasPrefix(tok, "gtok_") {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized", "code": "unauthorized"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxGuestReadyBodyBytes)
	var hello agent.GuestHello
	if err := json.NewDecoder(r.Body).Decode(&hello); err != nil {
		writeDecodeErr(w, err)
		return
	}

	_, _, sessTok, err := k.GuestBroker().ExchangeReady(r.Context(), tok, hello)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_token": sessTok,
	})
}

// handleGuestPoll long-polls for the next GuestRPCRequest queued for this guest session.
// Returns 200 JSON on work, 204 No Content on idle timeout, or 401 on invalid/revoked session.
func (s *Server) handleGuestPoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	if !strings.HasPrefix(tok, "gsess_") {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized", "code": "unauthorized"})
		return
	}

	wait := primitives.DefaultGuestPollWait
	if rawWait := strings.TrimSpace(r.URL.Query().Get("wait")); rawWait != "" {
		d, err := time.ParseDuration(rawWait)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "invalid wait duration: " + err.Error(),
				"code":  "validation_error",
			})
			return
		}
		if d < minGuestPollWait {
			d = minGuestPollWait
		}
		if d > primitives.MaxGuestPollWait {
			d = primitives.MaxGuestPollWait
		}
		wait = d
	}

	req, ok, err := k.GuestBroker().Poll(r.Context(), tok, wait)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		writePrimitiveErr(w, err)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

// handleGuestRPCResult accepts the GuestRPCResponse for an in-flight RPC call.
func (s *Server) handleGuestRPCResult(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	if _, _, ok := k.GuestBroker().ValidateSession(tok); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized", "code": "unauthorized"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxGuestResultBodyBytes)
	var resp agent.GuestRPCResponse
	if err := json.NewDecoder(r.Body).Decode(&resp); err != nil {
		writeDecodeErr(w, err)
		return
	}

	pathID := strings.TrimSpace(r.PathValue("id"))
	if pathID == "" || resp.ID != pathID {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "response id must match path id",
			"code":  "validation_error",
		})
		return
	}

	if err := k.GuestBroker().SubmitResult(tok, resp); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleGuestBlob streams a job-pinned blob to an authenticated HTTP guest
// with full HTTP Range and Content-Length support.
func (s *Server) handleGuestBlob(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	tok := bearerToken(r.Header.Get("Authorization"))
	jobID, _, ok := k.GuestBroker().ValidateSession(tok)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized", "code": "unauthorized"})
		return
	}

	blobID := strings.TrimSpace(r.PathValue("blob_id"))
	if blobID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "blob_id is required",
			"code":  "validation_error",
		})
		return
	}

	res, err := k.ResolveGuestBlob(jobID, blobID)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	if res.DiskPath != "" {
		f, err := os.Open(res.DiskPath)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "blob backing file unavailable", "code": "not_found"})
			return
		}
		defer f.Close()
		modTime := res.Meta.CreatedAt
		if modTime.IsZero() {
			if st, serr := f.Stat(); serr == nil {
				modTime = st.ModTime()
			}
		}
		http.ServeContent(w, r, res.Meta.Filename, modTime, f)
		return
	}
	http.ServeContent(w, r, res.Meta.Filename, res.Meta.CreatedAt, bytes.NewReader(res.RAMData))
}

func writeDecodeErr(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"error": "request body too large",
			"code":  "payload_too_large",
		})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]any{
		"error": "invalid json: " + err.Error(),
		"code":  "validation_error",
	})
}
