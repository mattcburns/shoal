// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/state"
)

// WithState attaches the process state database used for backup and cursors.
func (s *Server) WithState(db *state.DB) *Server {
	s.stateDB = db
	return s
}

func (s *Server) requireState(w http.ResponseWriter) *state.DB {
	if s.stateDB == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "state database is not open",
			"code":  "unavailable",
		})
		return nil
	}
	return s.stateDB
}

// handleAdminBackup writes a consistent snapshot to a temp file, then streams
// that file. The read transaction is not held across the client.
func (s *Server) handleAdminBackup(w http.ResponseWriter, r *http.Request) {
	db := s.requireState(w)
	if db == nil {
		return
	}
	f, err := os.CreateTemp("", "shoal-state-backup-*.db")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	tmp := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	defer os.Remove(tmp)
	if err := db.Backup(tmp); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	rf, err := os.Open(tmp)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	defer rf.Close()
	st, err := rf.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="state.db"`)
	http.ServeContent(w, r, "state.db", st.ModTime(), rf)
}

func (s *Server) handleInternalEventsTail(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	q := r.URL.Query()
	afterSeq, _ := strconv.ParseUint(q.Get("after_seq"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	res, err := k.Events().Since(r.Context(), eventlog.SinceFilter{
		AfterSeq: afterSeq,
		Limit:    limit,
	})
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleInternalEventsAck(w http.ResponseWriter, r *http.Request) {
	db := s.requireState(w)
	if db == nil {
		return
	}
	var body struct {
		Name     string `json:"name"`
		AckedSeq uint64 `json:"acked_seq"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON", "code": "validation_error"})
		return
	}
	if err := db.AckCursor(body.Name, body.AckedSeq); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
		return
	}
	minSeq, ok := db.MinCursor()
	writeJSON(w, http.StatusOK, map[string]any{
		"name":       body.Name,
		"acked_seq":  body.AckedSeq,
		"min_cursor": minSeq,
		"has_cursor": ok,
	})
}
