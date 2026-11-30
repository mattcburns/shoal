// SPDX-License-Identifier: AGPL-3.0-or-later

// Package api implements net/http ServeMux handlers for the Shoal HTTP API.
package api

import (
	"crypto/ecdsa"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/pprof"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/state"
	"github.com/mattcburns/shoal/internal/discover"
	"github.com/mattcburns/shoal/internal/federation"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/bundle"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

// maxListLimit bounds the ?limit= query param on list endpoints (device jobs,
// events, sensors, firmware) so a caller cannot force an unbounded scan.
const maxListLimit = 200

// Server is the HTTP API surface (health + primitives + discover + observe).
type Server struct {
	cfg          config.Config
	log          *slog.Logger
	mux          *http.ServeMux
	discover     *discover.Service
	observe      *observe.Service
	power        DevicePower
	creds        DeviceCredentials
	poll         DevicePoll
	directory    directory.Store
	primitives   *primitives.Kernel
	scriptStore  *script.Store
	scriptRunner *script.Runner
	bundleStore  *bundle.Store
	onDrain      func()
	stateDB      *state.DB
	capPub       *ecdsa.PublicKey
	capBroken    bool
}

// WithDrainHook registers a callback invoked when POST /v1/admin/drain is called.
func (s *Server) WithDrainHook(fn func()) *Server {
	s.onDrain = fn
	return s
}

// WithPprof mounts Go net/http/pprof endpoints under /debug/pprof/ behind API auth.
func (s *Server) WithPprof() *Server {
	s.mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	s.mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	s.mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	s.mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	s.mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	return s
}

// New constructs a Server with routes registered.
func New(cfg config.Config, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{
		cfg: cfg,
		log: log,
		mux: http.NewServeMux(),
	}
	if len(cfg.HubCapabilityPub) > 0 {
		pub, err := federation.ParsePublicPEM(cfg.HubCapabilityPub)
		if err != nil {
			s.capBroken = true
			log.Error("hub capability public key rejected")
		} else {
			s.capPub = pub
		}
	}
	s.routes()
	return s
}

// Handler returns the root handler (metrics + optional API auth wrappers).
func (s *Server) Handler() http.Handler {
	return s.withAPIAuth(withHTTPMetrics(s.mux))
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	s.mux.HandleFunc("POST /v1/discover/ingest", s.handleDiscoverIngest)
	s.mux.HandleFunc("POST /v1/discover/confirm", s.handleDiscoverConfirm)
	s.mux.HandleFunc("GET /v1/devices", s.handleListDevices)
	s.mux.HandleFunc("POST /v1/devices", s.handleCreateDevice)
	s.mux.HandleFunc("PATCH /v1/devices/{id}/state", s.handlePatchDeviceState)
	s.mux.HandleFunc("GET /v1/devices/{id}/status", s.handleDeviceStatus)
	s.mux.HandleFunc("GET /v1/devices/{id}/events", s.handleDeviceEvents)
	s.mux.HandleFunc("GET /v1/devices/{id}/jobs", s.handleDeviceJobs)
	s.mux.HandleFunc("GET /v1/devices/{id}/sensors", s.handleDeviceSensors)
	s.mux.HandleFunc("GET /v1/devices/{id}/firmware", s.handleDeviceFirmware)
	s.mux.HandleFunc("POST /v1/devices/{id}/power", s.handleDevicePower)
	s.mux.HandleFunc("POST /v1/devices/{id}/poll", s.handleDevicePoll)
	s.mux.HandleFunc("GET /v1/devices/{id}/credentials", s.handleDeviceCredentialsGet)
	s.mux.HandleFunc("PUT /v1/devices/{id}/credentials", s.handleDeviceCredentialsPut)
	s.mux.HandleFunc("POST /v1/admin/drain", s.handleAdminDrain)
	s.mux.HandleFunc("GET /v1/admin/backup", s.handleAdminBackup)
	s.mux.HandleFunc("GET /v1/internal/events/tail", s.handleInternalEventsTail)
	s.mux.HandleFunc("POST /v1/internal/events/ack", s.handleInternalEventsAck)
	s.registerPrimitiveRoutes()
	s.registerScriptRoutes()
	s.registerBundleRoutes()
	if !s.cfg.MCPDisabled {
		s.mux.HandleFunc("POST /mcp", s.handleMCP)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
	})
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	if s.primitives != nil && s.primitives.IsDraining() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":      "draining",
			"active_jobs": s.primitives.ActiveJobCount(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"store":  "local",
	})
}

func (s *Server) handleAdminDrain(w http.ResponseWriter, _ *http.Request) {
	active := 0
	if s.primitives != nil {
		s.primitives.SetDraining(true)
		active = s.primitives.ActiveJobCount()
	}
	if s.onDrain != nil {
		s.onDrain()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "draining",
		"active_jobs": active,
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
