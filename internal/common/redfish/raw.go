// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

type RawHTTPRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
}

type RawHTTPResponse struct {
	StatusCode int               `json:"status_code"`
	Headers    map[string]string `json:"headers,omitempty"`
	ETag       string            `json:"etag,omitempty"`
	TaskURI    string            `json:"task_uri,omitempty"`
	BodyJSON   any               `json:"body_json,omitempty"`
	BodyText   string            `json:"body_text,omitempty"`
}

type SystemMapSummary struct {
	ID                string   `json:"id"`
	ODataID           string   `json:"odata_id"`
	Name              string   `json:"name,omitempty"`
	Manufacturer      string   `json:"manufacturer,omitempty"`
	Model             string   `json:"model,omitempty"`
	SerialNumber      string   `json:"serial_number,omitempty"`
	UUID              string   `json:"uuid,omitempty"`
	MACAddresses      []string `json:"mac_addresses,omitempty"`
	PowerState        string   `json:"power_state,omitempty"`
	BiosURI           string   `json:"bios_uri,omitempty"`
	SecureBootURI     string   `json:"secure_boot_uri,omitempty"`
	StorageURI        string   `json:"storage_uri,omitempty"`
	EthernetURI       string   `json:"ethernet_uri,omitempty"`
	VirtualMediaURIs  []string `json:"virtual_media_uris,omitempty"`
	AllowedResetTypes []string `json:"allowed_reset_types,omitempty"`
	BootAllowable     []string `json:"boot_target_allowable_values,omitempty"`
	OEMVendors        []string `json:"oem_vendors,omitempty"`
}

type ManagerMapSummary struct {
	ID               string   `json:"id"`
	ODataID          string   `json:"odata_id"`
	Name             string   `json:"name,omitempty"`
	Model            string   `json:"model,omitempty"`
	FirmwareVersion  string   `json:"firmware_version,omitempty"`
	VirtualMediaURIs []string `json:"virtual_media_uris,omitempty"`
	OEMVendors       []string `json:"oem_vendors,omitempty"`
}

type ResourceMap struct {
	VendorHint           string                 `json:"vendor_hint"`
	MatchedVendorProfile *profiles.MatchSummary `json:"matched_vendor_profile,omitempty"`
	RedfishVersion       string                 `json:"redfish_version,omitempty"`
	ServiceRootUUID      string                 `json:"service_root_uuid,omitempty"`
	UpdateServiceURI     string                 `json:"update_service_uri,omitempty"`
	TaskServiceURI       string                 `json:"task_service_uri,omitempty"`
	Systems              []SystemMapSummary     `json:"systems"`
	Managers             []ManagerMapSummary    `json:"managers"`
	ChassisURIs          []string               `json:"chassis_uris,omitempty"`
}

type RawClient interface {
	RawRequest(ctx context.Context, req RawHTTPRequest) (RawHTTPResponse, error)
	DiscoverMap(ctx context.Context) (ResourceMap, error)
}

func validateRedfishSubPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", fmt.Errorf("redfish: path is required")
	}
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return "", fmt.Errorf("redfish: absolute URLs are prohibited; pass a /redfish/... path")
	}
	u, err := url.ParseRequestURI(p)
	if err != nil {
		if !strings.HasPrefix(p, "/") {
			return "", fmt.Errorf("redfish: path must begin with /redfish/")
		}
		return "", fmt.Errorf("redfish: invalid path %q: %w", p, err)
	}
	if strings.Contains(u.Path, "..") || !strings.HasPrefix(u.Path, "/redfish") {
		return "", fmt.Errorf("redfish: path %q must stay under /redfish", p)
	}
	return p, nil
}

func (c *client) RawRequest(ctx context.Context, r RawHTTPRequest) (RawHTTPResponse, error) {
	api, err := c.apiClient()
	if err != nil {
		return RawHTTPResponse{}, err
	}
	method := strings.ToUpper(strings.TrimSpace(r.Method))
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodHead:
	default:
		return RawHTTPResponse{}, fmt.Errorf("redfish: unsupported method %q", r.Method)
	}
	subPath, err := validateRedfishSubPath(r.Path)
	if err != nil {
		return RawHTTPResponse{}, err
	}

	res, err := doRawOnce(ctx, api, method, subPath, r.Headers, r.Body)
	if err != nil {
		return RawHTTPResponse{}, err
	}
	if method == http.MethodPatch && (res.StatusCode == http.StatusPreconditionFailed || res.StatusCode == http.StatusPreconditionRequired) {
		if _, hasIfMatch := r.Headers["If-Match"]; !hasIfMatch {
			if getRes, gerr := doRawOnce(ctx, api, http.MethodGet, subPath, nil, nil); gerr == nil && getRes.ETag != "" {
				hdrs := make(map[string]string)
				maps.Copy(hdrs, r.Headers)
				hdrs["If-Match"] = getRes.ETag
				return doRawOnce(ctx, api, method, subPath, hdrs, r.Body)
			}
		}
	}
	return res, nil
}

func doRawOnce(ctx context.Context, api *rfAPI, method, subPath string, headers map[string]string, bodyBytes []byte) (RawHTTPResponse, error) {
	var bodyReader io.Reader
	trimmedBody := bytes.TrimSpace(bodyBytes)
	if len(trimmedBody) > 0 {
		bodyReader = bytes.NewReader(trimmedBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, api.resolve(subPath), bodyReader)
	if err != nil {
		return RawHTTPResponse{}, err
	}
	req.Header.Set("Accept", "application/json")
	if len(trimmedBody) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "authorization" || lk == "x-auth-token" || lk == "host" {
			continue
		}
		req.Header.Set(k, v)
	}
	if api.sessionToken != "" {
		req.Header.Set("X-Auth-Token", api.sessionToken)
	} else if api.basicAuth && api.username != "" {
		req.SetBasicAuth(api.username, api.password)
	}

	if err := api.acquire(ctx); err != nil {
		return RawHTTPResponse{}, err
	}
	resp, err := api.httpClient.Do(req)
	api.release()
	if err != nil {
		return RawHTTPResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return RawHTTPResponse{}, err
	}

	outHdrs := map[string]string{}
	for _, h := range []string{"Content-Type", "Location", "ETag", "Allow", "Retry-After"} {
		if v := resp.Header.Get(h); v != "" {
			outHdrs[h] = v
		}
	}
	out := RawHTTPResponse{
		StatusCode: resp.StatusCode,
		Headers:    outHdrs,
		ETag:       resp.Header.Get("ETag"),
	}
	if loc := resp.Header.Get("Location"); loc != "" {
		if u, uerr := url.ParseRequestURI(loc); uerr == nil && strings.HasPrefix(u.Path, "/redfish") {
			out.TaskURI = u.RequestURI()
		} else if strings.HasPrefix(loc, "/redfish") {
			out.TaskURI = loc
		}
	}

	if len(bytes.TrimSpace(rawBody)) > 0 {
		var parsed any
		if json.Unmarshal(rawBody, &parsed) == nil {
			out.BodyJSON = sanitizeAny(parsed)
			if m, ok := parsed.(map[string]any); ok && out.TaskURI == "" {
				if odataType, _ := m["@odata.type"].(string); strings.Contains(odataType, "Task.") {
					if id, _ := m["@odata.id"].(string); strings.HasPrefix(id, "/redfish") {
						out.TaskURI = id
					}
				}
			}
		} else {
			txt := string(rawBody)
			if len(txt) > 8192 {
				txt = txt[:8192] + "...(truncated)"
			}
			out.BodyText = txt
		}
	}
	return out, nil
}

func sanitizeAny(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return redact.Map(t)
	case []any:
		out := make([]any, len(t))
		for i, el := range t {
			out[i] = sanitizeAny(el)
		}
		return out
	default:
		return v
	}
}

func (c *client) DiscoverMap(ctx context.Context) (ResourceMap, error) {
	api, err := c.apiClient()
	if err != nil {
		return ResourceMap{}, err
	}
	var rootRaw map[string]any
	if err := api.getJSON(ctx, "/redfish/v1/", &rootRaw); err != nil {
		return ResourceMap{}, err
	}
	rm := ResourceMap{
		VendorHint:      string(VendorUnknown),
		RedfishVersion:  c.root.RedfishVersion,
		ServiceRootUUID: c.root.UUID,
	}
	if us := nestedODataID(rootRaw, "UpdateService"); us != "" {
		rm.UpdateServiceURI = us
	}
	if ts := nestedODataID(rootRaw, "Tasks"); ts != "" {
		rm.TaskServiceURI = ts
	} else if ts := nestedODataID(rootRaw, "TaskService"); ts != "" {
		rm.TaskServiceURI = ts
	}

	if sysLinks, err := fetchCollectionLinks(ctx, api, c.root.Systems.ODataID); err == nil {
		for _, uri := range sysLinks {
			var raw map[string]any
			if api.getJSON(ctx, uri, &raw) != nil {
				continue
			}
			mfg, _ := raw["Manufacturer"].(string)
			mod, _ := raw["Model"].(string)
			if v := detectVendor(mfg, mod); v != VendorUnknown && rm.VendorHint == string(VendorUnknown) {
				rm.VendorHint = string(v)
			}
			sm := SystemMapSummary{
				ID:            strField(raw, "Id"),
				ODataID:       uri,
				Name:          strField(raw, "Name"),
				Manufacturer:  mfg,
				Model:         mod,
				SerialNumber:  strField(raw, "SerialNumber"),
				UUID:          strField(raw, "UUID"),
				PowerState:    strField(raw, "PowerState"),
				BiosURI:       nestedODataID(raw, "Bios"),
				SecureBootURI: nestedODataID(raw, "SecureBoot"),
				StorageURI:    nestedODataID(raw, "Storage"),
				EthernetURI:   nestedODataID(raw, "EthernetInterfaces"),
				OEMVendors:    oemKeys(raw),
			}
			if sm.EthernetURI != "" {
				if nicLinks, nerr := fetchCollectionLinks(ctx, api, sm.EthernetURI); nerr == nil {
					seen := make(map[string]bool)
					for idx, nicURI := range nicLinks {
						if idx >= 16 {
							break
						}
						var nic map[string]any
						if api.getJSON(ctx, nicURI, &nic) != nil {
							continue
						}
						mac := strings.ToLower(strings.TrimSpace(strField(nic, "MACAddress")))
						if mac == "" || mac == "00:00:00:00:00:00" || seen[mac] {
							continue
						}
						seen[mac] = true
						sm.MACAddresses = append(sm.MACAddresses, mac)
					}
					sort.Strings(sm.MACAddresses)
				}
			}
			if vmCol := nestedODataID(raw, "VirtualMedia"); vmCol != "" {
				sm.VirtualMediaURIs, _ = fetchCollectionLinks(ctx, api, vmCol)
			}
			if bootMap, ok := raw["Boot"].(map[string]any); ok {
				sm.BootAllowable = stringSliceField(bootMap, "BootSourceOverrideTarget@Redfish.AllowableValues")
			}
			if actions, ok := raw["Actions"].(map[string]any); ok {
				if rst, ok := actions["#ComputerSystem.Reset"].(map[string]any); ok {
					sm.AllowedResetTypes = stringSliceField(rst, "ResetType@Redfish.AllowableValues")
				}
			}
			rm.Systems = append(rm.Systems, sm)
		}
	}

	if mgrLinks, err := fetchCollectionLinks(ctx, api, c.root.Managers.ODataID); err == nil {
		for _, uri := range mgrLinks {
			var raw map[string]any
			if api.getJSON(ctx, uri, &raw) != nil {
				continue
			}
			mm := ManagerMapSummary{
				ID:              strField(raw, "Id"),
				ODataID:         uri,
				Name:            strField(raw, "Name"),
				Model:           strField(raw, "Model"),
				FirmwareVersion: strField(raw, "FirmwareVersion"),
				OEMVendors:      oemKeys(raw),
			}
			if vmCol := nestedODataID(raw, "VirtualMedia"); vmCol != "" {
				mm.VirtualMediaURIs, _ = fetchCollectionLinks(ctx, api, vmCol)
			}
			rm.Managers = append(rm.Managers, mm)
		}
	}
	if chLinks, err := fetchCollectionLinks(ctx, api, c.root.Chassis.ODataID); err == nil {
		rm.ChassisURIs = chLinks
	}
	match := c.vendorRegistry().Match(fingerprintFromResourceMap(rm))
	rm.MatchedVendorProfile = &match.Matched
	rm.VendorHint = string(vendorIDForProfile(match.Profile))
	return rm, nil
}

func fingerprintFromResourceMap(rm ResourceMap) profiles.Fingerprint {
	var fp profiles.Fingerprint
	oemSet := make(map[string]bool)
	if len(rm.Systems) > 0 {
		fp.Manufacturer = rm.Systems[0].Manufacturer
		fp.Model = rm.Systems[0].Model
	}
	for _, s := range rm.Systems {
		for _, k := range s.OEMVendors {
			oemSet[k] = true
		}
	}
	for _, m := range rm.Managers {
		if m.Name != "" {
			fp.ManagerNames = append(fp.ManagerNames, m.Name)
		}
		if m.Model != "" {
			fp.ManagerModels = append(fp.ManagerModels, m.Model)
		}
		if m.ID != "" {
			fp.ManagerIDs = append(fp.ManagerIDs, m.ID)
		}
		for _, k := range m.OEMVendors {
			oemSet[k] = true
		}
	}
	for k := range oemSet {
		fp.OEMKeys = append(fp.OEMKeys, k)
	}
	sort.Strings(fp.OEMKeys)
	return fp
}

func strField(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func nestedODataID(m map[string]any, key string) string {
	sub, ok := m[key].(map[string]any)
	if !ok {
		return ""
	}
	s, _ := sub["@odata.id"].(string)
	return s
}

func stringSliceField(m map[string]any, key string) []string {
	arr, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func oemKeys(m map[string]any) []string {
	oem, ok := m["Oem"].(map[string]any)
	if !ok || len(oem) == 0 {
		return nil
	}
	keys := make([]string, 0, len(oem))
	for k := range oem {
		if !strings.HasPrefix(k, "@") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func (f *Fake) RawRequest(_ context.Context, req RawHTTPRequest) (RawHTTPResponse, error) {
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	subPath, err := validateRedfishSubPath(req.Path)
	if err != nil {
		return RawHTTPResponse{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	switch {
	case method == http.MethodGet && (subPath == "/redfish/v1" || subPath == "/redfish/v1/"):
		return RawHTTPResponse{
			StatusCode: http.StatusOK,
			BodyJSON: map[string]any{
				"@odata.id":      "/redfish/v1/",
				"RedfishVersion": "1.15.0",
				"Systems":        map[string]any{"@odata.id": "/redfish/v1/Systems"},
				"Managers":       map[string]any{"@odata.id": "/redfish/v1/Managers"},
			},
		}, nil
	case method == http.MethodGet && subPath == "/redfish/v1/Systems/1":
		sys := SystemInfo{ID: "1", PowerState: "Off"}
		if len(f.Systems) > 0 {
			sys = f.Systems[0]
		}
		boot := f.Boot["1"]
		return RawHTTPResponse{
			StatusCode: http.StatusOK,
			ETag:       `W/"fake-1"`,
			BodyJSON: map[string]any{
				"@odata.id":    "/redfish/v1/Systems/1",
				"Id":           sys.ID,
				"Name":         sys.Name,
				"Manufacturer": sys.Manufacturer,
				"Model":        sys.Model,
				"PowerState":   sys.PowerState,
				"Boot": map[string]any{
					"BootSourceOverrideEnabled": boot.OverrideEnabled,
					"BootSourceOverrideTarget":  boot.OverrideTarget,
				},
			},
		}, nil
	case method == http.MethodPost && strings.HasSuffix(subPath, "/Actions/ComputerSystem.Reset"):
		var body struct {
			ResetType string `json:"ResetType"`
		}
		_ = json.Unmarshal(req.Body, &body)
		if body.ResetType == "" {
			body.ResetType = "ForceRestart"
		}
		_ = f.resetLocked("1", body.ResetType)
		return RawHTTPResponse{StatusCode: http.StatusNoContent}, nil
	case method == http.MethodPost && strings.Contains(subPath, "UpdateService.SimpleUpdate"):
		return RawHTTPResponse{
			StatusCode: http.StatusAccepted,
			TaskURI:    "/redfish/v1/TaskService/Tasks/1",
			BodyJSON: map[string]any{
				"@odata.id":   "/redfish/v1/TaskService/Tasks/1",
				"@odata.type": "#Task.v1_4_3.Task",
				"TaskState":   "Running",
			},
		}, nil
	case method == http.MethodGet && subPath == "/redfish/v1/TaskService/Tasks/1":
		return RawHTTPResponse{
			StatusCode: http.StatusOK,
			BodyJSON: map[string]any{
				"@odata.id":       "/redfish/v1/TaskService/Tasks/1",
				"TaskState":       "Completed",
				"PercentComplete": float64(100),
			},
		}, nil
	case method == http.MethodGet && subPath == "/redfish/v1/AccountService/Accounts":
		return RawHTTPResponse{
			StatusCode: http.StatusOK,
			BodyJSON: map[string]any{
				"@odata.id": "/redfish/v1/AccountService/Accounts",
				"Members": []any{
					map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/1"},
				},
			},
		}, nil
	case method == http.MethodGet && subPath == "/redfish/v1/AccountService/Accounts/1":
		return RawHTTPResponse{
			StatusCode: http.StatusOK,
			ETag:       `W/"acct-1"`,
			BodyJSON: map[string]any{
				"@odata.id": "/redfish/v1/AccountService/Accounts/1",
				"Id":        "1",
				"UserName":  "root",
			},
		}, nil
	case method == http.MethodPatch && subPath == "/redfish/v1/AccountService/Accounts/1":
		var body struct {
			Password string `json:"Password"`
		}
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return RawHTTPResponse{StatusCode: http.StatusBadRequest}, nil
		}
		f.AccountPassword = body.Password
		return RawHTTPResponse{
			StatusCode: http.StatusOK,
			BodyJSON: map[string]any{
				"@odata.id": "/redfish/v1/AccountService/Accounts/1",
				"UserName":  "root",
			},
		}, nil
	default:
		return RawHTTPResponse{
			StatusCode: http.StatusOK,
			BodyJSON:   map[string]any{"@odata.id": subPath},
		}, nil
	}
}

func (f *Fake) DiscoverMap(_ context.Context) (ResourceMap, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var vmURIs []string
	for k := range f.Media {
		vmURIs = append(vmURIs, k)
	}
	sort.Strings(vmURIs)
	rm := ResourceMap{
		VendorHint:       string(VendorUnknown),
		RedfishVersion:   "1.15.0",
		UpdateServiceURI: "/redfish/v1/UpdateService",
		TaskServiceURI:   "/redfish/v1/TaskService",
		Managers: []ManagerMapSummary{{
			ID:               "1",
			ODataID:          "/redfish/v1/Managers/1",
			VirtualMediaURIs: vmURIs,
		}},
	}
	for _, s := range f.Systems {
		rm.Systems = append(rm.Systems, SystemMapSummary{
			ID:               s.ID,
			ODataID:          s.ODataID,
			Name:             s.Name,
			Manufacturer:     s.Manufacturer,
			Model:            s.Model,
			SerialNumber:     s.Serial,
			UUID:             s.UUID,
			PowerState:       s.PowerState,
			VirtualMediaURIs: vmURIs,
		})
	}
	match := profiles.DefaultRegistry().Match(fingerprintFromResourceMap(rm))
	rm.MatchedVendorProfile = &match.Matched
	rm.VendorHint = string(vendorIDForProfile(match.Profile))
	return rm, nil
}

var (
	_ RawClient = (*client)(nil)
	_ RawClient = (*Fake)(nil)
)
