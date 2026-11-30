// SPDX-License-Identifier: AGPL-3.0-or-later

// Package relay is the outbound site sidecar.
// It enrolls with the hub, holds a short-lived client certificate, and
// splices hub proxy streams to the local shoal serve over loopback HTTP.
// It does not open state.db and must not import internal/common/state.
package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/mattcburns/shoal/internal/federation"
)

const versionFallback = "0.8.0"

// Config is the relay process configuration.
// CertDir, when set, is a private cache for the client certificate.
// It must not be the site data directory.
type Config struct {
	HubURL            string
	BootstrapToken    string
	CACertPEM         []byte
	SiteID            string
	RegionID          string
	TenantID          string
	Tenants           []string
	APIURL            string
	APIToken          string
	CertDir           string
	Version           string
	HeartbeatInterval time.Duration
	PollInterval      time.Duration
	Backoff           func(attempt int) time.Duration
	Logger            *slog.Logger
}

// Relay dials one hub and serves until the context is canceled.
type Relay struct {
	hubURL      string
	bootstrap   string
	caPEM       []byte
	roots       *x509.CertPool
	siteID      string
	regionID    string
	tenantID    string
	tenants     []string
	apiBase     string
	apiScheme   string
	apiHost     string
	apiToken    string
	certDir     string
	version     string
	heartbeat   time.Duration
	pollEvery   time.Duration
	backoff     func(int) time.Duration
	log         *slog.Logger
	siteClient  *http.Client
	proxyClient *http.Client

	mu         sync.Mutex
	cursor     uint64
	waiters    []ackWait
	registered chan uint64
	cert       *tls.Certificate
	leaf       *x509.Certificate
	invHash    [32]byte
	haveHash   bool

	writeMu sync.Mutex
	control net.Conn

	acked        atomic.Uint64
	connects     atomic.Uint64
	proxyStreams atomic.Uint64
	latest       atomic.Uint64
}

type ackWait struct {
	want uint64
	ch   chan struct{}
}

type tailPage struct {
	Events    []federation.Event `json:"events"`
	LatestSeq uint64             `json:"latest_seq"`
	HasMore   bool               `json:"has_more"`
}

type readyBody struct {
	Status     string `json:"status"`
	ActiveJobs int    `json:"active_jobs"`
}

type enrollResponse struct {
	ClientCertPEM string    `json:"client_cert_pem"`
	ClientKeyPEM  string    `json:"client_key_pem"`
	CAPEM         string    `json:"ca_pem"`
	ExpiresAt     time.Time `json:"expires_at"`
	SiteID        string    `json:"site_id"`
}

// New validates configuration. It does not dial.
func New(cfg Config) (*Relay, error) {
	if strings.TrimSpace(cfg.HubURL) == "" {
		return nil, errors.New("relay: hub url is required")
	}
	if strings.TrimSpace(cfg.BootstrapToken) == "" {
		return nil, errors.New("relay: bootstrap token is required")
	}
	if !federation.ValidSiteID(strings.TrimSpace(cfg.SiteID)) {
		return nil, errors.New("relay: invalid site_id")
	}
	if len(bytes.TrimSpace(cfg.CACertPEM)) == 0 {
		return nil, errors.New("relay: hub CA PEM is required")
	}
	api, err := url.Parse(strings.TrimSpace(cfg.APIURL))
	if err != nil || api.Host == "" || (api.Scheme != "http" && api.Scheme != "https") {
		return nil, errors.New("relay: api url must be http or https")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cfg.CACertPEM) {
		return nil, errors.New("relay: hub CA PEM was rejected")
	}
	hb := cfg.HeartbeatInterval
	if hb <= 0 {
		hb = 5 * time.Second
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = time.Second
	}
	back := cfg.Backoff
	if back == nil {
		back = func(attempt int) time.Duration {
			return federation.Backoff(attempt, federation.Jitter())
		}
	}
	version := cfg.Version
	if version == "" {
		version = versionFallback
	}
	tenantID := strings.TrimSpace(cfg.TenantID)
	var tenants []string
	for _, t := range cfg.Tenants {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		tenants = append(tenants, t)
	}
	if tenantID == "" && len(tenants) > 0 {
		tenantID = tenants[0]
	}
	if tenantID == "" {
		tenantID = federation.TenantDefault
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Relay{
		hubURL:    strings.TrimRight(strings.TrimSpace(cfg.HubURL), "/"),
		bootstrap: cfg.BootstrapToken,
		caPEM:     append([]byte(nil), cfg.CACertPEM...),
		roots:     pool,
		siteID:    strings.TrimSpace(cfg.SiteID),
		regionID:  strings.TrimSpace(cfg.RegionID),
		tenantID:  tenantID,
		tenants:   tenants,
		apiBase:   strings.TrimRight(api.String(), "/"),
		apiScheme: api.Scheme,
		apiHost:   api.Host,
		apiToken:  cfg.APIToken,
		certDir:   strings.TrimSpace(cfg.CertDir),
		version:   version,
		heartbeat: hb,
		pollEvery: poll,
		backoff:   back,
		log:       log,
		siteClient: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		proxyClient: &http.Client{
			Transport: &http.Transport{DisableCompression: true},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Acked is the last sequence the hub confirmed.
func (r *Relay) Acked() uint64 { return r.acked.Load() }

// Connects is how many tunnels have finished register.
func (r *Relay) Connects() uint64 { return r.connects.Load() }

// ProxyStreams is how many proxied HTTP streams this process has accepted.
func (r *Relay) ProxyStreams() uint64 { return r.proxyStreams.Load() }

// Run redials with backoff until ctx is canceled.
func (r *Relay) Run(ctx context.Context) error {
	attempt := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := r.once(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			r.log.Warn("relay session ended", "err", err.Error())
		}
		wait := r.backoff(attempt)
		attempt++
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (r *Relay) once(ctx context.Context) error {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cert, err := r.ensureCert(sctx)
	if err != nil {
		return err
	}
	nc, err := r.dial(sctx, cert)
	if err != nil {
		return err
	}
	sess, err := yamux.Client(nc, federation.YamuxConfig())
	if err != nil {
		return err
	}
	defer sess.Close()
	control, err := sess.Open()
	if err != nil {
		return err
	}
	defer control.Close()

	reg := make(chan uint64, 1)
	r.mu.Lock()
	r.registered = reg
	r.mu.Unlock()
	r.writeMu.Lock()
	r.control = control
	r.writeMu.Unlock()

	go r.acceptLoop(sctx, sess)
	errCh := make(chan error, 3)
	go func() { errCh <- r.readLoop(sctx, control, reg) }()
	if err := r.writeRegister(); err != nil {
		return err
	}
	select {
	case <-sctx.Done():
		return sctx.Err()
	case err := <-errCh:
		return err
	case <-reg:
	}
	r.connects.Add(1)
	go func() { errCh <- r.heartbeatLoop(sctx) }()
	go func() { errCh <- r.pollLoop(sctx) }()
	select {
	case <-sctx.Done():
		return sctx.Err()
	case err := <-errCh:
		return err
	}
}

func (r *Relay) dial(ctx context.Context, cert tls.Certificate) (net.Conn, error) {
	u, err := tunnelURL(r.hubURL)
	if err != nil {
		return nil, err
	}
	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      r.roots,
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"http/1.1"},
	}
	ws, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{
		Subprotocols: []string{federation.Subprotocol},
		HTTPClient: &http.Client{
			Transport: federation.TLSTransport(tlsCfg),
		},
	})
	if err != nil {
		return nil, err
	}
	return websocket.NetConn(ctx, ws, websocket.MessageBinary), nil
}

func tunnelURL(hub string) (string, error) {
	u, err := url.Parse(hub)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", fmt.Errorf("relay: hub url scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/hub/tunnel"
	u.RawQuery = ""
	return u.String(), nil
}

func (r *Relay) ensureCert(ctx context.Context) (tls.Certificate, error) {
	if r.cert != nil && r.leaf != nil && !federation.ShouldRenew(time.Now(), r.leaf.NotBefore, r.leaf.NotAfter) {
		return *r.cert, nil
	}
	if r.certDir != "" {
		if cert, leaf, err := loadCertPair(r.certDir); err == nil && !federation.ShouldRenew(time.Now(), leaf.NotBefore, leaf.NotAfter) {
			r.cert = &cert
			r.leaf = leaf
			return cert, nil
		}
	}
	return r.enroll(ctx)
}

func (r *Relay) enroll(ctx context.Context) (tls.Certificate, error) {
	enrollBody := map[string]any{
		"bootstrap_token": r.bootstrap,
		"site_id":         r.siteID,
		"region_id":       r.regionID,
		"tenant_id":       r.tenantID,
		"shoal_version":   r.version,
	}
	if len(r.tenants) > 0 {
		enrollBody["tenant_ids"] = r.tenants
	}
	body, err := json.Marshal(enrollBody)
	if err != nil {
		return tls.Certificate{}, err
	}
	ectx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ectx, http.MethodPost, r.hubURL+"/v1/hub/enroll", bytes.NewReader(body))
	if err != nil {
		return tls.Certificate{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: federation.TLSTransport(&tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    r.roots,
			NextProtos: []string{"http/1.1"},
		}),
	}
	resp, err := client.Do(req)
	if err != nil {
		return tls.Certificate{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return tls.Certificate{}, err
	}
	if resp.StatusCode != http.StatusCreated {
		return tls.Certificate{}, fmt.Errorf("relay: enroll status %d", resp.StatusCode)
	}
	var out enrollResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return tls.Certificate{}, err
	}
	pair, err := tls.X509KeyPair([]byte(out.ClientCertPEM), []byte(out.ClientKeyPEM))
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return tls.Certificate{}, err
	}
	r.cert = &pair
	r.leaf = leaf
	if r.certDir != "" {
		_ = saveCertPair(r.certDir, []byte(out.ClientCertPEM), []byte(out.ClientKeyPEM))
	}
	return pair, nil
}

func loadCertPair(dir string) (tls.Certificate, *x509.Certificate, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, "client.pem"))
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, "client.key"))
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return pair, leaf, nil
}

func saveCertPair(dir string, certPEM, keyPEM []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "client.key"), keyPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "client.pem"), certPEM, 0o644)
}

func (r *Relay) writeRegister() error {
	return r.writeFrame(federation.Frame{
		Type:         federation.FrameRegister,
		SiteID:       r.siteID,
		RegionID:     r.regionID,
		TenantID:     r.tenantID,
		ShoalVersion: r.version,
		LatestSeq:    r.latest.Load(),
	})
}

func (r *Relay) writeFrame(v any) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if r.control == nil {
		return errors.New("relay: no control stream")
	}
	return federation.WriteFrame(r.control, v)
}

func (r *Relay) readLoop(ctx context.Context, control net.Conn, reg chan uint64) error {
	br := bufio.NewReaderSize(control, 64*1024)
	sent := false
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		frame, err := federation.ReadFrame(br)
		if err != nil {
			return err
		}
		switch frame.Type {
		case federation.FrameRegisterAck:
			r.noteAck(frame.AckedSeq)
			if !sent {
				sent = true
				select {
				case reg <- frame.AckedSeq:
				default:
				}
			}
		case federation.FrameAck:
			r.noteAck(frame.AckedSeq)
		case federation.FrameBundle:
			f := frame
			go r.importBundle(f)
		default:
		}
	}
}

func (r *Relay) noteAck(seq uint64) {
	var advanced bool
	var cur uint64
	var ready []chan struct{}
	r.mu.Lock()
	if seq > r.cursor {
		r.cursor = seq
		advanced = true
	}
	cur = r.cursor
	keep := r.waiters[:0]
	for _, w := range r.waiters {
		if cur >= w.want {
			ready = append(ready, w.ch)
			continue
		}
		keep = append(keep, w)
	}
	r.waiters = keep
	r.mu.Unlock()
	r.acked.Store(cur)
	for _, ch := range ready {
		close(ch)
	}
	if advanced {
		actx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = r.siteAck(actx, cur)
		cancel()
	}
}

func (r *Relay) waitAck(ctx context.Context, want uint64) error {
	r.mu.Lock()
	if r.cursor >= want {
		r.mu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	r.waiters = append(r.waiters, ackWait{want: want, ch: ch})
	r.mu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Relay) heartbeatLoop(ctx context.Context) error {
	t := time.NewTicker(r.heartbeat)
	defer t.Stop()
	if err := r.beat(ctx); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			if err := r.beat(ctx); err != nil {
				return err
			}
		}
	}
}

func (r *Relay) beat(ctx context.Context) error {
	draining, jobs, err := r.ready(ctx)
	if err != nil {
		r.log.Warn("readyz", "err", err.Error())
		return nil
	}
	return r.writeFrame(federation.HeartbeatFrame(draining, jobs, r.latest.Load()))
}

func (r *Relay) pollLoop(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := r.syncOnce(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		timer := time.NewTimer(r.pollEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (r *Relay) syncOnce(ctx context.Context) (int, error) {
	r.mu.Lock()
	after := r.cursor
	r.mu.Unlock()
	page, err := r.tail(ctx, after)
	if err != nil {
		return 0, err
	}
	if page.LatestSeq > r.latest.Load() {
		r.latest.Store(page.LatestSeq)
	}
	devs, changed, err := r.inventory(ctx)
	if err != nil {
		return 0, err
	}
	if len(page.Events) == 0 && !changed {
		return 0, nil
	}
	if err := r.writeFrame(federation.Frame{
		Type:      federation.FrameEvents,
		LatestSeq: page.LatestSeq,
		Events:    page.Events,
		Devices:   devs,
	}); err != nil {
		return 0, err
	}
	if len(page.Events) == 0 {
		return 0, nil
	}
	ack := page.Events[len(page.Events)-1].Seq
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := r.waitAck(wctx, ack); err != nil {
		return 0, err
	}
	return len(page.Events), nil
}

func (r *Relay) tail(ctx context.Context, after uint64) (tailPage, error) {
	var page tailPage
	path := fmt.Sprintf("/v1/internal/events/tail?after_seq=%d&limit=200", after)
	resp, err := r.siteDo(ctx, http.MethodGet, path, nil)
	if err != nil {
		return page, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return page, fmt.Errorf("relay: tail status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, federation.MaxFrame)).Decode(&page); err != nil {
		return page, err
	}
	return page, nil
}

func (r *Relay) inventory(ctx context.Context) ([]federation.Device, bool, error) {
	resp, err := r.siteDo(ctx, http.MethodGet, "/v1/devices", nil)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("relay: devices status %d", resp.StatusCode)
	}
	var body struct {
		Devices []federation.Device `json:"devices"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, federation.MaxFrame)).Decode(&body); err != nil {
		return nil, false, err
	}
	for i := range body.Devices {
		body.Devices[i].SiteID = r.siteID
		if strings.TrimSpace(body.Devices[i].TenantID) == "" {
			body.Devices[i].TenantID = r.tenantID
		}
		body.Devices[i].RegionID = r.regionID
	}
	raw, err := json.Marshal(body.Devices)
	if err != nil {
		return nil, false, err
	}
	sum := sha256.Sum256(raw)
	changed := !r.haveHash || sum != r.invHash
	r.invHash = sum
	r.haveHash = true
	return body.Devices, changed, nil
}

func (r *Relay) importBundle(f federation.Frame) {
	if strings.TrimSpace(f.URL) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	body, err := json.Marshal(map[string]string{
		"url":       f.URL,
		"sha256":    f.SHA256,
		"signature": f.Signature,
		"id":        f.ID,
		"version":   f.Version,
	})
	if err != nil {
		return
	}
	resp, err := r.siteDo(ctx, http.MethodPost, "/v1/agent/bundles/import", body)
	if err != nil {
		r.log.Warn("bundle import", "id", f.ID, "err", err.Error())
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		r.log.Warn("bundle import", "id", f.ID, "status", resp.StatusCode)
	}
}

func (r *Relay) siteAck(ctx context.Context, seq uint64) error {
	body, err := json.Marshal(map[string]any{"name": "hub", "acked_seq": seq})
	if err != nil {
		return err
	}
	resp, err := r.siteDo(ctx, http.MethodPost, "/v1/internal/events/ack", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("relay: ack status %d", resp.StatusCode)
	}
	return nil
}

func (r *Relay) ready(ctx context.Context) (bool, int, error) {
	resp, err := r.siteDo(ctx, http.MethodGet, "/readyz", nil)
	if err != nil {
		return false, 0, err
	}
	defer resp.Body.Close()
	var body readyBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil {
		return false, 0, err
	}
	return body.Status == "draining", body.ActiveJobs, nil
}

func (r *Relay) siteDo(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.apiBase+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+r.apiToken)
	}
	return r.siteClient.Do(req)
}

func (r *Relay) acceptLoop(ctx context.Context, sess *yamux.Session) {
	for {
		stream, err := sess.Accept()
		if err != nil {
			return
		}
		r.proxyStreams.Add(1)
		go r.handleProxy(ctx, stream)
	}
}

func (r *Relay) handleProxy(ctx context.Context, stream net.Conn) {
	defer stream.Close()
	br := bufio.NewReader(stream)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	defer req.Body.Close()
	path := req.URL.Path
	if path == "/iso" || strings.HasPrefix(path, "/iso/") {
		_ = federation.WriteStatus(stream, http.StatusNotFound)
		return
	}
	req.RequestURI = ""
	req.URL.Scheme = r.apiScheme
	req.URL.Host = r.apiHost
	req.Host = r.apiHost
	if r.apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+r.apiToken)
	} else {
		req.Header.Del("Authorization")
	}
	resp, err := r.proxyClient.Do(req.WithContext(ctx))
	if err != nil {
		_ = federation.WriteStatus(stream, http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	_ = resp.Write(stream)
}
