// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/audit"
)

func (s *Server) registerAuditRoutes() {
	s.mux.HandleFunc("GET /v1/audit", s.handleAuditQuery)
}

func (s *Server) handleAuditQuery(w http.ResponseWriter, r *http.Request) {
	if s.auditStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "audit store is not enabled on this server",
			"code":  "unavailable",
		})
		return
	}
	q := r.URL.Query()
	f := audit.QueryFilter{
		Principal: strings.TrimSpace(q.Get("principal")),
		DeviceID:  strings.TrimSpace(q.Get("device")),
		JobID:     strings.TrimSpace(q.Get("job")),
		Action:    strings.TrimSpace(q.Get("action")),
		Decision:  strings.TrimSpace(q.Get("decision")),
	}
	if v := strings.TrimSpace(q.Get("since")); v != "" {
		if ts, err := parseAuditTime(v); err == nil {
			f.Since = ts
		} else {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid since timestamp", "code": "validation_error"})
			return
		}
	}
	if v := strings.TrimSpace(q.Get("until")); v != "" {
		if ts, err := parseAuditTime(v); err == nil {
			f.Until = ts
		} else {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid until timestamp", "code": "validation_error"})
			return
		}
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
	f.Limit = limit
	f.Cursor = cursor
	page, err := s.auditStore.QueryPage(r.Context(), f)
	if err != nil {
		if strings.Contains(err.Error(), "cursor") {
			writePageError(w, errInvalidCursor)
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	if page.Records == nil {
		page.Records = []audit.Record{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": page.Records, "next_cursor": page.NextCursor})
}

func parseAuditTime(raw string) (time.Time, error) {
	if d, err := time.ParseDuration(raw); err == nil {
		return time.Now().UTC().Add(-d), nil
	}
	return time.Parse(time.RFC3339, raw)
}
