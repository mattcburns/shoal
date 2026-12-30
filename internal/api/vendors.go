// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

const maxVendorProfileBytes = 1 << 20

func (s *Server) WithVendors(reg *profiles.Registry) *Server {
	s.vendorProfiles = reg
	return s
}

func (s *Server) registerVendorRoutes() {
	s.mux.HandleFunc("GET /v1/agent/vendors/schema", s.handleVendorSchema)
	s.mux.HandleFunc("GET /v1/agent/vendors", s.handleVendorList)
	s.mux.HandleFunc("POST /v1/agent/vendors", s.handleVendorCreate)
	s.mux.HandleFunc("POST /v1/agent/vendors/validate", s.handleVendorValidate)
	s.mux.HandleFunc("POST /v1/agent/vendors/match", s.handleVendorMatch)
	s.mux.HandleFunc("GET /v1/agent/vendors/{id}", s.handleVendorGet)
	s.mux.HandleFunc("PUT /v1/agent/vendors/{id}", s.handleVendorPut)
	s.mux.HandleFunc("DELETE /v1/agent/vendors/{id}", s.handleVendorDelete)
}

func (s *Server) requireVendorRegistry(w http.ResponseWriter) *profiles.Registry {
	if s.vendorProfiles == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "vendor profiles registry is not enabled on this server")
		return nil
	}
	return s.vendorProfiles
}

func (s *Server) handleVendorSchema(w http.ResponseWriter, _ *http.Request) {
	reg := s.requireVendorRegistry(w)
	if reg == nil {
		return
	}
	w.Header().Set("Content-Type", "application/schema+json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(reg.Schema()))
}

func (s *Server) handleVendorList(w http.ResponseWriter, r *http.Request) {
	reg := s.requireVendorRegistry(w)
	if reg == nil {
		return
	}
	layer := r.URL.Query().Get("layer")
	items, err := reg.List(layer)
	if err != nil {
		writeVendorErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"vendors": items,
	})
}

func (s *Server) handleVendorGet(w http.ResponseWriter, r *http.Request) {
	reg := s.requireVendorRegistry(w)
	if reg == nil {
		return
	}
	rec, err := reg.Get(r.PathValue("id"))
	if err != nil {
		writeVendorErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func decodeVendorProfileBody(r *http.Request) (profiles.Profile, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxVendorProfileBytes+1))
	if err != nil {
		return profiles.Profile{}, err
	}
	if len(raw) > maxVendorProfileBytes {
		return profiles.Profile{}, profiles.ErrValidation
	}
	return profiles.ParseStrict(raw)
}

func (s *Server) handleVendorCreate(w http.ResponseWriter, r *http.Request) {
	reg := s.requireVendorRegistry(w)
	if reg == nil {
		return
	}
	p, err := decodeVendorProfileBody(r)
	if err != nil {
		writeVendorErr(w, err)
		return
	}
	rec, err := reg.Save(p)
	if err != nil {
		writeVendorErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleVendorPut(w http.ResponseWriter, r *http.Request) {
	reg := s.requireVendorRegistry(w)
	if reg == nil {
		return
	}
	pathID := strings.TrimSpace(r.PathValue("id"))
	p, err := decodeVendorProfileBody(r)
	if err != nil {
		writeVendorErr(w, err)
		return
	}
	if p.ID == "" {
		p.ID = pathID
	} else if p.ID != pathID {
		writeError(w, http.StatusBadRequest, "validation_error", "profile id in body does not match URL path id")
		return
	}
	rec, err := reg.Save(p)
	if err != nil {
		writeVendorErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleVendorDelete(w http.ResponseWriter, r *http.Request) {
	reg := s.requireVendorRegistry(w)
	if reg == nil {
		return
	}
	res, err := reg.Delete(r.PathValue("id"))
	if err != nil {
		writeVendorErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleVendorValidate(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxVendorProfileBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "errors": []string{err.Error()}})
		return
	}
	if len(raw) > maxVendorProfileBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "errors": []string{"payload exceeds 1 MiB limit"}})
		return
	}
	p, err := profiles.ParseStrict(raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "errors": []string{err.Error()}})
		return
	}
	if errs := profiles.Validate(p); len(errs) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "errors": errs})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true, "errors": []string{}})
}

func (s *Server) handleVendorMatch(w http.ResponseWriter, r *http.Request) {
	reg := s.requireVendorRegistry(w)
	if reg == nil {
		return
	}
	var fp profiles.Fingerprint
	if err := json.NewDecoder(io.LimitReader(r.Body, maxVendorProfileBytes)).Decode(&fp); err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", "invalid json: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, reg.Match(fp))
}

func writeVendorErr(w http.ResponseWriter, err error) {
	writeAPIError(w, nil, nil, err)
}
