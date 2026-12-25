// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
)

func (s *Server) WithDirectory(store directory.Store) *Server {
	s.directory = store
	return s
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	if s.directory == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "device directory not configured",
		})
		return
	}
	list, err := s.directory.ListDevices(r.Context())
	if err != nil {
		writeUpstreamError(w, s.log, "list devices", err)
		return
	}
	limit := parseLimit(r, maxListLimit)
	if len(list) > limit {
		list = list[:limit]
	}
	if list == nil {
		list = []models.DeviceIdentity{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": list})
}

type createDeviceRequest struct {
	Name          string `json:"name"`
	Serial        string `json:"serial"`
	Vendor        string `json:"vendor"`
	Model         string `json:"model"`
	BMCIP         string `json:"bmc_ip"`
	CredentialRef string `json:"credential_ref"`
}

func (s *Server) handleCreateDevice(w http.ResponseWriter, r *http.Request) {
	if s.directory == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "device directory not configured",
		})
		return
	}
	var req createDeviceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if err := validateCreateDevice(req.Name, req.Serial); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	d := models.DeviceIdentity{
		Name:           req.Name,
		Serial:         req.Serial,
		Vendor:         req.Vendor,
		Model:          req.Model,
		BMCIP:          req.BMCIP,
		CredentialRef:  req.CredentialRef,
		LifecycleState: models.StateDiscovered,
	}
	id, err := s.directory.UpsertDevice(r.Context(), d)
	if err != nil {
		writeUpstreamError(w, s.log, "create device", err)
		return
	}
	d.ID = id
	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) handleGetDevice(w http.ResponseWriter, r *http.Request) {
	if s.directory == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "device directory not configured",
		})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
		return
	}
	resolved, err := s.directory.ResolveDeviceID(r.Context(), id)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "device not found"})
			return
		}
		writeUpstreamError(w, s.log, "resolve device", err, "device_id", id)
		return
	}
	dev, err := s.directory.GetDevice(r.Context(), resolved)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "device not found"})
			return
		}
		writeUpstreamError(w, s.log, "get device", err, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, dev)
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	if s.directory == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "device directory not configured",
		})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
		return
	}
	resolved, err := s.directory.ResolveDeviceID(r.Context(), id)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "device not found"})
			return
		}
		writeUpstreamError(w, s.log, "resolve device", err, "device_id", id)
		return
	}
	if err := s.directory.DeleteDevice(r.Context(), resolved); err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "device not found"})
			return
		}
		writeUpstreamError(w, s.log, "delete device", err, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"id":      resolved,
	})
}

type patchDeviceStateRequest struct {
	State             string `json:"state,omitempty"`
	MaintenanceMode   *bool  `json:"maintenance_mode,omitempty"`
	MaintenanceReason string `json:"maintenance_reason,omitempty"`
}

func (s *Server) handlePatchDeviceState(w http.ResponseWriter, r *http.Request) {
	if s.directory == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "device directory not configured",
		})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
		return
	}
	var req patchDeviceStateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	resolved, err := s.directory.ResolveDeviceID(r.Context(), id)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "device not found"})
			return
		}
		writeUpstreamError(w, s.log, "resolve device", err, "device_id", id)
		return
	}
	dev, err := s.directory.GetDevice(r.Context(), resolved)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "device not found"})
			return
		}
		writeUpstreamError(w, s.log, "get device", err, "device_id", id)
		return
	}
	if st := strings.TrimSpace(req.State); st != "" {
		ls := models.LifecycleState(strings.ToLower(st))
		if !models.IsValidRestingState(ls) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid lifecycle state: " + st})
			return
		}
		dev.LifecycleState = ls
	}
	if req.MaintenanceMode != nil {
		dev.MaintenanceMode = *req.MaintenanceMode
		if !dev.MaintenanceMode {
			dev.MaintenanceReason = ""
		} else if reason := strings.TrimSpace(req.MaintenanceReason); reason != "" {
			dev.MaintenanceReason = reason
		}
	} else if reason := strings.TrimSpace(req.MaintenanceReason); reason != "" && dev.MaintenanceMode {
		dev.MaintenanceReason = reason
	}
	if _, err := s.directory.UpsertDevice(r.Context(), dev); err != nil {
		writeUpstreamError(w, s.log, "update device state", err, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, dev)
}
