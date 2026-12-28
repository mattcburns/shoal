// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/auth"
)

func (s *Server) registerAuthRoutes() {
	s.mux.HandleFunc("GET /v1/auth/whoami", s.handleAuthWhoami)

	s.mux.HandleFunc("GET /v1/auth/keys", s.handleAuthKeyList)
	s.mux.HandleFunc("POST /v1/auth/keys", s.handleAuthKeyCreate)
	s.mux.HandleFunc("GET /v1/auth/keys/{id}", s.handleAuthKeyGet)
	s.mux.HandleFunc("PUT /v1/auth/keys/{id}", s.handleAuthKeyUpdate)
	s.mux.HandleFunc("DELETE /v1/auth/keys/{id}", s.handleAuthKeyDelete)
	s.mux.HandleFunc("POST /v1/auth/keys/{id}/revoke", s.handleAuthKeyRevoke)

	s.mux.HandleFunc("GET /v1/auth/roles", s.handleAuthRoleList)
	s.mux.HandleFunc("POST /v1/auth/roles", s.handleAuthRoleCreate)
	s.mux.HandleFunc("GET /v1/auth/roles/{id}", s.handleAuthRoleGet)
	s.mux.HandleFunc("PUT /v1/auth/roles/{id}", s.handleAuthRolePut)
	s.mux.HandleFunc("DELETE /v1/auth/roles/{id}", s.handleAuthRoleDelete)

	s.mux.HandleFunc("GET /v1/auth/oidc-mappings", s.handleAuthOIDCList)
	s.mux.HandleFunc("POST /v1/auth/oidc-mappings", s.handleAuthOIDCCreate)
	s.mux.HandleFunc("GET /v1/auth/oidc-mappings/{id}", s.handleAuthOIDCGet)
	s.mux.HandleFunc("PUT /v1/auth/oidc-mappings/{id}", s.handleAuthOIDCPut)
	s.mux.HandleFunc("DELETE /v1/auth/oidc-mappings/{id}", s.handleAuthOIDCDelete)
}

func (s *Server) requireAuthStore(w http.ResponseWriter) *auth.Store {
	if s.authStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "auth store is not enabled on this server",
			"code":  "unavailable",
		})
		return nil
	}
	return s.authStore
}

func writeAuthErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "not_found"})
	case errors.Is(err, auth.ErrBuiltinReadOnly):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "code": "policy_blocked"})
	case errors.Is(err, auth.ErrValidation):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
	}
}

func (s *Server) handleAuthWhoami(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized", "code": "unauthorized"})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleAuthKeyList(w http.ResponseWriter, _ *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": st.ListKeys()})
}

func (s *Server) handleAuthKeyCreate(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	var in auth.CreateKeyInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		in.CreatedBy = p.ID
	}
	res, err := st.CreateKey(r.Context(), in)
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleAuthKeyGet(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	v, err := st.GetKey(r.PathValue("id"))
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleAuthKeyUpdate(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	var in auth.UpdateKeyInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	v, err := st.UpdateKey(r.Context(), r.PathValue("id"), in)
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleAuthKeyRevoke(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	v, err := st.RevokeKey(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleAuthKeyDelete(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	id := r.PathValue("id")
	if err := st.DeleteKey(r.Context(), id); err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "key_id": id})
}

func (s *Server) handleAuthRoleList(w http.ResponseWriter, _ *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"roles": st.ListRoles()})
}

func (s *Server) handleAuthRoleCreate(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	var role auth.Role
	if err := json.NewDecoder(r.Body).Decode(&role); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	saved, err := st.PutRole(r.Context(), role)
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleAuthRoleGet(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	role, err := st.GetRole(r.PathValue("id"))
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, role)
}

func (s *Server) handleAuthRolePut(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	pathID := strings.TrimSpace(r.PathValue("id"))
	var role auth.Role
	if err := json.NewDecoder(r.Body).Decode(&role); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	if role.ID == "" {
		role.ID = pathID
	} else if !strings.EqualFold(role.ID, pathID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "role id in body does not match URL path id", "code": "validation_error"})
		return
	}
	saved, err := st.PutRole(r.Context(), role)
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleAuthRoleDelete(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	id := r.PathValue("id")
	if err := st.DeleteRole(r.Context(), id); err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleAuthOIDCList(w http.ResponseWriter, _ *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mappings": st.ListOIDCMappings()})
}

func (s *Server) handleAuthOIDCCreate(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	var m auth.OIDCMapping
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	saved, err := st.PutOIDCMapping(r.Context(), m)
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleAuthOIDCGet(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	m, err := st.GetOIDCMapping(r.PathValue("id"))
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) handleAuthOIDCPut(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	pathID := strings.TrimSpace(r.PathValue("id"))
	var m auth.OIDCMapping
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	if m.ID == "" {
		m.ID = pathID
	} else if !strings.EqualFold(m.ID, pathID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "mapping id in body does not match URL path id", "code": "validation_error"})
		return
	}
	saved, err := st.PutOIDCMapping(r.Context(), m)
	if err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleAuthOIDCDelete(w http.ResponseWriter, r *http.Request) {
	st := s.requireAuthStore(w)
	if st == nil {
		return
	}
	id := r.PathValue("id")
	if err := st.DeleteOIDCMapping(r.Context(), id); err != nil {
		writeAuthErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
