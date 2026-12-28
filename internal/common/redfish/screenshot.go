// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

type ScreenshotKind string

const (
	ScreenshotCurrent   ScreenshotKind = "current"
	ScreenshotLastCrash ScreenshotKind = "last_crash"
)

type VendorID string

const (
	VendorUnknown    VendorID = "unknown"
	VendorDell       VendorID = "dell"
	VendorSupermicro VendorID = "supermicro"
	VendorHPE        VendorID = "hpe"
)

var defaultScreenshotResponseFields = []string{
	"ServerScreenShot", "server_screenshot", "Image", "Data", "Base64Image", "Screenshot",
}

var defaultScreenshotDownloadFields = []string{
	"@odata.id", "Download", "URI", "Url", "url", "Location",
}

type CaptureDebugStep struct {
	At          time.Time `json:"at"`
	Phase       string    `json:"phase"`
	Vendor      string    `json:"vendor,omitempty"`
	Method      string    `json:"method,omitempty"`
	URL         string    `json:"url,omitempty"`
	StatusCode  int       `json:"status_code,omitempty"`
	OK          bool      `json:"ok"`
	Message     string    `json:"message"`
	BodyPreview string    `json:"body_preview,omitempty"`
	ElapsedMS   int64     `json:"elapsed_ms,omitempty"`
}

type Screenshot struct {
	Image     []byte             `json:"image_base64,omitempty"`
	MediaType string             `json:"media_type,omitempty"`
	Vendor    VendorID           `json:"vendor,omitempty"`
	Kind      ScreenshotKind     `json:"kind,omitempty"`
	Source    string             `json:"source,omitempty"`
	Debug     []CaptureDebugStep `json:"debug,omitempty"`
}

func (c *client) CaptureScreenshot(ctx context.Context, systemID string, kind ScreenshotKind) (Screenshot, error) {
	if kind == "" {
		kind = ScreenshotCurrent
	}
	var dbg []CaptureDebugStep
	add := func(step CaptureDebugStep) {
		if step.At.IsZero() {
			step.At = time.Now().UTC()
		}
		if len(step.BodyPreview) > 400 {
			step.BodyPreview = step.BodyPreview[:400] + "…"
		}
		dbg = append(dbg, step)
	}

	if systemID == "" {
		systems, lerr := c.ListSystems(ctx)
		if lerr != nil {
			add(CaptureDebugStep{Phase: "detect", OK: false, Message: "list systems: " + lerr.Error()})
			return Screenshot{Debug: dbg}, lerr
		}
		if len(systems) == 0 {
			add(CaptureDebugStep{Phase: "detect", OK: false, Message: "no systems"})
			return Screenshot{Debug: dbg}, fmt.Errorf("redfish: no systems")
		}
		systemID = systems[0].ID
		add(CaptureDebugStep{
			Phase: "detect", OK: true,
			Message: fmt.Sprintf("system_id empty; using first of %d systems id=%s name=%s", len(systems), systems[0].ID, systems[0].Name),
		})
	}
	sys, err := c.computerSystem(ctx, systemID)
	if err != nil {
		add(CaptureDebugStep{Phase: "detect", OK: false, Message: "get system: " + err.Error()})
		return Screenshot{Debug: dbg}, err
	}
	add(CaptureDebugStep{
		Phase:   "detect",
		OK:      true,
		Message: fmt.Sprintf("system id=%s name=%s manufacturer=%s model=%s", sys.ID, sys.Name, sys.Manufacturer, sys.Model),
	})

	managers, err := c.managers(ctx)
	if err != nil {
		add(CaptureDebugStep{Phase: "detect", OK: false, Message: "list managers: " + err.Error()})
	} else {
		for _, m := range managers {
			add(CaptureDebugStep{
				Phase:   "detect",
				OK:      true,
				Message: fmt.Sprintf("manager id=%s name=%s model=%s odata=%s", m.ID, m.Name, m.Model, m.ODataID),
			})
		}
	}

	match, vendor := c.matchProfile(sys, managers)
	add(CaptureDebugStep{
		Phase:   "detect",
		Vendor:  string(vendor),
		OK:      true,
		Message: fmt.Sprintf("matched vendor_profile=%s layer=%s vendor=%s", match.Matched.ID, match.Matched.Layer, vendor),
	})

	steps := match.Profile.Screenshot.Current
	if kind == ScreenshotLastCrash {
		steps = match.Profile.Screenshot.LastCrash
	}
	if len(steps) == 0 {
		add(CaptureDebugStep{
			Phase:   "probe",
			Vendor:  string(vendor),
			OK:      false,
			Message: fmt.Sprintf("vendor profile %q has no screenshot adapter for kind %q; use -file for operator capture", match.Profile.ID, kind),
		})
		return Screenshot{Debug: dbg, Vendor: vendor, Kind: kind},
			fmt.Errorf("redfish: screenshot unsupported for vendor %q (profile %q)\n%s", vendor, match.Profile.ID, formatDebug(dbg))
	}

	shot, err := c.captureWithProfile(ctx, sys, managers, match.Profile.ID, vendor, kind, steps, add)
	shot.Debug = dbg
	if err != nil {
		return shot, fmt.Errorf("%w\n%s", err, formatDebug(dbg))
	}
	return shot, nil
}

func detectVendor(parts ...string) VendorID {
	joined := strings.Join(parts, " ")
	res := profiles.DefaultRegistry().Match(profiles.Fingerprint{
		Manufacturer: joined,
		ManagerNames: parts,
	})
	return vendorIDForProfile(res.Profile)
}

func (c *client) captureWithProfile(
	ctx context.Context,
	sys *rfComputerSystem,
	managers []*rfManager,
	profileID string,
	vendor VendorID,
	kind ScreenshotKind,
	steps []profiles.ScreenshotStep,
	add func(CaptureDebugStep),
) (Screenshot, error) {
	api, err := c.apiClient()
	if err != nil {
		return Screenshot{Vendor: vendor, Kind: kind}, err
	}
	if len(managers) == 0 {
		managers = []*rfManager{nil}
	}
	var lastErr error
	for _, m := range managers {
		vars := profiles.TemplateVars{
			System:   sys.ODataID,
			SystemID: sys.ID,
		}
		mgrBase := ""
		if m != nil {
			vars.Manager = m.ODataID
			vars.ManagerID = m.ID
			mgrBase = strings.TrimSuffix(m.ODataID, "/")
		}
		for _, step := range steps {
			method := strings.ToUpper(strings.TrimSpace(step.Method))
			if method == "" {
				method = http.MethodPost
			}
			respFields := step.ResponseFields
			if len(respFields) == 0 {
				respFields = defaultScreenshotResponseFields
			}
			dlFields := step.DownloadURLFields
			if len(dlFields) == 0 {
				dlFields = defaultScreenshotDownloadFields
			}
			srcName := step.Source
			if srcName == "" {
				srcName = profileID + "_screenshot"
			}
			for _, tpl := range step.Paths {
				targetURL, ok := profiles.ExpandPath(tpl, vars)
				if !ok {
					continue
				}
				start := time.Now()
				add(CaptureDebugStep{
					Phase:   "request",
					Vendor:  string(vendor),
					Method:  method,
					URL:     targetURL,
					Message: "screenshot step " + srcName,
				})
				var resp *http.Response
				if method == http.MethodGet {
					resp, err = api.Get(ctx, targetURL)
				} else {
					payload := step.Body
					if payload == nil {
						payload = map[string]any{}
					}
					resp, err = api.Post(ctx, targetURL, payload)
				}
				elapsed := time.Since(start).Milliseconds()
				if err != nil {
					statusCode := 0
					preview := ""
					if httpErr, ok := errors.AsType[*rfHTTPError](err); ok {
						statusCode = httpErr.StatusCode
						preview = sanitizePreview(httpErr.Body)
					}
					add(CaptureDebugStep{
						Phase: "request", Vendor: string(vendor), Method: method, URL: targetURL,
						StatusCode: statusCode, OK: false, Message: err.Error(), BodyPreview: preview, ElapsedMS: elapsed,
					})
					lastErr = err
					continue
				}
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
				_ = resp.Body.Close()
				preview := sanitizePreview(string(body))
				add(CaptureDebugStep{
					Phase: "request", Vendor: string(vendor), Method: method, URL: targetURL,
					StatusCode: resp.StatusCode, OK: true,
					Message: http.StatusText(resp.StatusCode), BodyPreview: preview, ElapsedMS: elapsed,
				})
				img, mt, perr := parseImagePayloadWithFields(body, resp.Header.Get("Content-Type"), respFields)
				if perr == nil && len(img) > 0 {
					add(CaptureDebugStep{
						Phase: "parse", Vendor: string(vendor), OK: true,
						Message: fmt.Sprintf("decoded image bytes=%d media_type=%s", len(img), mt),
					})
					return Screenshot{
						Image: img, MediaType: mt, Vendor: vendor, Kind: kind,
						Source: srcName,
					}, nil
				}
				downloadURL := extractDownloadURLWithFields(body, mgrBase, dlFields)
				if downloadURL == "" && step.FallbackDownloadPath != "" {
					if expanded, ok := profiles.ExpandPath(step.FallbackDownloadPath, vars); ok {
						downloadURL = expanded
					}
				}
				if downloadURL == "" {
					add(CaptureDebugStep{
						Phase: "parse", Vendor: string(vendor), OK: false,
						Message: perr.Error(), BodyPreview: preview,
					})
					lastErr = perr
					continue
				}
				start2 := time.Now()
				add(CaptureDebugStep{
					Phase: "request", Vendor: string(vendor), Method: http.MethodGet, URL: downloadURL,
					Message: "download " + srcName,
				})
				dresp, derr := api.Get(ctx, downloadURL)
				elapsed2 := time.Since(start2).Milliseconds()
				if derr != nil {
					statusCode := 0
					dpreview := ""
					if httpErr, ok := errors.AsType[*rfHTTPError](derr); ok {
						statusCode = httpErr.StatusCode
						dpreview = sanitizePreview(httpErr.Body)
					}
					add(CaptureDebugStep{
						Phase: "request", Vendor: string(vendor), Method: http.MethodGet, URL: downloadURL,
						StatusCode: statusCode, OK: false, Message: derr.Error(), BodyPreview: dpreview, ElapsedMS: elapsed2,
					})
					lastErr = derr
					continue
				}
				dbody, _ := io.ReadAll(io.LimitReader(dresp.Body, 4<<20))
				_ = dresp.Body.Close()
				dpreview := sanitizePreview(string(dbody))
				add(CaptureDebugStep{
					Phase: "request", Vendor: string(vendor), Method: http.MethodGet, URL: downloadURL,
					StatusCode: dresp.StatusCode, OK: true,
					Message: http.StatusText(dresp.StatusCode), BodyPreview: dpreview, ElapsedMS: elapsed2,
				})
				img, mt, perr = parseImagePayloadWithFields(dbody, dresp.Header.Get("Content-Type"), respFields)
				if perr != nil {
					add(CaptureDebugStep{Phase: "parse", Vendor: string(vendor), OK: false, Message: perr.Error()})
					lastErr = perr
					continue
				}
				add(CaptureDebugStep{
					Phase: "parse", Vendor: string(vendor), OK: true,
					Message: fmt.Sprintf("decoded image bytes=%d media_type=%s", len(img), mt),
				})
				return Screenshot{
					Image: img, MediaType: mt, Vendor: vendor, Kind: kind,
					Source: srcName,
				}, nil
			}
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%s screenshot: no managers or all paths failed", profileID)
	}
	add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), OK: false, Message: lastErr.Error()})
	return Screenshot{Vendor: vendor, Kind: kind}, lastErr
}

func parseImagePayload(body []byte, contentType string) (img []byte, mediaType string, err error) {
	return parseImagePayloadWithFields(body, contentType, defaultScreenshotResponseFields)
}

func parseImagePayloadWithFields(body []byte, contentType string, fields []string) (img []byte, mediaType string, err error) {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "image/jpeg") || strings.Contains(ct, "image/jpg") {
		return body, "image/jpeg", nil
	}
	if strings.Contains(ct, "image/png") {
		return body, "image/png", nil
	}
	if len(body) >= 3 && body[0] == 0xff && body[1] == 0xd8 {
		return body, "image/jpeg", nil
	}
	if len(body) >= 4 && body[0] == 0x89 && body[1] == 'P' && body[2] == 'N' && body[3] == 'G' {
		return body, "image/png", nil
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err == nil {
		for _, key := range fields {
			v, ok := m[key].(string)
			if !ok || v == "" {
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				raw, err = base64.RawStdEncoding.DecodeString(v)
			}
			if err != nil {
				return nil, "", fmt.Errorf("base64 decode %s: %w", key, err)
			}
			mt := "image/jpeg"
			if len(raw) >= 4 && raw[0] == 0x89 {
				mt = "image/png"
			}
			return raw, mt, nil
		}
	}
	return nil, "", fmt.Errorf("no image payload in response (content-type=%q bytes=%d)", contentType, len(body))
}

func extractDownloadURLWithFields(body []byte, managerBase string, fields []string) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return ""
	}
	for _, key := range fields {
		if v, ok := m[key].(string); ok && v != "" {
			if strings.HasPrefix(v, "http") || strings.HasPrefix(v, "/") {
				return v
			}
			if managerBase != "" {
				return managerBase + "/" + strings.TrimPrefix(v, "/")
			}
			return "/" + strings.TrimPrefix(v, "/")
		}
	}
	return ""
}

func sanitizePreview(s string) string {
	lower := strings.ToLower(s)
	for _, bad := range []string{"password", "passwd", "secret", "token", "authorization"} {
		if strings.Contains(lower, bad) {
			return "[redacted: body contained sensitive key]"
		}
	}
	s = string(bytes.Join(bytes.Fields([]byte(s)), []byte(" ")))
	if len(s) > 400 {
		return s[:400] + "…"
	}
	return s
}

func formatDebug(steps []CaptureDebugStep) string {
	var b strings.Builder
	b.WriteString("screenshot debug:\n")
	for i, s := range steps {
		fmt.Fprintf(&b, "  %d. [%s] ok=%v", i+1, s.Phase, s.OK)
		if s.Vendor != "" {
			fmt.Fprintf(&b, " vendor=%s", s.Vendor)
		}
		if s.Method != "" {
			fmt.Fprintf(&b, " %s", s.Method)
		}
		if s.URL != "" {
			fmt.Fprintf(&b, " %s", s.URL)
		}
		if s.StatusCode != 0 {
			fmt.Fprintf(&b, " status=%d", s.StatusCode)
		}
		if s.Message != "" {
			fmt.Fprintf(&b, " — %s", s.Message)
		}
		if s.BodyPreview != "" {
			fmt.Fprintf(&b, " body=%q", s.BodyPreview)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
