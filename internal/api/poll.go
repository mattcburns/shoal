// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

type DevicePollRequest struct {
	BMCEndpoint string `json:"bmc_endpoint,omitempty"`
	BMCUsername string `json:"bmc_username,omitempty"`
	BMCPassword string `json:"bmc_password,omitempty"`
	SystemID    string `json:"system_id,omitempty"`
}

type DevicePollResult struct {
	DeviceID        string `json:"device_id"`
	SELNew          int    `json:"sel_new"`
	SensorsWritten  int    `json:"sensors_written"`
	FirmwareWritten int    `json:"firmware_written"`
	PowerState      string `json:"power_state,omitempty"`
}

type DevicePoll interface {
	Poll(ctx context.Context, deviceID string, req DevicePollRequest) (DevicePollResult, error)
}

func (s *Server) WithDevicePoll(p DevicePoll) *Server {
	s.poll = p
	return s
}

func (s *Server) handleDevicePoll(w http.ResponseWriter, r *http.Request) {
	if s.poll == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "device poll not configured")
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
	var req DevicePollRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeError(w, http.StatusBadRequest, "validation_error", "invalid json")
			return
		}
	}
	if (strings.TrimSpace(req.BMCUsername) == "" || req.BMCPassword == "") && s.creds != nil {
		if u, p, err := s.creds.Resolve(r.Context(), id); err == nil {
			if strings.TrimSpace(req.BMCUsername) == "" {
				req.BMCUsername = u
			}
			if req.BMCPassword == "" {
				req.BMCPassword = p
			}
		}
	}
	if strings.TrimSpace(req.BMCUsername) == "" {
		req.BMCUsername = s.cfg.BMCUsername
	}
	if req.BMCPassword == "" {
		req.BMCPassword = s.cfg.BMCPassword
	}
	if strings.TrimSpace(req.BMCEndpoint) == "" && s.creds != nil {
		if view, err := s.creds.Get(r.Context(), id, ""); err == nil {
			req.BMCEndpoint = endpointFromBMCIP(view.BMCIP)
		}
	}
	if err := validateDevicePoll(req.BMCEndpoint); err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", err.Error())
		return
	}
	out, err := s.poll.Poll(r.Context(), id, req)
	if err != nil {
		writeUpstreamErrorBody(w, s.log, "device poll", err, map[string]any{
			"device_id":        id,
			"sel_new":          out.SELNew,
			"sensors_written":  out.SensorsWritten,
			"firmware_written": out.FirmwareWritten,
			"power_state":      out.PowerState,
		}, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func endpointFromBMCIP(ip string) string {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return ""
	}
	if strings.HasPrefix(ip, "http://") || strings.HasPrefix(ip, "https://") {
		return ip
	}
	return "https://" + ip
}
