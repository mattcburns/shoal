// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

type DeviceCredentialsView struct {
	DeviceID            string                          `json:"device_id"`
	CredentialRef       string                          `json:"credential_ref"`
	Username            string                          `json:"username,omitempty"`
	HasPassword         bool                            `json:"has_password"`
	BMCIP               string                          `json:"bmc_ip,omitempty"`
	PreviousCredentials []models.CredentialHistoryEntry `json:"previous_credentials,omitempty"`
}

type DeviceCredentialsPut struct {
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	BMCIP         string `json:"bmc_ip,omitempty"`
	CredentialRef string `json:"credential_ref,omitempty"`
}

type DeviceCredentials interface {
	Get(ctx context.Context, deviceID, credentialRef string) (DeviceCredentialsView, error)
	Put(ctx context.Context, deviceID string, req DeviceCredentialsPut) (DeviceCredentialsView, error)
	Resolve(ctx context.Context, deviceID string) (username, password string, err error)
}

func (s *Server) WithDeviceCredentials(c DeviceCredentials) *Server {
	s.creds = c
	return s
}

func (s *Server) handleDeviceCredentialsGet(w http.ResponseWriter, r *http.Request) {
	if s.creds == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "credentials store not configured")
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "missing device id")
		return
	}
	if !s.authorizeDeviceAccess(r.Context(), w, id) {
		return
	}
	view, err := s.creds.Get(r.Context(), id, r.URL.Query().Get("credential_ref"))
	if err != nil {
		writeUpstreamError(w, s.log, "device credentials get", err, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeviceCredentialsPut(w http.ResponseWriter, r *http.Request) {
	if s.creds == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "credentials store not configured")
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "missing device id")
		return
	}
	if !s.authorizeDeviceAccess(r.Context(), w, id) {
		return
	}
	var req DeviceCredentialsPut
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", "invalid json")
		return
	}
	if err := validateDeviceCredentialsPut(req); err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", err.Error())
		return
	}
	view, err := s.creds.Put(r.Context(), id, req)
	if err != nil {
		if errors.Is(err, secrets.ErrReadOnly) {
			s.log.Warn("device credentials put", "device_id", id, "err", err.Error())
			writeError(w, http.StatusNotImplemented, "read_only", "secrets backend is read-only")
			return
		}
		msg := err.Error()
		switch msg {
		case "username is required", "password is required for new credentials":
			s.log.Warn("device credentials put", "device_id", id, "err", msg)
			writeError(w, http.StatusBadRequest, "validation_error", msg)
			return
		case "secrets backend not configured (set SHOAL_SECRETS_DIR)":
			s.log.Warn("device credentials put", "device_id", id, "err", msg)
			writeError(w, http.StatusServiceUnavailable, "not_configured", msg)
			return
		}
		if strings.Contains(msg, "not found") || strings.Contains(msg, "status 404") {
			s.log.Warn("device credentials put", "device_id", id, "err", msg)
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		writeUpstreamError(w, s.log, "device credentials put", err, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, view)
}
