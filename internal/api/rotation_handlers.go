// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/primitives"
)

type rotationRetryRequest struct {
	DeviceIDs []string `json:"device_ids,omitempty"`
}

func (s *Server) registerRotationRoutes() {
	s.mux.HandleFunc("POST /v1/security/rotations", s.handleRotationCreate)
	s.mux.HandleFunc("GET /v1/security/rotations", s.handleRotationList)
	s.mux.HandleFunc("GET /v1/security/rotations/{id}", s.handleRotationGet)
	s.mux.HandleFunc("GET /v1/security/rotations/{id}/items", s.handleRotationItemsList)
	s.mux.HandleFunc("POST /v1/security/rotations/{id}/pause", s.handleRotationPause)
	s.mux.HandleFunc("POST /v1/security/rotations/{id}/resume", s.handleRotationResume)
	s.mux.HandleFunc("POST /v1/security/rotations/{id}/cancel", s.handleRotationCancel)
	s.mux.HandleFunc("POST /v1/security/rotations/{id}/retry", s.handleRotationRetry)
	s.mux.HandleFunc("DELETE /v1/security/rotations/{id}", s.handleRotationDelete)
}

func (s *Server) allowRotationRead(w http.ResponseWriter, r *http.Request) bool {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		return true
	}
	if p.HasPermission(auth.PermDeviceAuthRead) || p.HasPermission(auth.PermAuditRead) {
		return true
	}
	writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
		Code:  "forbidden",
		Error: "forbidden: missing permission device:credentials:read or audit:read",
	})
	return false
}

func (s *Server) authorizeRotationDevices(w http.ResponseWriter, r *http.Request, devices []models.DeviceIdentity) bool {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		return true
	}
	outOfScope := 0
	capDenied := 0
	capReason := ""
	for _, dev := range devices {
		if !p.MatchesDevice(dev.Labels) {
			outOfScope++
			continue
		}
		if ok, reason := p.AllowsCapabilities(dev.Labels, []string{auth.CapBMCAuthMutation}); !ok {
			capDenied++
			capReason = reason
		}
	}
	if outOfScope > 0 {
		writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
			Code:    "forbidden",
			Error:   "forbidden: principal scope excludes one or more target devices",
			Details: map[string]any{"out_of_scope_count": outOfScope},
		})
		return false
	}
	if capDenied > 0 {
		writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
			Code:  "forbidden",
			Error: "forbidden: " + capReason,
		})
		return false
	}
	return true
}

func (s *Server) authorizeRotationRunMutation(w http.ResponseWriter, r *http.Request, runID string) bool {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		return true
	}
	if s.primitives == nil {
		return true
	}
	sum, err := s.primitives.GetRotationRun(r.Context(), runID)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return false
	}
	if s.directory != nil {
		outOfScope := 0
		capDenied := 0
		capReason := ""
		for _, id := range sum.Run.DeviceIDs {
			dev, derr := s.directory.GetDevice(r.Context(), id)
			if derr != nil || !p.MatchesDevice(dev.Labels) {
				outOfScope++
				continue
			}
			if ok, reason := p.AllowsCapabilities(dev.Labels, []string{auth.CapBMCAuthMutation}); !ok {
				capDenied++
				capReason = reason
			}
		}
		if outOfScope > 0 {
			writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
				Code:    "forbidden",
				Error:   "forbidden: principal scope excludes one or more target devices",
				Details: map[string]any{"out_of_scope_count": outOfScope},
			})
			return false
		}
		if capDenied > 0 {
			writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
				Code:  "forbidden",
				Error: "forbidden: " + capReason,
			})
			return false
		}
	}
	return true
}

func (s *Server) handleRotationCreate(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	var req primitives.CreateRotationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorEnvelope(w, r, http.StatusBadRequest, ErrorEnvelope{Code: "validation_error", Error: "invalid JSON: " + err.Error()})
		return
	}
	if req.RevokeAPIKeysBefore != nil {
		if p, ok := auth.PrincipalFromContext(r.Context()); ok && !p.HasPermission(auth.PermAuthManage) {
			writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
				Code:  "forbidden",
				Error: "forbidden: revoke_api_keys_before requires permission auth:manage",
			})
			return
		}
	}
	targets, err := s.primitives.ResolveRotationTargets(r.Context(), req)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	if !s.authorizeRotationDevices(w, r, targets) {
		return
	}
	sum, err := s.primitives.CreateRotationRun(r.Context(), req)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	status := http.StatusAccepted
	if req.DryRun {
		status = http.StatusOK
	}
	writeJSON(w, status, sum)
}

func (s *Server) handleRotationList(w http.ResponseWriter, r *http.Request) {
	if !s.allowRotationRead(w, r) {
		return
	}
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeErrorEnvelope(w, r, http.StatusBadRequest, ErrorEnvelope{Code: "validation_error", Error: "invalid limit parameter"})
			return
		}
		limit = n
	}
	page, err := s.primitives.ListRotationRuns(r.Context(), primitives.RotationRunListQuery{
		State:  r.URL.Query().Get("state"),
		Kind:   r.URL.Query().Get("kind"),
		Mode:   r.URL.Query().Get("mode"),
		Limit:  limit,
		Cursor: r.URL.Query().Get("cursor"),
	})
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleRotationGet(w http.ResponseWriter, r *http.Request) {
	if !s.allowRotationRead(w, r) {
		return
	}
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	sum, err := s.primitives.GetRotationRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleRotationItemsList(w http.ResponseWriter, r *http.Request) {
	if !s.allowRotationRead(w, r) {
		return
	}
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeErrorEnvelope(w, r, http.StatusBadRequest, ErrorEnvelope{Code: "validation_error", Error: "invalid limit parameter"})
			return
		}
		limit = n
	}
	page, err := s.primitives.ListRotationItems(r.Context(), primitives.RotationItemListQuery{
		RunID:  r.PathValue("id"),
		State:  r.URL.Query().Get("state"),
		Limit:  limit,
		Cursor: r.URL.Query().Get("cursor"),
	})
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleRotationPause(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	id := r.PathValue("id")
	if !s.authorizeRotationRunMutation(w, r, id) {
		return
	}
	sum, err := s.primitives.PauseRotationRun(r.Context(), id)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleRotationResume(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	id := r.PathValue("id")
	if !s.authorizeRotationRunMutation(w, r, id) {
		return
	}
	sum, err := s.primitives.ResumeRotationRun(r.Context(), id)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusAccepted, sum)
}

func (s *Server) handleRotationCancel(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	id := r.PathValue("id")
	if !s.authorizeRotationRunMutation(w, r, id) {
		return
	}
	sum, err := s.primitives.CancelRotationRun(r.Context(), id)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleRotationRetry(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	id := r.PathValue("id")
	if !s.authorizeRotationRunMutation(w, r, id) {
		return
	}
	var req rotationRetryRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErrorEnvelope(w, r, http.StatusBadRequest, ErrorEnvelope{Code: "validation_error", Error: "invalid JSON: " + err.Error()})
			return
		}
	}
	sum, err := s.primitives.RetryRotationRun(r.Context(), id, req.DeviceIDs)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusAccepted, sum)
}

func (s *Server) handleRotationDelete(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeAPIError(w, r, s.log, ErrNotConfigured)
		return
	}
	id := r.PathValue("id")
	if !s.authorizeRotationRunMutation(w, r, id) {
		return
	}
	if err := s.primitives.DeleteRotationRun(r.Context(), id); err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
