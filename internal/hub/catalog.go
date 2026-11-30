// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
)

// Rollout is the in-memory status of one canary run. A hub restart drops it.
// The catalog rows themselves live in the read model.
type Rollout struct {
	ID               string         `json:"id"`
	ScriptID         string         `json:"script_id"`
	TenantID         string         `json:"tenant_id,omitempty"`
	DeviceIDs        []string       `json:"device_ids"`
	WaveSize         int            `json:"wave_size"`
	FailureThreshold int            `json:"failure_threshold"`
	Params           map[string]any `json:"params,omitempty"`
	Status           string         `json:"status"`
	Failures         int            `json:"failures"`
	Completed        []string       `json:"completed"`
	Failed           []string       `json:"failed"`
	Skipped          []string       `json:"skipped"`
}

type rolloutRec struct {
	mu   sync.Mutex
	body Rollout
}

// ScriptCall runs one script on one device. Tests replace it. The production
// call goes through the site proxy and the site's script runner.
type ScriptCall func(ctx context.Context, inv ScriptInvocation) (string, error)

// ScriptInvocation is one POST /v1/agent/scripts/{id}/run on a site.
type ScriptInvocation struct {
	SiteID         string
	TenantID       string
	DeviceID       string
	ScriptID       string
	IdempotencyKey string
	Params         map[string]any
}

type catalogView struct {
	ID        string    `json:"id"`
	Version   string    `json:"version"`
	URL       string    `json:"url"`
	SHA256    string    `json:"sha256"`
	Signature string    `json:"signature"`
	TenantID  string    `json:"tenant_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func (h *Hub) handleCatalogPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID       string `json:"id"`
		Version  string `json:"version"`
		URL      string `json:"url"`
		SHA256   string `json:"sha256"`
		TenantID string `json:"tenant_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON", "code": "validation_error"})
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	req.Version = strings.TrimSpace(req.Version)
	req.URL = strings.TrimSpace(req.URL)
	req.SHA256 = strings.ToLower(strings.TrimSpace(req.SHA256))
	req.TenantID = strings.TrimSpace(req.TenantID)
	if !federation.ValidSiteID(req.ID) || req.Version == "" || !validBundleURL(req.URL) || !validSHA256(req.SHA256) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id, version, url, and sha256 are required", "code": "validation_error"})
		return
	}
	if req.TenantID != "" && !federation.ValidSiteID(req.TenantID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid tenant_id", "code": "validation_error"})
		return
	}
	if !canAdminTenant(principalFrom(r.Context()), req.TenantID) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "code": "forbidden"})
		return
	}
	if h.cap == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "capability key", "code": "internal_error"})
		return
	}
	sig, err := h.cap.SignBundle(req.ID, req.Version, req.SHA256, req.URL)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "sign failed", "code": "internal_error"})
		return
	}
	entry := CatalogEntry{
		ID: req.ID, Version: req.Version, URL: req.URL, SHA256: req.SHA256,
		Signature: sig, TenantID: req.TenantID, CreatedAt: time.Now().UTC(),
	}
	if err := h.cfg.Store.PutCatalog(r.Context(), entry); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "catalog write failed", "code": "internal_error"})
		return
	}
	h.notifyBundle(r.Context(), entry)
	writeJSON(w, http.StatusCreated, catalogViewFrom(entry))
}

func (h *Hub) handleCatalogList(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	list, err := h.cfg.Store.ListCatalog(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "list failed", "code": "internal_error"})
		return
	}
	want := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	out := make([]catalogView, 0, len(list))
	for _, e := range list {
		if want != "" && e.TenantID != want {
			continue
		}
		if !canViewTenant(p, e.TenantID) {
			continue
		}
		out = append(out, catalogViewFrom(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{"catalog": out})
}

func catalogViewFrom(e CatalogEntry) catalogView {
	return catalogView{
		ID: e.ID, Version: e.Version, URL: e.URL, SHA256: e.SHA256,
		Signature: e.Signature, TenantID: e.TenantID, CreatedAt: e.CreatedAt,
	}
}

func (h *Hub) notifyBundle(ctx context.Context, e CatalogEntry) {
	h.mu.Lock()
	ids := make([]string, 0, len(h.sessions))
	for id := range h.sessions {
		ids = append(ids, id)
	}
	h.mu.Unlock()
	frame := federation.Frame{
		Type:      federation.FrameBundle,
		ID:        e.ID,
		Version:   e.Version,
		URL:       e.URL,
		SHA256:    e.SHA256,
		Signature: e.Signature,
	}
	for _, id := range ids {
		site, ok, err := h.cfg.Store.GetSite(ctx, id)
		if err != nil || !ok {
			continue
		}
		if e.TenantID != "" && !tenantAllowed(site.AllowedTenants, e.TenantID) {
			continue
		}
		if err := h.writeSite(id, frame); err != nil {
			h.log.Warn("bundle notify", "site_id", id, "id", e.ID)
		}
	}
}

func (h *Hub) handleRolloutCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ScriptID         string         `json:"script_id"`
		TenantID         string         `json:"tenant_id"`
		DeviceIDs        []string       `json:"device_ids"`
		WaveSize         int            `json:"wave_size"`
		FailureThreshold int            `json:"failure_threshold"`
		Params           map[string]any `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON", "code": "validation_error"})
		return
	}
	req.ScriptID = strings.TrimSpace(req.ScriptID)
	req.TenantID = strings.TrimSpace(req.TenantID)
	if req.ScriptID == "" || len(req.DeviceIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "script_id and device_ids are required", "code": "validation_error"})
		return
	}
	if req.TenantID != "" && !federation.ValidSiteID(req.TenantID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid tenant_id", "code": "validation_error"})
		return
	}
	if !canAdminTenant(principalFrom(r.Context()), req.TenantID) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "code": "forbidden"})
		return
	}
	if req.WaveSize < 1 {
		req.WaveSize = 1
	}
	if req.FailureThreshold < 1 {
		req.FailureThreshold = 1
	}
	ro := Rollout{
		ID:               newRolloutID(),
		ScriptID:         req.ScriptID,
		TenantID:         req.TenantID,
		DeviceIDs:        append([]string{}, req.DeviceIDs...),
		WaveSize:         req.WaveSize,
		FailureThreshold: req.FailureThreshold,
		Params:           req.Params,
		Status:           "running",
		Completed:        []string{},
		Failed:           []string{},
		Skipped:          []string{},
	}
	rec := &rolloutRec{body: ro}
	h.rollMu.Lock()
	h.rollouts[ro.ID] = rec
	h.rollMu.Unlock()
	go executeRollout(context.Background(), h.cfg.Store, rec, func(ctx context.Context, inv ScriptInvocation) (string, error) {
		if h.scriptCall != nil {
			return h.scriptCall(ctx, inv)
		}
		return h.proxyScript(ctx, inv)
	})
	writeJSON(w, http.StatusAccepted, ro)
}

func (h *Hub) handleRolloutGet(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	h.rollMu.Lock()
	rec := h.rollouts[id]
	h.rollMu.Unlock()
	if rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "rollout not found", "code": "not_found"})
		return
	}
	rec.mu.Lock()
	body := rec.body
	body.DeviceIDs = append([]string{}, rec.body.DeviceIDs...)
	body.Completed = append([]string{}, rec.body.Completed...)
	body.Failed = append([]string{}, rec.body.Failed...)
	body.Skipped = append([]string{}, rec.body.Skipped...)
	rec.mu.Unlock()
	if !canViewTenant(principalFrom(r.Context()), body.TenantID) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "code": "forbidden"})
		return
	}
	writeJSON(w, http.StatusOK, body)
}

func (h *Hub) proxyScript(ctx context.Context, inv ScriptInvocation) (string, error) {
	payload := map[string]any{
		"device_id":       inv.DeviceID,
		"idempotency_key": inv.IdempotencyKey,
	}
	if inv.Params != nil {
		payload["params"] = inv.Params
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	stream, err := h.openStream(inv.SiteID)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	path := "/v1/agent/scripts/" + url.PathEscape(inv.ScriptID) + "/run"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://shoal-site"+path, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(ctx, principalKey, federation.Principal{Subject: "shoal-rollout"}))
	if err := h.attachCapability(req, inv.SiteID, inv.TenantID, inv.DeviceID, ""); err != nil {
		return "", err
	}
	if err := federation.WriteHTTPRequest(stream, req, body); err != nil {
		return "", err
	}
	resp, err := http.ReadResponse(bufio.NewReader(stream), nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "failed", nil
	}
	var result struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "failed", nil
	}
	return result.Status, nil
}

func executeRollout(ctx context.Context, st Store, rec *rolloutRec, call ScriptCall) {
	rec.mu.Lock()
	ro := rec.body
	ro.DeviceIDs = append([]string{}, rec.body.DeviceIDs...)
	rec.mu.Unlock()

	type target struct {
		site, device, tenant string
	}
	wave := ro.WaveSize
	if wave < 1 {
		wave = 1
	}
	thresh := ro.FailureThreshold
	if thresh < 1 {
		thresh = 1
	}
	bySite := map[string][]target{}
	var order []string
	var skipped []string
	for _, id := range ro.DeviceIDs {
		d, ok, err := st.GetDevice(ctx, id)
		if err != nil || !ok || d.SiteID == "" {
			skipped = append(skipped, id)
			continue
		}
		tenant := fillTenant(d.TenantID)
		if ro.TenantID != "" && tenant != ro.TenantID {
			skipped = append(skipped, id)
			continue
		}
		site, ok, err := st.GetSite(ctx, d.SiteID)
		if err == nil && ok && site.Draining {
			skipped = append(skipped, id)
			continue
		}
		if _, seen := bySite[d.SiteID]; !seen {
			order = append(order, d.SiteID)
		}
		bySite[d.SiteID] = append(bySite[d.SiteID], target{site: d.SiteID, device: d.ID, tenant: tenant})
	}
	var targets []target
	for _, siteID := range order {
		targets = append(targets, bySite[siteID]...)
	}
	var completed, failed []string
	failures := 0
	paused := false
	for i := 0; i < len(targets); {
		if paused || ctx.Err() != nil {
			for _, t := range targets[i:] {
				skipped = append(skipped, t.device)
			}
			break
		}
		siteID := targets[i].site
		site, ok, _ := st.GetSite(ctx, siteID)
		if ok && site.Draining {
			for i < len(targets) && targets[i].site == siteID {
				skipped = append(skipped, targets[i].device)
				i++
			}
			continue
		}
		n := 0
		for n < wave && i+n < len(targets) && targets[i+n].site == siteID {
			n++
		}
		for _, t := range targets[i : i+n] {
			if paused {
				skipped = append(skipped, t.device)
				continue
			}
			status, err := call(ctx, ScriptInvocation{
				SiteID:         t.site,
				TenantID:       t.tenant,
				DeviceID:       t.device,
				ScriptID:       ro.ScriptID,
				IdempotencyKey: "rollout-" + ro.ID + "-" + t.device,
				Params:         ro.Params,
			})
			if err != nil || status == "failed" {
				failures++
				failed = append(failed, t.device)
				if failures >= thresh {
					paused = true
				}
				continue
			}
			completed = append(completed, t.device)
		}
		i += n
	}
	status := "completed"
	if paused {
		status = "paused"
	}
	if completed == nil {
		completed = []string{}
	}
	if failed == nil {
		failed = []string{}
	}
	if skipped == nil {
		skipped = []string{}
	}
	rec.mu.Lock()
	rec.body.Status = status
	rec.body.Failures = failures
	rec.body.Completed = completed
	rec.body.Failed = failed
	rec.body.Skipped = skipped
	rec.mu.Unlock()
}

func canAdminTenant(p federation.Principal, tenant string) bool {
	if p.Admin {
		return true
	}
	if tenant == "" {
		return false
	}
	return p.Can(tenant, federation.RoleAdmin)
}

func canViewTenant(p federation.Principal, tenant string) bool {
	if p.Admin {
		return true
	}
	if tenant == "" {
		return len(p.Access) > 0
	}
	return p.Can(tenant, federation.RoleViewer)
}

func validBundleURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return true
}

func newRolloutID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
