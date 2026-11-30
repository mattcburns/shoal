// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/federation"
)

var (
	errCapabilityUnauth    = errors.New("capability")
	errCapabilityForbidden = errors.New("capability forbidden")
)

// withAPIAuth requires Authorization: Bearer <token> for /v1/* and /mcp when APIToken is set.
// /healthz, /readyz, and /metrics stay open for probes and scrapers. /iso/ stays open for BMCs.
// X-Shoal-Capability is ignored unless a hub public key is configured. A missing
// header still accepts the local bearer. A bad capability fails even when the bearer is valid.
func (s *Server) withAPIAuth(next http.Handler) http.Handler {
	token := strings.TrimSpace(s.cfg.APIToken)
	if token == "" && s.capPub == nil && !s.capBroken {
		return next
	}
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requiresAPIAuth(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if token != "" {
			got := bearerToken(r.Header.Get("Authorization"))
			if subtle.ConstantTimeCompare([]byte(got), want) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"error": "unauthorized",
				})
				return
			}
		}
		if err := s.authorizeCapability(r); err != nil {
			code := http.StatusForbidden
			msg := "forbidden"
			if errors.Is(err, errCapabilityUnauth) {
				code = http.StatusUnauthorized
				msg = "unauthorized"
			}
			writeJSON(w, code, map[string]any{"error": msg})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authorizeCapability(r *http.Request) error {
	header := strings.TrimSpace(r.Header.Get("X-Shoal-Capability"))
	if header == "" {
		return nil
	}
	if s.capPub == nil {
		if s.capBroken {
			return errCapabilityUnauth
		}
		return nil
	}
	if len(header) > 8192 {
		return errCapabilityUnauth
	}
	cap, err := federation.VerifyCapability(s.capPub, header, time.Now())
	if err != nil {
		return errCapabilityUnauth
	}
	if s.cfg.SiteID != "" && cap.Audience != s.cfg.SiteID {
		return errCapabilityForbidden
	}
	deviceID, jobID := resourceIDs(r.URL.Path)
	if deviceID != "" && cap.DeviceID != deviceID {
		return errCapabilityForbidden
	}
	if jobID != "" && cap.JobID != jobID {
		return errCapabilityForbidden
	}
	if cap.DeviceID != "" && s.directory != nil {
		dev, err := s.directory.GetDevice(r.Context(), cap.DeviceID)
		if err != nil {
			if !errors.Is(err, directory.ErrNotFound) {
				return errCapabilityForbidden
			}
		} else if dev.TenantID != "" && dev.TenantID != cap.TenantID {
			return errCapabilityForbidden
		}
	}
	return nil
}

func resourceIDs(path string) (deviceID, jobID string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 3 && parts[0] == "v1" && parts[1] == "devices" && parts[2] != "" {
		deviceID = parts[2]
	}
	if len(parts) >= 4 && parts[0] == "v1" && parts[1] == "agent" && parts[2] == "jobs" && parts[3] != "" {
		jobID = parts[3]
	}
	return deviceID, jobID
}

func requiresAPIAuth(path string) bool {
	return strings.HasPrefix(path, "/v1/") || path == "/mcp" || strings.HasPrefix(path, "/mcp/")
}

func bearerToken(h string) string {
	const p = "Bearer "
	if len(h) < len(p) || !strings.EqualFold(h[:len(p)], p) {
		// Also accept exact "bearer " mixed case via TrimPrefix after lower — use prefix check.
		if len(h) >= 7 && strings.EqualFold(h[:7], "bearer ") {
			return strings.TrimSpace(h[7:])
		}
		return ""
	}
	return strings.TrimSpace(h[len(p):])
}
