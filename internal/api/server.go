// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/pprof"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/discover"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/bundle"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

const maxListLimit = 200

type Server struct {
	cfg            config.Config
	log            *slog.Logger
	mux            *http.ServeMux
	discover       *discover.Service
	observe        *observe.Service
	power          DevicePower
	creds          DeviceCredentials
	poll           DevicePoll
	directory      directory.Store
	primitives     *primitives.Kernel
	scriptStore    *script.Store
	scriptRunner   *script.Runner
	bundleStore    *bundle.Store
	vendorProfiles *profiles.Registry
	authStore      *auth.Store
	authenticator  *auth.Authenticator
	auditStore     audit.Store
	onDrain        func()
	version        string
	dbPair         *sqlite.Pair
}

func (s *Server) WithAuth(st *auth.Store, a *auth.Authenticator) *Server {
	s.authStore = st
	if a != nil {
		s.authenticator = a
	}
	return s
}

func (s *Server) WithAudit(st audit.Store) *Server {
	s.auditStore = st
	return s
}

func (s *Server) WithVersion(v string) *Server {
	s.version = v
	return s
}

func (s *Server) WithDrainHook(fn func()) *Server {
	s.onDrain = fn
	return s
}

func (s *Server) WithPprof() *Server {
	s.mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	s.mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	s.mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	s.mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	s.mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	return s
}

func New(cfg config.Config, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{
		cfg: cfg,
		log: log,
		mux: http.NewServeMux(),
		authenticator: auth.NewAuthenticator(auth.Config{
			StaticAPIToken: cfg.APIToken,
			AuthRequired:   cfg.AuthRequired,
		}),
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.withAPIAuth(withHTTPMetrics(s.mux))
}

func (s *Server) mcpEnabled() bool {
	return !s.cfg.MCPDisabled && s.primitives != nil
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	s.mux.HandleFunc("GET /v1/guide", s.handleGuide)
	s.mux.HandleFunc("GET /v1/openapi.json", s.handleOpenAPI)
	s.mux.HandleFunc("POST /mcp", s.handleMCP)
	s.mux.HandleFunc("POST /v1/discover/ingest", s.handleDiscoverIngest)
	s.mux.HandleFunc("GET /v1/devices", s.handleListDevices)
	s.mux.HandleFunc("POST /v1/devices", s.handleCreateDevice)
	s.mux.HandleFunc("GET /v1/devices/{id}", s.handleGetDevice)
	s.mux.HandleFunc("DELETE /v1/devices/{id}", s.handleDeleteDevice)
	s.mux.HandleFunc("PATCH /v1/devices/{id}/state", s.handlePatchDeviceState)
	s.mux.HandleFunc("GET /v1/devices/{id}/status", s.handleDeviceStatus)
	s.mux.HandleFunc("GET /v1/devices/{id}/events", s.handleDeviceEvents)
	s.mux.HandleFunc("GET /v1/devices/{id}/jobs", s.handleDeviceJobs)
	s.mux.HandleFunc("GET /v1/devices/{id}/sensors", s.handleDeviceSensors)
	s.mux.HandleFunc("GET /v1/devices/{id}/firmware", s.handleDeviceFirmware)
	s.mux.HandleFunc("GET /v1/devices/{id}/bios", s.handleDeviceInventory("bios"))
	s.mux.HandleFunc("GET /v1/devices/{id}/storage", s.handleDeviceInventory("storage"))
	s.mux.HandleFunc("GET /v1/devices/{id}/network", s.handleDeviceInventory("network"))
	s.mux.HandleFunc("GET /v1/devices/{id}/bmc", s.handleDeviceInventory("bmc"))
	s.mux.HandleFunc("POST /v1/devices/{id}/power", s.handleDevicePower)
	s.mux.HandleFunc("POST /v1/devices/{id}/poll", s.handleDevicePoll)
	s.mux.HandleFunc("GET /v1/devices/{id}/credentials", s.handleDeviceCredentialsGet)
	s.mux.HandleFunc("PUT /v1/devices/{id}/credentials", s.handleDeviceCredentialsPut)
	s.mux.HandleFunc("GET /v1/admin/doctor", s.handleAdminDoctor)
	s.mux.HandleFunc("POST /v1/admin/drain", s.handleAdminDrain)
	s.mux.HandleFunc("POST /v1/admin/db/backup", s.handleDBBackup)
	s.registerPrimitiveRoutes()
	s.registerScriptRoutes()
	s.registerBundleRoutes()
	s.registerVendorRoutes()
	s.registerAuthRoutes()
	s.registerAuditRoutes()
	s.registerGuestRoutes()
	s.registerBootRoutes()
	s.registerSecurityRoutes()
	s.registerRotationRoutes()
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
