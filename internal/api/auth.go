// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
)

type auditStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *auditStatusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (s *Server) withAPIAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if isPublicRoute(p) {
			next.ServeHTTP(w, r)
			return
		}
		if p == "/metrics" && (s.cfg.MetricsPublic || !s.authActive()) {
			next.ServeHTTP(w, r)
			return
		}
		if !requiresAPIAuth(p) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(p, "/debug/pprof/") && !s.authActive() && !isLoopbackHost(sourceIP(r)) {
			s.recordAudit(r.Context(), auth.Principal{ID: "anonymous:local", Type: "none"}, sourceIP(r), "http", auth.PermDebugRead, p, "", "", audit.DecisionDeny, http.StatusForbidden, "pprof restricted to loopback when auth is disabled")
			writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
				Code:  "forbidden",
				Error: "forbidden: pprof restricted to loopback when auth is disabled",
			})
			return
		}

		token := bearerToken(r.Header.Get("Authorization"))
		principal, err := s.authenticator.Authenticate(r.Context(), token)
		if err != nil {
			s.recordAudit(r.Context(), auth.Principal{ID: "unauthenticated", Type: "none"}, sourceIP(r), "http", r.Method+" "+p, p, "", "", audit.DecisionDeny, http.StatusUnauthorized, err.Error())
			writeErrorEnvelope(w, r, http.StatusUnauthorized, ErrorEnvelope{
				Code:  "unauthorized",
				Error: "unauthorized",
			})
			return
		}

		ctx := auth.WithPrincipal(r.Context(), principal)
		reqPerm := requiredPermission(r.Method, p)
		if reqPerm != "" && !principal.HasPermission(reqPerm) {
			s.recordAudit(ctx, principal, sourceIP(r), "http", reqPerm, p, extractDeviceID(p), extractJobID(p), audit.DecisionDeny, http.StatusForbidden, "missing permission "+reqPerm)
			writeErrorEnvelope(w, r, http.StatusForbidden, ErrorEnvelope{
				Code:  "forbidden",
				Error: "forbidden: missing permission " + reqPerm,
			})
			return
		}

		aw := &auditStatusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(aw, r.WithContext(ctx))

		if shouldAuditHTTP(r.Method, p, aw.status) {
			decision := audit.DecisionAllow
			if aw.status == http.StatusUnauthorized || aw.status == http.StatusForbidden {
				decision = audit.DecisionDeny
			}
			action := reqPerm
			if action == "" {
				action = r.Method + " " + p
			}
			s.recordAudit(ctx, principal, sourceIP(r), "http", action, p, extractDeviceID(p), extractJobID(p), decision, aw.status, "")
		}
	})
}

func (s *Server) authActive() bool {
	return s.authenticator != nil && s.authenticator.AuthActive()
}

func isPublicRoute(path string) bool {
	if path == "/healthz" || path == "/readyz" {
		return true
	}
	return strings.HasPrefix(path, "/iso/") ||
		strings.HasPrefix(path, "/v1/boot/") ||
		strings.HasPrefix(path, "/v1/guest/")
}

func requiresAPIAuth(path string) bool {
	return strings.HasPrefix(path, "/v1/") ||
		path == "/mcp" ||
		path == "/metrics" ||
		strings.HasPrefix(path, "/debug/pprof/")
}

func shouldAuditHTTP(method, path string, status int) bool {
	if path == "/mcp" {
		return status == http.StatusUnauthorized || status == http.StatusForbidden
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return true
	}
	if strings.HasPrefix(path, "/v1/auth/") && path != "/v1/auth/whoami" {
		return true
	}
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func requiredPermission(method, path string) string {
	switch {
	case path == "/metrics":
		return auth.PermMetricsRead
	case strings.HasPrefix(path, "/debug/pprof/"):
		return auth.PermDebugRead
	case path == "/v1/auth/whoami":
		return ""
	case strings.HasPrefix(path, "/v1/auth/"):
		if method == http.MethodGet {
			return auth.PermAuthRead
		}
		return auth.PermAuthManage
	case strings.HasPrefix(path, "/v1/audit"):
		return auth.PermAuditRead
	case path == "/v1/security/signing-key":
		return auth.PermDeviceRead
	case strings.HasPrefix(path, "/v1/security/rotations"):
		if method == http.MethodGet {
			return ""
		}
		return auth.PermDeviceAuthWrite
	case strings.HasPrefix(path, "/v1/attest/policies"):
		if method == http.MethodGet {
			return auth.PermSecurityAttestRead
		}
		return auth.PermSecurityTrustWrite
	case strings.HasPrefix(path, "/v1/attest/receipts"):
		return auth.PermSecurityAttestRead
	case strings.HasPrefix(path, "/v1/sanitization/certificates"):
		return auth.PermSecuritySanitizeRead
	case strings.HasPrefix(path, "/v1/agent/trust-bundles"):
		if method == http.MethodGet || strings.HasSuffix(path, "/verify") {
			return auth.PermSecurityAttestRead
		}
		return auth.PermSecurityTrustWrite
	case strings.HasSuffix(path, "/redfish/cert/csr") || strings.HasSuffix(path, "/redfish/cert/install"):
		return auth.PermDeviceAuthWrite
	case strings.HasSuffix(path, "/guest/sanitize") || strings.HasSuffix(path, "/redfish/sanitize"):
		return auth.PermSecuritySanitize
	case strings.HasSuffix(path, "/attest/tpm") || strings.HasSuffix(path, "/cc/probe") || strings.HasSuffix(path, "/cc/attest") || strings.HasSuffix(path, "/verify/confidential-compute"):
		return auth.PermSecurityAttest
	case path == "/v1/admin/doctor":
		return auth.PermObserveRead
	case path == "/v1/admin/drain" || path == "/v1/admin/db/backup":
		return auth.PermAdminDrain
	case path == "/v1/guide" || path == "/v1/openapi.json" || strings.HasPrefix(path, "/v1/primitives"):
		return auth.PermDeviceRead
	case path == "/mcp":
		return ""
	case strings.HasPrefix(path, "/v1/discover/"):
		return auth.PermDiscoverWrite
	case strings.HasPrefix(path, "/v1/events/"):
		return auth.PermEventRead
	case strings.HasPrefix(path, "/v1/agent/vendors"):
		if method == http.MethodGet || strings.HasSuffix(path, "/validate") || strings.HasSuffix(path, "/match") {
			return auth.PermVendorRead
		}
		return auth.PermVendorWrite
	case strings.HasPrefix(path, "/v1/agent/bundles"):
		if method == http.MethodGet {
			return auth.PermBundleRead
		}
		return auth.PermBundleWrite
	case strings.HasPrefix(path, "/v1/agent/scripts"):
		if method == http.MethodGet || strings.HasSuffix(path, "/validate") {
			return auth.PermScriptRead
		}
		if strings.HasSuffix(path, "/run") {
			return auth.PermScriptRun
		}
		return auth.PermScriptWrite
	case strings.HasPrefix(path, "/v1/agent/guidance"):
		if method == http.MethodGet {
			return auth.PermGuidanceRead
		}
		if strings.HasSuffix(path, "/feedback") {
			return auth.PermGuidanceFeedback
		}
		return auth.PermGuidanceWrite
	case strings.HasPrefix(path, "/v1/agent/blobs"):
		if method == http.MethodGet {
			return auth.PermJobRead
		}
		return auth.PermJobManage
	case path == "/v1/agent/jobs":
		if method == http.MethodGet {
			return auth.PermJobRead
		}
		return auth.PermJobStart
	case strings.HasPrefix(path, "/v1/agent/jobs/"):
		if method == http.MethodGet {
			return auth.PermJobRead
		}
		return auth.PermJobManage
	case path == "/v1/devices":
		if method == http.MethodGet {
			return auth.PermDeviceRead
		}
		return auth.PermDeviceWrite
	case strings.HasPrefix(path, "/v1/devices/"):
		switch {
		case strings.HasSuffix(path, "/credentials"):
			if method == http.MethodGet {
				return auth.PermDeviceAuthRead
			}
			return auth.PermDeviceAuthWrite
		case strings.HasSuffix(path, "/power"):
			return auth.PermDevicePower
		case strings.HasSuffix(path, "/poll"):
			return auth.PermObservePoll
		case strings.HasSuffix(path, "/state"):
			return auth.PermDeviceWrite
		case strings.HasSuffix(path, "/status"), strings.HasSuffix(path, "/events"),
			strings.HasSuffix(path, "/jobs"), strings.HasSuffix(path, "/sensors"), strings.HasSuffix(path, "/firmware"),
			strings.HasSuffix(path, "/bios"), strings.HasSuffix(path, "/storage"), strings.HasSuffix(path, "/network"), strings.HasSuffix(path, "/bmc"):
			return auth.PermObserveRead
		case method == http.MethodDelete:
			return auth.PermDeviceDelete
		default:
			return auth.PermDeviceRead
		}
	default:
		return ""
	}
}

func (s *Server) recordAudit(ctx context.Context, p auth.Principal, srcIP, surface, action, resource, deviceID, jobID, decision string, status int, reason string) {
	if s.auditStore == nil {
		return
	}
	traceID := ""
	if jobID != "" && s.primitives != nil {
		if j, err := s.primitives.GetJob(jobID); err == nil {
			traceID = j.TraceID
			if deviceID == "" {
				deviceID = j.DeviceID
			}
		}
	}
	_, _ = s.auditStore.Append(ctx, audit.Record{
		TS:            time.Now().UTC(),
		PrincipalID:   p.ID,
		PrincipalType: p.Type,
		Roles:         p.Roles,
		SourceIP:      srcIP,
		Surface:       surface,
		Action:        action,
		Resource:      resource,
		DeviceID:      deviceID,
		JobID:         jobID,
		TraceID:       traceID,
		Decision:      decision,
		StatusCode:    status,
		Reason:        reason,
	})
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(strings.TrimSpace(host), "localhost") {
		return true
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	return ip != nil && ip.IsLoopback()
}

func (s *Server) authorizeDeviceAccess(ctx context.Context, w http.ResponseWriter, deviceID string) bool {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return true
	}
	var labels map[string]string
	if s.directory != nil && deviceID != "" {
		if dev, err := s.directory.GetDevice(ctx, deviceID); err == nil {
			labels = dev.Labels
		}
	}
	if p.MatchesDevice(labels) {
		return true
	}
	s.recordAudit(ctx, p, "", "http", "device.scope_check", "/v1/devices/"+deviceID, deviceID, "", audit.DecisionDeny, http.StatusForbidden, "device outside principal scope")
	writeError(w, http.StatusForbidden, "forbidden", "forbidden: device outside principal scope")
	return false
}

func extractDeviceID(path string) string {
	if after, ok := strings.CutPrefix(path, "/v1/devices/"); ok {
		id, _, _ := strings.Cut(after, "/")
		return id
	}
	return ""
}

func extractJobID(path string) string {
	if after, ok := strings.CutPrefix(path, "/v1/agent/jobs/"); ok {
		id, _, _ := strings.Cut(after, "/")
		return id
	}
	return ""
}

func sourceIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func bearerToken(h string) string {
	const p = "Bearer "
	if len(h) < len(p) || !strings.EqualFold(h[:len(p)], p) {
		if len(h) >= 7 && strings.EqualFold(h[:7], "bearer ") {
			return strings.TrimSpace(h[7:])
		}
		return ""
	}
	return strings.TrimSpace(h[len(p):])
}
