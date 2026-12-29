// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"strings"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

var labelKeyRe = regexp.MustCompile(`^[a-zA-Z0-9._/-]{1,63}$`)

func validateLabels(labels map[string]string) error {
	for k, v := range labels {
		if !labelKeyRe.MatchString(k) {
			return errors.New("invalid label key: " + k)
		}
		if len(v) > 128 {
			return errors.New("label value too long for key: " + k)
		}
	}
	return nil
}

func parseLabelFilters(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make(map[string]string)
	for _, raw := range values {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		k, v, ok := strings.Cut(raw, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || !labelKeyRe.MatchString(k) {
			return nil, errors.New("invalid label filter (expected k=v): " + raw)
		}
		out[k] = v
	}
	return out, nil
}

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
	labelFilters, err := parseLabelFilters(r.URL.Query()["label"])
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	limit, err := parsePageLimit(r)
	if err != nil {
		writePageError(w, err)
		return
	}
	cursor, err := parseCursor(r)
	if err != nil {
		writePageError(w, err)
		return
	}
	p, hasPrincipal := auth.PrincipalFromContext(r.Context())
	filtered := make([]models.DeviceIdentity, 0, limit)
	next := ""
	for len(filtered) < limit {
		page, err := s.directory.ListDevicesPage(r.Context(), directory.ListPageQuery{
			Limit:  limit,
			Cursor: cursor,
			Labels: labelFilters,
		})
		if err != nil {
			if strings.Contains(err.Error(), "invalid cursor") {
				writePageError(w, errInvalidCursor)
				return
			}
			writeUpstreamError(w, s.log, "list devices", err)
			return
		}
		hasMoreOnPage := false
		for i, d := range page.Devices {
			if hasPrincipal && !p.MatchesDevice(d.Labels) {
				continue
			}
			filtered = append(filtered, d)
			if len(filtered) >= limit {
				for _, rem := range page.Devices[i+1:] {
					if !hasPrincipal || p.MatchesDevice(rem.Labels) {
						hasMoreOnPage = true
						break
					}
				}
				break
			}
		}
		if len(filtered) >= limit {
			if hasMoreOnPage || page.NextCursor != "" {
				tok, encErr := sqlite.EncodeCursor(filtered[len(filtered)-1].ID)
				if encErr != nil {
					writeUpstreamError(w, s.log, "list devices", encErr)
					return
				}
				next = tok
			} else {
				next = ""
			}
			break
		}
		if page.NextCursor == "" {
			next = ""
			break
		}
		cursor = page.NextCursor
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": filtered, "next_cursor": next})
}

type createDeviceRequest struct {
	Name          string            `json:"name"`
	Serial        string            `json:"serial"`
	Vendor        string            `json:"vendor"`
	Model         string            `json:"model"`
	BMCIP         string            `json:"bmc_ip"`
	CredentialRef string            `json:"credential_ref"`
	Labels        map[string]string `json:"labels,omitempty"`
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
	if err := validateLabels(req.Labels); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		if !p.MatchesDevice(req.Labels) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden: device labels outside principal scope", "code": "forbidden"})
			return
		}
		for _, candidate := range []string{strings.TrimSpace(req.Serial), strings.TrimSpace(req.Name)} {
			if candidate == "" {
				continue
			}
			existingID, rerr := s.directory.ResolveDeviceID(r.Context(), candidate)
			if rerr != nil {
				continue
			}
			existing, gerr := s.directory.GetDevice(r.Context(), existingID)
			if gerr == nil && !p.MatchesDevice(existing.Labels) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden: existing device outside principal scope", "code": "forbidden"})
				return
			}
		}
	}
	d := models.DeviceIdentity{
		Name:           req.Name,
		Serial:         req.Serial,
		Vendor:         req.Vendor,
		Model:          req.Model,
		BMCIP:          req.BMCIP,
		CredentialRef:  req.CredentialRef,
		Labels:         maps.Clone(req.Labels),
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
	if !s.authorizeDeviceAccess(r.Context(), w, resolved) {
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
	if !s.authorizeDeviceAccess(r.Context(), w, resolved) {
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
	State             string            `json:"state,omitempty"`
	MaintenanceMode   *bool             `json:"maintenance_mode,omitempty"`
	MaintenanceReason string            `json:"maintenance_reason,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	RemoveLabels      []string          `json:"remove_labels,omitempty"`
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
	if !s.authorizeDeviceAccess(r.Context(), w, resolved) {
		return
	}
	if err := validateLabels(req.Labels); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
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
	if len(req.Labels) > 0 || len(req.RemoveLabels) > 0 {
		if dev.Labels == nil {
			dev.Labels = make(map[string]string)
		}
		for k, v := range req.Labels {
			if v == "" {
				delete(dev.Labels, k)
			} else {
				dev.Labels[k] = v
			}
		}
		for _, k := range req.RemoveLabels {
			delete(dev.Labels, k)
		}
		if len(dev.Labels) == 0 {
			dev.Labels = nil
		}
	}
	if _, err := s.directory.UpsertDevice(r.Context(), dev); err != nil {
		writeUpstreamError(w, s.log, "update device state", err, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, dev)
}
