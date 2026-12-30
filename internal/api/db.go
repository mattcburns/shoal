// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/primitives"
)

type dbBackupRequest struct {
	DestDir string `json:"dest_dir"`
}

func (s *Server) WithDBBackup(pair *sqlite.Pair) *Server {
	s.dbPair = pair
	return s
}

func (s *Server) handleDBBackup(w http.ResponseWriter, r *http.Request) {
	if s.dbPair == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"code":  "unavailable",
			"error": "sqlite stores are not configured",
		})
		return
	}
	var req dbBackupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"code":  "validation_error",
			"error": "invalid JSON body",
		})
		return
	}
	dest := strings.TrimSpace(req.DestDir)
	if dest == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"code":  "validation_error",
			"error": "dest_dir is required",
		})
		return
	}
	got, err := s.dbPair.Backup(r.Context(), dest)
	if err != nil {
		if errors.Is(err, sqlite.ErrBackupValidation) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"code":  "validation_error",
				"error": err.Error(),
			})
			return
		}
		writeUpstreamError(w, s.log, "db backup", err)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

func (s *Server) mcpDBBackup(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		DestDir string `json:"dest_dir"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	if s.dbPair == nil {
		return nil, fmt.Errorf("%w: sqlite stores are not configured", primitives.ErrValidation)
	}
	dest := strings.TrimSpace(args.DestDir)
	if dest == "" {
		return nil, fmt.Errorf("%w: dest_dir is required", primitives.ErrValidation)
	}
	return s.dbPair.Backup(ctx, dest)
}
