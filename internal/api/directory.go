// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/primitives"
)

// WithDirectory attaches a device directory store for GET/POST /v1/devices.
// Mirrors WithProfiles's shape (profiles.go): nil is safe -- the routes
// report 503 rather than a nil-pointer panic -- so callers that haven't
// configured a directory backend can wire it unconditionally.
func (s *Server) WithDirectory(store directory.Store) *Server {
	s.directory = store
	return s
}

// handleListDevices lists every device known to the configured directory
// backend (local file store or NetBox).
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
	// No natural "since" cursor for a full device list, so -- like the
	// sensors/firmware endpoints in devices.go -- this defaults to the
	// server-side maximum rather than a smaller page size.
	limit := parseLimit(r, maxListLimit, maxListLimit)
	if len(list) > limit {
		list = list[:limit]
	}
	if list == nil {
		list = []models.DeviceIdentity{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": list})
}

// createDeviceRequest is the POST /v1/devices request body. lifecycle_state
// is intentionally absent: a client can never set it on create -- every new
// device starts at models.StateDiscovered (set server-side in
// handleCreateDevice), matching how Discover ingest establishes new device
// records elsewhere in the system.
type createDeviceRequest struct {
	Name          string                 `json:"name"`
	Serial        string                 `json:"serial"`
	Vendor        string                 `json:"vendor"`
	Model         string                 `json:"model"`
	BMCIP         string                 `json:"bmc_ip"`
	CredentialRef string                 `json:"credential_ref"`
	SMBIOSUUID    string                 `json:"smbios_uuid,omitempty"`
	MACs          []string               `json:"macs,omitempty"`
	GuestNet      *models.GuestNetConfig `json:"guest_net,omitempty"`
}

// handleCreateDevice registers a new device identity record.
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
	if err := agent.ValidateGuestNetConfig(req.GuestNet); err != nil {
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
		SMBIOSUUID:     req.SMBIOSUUID,
		MACs:           req.MACs,
		GuestNet:       req.GuestNet,
		LifecycleState: models.StateDiscovered,
	}
	id, err := s.directory.UpsertDevice(r.Context(), d)
	if err != nil {
		writeUpstreamError(w, s.log, "create device", err)
		return
	}
	if stored, gerr := s.directory.GetDevice(r.Context(), id); gerr == nil {
		d = stored
	} else {
		d.ID = id
	}
	writeJSON(w, http.StatusCreated, d)
}

type patchDeviceStateRequest struct {
	State             string `json:"state,omitempty"`
	MaintenanceMode   *bool  `json:"maintenance_mode,omitempty"`
	MaintenanceReason string `json:"maintenance_reason,omitempty"`
}

// handlePatchDeviceState updates a device's resting lifecycle state and/or
// orthogonal maintenance_mode flag without mutating identity or credentials.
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
	dev, err := s.patchDeviceState(r.Context(), id, req)
	if err != nil {
		switch {
		case errors.Is(err, primitives.ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "device not found"})
		case errors.Is(err, primitives.ErrValidation):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		default:
			writeUpstreamError(w, s.log, "update device state", err, "device_id", id)
		}
		return
	}
	writeJSON(w, http.StatusOK, dev)
}

// patchDeviceState is the shared helper behind PATCH /v1/devices/{id}/state
// and the MCP device_set_state tool.
func (s *Server) patchDeviceState(ctx context.Context, id string, req patchDeviceStateRequest) (models.DeviceIdentity, error) {
	if s.directory == nil {
		return models.DeviceIdentity{}, fmt.Errorf("%w: device directory not configured", primitives.ErrHardware)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return models.DeviceIdentity{}, fmt.Errorf("%w: missing device id", primitives.ErrValidation)
	}
	resolved, err := s.directory.ResolveDeviceID(ctx, id)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			return models.DeviceIdentity{}, fmt.Errorf("%w: device %q not found", primitives.ErrNotFound, id)
		}
		return models.DeviceIdentity{}, err
	}
	dev, err := s.directory.GetDevice(ctx, resolved)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			return models.DeviceIdentity{}, fmt.Errorf("%w: device %q not found", primitives.ErrNotFound, id)
		}
		return models.DeviceIdentity{}, err
	}
	if st := strings.TrimSpace(req.State); st != "" {
		ls := models.LifecycleState(strings.ToLower(st))
		if !models.IsValidRestingState(ls) {
			return models.DeviceIdentity{}, fmt.Errorf("%w: invalid lifecycle state: %s", primitives.ErrValidation, st)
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
	if _, err := s.directory.UpsertDevice(ctx, dev); err != nil {
		return models.DeviceIdentity{}, err
	}
	return dev, nil
}
