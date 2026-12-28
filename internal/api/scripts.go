// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/primitives/script"
)

func (s *Server) WithScripts(st *script.Store, r *script.Runner) *Server {
	s.scriptStore = st
	s.scriptRunner = r
	return s
}

func (s *Server) registerScriptRoutes() {
	s.mux.HandleFunc("GET /v1/agent/scripts/schema", s.handleScriptSchema)
	s.mux.HandleFunc("GET /v1/agent/scripts", s.handleScriptList)
	s.mux.HandleFunc("POST /v1/agent/scripts", s.handleScriptSave)
	s.mux.HandleFunc("POST /v1/agent/scripts/validate", s.handleScriptValidate)
	s.mux.HandleFunc("GET /v1/agent/scripts/{id}", s.handleScriptGet)
	s.mux.HandleFunc("DELETE /v1/agent/scripts/{id}", s.handleScriptDelete)
	s.mux.HandleFunc("POST /v1/agent/scripts/{id}/run", s.handleScriptRun)
}

func (s *Server) requireScriptStore(w http.ResponseWriter) *script.Store {
	if s.scriptStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "script store is not enabled on this server",
			"code":  "unavailable",
		})
		return nil
	}
	return s.scriptStore
}

func (s *Server) handleScriptSchema(w http.ResponseWriter, _ *http.Request) {
	st := s.requireScriptStore(w)
	if st == nil {
		return
	}
	w.Header().Set("Content-Type", "application/schema+json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(st.Schema()))
}

func (s *Server) handleScriptList(w http.ResponseWriter, r *http.Request) {
	st := s.requireScriptStore(w)
	if st == nil {
		return
	}
	if matchJob := strings.TrimSpace(r.URL.Query().Get("match_job")); matchJob != "" {
		k := s.requireKernel(w)
		if k == nil {
			return
		}
		j, err := k.GetJob(matchJob)
		if err != nil {
			writePrimitiveErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"job_id":           j.ID,
			"fingerprint_tags": j.FingerprintTags,
			"scripts":          st.Match(j.FingerprintTags, j.Intent, 10),
		})
		return
	}
	tag := r.URL.Query().Get("tag")
	writeJSON(w, http.StatusOK, map[string]any{
		"scripts": st.List(tag),
	})
}

func (s *Server) handleScriptGet(w http.ResponseWriter, r *http.Request) {
	st := s.requireScriptStore(w)
	if st == nil {
		return
	}
	pkg, err := st.Get(r.PathValue("id"))
	if err != nil {
		writeScriptErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pkg)
}

func (s *Server) handleScriptValidate(w http.ResponseWriter, r *http.Request) {
	var pkg script.Package
	if err := json.NewDecoder(r.Body).Decode(&pkg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "errors": []string{"invalid json: " + err.Error()}})
		return
	}
	errs := script.Validate(pkg)
	if len(errs) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "errors": errs})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true, "errors": []string{}})
}

func (s *Server) handleScriptSave(w http.ResponseWriter, r *http.Request) {
	st := s.requireScriptStore(w)
	if st == nil {
		return
	}
	var pkg script.Package
	if err := json.NewDecoder(r.Body).Decode(&pkg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	saved, err := st.Save(pkg)
	if err != nil {
		writeScriptErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleScriptDelete(w http.ResponseWriter, r *http.Request) {
	st := s.requireScriptStore(w)
	if st == nil {
		return
	}
	id := r.PathValue("id")
	if err := st.Delete(id); err != nil {
		writeScriptErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) handleScriptRun(w http.ResponseWriter, r *http.Request) {
	if s.scriptRunner == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "script runner is not enabled on this server",
			"code":  "unavailable",
		})
		return
	}
	var req script.RunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	req.ScriptID = r.PathValue("id")
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	res, err := s.scriptRunner.Run(r.Context(), req)
	if err != nil {
		if res.JobID != "" {
			writeJSON(w, http.StatusBadGateway, res)
			return
		}
		writeScriptErr(w, err)
		return
	}
	if req.Async && !req.DryRun {
		writeJSON(w, http.StatusAccepted, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeScriptErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, script.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "not_found"})
	case errors.Is(err, script.ErrBuiltinReadOnly):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "code": "policy_blocked"})
	case errors.Is(err, script.ErrValidation):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
	default:
		writePrimitiveErr(w, err)
	}
}
