// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/discover"
)

func (s *Server) WithDiscover(svc *discover.Service) *Server {
	s.discover = svc
	return s
}

func (s *Server) handleDiscoverIngest(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "discover not configured")
		return
	}
	var in models.RawAssetInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", "invalid json: "+err.Error())
		return
	}
	if err := discover.RawAssetInput(in); err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", err.Error())
		return
	}
	got, err := s.discover.Ingest(r.Context(), in)
	if err != nil {
		if mfErr, ok := errors.AsType[*discover.MissingFieldsError](err); ok {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"code":           "missing_fields",
				"error":          mfErr.Error(),
				"missing_fields": mfErr.MissingFields,
				"partial":        mfErr.Partial,
				"redacted_input": mfErr.RedactedInput,
			})
			return
		}
		s.log.Error("discover ingest failed", "err", err.Error())
		writeError(w, http.StatusBadRequest, "validation_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, got)
}
