// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/mattcburns/shoal/internal/federation"
)

const hubVersionFallback = "0.8.0"

// Config is the hub process configuration. Tests inject Store.
// The CLI requires a Postgres DSN and opens it before New.
type Config struct {
	Store          Store
	APIToken       string
	BootstrapToken string
	DataDir        string
	CertTTL        time.Duration
	Version        string
	ServerNames    []string
	Logger         *slog.Logger
	OIDC           *federation.OIDCVerifier
	OIDCIssuer     string
	OIDCAudience   string
}

// Hub is the regional control plane: enrollment, tunnel manager, read model,
// and the /v1 and /mcp router.
type Hub struct {
	cfg     Config
	ca      *federation.CA
	tlsCfg  *tls.Config
	mux     *http.ServeMux
	log     *slog.Logger
	ttl     time.Duration
	version string
	cap     *federation.CapabilityKey
	oidc    *federation.OIDCVerifier

	mu         sync.Mutex
	sessions   map[string]*liveSession
	nextGen    uint64
	proxyOpens atomic.Uint64

	rollMu     sync.Mutex
	rollouts   map[string]*rolloutRec
	scriptCall ScriptCall
}

type liveSession struct {
	gen     uint64
	sess    *yamux.Session
	control net.Conn
	writeMu sync.Mutex
}

type ctxKey int

const principalKey ctxKey = 1

// New builds a hub. Store is required. The CA is ephemeral when DataDir is empty.
func New(cfg Config) (*Hub, error) {
	if cfg.Store == nil {
		return nil, errors.New("hub: store is required")
	}
	ca, err := federation.LoadOrCreate(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	capKey, err := federation.LoadOrCreateCapability(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	srvCert, err := ca.ServerCertificate(cfg.ServerNames)
	if err != nil {
		return nil, err
	}
	ttl := cfg.CertTTL
	if ttl <= 0 {
		ttl = federation.DefaultCertTTL
	}
	version := cfg.Version
	if version == "" {
		version = hubVersionFallback
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	var oidc *federation.OIDCVerifier
	if cfg.OIDC != nil {
		oidc = cfg.OIDC
	} else if strings.TrimSpace(cfg.OIDCIssuer) != "" {
		oidc = &federation.OIDCVerifier{
			Issuer:   strings.TrimSpace(cfg.OIDCIssuer),
			Audience: strings.TrimSpace(cfg.OIDCAudience),
		}
	}
	h := &Hub{
		cfg:      cfg,
		ca:       ca,
		cap:      capKey,
		oidc:     oidc,
		log:      log,
		ttl:      ttl,
		version:  version,
		sessions: map[string]*liveSession{},
		rollouts: map[string]*rolloutRec{},
		tlsCfg: &tls.Config{
			Certificates: []tls.Certificate{srvCert},
			ClientCAs:    ca.Pool(),
			ClientAuth:   tls.VerifyClientCertIfGiven,
			MinVersion:   tls.VersionTLS12,
			NextProtos:   []string{"http/1.1"},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.handleHealth)
	mux.HandleFunc("GET /readyz", h.handleHealth)
	mux.HandleFunc("POST /v1/hub/enroll", h.handleEnroll)
	mux.HandleFunc("GET /v1/hub/tunnel", h.handleTunnel)
	mux.HandleFunc("POST /v1/hub/catalog", h.handleCatalogPut)
	mux.HandleFunc("GET /v1/hub/catalog", h.handleCatalogList)
	mux.HandleFunc("POST /v1/hub/rollouts", h.handleRolloutCreate)
	mux.HandleFunc("GET /v1/hub/rollouts/{id}", h.handleRolloutGet)
	mux.HandleFunc("GET /v1/devices", h.handleListDevices)
	mux.HandleFunc("GET /v1/agent/jobs", h.handleListJobs)
	mux.HandleFunc("POST /mcp", h.handleMCP)
	mux.HandleFunc("GET /mcp", methodNotAllowed)
	mux.HandleFunc("/iso", h.handleISO)
	mux.HandleFunc("/iso/", h.handleISO)
	mux.HandleFunc("/", h.handleProxy)
	h.mux = mux
	return h, nil
}

// Handler is the hub HTTP handler. Enroll and the tunnel do not use the API token.
func (h *Hub) Handler() http.Handler { return h.auth(h.mux) }

// TLSConfig is the listener config: hub server cert, optional client certs.
func (h *Hub) TLSConfig() *tls.Config { return h.tlsCfg.Clone() }

// CACertPEM is the authority the relay must trust.
func (h *Hub) CACertPEM() []byte { return h.ca.CertPEM() }

// CapabilityPublicPEM is the hub signing key sites configure as
// SHOAL_HUB_CAPABILITY_PUB. An empty data directory keeps the key in memory.
func (h *Hub) CapabilityPublicPEM() []byte {
	if h.cap == nil {
		return nil
	}
	return h.cap.PublicPEM()
}

// ProxyOpens is how many yamux proxy streams this process has opened.
func (h *Hub) ProxyOpens() uint64 { return h.proxyOpens.Load() }

// ListenAndServe serves HTTPS with the hub certificate until ctx is canceled.
func (h *Hub) ListenAndServe(ctx context.Context, addr string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ln, err := tls.Listen("tcp", addr, h.TLSConfig())
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           h.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
		return nil
	}
}

// DropSite closes the live tunnel so the relay reconnects and tails after acked_seq.
func (h *Hub) DropSite(siteID string) {
	h.mu.Lock()
	cur := h.sessions[siteID]
	h.mu.Unlock()
	if cur != nil && cur.sess != nil {
		_ = cur.sess.Close()
	}
}

func (h *Hub) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hubAuthRequired(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		p, code := h.authenticate(r)
		if code != 0 {
			writeJSON(w, code, map[string]any{"error": "unauthorized"})
			return
		}
		ctx := context.WithValue(r.Context(), principalKey, p)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (h *Hub) authenticate(r *http.Request) (federation.Principal, int) {
	raw := bearer(r.Header.Get("Authorization"))
	api := strings.TrimSpace(h.cfg.APIToken)
	if api != "" && raw != "" && federation.TokenEqual(raw, api) {
		return federation.Principal{Subject: "api-token", Admin: true}, 0
	}
	if h.oidc != nil && raw != "" {
		p, err := h.oidc.Principal(r.Context(), raw)
		if err != nil {
			return federation.Principal{}, http.StatusUnauthorized
		}
		if p.Subject == "" {
			p.Subject = "oidc"
		}
		return p, 0
	}
	if api == "" && h.oidc == nil {
		return federation.Principal{Subject: "anonymous", Admin: true}, 0
	}
	return federation.Principal{}, http.StatusUnauthorized
}

func principalFrom(ctx context.Context) federation.Principal {
	p, ok := ctx.Value(principalKey).(federation.Principal)
	if !ok {
		return federation.Principal{Admin: true}
	}
	return p
}

func hubAuthRequired(path string) bool {
	switch path {
	case "/healthz", "/readyz", "/v1/hub/enroll", "/v1/hub/tunnel":
		return false
	}
	if path == "/iso" || strings.HasPrefix(path, "/iso/") {
		return false
	}
	return true
}

func (h *Hub) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (h *Hub) handleISO(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

func methodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", "POST")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

type enrollRequest struct {
	BootstrapToken string   `json:"bootstrap_token"`
	SiteID         string   `json:"site_id"`
	RegionID       string   `json:"region_id"`
	TenantID       string   `json:"tenant_id"`
	TenantIDs      []string `json:"tenant_ids"`
	ShoalVersion   string   `json:"shoal_version"`
}

func (h *Hub) handleEnroll(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "enrollment requires TLS"})
		return
	}
	var req enrollRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
		return
	}
	req.SiteID = strings.TrimSpace(req.SiteID)
	req.RegionID = strings.TrimSpace(req.RegionID)
	if !federation.ValidSiteID(req.SiteID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid site_id"})
		return
	}
	if !h.enrollAuthorized(r, req) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	tenants := req.TenantIDs
	if len(tenants) == 0 {
		t := strings.TrimSpace(req.TenantID)
		if t == "" {
			t = federation.TenantDefault
		}
		tenants = []string{t}
	}
	certPEM, keyPEM, exp, err := h.ca.IssueClientTenants(req.SiteID, req.RegionID, tenants, h.ttl)
	if err != nil {
		h.log.Error("enroll issue", "site_id", req.SiteID, "err", err.Error())
		if strings.Contains(err.Error(), "invalid tenant") || strings.Contains(err.Error(), "too many tenants") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid tenant_ids"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "enrollment failed"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_cert_pem": string(certPEM),
		"client_key_pem":  string(keyPEM),
		"ca_pem":          string(h.ca.CertPEM()),
		"expires_at":      exp.UTC(),
		"site_id":         req.SiteID,
	})
}

func (h *Hub) enrollAuthorized(r *http.Request, req enrollRequest) bool {
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		id, ok := federation.SiteIDFromCert(r.TLS.PeerCertificates[0])
		return ok && id == req.SiteID
	}
	want := strings.TrimSpace(h.cfg.BootstrapToken)
	if want == "" {
		return false
	}
	return federation.TokenEqual(req.BootstrapToken, want)
}

func (h *Hub) handleTunnel(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		http.Error(w, "client certificate required", http.StatusUnauthorized)
		return
	}
	siteID, ok := federation.SiteIDFromCert(r.TLS.PeerCertificates[0])
	if !ok {
		http.Error(w, "client certificate is missing a site SAN", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{federation.Subprotocol},
		InsecureSkipVerify: true,
	})
	if err != nil {
		h.log.Warn("tunnel accept", "site_id", siteID, "err", err.Error())
		return
	}
	ctx := r.Context()
	nc := websocket.NetConn(ctx, conn, websocket.MessageBinary)
	sess, err := yamux.Server(nc, federation.YamuxConfig())
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "yamux")
		return
	}
	defer sess.Close()
	control, err := sess.Accept()
	if err != nil {
		return
	}
	defer control.Close()
	h.serveControl(ctx, r.TLS.PeerCertificates[0], sess, control)
}

func (h *Hub) serveControl(ctx context.Context, cert *x509.Certificate, sess *yamux.Session, control net.Conn) {
	certSite, ok := federation.SiteIDFromCert(cert)
	if !ok {
		return
	}
	br := bufio.NewReaderSize(control, 64*1024)
	_ = control.SetReadDeadline(time.Now().Add(15 * time.Second))
	frame, err := federation.ReadFrame(br)
	_ = control.SetReadDeadline(time.Time{})
	if err != nil {
		h.log.Warn("tunnel register", "site_id", certSite, "err", err.Error())
		return
	}
	region, tenants, ok := registerRegion(cert, frame)
	if !ok {
		h.log.Warn("tunnel register rejected", "site_id", certSite)
		return
	}
	connected := true
	if err := Apply(ctx, h.cfg.Store, Update{
		SiteID:         certSite,
		RegionID:       region,
		Version:        frame.ShoalVersion,
		Connected:      &connected,
		LatestSeq:      frame.LatestSeq,
		AllowedTenants: tenants,
		SetTenants:     true,
	}); err != nil {
		h.log.Warn("register project", "site_id", certSite, "err", err.Error())
		return
	}
	site, _, err := h.cfg.Store.GetSite(ctx, certSite)
	if err != nil {
		return
	}
	gen := h.attach(certSite, sess, control)
	defer h.detach(certSite, gen)
	if err := h.writeSite(certSite, federation.AckFrame(federation.FrameRegisterAck, site.AckedSeq)); err != nil {
		return
	}
	for {
		frame, err := federation.ReadFrame(br)
		if err != nil {
			return
		}
		if err := h.onFrame(ctx, certSite, region, frame); err != nil {
			h.log.Warn("control frame", "site_id", certSite, "err", err.Error())
			return
		}
	}
}

func (h *Hub) onFrame(ctx context.Context, siteID, region string, frame federation.Frame) error {
	switch frame.Type {
	case federation.FrameHeartbeat:
		jobs := frame.ActiveJobs
		draining := frame.Draining
		return Apply(ctx, h.cfg.Store, Update{
			SiteID:     siteID,
			RegionID:   region,
			Draining:   &draining,
			ActiveJobs: &jobs,
			LatestSeq:  frame.LatestSeq,
		})
	case federation.FrameEvents:
		if err := Apply(ctx, h.cfg.Store, Update{
			SiteID:    siteID,
			RegionID:  region,
			LatestSeq: frame.LatestSeq,
			Events:    frame.Events,
			Devices:   frame.Devices,
		}); err != nil {
			return err
		}
		if len(frame.Events) == 0 {
			return nil
		}
		seq := frame.Events[len(frame.Events)-1].Seq
		if err := h.cfg.Store.AckSite(ctx, siteID, seq); err != nil {
			return err
		}
		site, _, err := h.cfg.Store.GetSite(ctx, siteID)
		if err != nil {
			return err
		}
		return h.writeSite(siteID, federation.AckFrame(federation.FrameAck, site.AckedSeq))
	case federation.FrameBundle:
		return nil
	default:
		return nil
	}
}

func (h *Hub) attach(siteID string, sess *yamux.Session, control net.Conn) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextGen++
	gen := h.nextGen
	if old := h.sessions[siteID]; old != nil && old.sess != nil {
		_ = old.sess.Close()
	}
	h.sessions[siteID] = &liveSession{gen: gen, sess: sess, control: control}
	return gen
}

func (h *Hub) writeSite(siteID string, v any) error {
	h.mu.Lock()
	cur := h.sessions[siteID]
	h.mu.Unlock()
	if cur == nil || cur.control == nil {
		return errSiteDown
	}
	cur.writeMu.Lock()
	defer cur.writeMu.Unlock()
	return federation.WriteFrame(cur.control, v)
}

func (h *Hub) detach(siteID string, gen uint64) {
	h.mu.Lock()
	cur := h.sessions[siteID]
	if cur != nil && cur.gen == gen {
		delete(h.sessions, siteID)
	}
	h.mu.Unlock()
	if cur != nil && cur.gen == gen {
		_ = h.cfg.Store.SetConnected(context.Background(), siteID, false)
	}
}

func (h *Hub) openStream(siteID string) (net.Conn, error) {
	h.mu.Lock()
	cur := h.sessions[siteID]
	h.mu.Unlock()
	if cur == nil || cur.sess == nil {
		return nil, errSiteDown
	}
	st, err := cur.sess.Open()
	if err != nil {
		return nil, errSiteDown
	}
	h.proxyOpens.Add(1)
	return st, nil
}

func registerRegion(cert *x509.Certificate, frame federation.Frame) (string, []string, bool) {
	siteID, ok := federation.SiteIDFromCert(cert)
	if !ok || frame.Type != federation.FrameRegister || frame.SiteID != siteID {
		return "", nil, false
	}
	if cert.Subject.CommonName != "" && cert.Subject.CommonName != siteID {
		return "", nil, false
	}
	tenants := append([]string{}, cert.Subject.Organization...)
	if len(tenants) == 0 {
		tenants = []string{federation.TenantDefault}
	}
	for _, t := range tenants {
		if !federation.ValidSiteID(t) {
			return "", nil, false
		}
	}
	if frame.TenantID != "" && !tenantAllowed(tenants, frame.TenantID) {
		return "", nil, false
	}
	region := strings.TrimSpace(frame.RegionID)
	if len(cert.Subject.OrganizationalUnit) > 0 {
		ou := cert.Subject.OrganizationalUnit[0]
		if region == "" {
			region = ou
		} else if region != ou {
			return "", nil, false
		}
	}
	return region, tenants, true
}

var errSiteDown = errors.New("site unavailable")

func bearer(h string) string {
	const p = "bearer "
	if len(h) < len(p) || !strings.EqualFold(h[:len(p)], p) {
		return ""
	}
	return strings.TrimSpace(h[len(p):])
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func readBody(w http.ResponseWriter, r *http.Request, n int64) ([]byte, error) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, n))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body too large", "code": "validation_error"})
		return nil, err
	}
	return b, nil
}
