// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/doctor"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/trustbundle"
)

func (s *Server) doctorOptions(categories []string, probeBMCs bool) doctor.Options {
	var tb *trustbundle.Store
	if s.primitives != nil {
		tb = s.primitives.TrustBundles()
	}
	return doctor.Options{
		Mode:           "server",
		Version:        s.version,
		Config:         s.cfg,
		Categories:     categories,
		ProbeBMCs:      probeBMCs,
		DBPair:         s.dbPair,
		Directory:      s.directory,
		Kernel:         s.primitives,
		AuthActive:     s.authActive(),
		TrustBundles:   tb,
		VendorProfiles: s.vendorProfiles,
		ScriptStore:    s.scriptStore,
	}
}

func (s *Server) handleAdminDoctor(w http.ResponseWriter, r *http.Request) {
	probeBMCs := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("probe_bmcs")), "true") ||
		strings.TrimSpace(r.URL.Query().Get("probe_bmcs")) == "1"
	if probeBMCs {
		if p, ok := auth.PrincipalFromContext(r.Context()); ok && !p.HasPermission(auth.PermObservePoll) {
			writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
				Code:  "forbidden",
				Error: "forbidden: missing permission " + auth.PermObservePoll,
			})
			return
		}
	}
	categories := parseCSVQuery(r.URL.Query().Get("category"))
	rep := doctor.Run(r.Context(), s.doctorOptions(categories, probeBMCs))
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) mcpDoctorCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Categories []string `json:"categories"`
		ProbeBMCs  bool     `json:"probe_bmcs"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	if args.ProbeBMCs {
		if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermObservePoll) {
			return nil, fmt.Errorf("%w: missing permission %s", primitives.ErrPolicyBlocked, auth.PermObservePoll)
		}
	}
	return doctor.Run(ctx, s.doctorOptions(args.Categories, args.ProbeBMCs)), nil
}
