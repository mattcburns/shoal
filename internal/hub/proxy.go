// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
)

const listCap = 200

func (h *Hub) handleListDevices(w http.ResponseWriter, r *http.Request) {
	f, err := deviceFilter(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
		return
	}
	p := principalFrom(r.Context())
	if !p.Admin && f.TenantID != "" && !p.Can(f.TenantID, federation.RoleViewer) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "code": "forbidden"})
		return
	}
	list, err := h.cfg.Store.ListDevices(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "list failed", "code": "internal_error"})
		return
	}
	list = visibleDevices(p, list)
	if len(list) > listCap {
		list = list[:listCap]
	}
	if list == nil {
		list = []federation.Device{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": list})
}

func (h *Hub) handleListJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := JobFilter{
		SiteID:   strings.TrimSpace(q.Get("site_id")),
		DeviceID: strings.TrimSpace(q.Get("device_id")),
		TenantID: strings.TrimSpace(q.Get("tenant_id")),
	}
	p := principalFrom(r.Context())
	if !p.Admin && f.TenantID != "" && !p.Can(f.TenantID, federation.RoleViewer) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "code": "forbidden"})
		return
	}
	list, err := h.cfg.Store.ListJobs(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "list failed", "code": "internal_error"})
		return
	}
	list = visibleJobs(p, list)
	if len(list) > listCap {
		list = list[:listCap]
	}
	if list == nil {
		list = []Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": list})
}

func deviceFilter(r *http.Request) (DeviceFilter, error) {
	q := r.URL.Query()
	f := DeviceFilter{
		SiteID:         strings.TrimSpace(q.Get("site_id")),
		RegionID:       strings.TrimSpace(q.Get("region")),
		TenantID:       strings.TrimSpace(q.Get("tenant_id")),
		LifecycleState: strings.TrimSpace(q.Get("lifecycle_state")),
		Tag:            strings.TrimSpace(q.Get("tag")),
	}
	if f.RegionID == "" {
		f.RegionID = strings.TrimSpace(q.Get("region_id"))
	}
	if raw := strings.TrimSpace(q.Get("maintenance_mode")); raw != "" {
		v, err := parseBool(raw)
		if err != nil {
			return DeviceFilter{}, err
		}
		f.MaintenanceMode = &v
	}
	return f, nil
}

func parseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "1", "t", "true", "yes":
		return true, nil
	case "0", "f", "false", "no":
		return false, nil
	default:
		return false, errBadBool
	}
}

var errBadBool = errString("maintenance_mode must be true or false")

type errString string

func (e errString) Error() string { return string(e) }

func (h *Hub) handleProxy(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/iso" || strings.HasPrefix(r.URL.Path, "/iso/") {
		http.NotFound(w, r)
		return
	}
	body, err := readBody(w, r, federation.MaxHTTPBody)
	if err != nil {
		return
	}
	deviceID, jobID := idsFromRequest(r, body)
	if deviceID == "" && jobID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "device_id or job_id required",
			"code":  "validation_error",
		})
		return
	}
	h.proxyToSite(w, r, body, deviceID, jobID)
}

func (h *Hub) proxyToSite(w http.ResponseWriter, r *http.Request, body []byte, deviceID, jobID string) {
	siteID, tenant, code, msg := h.authorizeProxy(r, deviceID, jobID)
	if code != 0 {
		writeJSON(w, code, map[string]any{"error": msg, "code": codeName(code)})
		return
	}
	h.forwardToSite(w, r, body, siteID, tenant, deviceID, jobID)
}

func (h *Hub) authorizeProxy(r *http.Request, deviceID, jobID string) (string, string, int, string) {
	siteID, tenant, code, msg := h.resolveSite(r, deviceID, jobID)
	if code != 0 {
		return "", "", code, msg
	}
	need := federation.RoleOperator
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		need = federation.RoleViewer
	}
	if r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/") {
		need = federation.RoleOperator
	}
	if !principalFrom(r.Context()).Can(tenant, need) {
		return "", "", http.StatusForbidden, "forbidden"
	}
	return siteID, tenant, 0, ""
}

func (h *Hub) forwardToSite(w http.ResponseWriter, r *http.Request, body []byte, siteID, tenant, deviceID, jobID string) {
	stream, err := h.openStream(siteID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "site unavailable", "code": "unavailable"})
		return
	}
	defer stream.Close()
	out := r.Clone(r.Context())
	out.Header = r.Header.Clone()
	if err := h.attachCapability(out, siteID, tenant, deviceID, jobID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "capability", "code": "internal_error"})
		return
	}
	if err := federation.WriteHTTPRequest(stream, out, body); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "site proxy failed", "code": "unavailable"})
		return
	}
	if err := federation.CopyHTTPResponse(stream, w); err != nil {
		h.log.Warn("proxy response", "site_id", siteID, "err", err.Error())
	}
}

func (h *Hub) attachCapability(r *http.Request, siteID, tenant, deviceID, jobID string) error {
	if h.cap == nil {
		return nil
	}
	scope := string(federation.RoleOperator)
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		scope = string(federation.RoleViewer)
	}
	if r.URL != nil && (r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/")) {
		scope = string(federation.RoleOperator)
	}
	p := principalFrom(r.Context())
	actor := p.Subject
	if actor == "" {
		actor = "shoal-hub"
	}
	if strings.TrimSpace(tenant) == "" {
		tenant = federation.TenantDefault
	}
	tok, err := h.cap.SignCapability(federation.Capability{
		Audience: siteID,
		Subject:  actor,
		TenantID: tenant,
		DeviceID: deviceID,
		JobID:    jobID,
		Scope:    scope,
	}, time.Now())
	if err != nil {
		return err
	}
	r.Header.Set("X-Shoal-Capability", tok)
	return nil
}

func (h *Hub) resolveSite(r *http.Request, deviceID, jobID string) (string, string, int, string) {
	var siteD, siteJ, tenantD, tenantJ string
	if deviceID != "" {
		d, ok, err := h.cfg.Store.GetDevice(r.Context(), deviceID)
		if err != nil {
			return "", "", http.StatusInternalServerError, "lookup failed"
		}
		if !ok || d.SiteID == "" {
			return "", "", http.StatusNotFound, "device or job not found"
		}
		siteD = d.SiteID
		tenantD = fillTenant(d.TenantID)
	}
	if jobID != "" {
		j, ok, err := h.cfg.Store.GetJob(r.Context(), jobID)
		if err != nil {
			return "", "", http.StatusInternalServerError, "lookup failed"
		}
		if !ok || j.SiteID == "" {
			return "", "", http.StatusNotFound, "device or job not found"
		}
		siteJ = j.SiteID
		tenantJ = fillTenant(j.TenantID)
	}
	if siteD != "" && siteJ != "" && (siteD != siteJ || tenantD != tenantJ) {
		return "", "", http.StatusConflict, "device_id and job_id are on different sites"
	}
	if siteD != "" {
		return siteD, tenantD, 0, ""
	}
	return siteJ, tenantJ, 0, ""
}

func visibleDevices(p federation.Principal, list []federation.Device) []federation.Device {
	if p.Admin {
		return list
	}
	out := make([]federation.Device, 0, len(list))
	for _, d := range list {
		if p.Can(fillTenant(d.TenantID), federation.RoleViewer) {
			out = append(out, d)
		}
	}
	return out
}

func visibleJobs(p federation.Principal, list []Job) []Job {
	if p.Admin {
		return list
	}
	out := make([]Job, 0, len(list))
	for _, j := range list {
		if p.Can(fillTenant(j.TenantID), federation.RoleViewer) {
			out = append(out, j)
		}
	}
	return out
}

func codeName(code int) string {
	switch code {
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusServiceUnavailable:
		return "unavailable"
	case http.StatusBadRequest:
		return "validation_error"
	case http.StatusForbidden:
		return "forbidden"
	default:
		return "internal_error"
	}
}

func idsFromRequest(r *http.Request, body []byte) (deviceID, jobID string) {
	deviceID, jobID = idsFromPath(r.URL.Path)
	if q := strings.TrimSpace(r.URL.Query().Get("device_id")); q != "" && deviceID == "" {
		deviceID = q
	}
	if q := strings.TrimSpace(r.URL.Query().Get("job_id")); q != "" && jobID == "" {
		jobID = q
	}
	if deviceID == "" || jobID == "" {
		d2, j2 := idsFromJSON(body)
		if deviceID == "" {
			deviceID = d2
		}
		if jobID == "" {
			jobID = j2
		}
	}
	return deviceID, jobID
}

func idsFromPath(path string) (deviceID, jobID string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 3 && parts[0] == "v1" && parts[1] == "devices" && parts[2] != "" {
		deviceID = parts[2]
	}
	if len(parts) >= 4 && parts[0] == "v1" && parts[1] == "agent" && parts[2] == "jobs" && parts[3] != "" {
		jobID = parts[3]
	}
	return deviceID, jobID
}

func idsFromJSON(body []byte) (deviceID, jobID string) {
	body = bytesTrim(body)
	if len(body) == 0 || body[0] != '{' {
		return "", ""
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return "", ""
	}
	walkIDs(v, &deviceID, &jobID)
	return deviceID, jobID
}

func walkIDs(v any, deviceID, jobID *string) {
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
		if s, ok := t["uri"].(string); ok {
			d, j := idsFromURI(s)
			if *deviceID == "" {
				*deviceID = d
			}
			if *jobID == "" {
				*jobID = j
			}
		}
		for _, child := range t {
			walkIDs(child, deviceID, jobID)
		}
	case []any:
		for _, child := range t {
			walkIDs(child, deviceID, jobID)
		}
	}
}

func idsFromURI(s string) (deviceID, jobID string) {
	if !strings.HasPrefix(s, "shoal://") {
		return "", ""
	}
	rest := strings.TrimPrefix(s, "shoal://")
	rest = strings.Trim(rest, "/")
	parts := strings.Split(rest, "/")
	if len(parts) >= 2 && parts[0] == "jobs" {
		return "", parts[1]
	}
	if len(parts) >= 2 && parts[0] == "devices" {
		return parts[1], ""
	}
	return "", ""
}

func bytesTrim(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t') {
		b = b[1:]
	}
	return b
}
