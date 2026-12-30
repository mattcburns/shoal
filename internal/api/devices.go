// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/primitives"
)

func (s *Server) WithObserve(obs *observe.Service) *Server {
	s.observe = obs
	return s
}

func parseLimit(r *http.Request, def int) int {
	limit := def
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	return limit
}

func (s *Server) handleDeviceStatus(w http.ResponseWriter, r *http.Request) {
	if s.observe == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "observe not configured",
		})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
		return
	}
	if !s.authorizeDeviceAccess(r.Context(), w, id) {
		return
	}
	st, err := s.observe.Status(r.Context(), id)
	if err != nil {
		writeUpstreamError(w, s.log, "device status", err, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleDeviceEvents(w http.ResponseWriter, r *http.Request) {
	if s.observe == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "observe not configured",
		})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
		return
	}
	if !s.authorizeDeviceAccess(r.Context(), w, id) {
		return
	}
	limit := parseLimit(r, 50)
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			since = t
		}
	}
	evs, err := s.observe.ListEvents(r.Context(), id, since, limit)
	if err != nil {
		if isNotConfiguredErr(err) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "observe not configured"})
			return
		}
		writeUpstreamError(w, s.log, "device events", err, "device_id", id)
		return
	}
	if evs == nil {
		evs = []models.NormalizedEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_id": id,
		"events":    evs,
	})
}

func (s *Server) handleDeviceJobs(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "primitives kernel not configured",
		})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
		return
	}
	if !s.authorizeDeviceAccess(r.Context(), w, id) {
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
	wantState := strings.TrimSpace(r.URL.Query().Get("state"))
	page, err := s.primitives.ListJobsPage(primitives.JobListQuery{
		DeviceID: id,
		State:    wantState,
		Limit:    limit,
		Cursor:   cursor,
	})
	if err != nil {
		if strings.Contains(err.Error(), "cursor") {
			writePageError(w, errInvalidCursor)
			return
		}
		writeUpstreamError(w, s.log, "list device jobs", err, "device_id", id)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_id":   id,
		"jobs":        page.Jobs,
		"next_cursor": page.NextCursor,
	})
}

func (s *Server) handleDeviceSensors(w http.ResponseWriter, r *http.Request) {
	if s.observe == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "observe not configured",
		})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
		return
	}
	if !s.authorizeDeviceAccess(r.Context(), w, id) {
		return
	}
	limit := parseLimit(r, maxListLimit)
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			since = t
		}
	}
	readings, err := s.observe.ListSensors(r.Context(), id, since, limit)
	if err != nil {
		if isNotConfiguredErr(err) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "observe not configured"})
			return
		}
		writeUpstreamError(w, s.log, "device sensors", err, "device_id", id)
		return
	}
	if readings == nil {
		readings = []telemetry.SensorReading{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_id": id,
		"sensors":   readings,
	})
}

func (s *Server) handleDeviceFirmware(w http.ResponseWriter, r *http.Request) {
	if s.observe == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "observe not configured",
		})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
		return
	}
	if !s.authorizeDeviceAccess(r.Context(), w, id) {
		return
	}
	limit := parseLimit(r, maxListLimit)
	comps, err := s.observe.ListFirmware(r.Context(), id, limit)
	if err != nil {
		if isNotConfiguredErr(err) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "observe not configured"})
			return
		}
		writeUpstreamError(w, s.log, "device firmware", err, "device_id", id)
		return
	}
	if comps == nil {
		comps = []telemetry.FirmwareComponent{}
	}
	var ts time.Time
	if len(comps) > 0 {
		ts = comps[0].TS
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_id": id,
		"ts":        ts,
		"firmware":  comps,
	})
}

func (s *Server) handleDeviceInventory(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.observe == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": "observe not configured",
			})
			return
		}
		id := r.PathValue("id")
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing device id"})
			return
		}
		if !s.authorizeDeviceAccess(r.Context(), w, id) {
			return
		}
		snap, err := s.observe.GetInventory(r.Context(), id, kind)
		if err != nil {
			if isNotConfiguredErr(err) {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "observe not configured"})
				return
			}
			writeUpstreamError(w, s.log, "device "+kind, err, "device_id", id)
			return
		}
		if snap.Data == nil {
			snap.Data = map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"device_id": id,
			"kind":      kind,
			"ts":        snap.TS,
			kind:        snap.Data,
		})
	}
}
