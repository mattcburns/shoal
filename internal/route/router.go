// SPDX-License-Identifier: AGPL-3.0-or-later

// Package route is a thin front in front of regional hubs.
// It does not keep a database and it does not run consensus.
// Reads of the inventory fan out. A call that names a device or a job
// goes only to the hub whose inventory owns that id.
package route

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
)

// Upstream is one regional hub.
type Upstream struct {
	Region string
	URL    string
}

// Config is the router process configuration.
type Config struct {
	Upstreams []Upstream
	Token     string
	Logger    *slog.Logger
	Client    *http.Client
}

// Router fans out reads and forwards writes.
type Router struct {
	up     []Upstream
	token  string
	log    *slog.Logger
	client *http.Client
}

// New validates upstreams. Each URL must be http or https.
func New(cfg Config) (*Router, error) {
	if len(cfg.Upstreams) == 0 {
		return nil, errors.New("route: at least one upstream is required")
	}
	var up []Upstream
	seen := map[string]struct{}{}
	for _, u := range cfg.Upstreams {
		region := strings.TrimSpace(u.Region)
		raw := strings.TrimRight(strings.TrimSpace(u.URL), "/")
		if region == "" || raw == "" {
			return nil, errors.New("route: upstream region and url are required")
		}
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return nil, errors.New("route: upstream url must be http or https")
		}
		if _, ok := seen[region]; ok {
			return nil, errors.New("route: duplicate region")
		}
		seen[region] = struct{}{}
		up = append(up, Upstream{Region: region, URL: raw})
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Router{up: up, token: strings.TrimSpace(cfg.Token), log: log, client: client}, nil
}

// Handler is the plain HTTP front.
func (rt *Router) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/iso", notFound)
	mux.HandleFunc("/iso/", notFound)
	mux.HandleFunc("/", rt.handle)
	return rt.auth(mux)
}

// ListenAndServe serves plain HTTP until ctx is canceled.
func (rt *Router) ListenAndServe(ctx context.Context, addr string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           rt.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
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

func (rt *Router) auth(next http.Handler) http.Handler {
	if rt.token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		if !federation.TokenEqual(bearer(r.Header.Get("Authorization")), rt.token) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (rt *Router) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/iso" || strings.HasPrefix(r.URL.Path, "/iso/") {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, federation.MaxHTTPBody))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body too large", "code": "validation_error"})
		return
	}
	deviceID, jobID := idsFrom(r, body)
	if fanoutRead(r, deviceID, jobID) {
		rt.merge(w, r, body)
		return
	}
	if deviceID == "" && jobID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device_id or job_id required", "code": "validation_error"})
		return
	}
	up, code, msg := rt.owner(r.Context(), deviceID, jobID, r.Header.Get("Authorization"))
	if code != 0 {
		writeJSON(w, code, map[string]any{"error": msg, "code": codeName(code)})
		return
	}
	rt.forward(w, r, body, up)
}

func fanoutRead(r *http.Request, deviceID, jobID string) bool {
	if deviceID != "" || jobID != "" {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return r.URL.Path == "/v1/devices" || r.URL.Path == "/v1/agent/jobs"
}

func (rt *Router) merge(w http.ResponseWriter, r *http.Request, body []byte) {
	key := "devices"
	if r.URL.Path == "/v1/agent/jobs" {
		key = "jobs"
	}
	seen := map[string]struct{}{}
	var merged []json.RawMessage
	okN := 0
	for _, up := range rt.up {
		raw, status, err := rt.do(r.Context(), up, r, body)
		if err != nil || status != http.StatusOK {
			rt.log.Warn("router fanout", "region", up.Region, "status", status)
			continue
		}
		okN++
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		var rows []json.RawMessage
		if err := json.Unmarshal(doc[key], &rows); err != nil {
			continue
		}
		for _, row := range rows {
			id := jsonID(row)
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			merged = append(merged, row)
		}
	}
	if okN == 0 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "site unavailable", "code": "unavailable"})
		return
	}
	if merged == nil {
		merged = []json.RawMessage{}
	}
	writeJSON(w, http.StatusOK, map[string]any{key: merged})
}

func (rt *Router) owner(ctx context.Context, deviceID, jobID, auth string) (Upstream, int, string) {
	var devUp, jobUp Upstream
	var devFound, jobFound bool
	for _, up := range rt.up {
		if deviceID != "" && !devFound && rt.hasID(ctx, up, "/v1/devices", "devices", deviceID, auth) {
			devUp = up
			devFound = true
		}
		if jobID != "" && !jobFound && rt.hasID(ctx, up, "/v1/agent/jobs", "jobs", jobID, auth) {
			jobUp = up
			jobFound = true
		}
	}
	if deviceID != "" && !devFound {
		return Upstream{}, http.StatusNotFound, "device or job not found"
	}
	if jobID != "" && !jobFound {
		return Upstream{}, http.StatusNotFound, "device or job not found"
	}
	if devFound && jobFound && devUp.URL != jobUp.URL {
		return Upstream{}, http.StatusConflict, "device_id and job_id are on different sites"
	}
	if devFound {
		return devUp, 0, ""
	}
	return jobUp, 0, ""
}

func (rt *Router) hasID(ctx context.Context, up Upstream, path, key, id, auth string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, up.URL+path, nil)
	if err != nil {
		return false
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := rt.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, federation.MaxHTTPBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		return false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(doc[key], &rows); err != nil {
		return false
	}
	for _, row := range rows {
		if jsonID(row) == id {
			return true
		}
	}
	return false
}

func (rt *Router) forward(w http.ResponseWriter, r *http.Request, body []byte, up Upstream) {
	raw, status, err := rt.do(r.Context(), up, r, body)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "site unavailable", "code": "unavailable"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func (rt *Router) do(ctx context.Context, up Upstream, r *http.Request, body []byte) ([]byte, int, error) {
	u := up.URL + r.URL.RequestURI()
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, u, reader)
	if err != nil {
		return nil, 0, err
	}
	if auth := r.Header.Get("Authorization"); auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	resp, err := rt.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, federation.MaxHTTPBody+1))
	if err != nil {
		return nil, 0, err
	}
	return raw, resp.StatusCode, nil
}

func jsonID(raw json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	for _, k := range []string{"id", "ID", "job_id"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func idsFrom(r *http.Request, body []byte) (deviceID, jobID string) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) >= 3 && parts[0] == "v1" && parts[1] == "devices" && parts[2] != "" {
		deviceID = parts[2]
	}
	if len(parts) >= 4 && parts[0] == "v1" && parts[1] == "agent" && parts[2] == "jobs" && parts[3] != "" {
		jobID = parts[3]
	}
	if q := strings.TrimSpace(r.URL.Query().Get("device_id")); q != "" && deviceID == "" {
		deviceID = q
	}
	if q := strings.TrimSpace(r.URL.Query().Get("job_id")); q != "" && jobID == "" {
		jobID = q
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] != '{' {
		return deviceID, jobID
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return deviceID, jobID
	}
	var d, j string
	walk(v, &d, &j)
	if deviceID == "" {
		deviceID = d
	}
	if jobID == "" {
		jobID = j
	}
	return deviceID, jobID
}

func walk(v any, deviceID, jobID *string) {
	switch t := v.(type) {
	case map[string]any:
		if *deviceID == "" {
			if s, ok := t["device_id"].(string); ok {
				*deviceID = strings.TrimSpace(s)
			}
		}
		if *jobID == "" {
			if s, ok := t["job_id"].(string); ok {
				*jobID = strings.TrimSpace(s)
			}
		}
		for _, child := range t {
			walk(child, deviceID, jobID)
		}
	case []any:
		for _, child := range t {
			walk(child, deviceID, jobID)
		}
	}
}

func bearer(h string) string {
	const p = "bearer "
	if len(h) < len(p) || !strings.EqualFold(h[:len(p)], p) {
		return ""
	}
	return strings.TrimSpace(h[len(p):])
}

func codeName(code int) string {
	switch code {
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusServiceUnavailable:
		return "unavailable"
	default:
		return "internal_error"
	}
}

func notFound(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
