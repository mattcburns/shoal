// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
)

// FirmwarePushClient streams a firmware image to the BMC.
// The reader is copied once. Callers should pass an os.File for on-disk blobs.
type FirmwarePushClient interface {
	PushFirmware(ctx context.Context, body io.Reader, size int64, filename string, targets []string) (taskURI string, err error)
}

type rfUpdatePush struct {
	MultipartHttpPushUri string `json:"MultipartHttpPushUri"`
	HttpPushUri          string `json:"HttpPushUri"`
}

// PushFirmware prefers MultipartHttpPushUri and falls back to HttpPushUri.
// Multipart is streamed (chunked). HttpPushUri sets Content-Length when size >= 0.
func (c *client) PushFirmware(ctx context.Context, body io.Reader, size int64, filename string, targets []string) (string, error) {
	api, err := c.apiClient()
	if err != nil {
		return "", err
	}
	path := c.root.UpdateService.ODataID
	if path == "" {
		path = "/redfish/v1/UpdateService"
	}
	var svc rfUpdatePush
	if err := api.getJSON(path, &svc); err != nil {
		return "", fmt.Errorf("redfish: read UpdateService: %w", err)
	}
	filename = cleanPushName(filename)
	targets = cleanTargets(targets)
	if uri := strings.TrimSpace(svc.MultipartHttpPushUri); uri != "" {
		return c.pushMultipart(ctx, api, uri, body, filename, targets)
	}
	if uri := strings.TrimSpace(svc.HttpPushUri); uri != "" {
		return c.pushOctet(ctx, api, uri, body, size)
	}
	return "", fmt.Errorf("redfish: UpdateService has no MultipartHttpPushUri or HttpPushUri")
}

func (c *client) pushMultipart(ctx context.Context, api *rfAPI, uri string, body io.Reader, filename string, targets []string) (string, error) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()
	go func() {
		var werr error
		defer func() {
			if cerr := mw.Close(); werr == nil {
				werr = cerr
			}
			_ = pw.CloseWithError(werr)
		}()
		params := map[string]any{}
		if len(targets) > 0 {
			params["Targets"] = targets
		}
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", `form-data; name="UpdateParameters"`)
		hdr.Set("Content-Type", "application/json")
		part, err := mw.CreatePart(hdr)
		if err != nil {
			werr = err
			return
		}
		if err := json.NewEncoder(part).Encode(params); err != nil {
			werr = err
			return
		}
		fw, err := mw.CreateFormFile("UpdateFile", filename)
		if err != nil {
			werr = err
			return
		}
		if _, err := io.Copy(fw, body); err != nil {
			werr = err
		}
	}()
	status, header, raw, err := api.postReader(ctx, uri, contentType, pr, -1)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("redfish: push firmware: HTTP %d", status)
	}
	return taskURIFrom(header, raw), nil
}

func (c *client) pushOctet(ctx context.Context, api *rfAPI, uri string, body io.Reader, size int64) (string, error) {
	status, header, raw, err := api.postReader(ctx, uri, "application/octet-stream", body, size)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("redfish: push firmware: HTTP %d", status)
	}
	return taskURIFrom(header, raw), nil
}

func (a *rfAPI) postReader(ctx context.Context, path, contentType string, body io.Reader, size int64) (int, http.Header, []byte, error) {
	if ctx == nil {
		ctx = a.ctx
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.resolve(path), body)
	if err != nil {
		return 0, nil, nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", contentType)
	if a.sessionToken != "" {
		req.Header.Set("X-Auth-Token", a.sessionToken)
	} else if a.basicAuth && a.username != "" {
		req.SetBasicAuth(a.username, a.password)
	}
	if err := a.acquire(); err != nil {
		return 0, nil, nil, err
	}
	resp, err := a.httpClient.Do(req)
	a.release()
	if err != nil {
		return 0, nil, nil, fmt.Errorf("redfish: push firmware: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, fmt.Errorf("redfish: push firmware: read response")
	}
	return resp.StatusCode, resp.Header, raw, nil
}

func taskURIFrom(header http.Header, raw []byte) string {
	if header != nil {
		if loc := header.Get("Location"); loc != "" {
			if u, err := url.ParseRequestURI(loc); err == nil && strings.HasPrefix(u.Path, "/redfish") {
				return u.RequestURI()
			}
			if strings.HasPrefix(loc, "/redfish") {
				return loc
			}
		}
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		if id, _ := m["@odata.id"].(string); strings.HasPrefix(id, "/redfish") {
			return id
		}
	}
	return ""
}

func cleanPushName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, `\`, "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if name == "" || name == "." || name == ".." {
		return "firmware.bin"
	}
	return name
}

var (
	_ FirmwarePushClient = (*client)(nil)
	_ FirmwarePushClient = (*Fake)(nil)
)

func cleanTargets(in []string) []string {
	var out []string
	for _, t := range in {
		t = strings.TrimSpace(t)
		if strings.HasPrefix(t, "/redfish/") {
			out = append(out, t)
		}
	}
	return out
}
