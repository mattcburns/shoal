// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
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

type PushFirmwareRequest struct {
	PushURI       string
	ForceRaw      bool
	Filename      string
	Data          io.Reader
	ContentLength int64
	Targets       []string
	ApplyTime     string
}

type PushFirmwareClient interface {
	PushFirmware(ctx context.Context, req PushFirmwareRequest) (RawHTTPResponse, error)
}

func (c *client) PushFirmware(ctx context.Context, req PushFirmwareRequest) (RawHTTPResponse, error) {
	if req.Data == nil {
		return RawHTTPResponse{}, fmt.Errorf("redfish: firmware stream is required")
	}
	api, err := c.apiClient()
	if err != nil {
		return RawHTTPResponse{}, err
	}

	pushURI := strings.TrimSpace(req.PushURI)
	useMultipart := !req.ForceRaw
	if pushURI == "" {
		var us struct {
			MultipartHTTPPushURI string `json:"MultipartHttpPushUri"`
			HTTPPushURI          string `json:"HttpPushUri"`
		}
		if err := api.getJSON(ctx, "/redfish/v1/UpdateService", &us); err != nil {
			return RawHTTPResponse{}, fmt.Errorf("redfish: discover UpdateService push URI: %w", err)
		}
		switch {
		case req.ForceRaw && strings.TrimSpace(us.HTTPPushURI) != "":
			pushURI = strings.TrimSpace(us.HTTPPushURI)
			useMultipart = false
		case strings.TrimSpace(us.MultipartHTTPPushURI) != "":
			pushURI = strings.TrimSpace(us.MultipartHTTPPushURI)
			useMultipart = true
		case strings.TrimSpace(us.HTTPPushURI) != "":
			pushURI = strings.TrimSpace(us.HTTPPushURI)
			useMultipart = false
		default:
			return RawHTTPResponse{}, fmt.Errorf("redfish: UpdateService exposes neither MultipartHttpPushUri nor HttpPushUri")
		}
	}

	subPath, err := validateRedfishSubPath(pushURI)
	if err != nil {
		return RawHTTPResponse{}, err
	}

	filename := strings.TrimSpace(req.Filename)
	if filename == "" {
		filename = "firmware.bin"
	}

	var httpReq *http.Request
	var pipeErrCh chan error
	if useMultipart {
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		pipeErrCh = make(chan error, 1)
		go func() {
			var gerr error
			defer func() {
				if cerr := mw.Close(); gerr == nil && cerr != nil {
					gerr = cerr
				}
				_ = pw.CloseWithError(gerr)
				pipeErrCh <- gerr
			}()
			if len(req.Targets) > 0 || strings.TrimSpace(req.ApplyTime) != "" {
				params := make(map[string]any)
				if len(req.Targets) > 0 {
					params["Targets"] = req.Targets
				}
				if at := strings.TrimSpace(req.ApplyTime); at != "" {
					params["@Redfish.OperationApplyTime"] = at
				}
				rawParams, merr := json.Marshal(params)
				if merr != nil {
					gerr = merr
					return
				}
				hdr := make(textproto.MIMEHeader)
				hdr.Set("Content-Disposition", `form-data; name="UpdateParameters"`)
				hdr.Set("Content-Type", "application/json")
				pwPart, perr := mw.CreatePart(hdr)
				if perr != nil {
					gerr = perr
					return
				}
				if _, werr := pwPart.Write(rawParams); werr != nil {
					gerr = werr
					return
				}
			}
			part, perr := mw.CreateFormFile("UpdateFile", filename)
			if perr != nil {
				gerr = perr
				return
			}
			buf := make([]byte, 256<<10)
			if _, cerr := io.CopyBuffer(part, req.Data, buf); cerr != nil {
				gerr = cerr
				return
			}
		}()

		httpReq, err = http.NewRequestWithContext(ctx, http.MethodPost, api.resolve(subPath), pr)
		if err != nil {
			_ = pr.Close()
			return RawHTTPResponse{}, err
		}
		httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	} else {
		httpReq, err = http.NewRequestWithContext(ctx, http.MethodPost, api.resolve(subPath), req.Data)
		if err != nil {
			return RawHTTPResponse{}, err
		}
		httpReq.Header.Set("Content-Type", "application/octet-stream")
		if req.ContentLength >= 0 {
			httpReq.ContentLength = req.ContentLength
		}
	}

	httpReq.Header.Set("Accept", "application/json")
	if api.sessionToken != "" {
		httpReq.Header.Set("X-Auth-Token", api.sessionToken)
	} else if api.basicAuth && api.username != "" {
		httpReq.SetBasicAuth(api.username, api.password)
	}

	if err := api.acquire(ctx); err != nil {
		return RawHTTPResponse{}, err
	}
	resp, err := api.httpClient.Do(httpReq)
	api.release()
	if err != nil {
		return RawHTTPResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if pipeErrCh != nil {
		if perr := <-pipeErrCh; perr != nil {
			return RawHTTPResponse{}, fmt.Errorf("redfish: stream multipart firmware: %w", perr)
		}
	}

	return parseRawHTTPResponse(resp)
}

func parseRawHTTPResponse(resp *http.Response) (RawHTTPResponse, error) {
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

func (f *Fake) PushFirmware(_ context.Context, req PushFirmwareRequest) (RawHTTPResponse, error) {
	var n int64
	if req.Data != nil {
		n, _ = io.Copy(io.Discard, req.Data)
	}
	pushURI := strings.TrimSpace(req.PushURI)
	useMultipart := !req.ForceRaw
	if pushURI == "" {
		if req.ForceRaw {
			pushURI = "/redfish/v1/UpdateService/FirmwareInventory"
			useMultipart = false
		} else {
			pushURI = "/redfish/v1/UpdateService/upload"
			useMultipart = true
		}
	}
	f.mu.Lock()
	f.LastPushURI = pushURI
	f.LastPushFilename = req.Filename
	f.LastPushMultipart = useMultipart
	f.LastPushTargets = append([]string(nil), req.Targets...)
	f.LastPushBytes = n
	f.mu.Unlock()
	return RawHTTPResponse{
		StatusCode: http.StatusAccepted,
		TaskURI:    "/redfish/v1/TaskService/Tasks/1",
		BodyJSON: map[string]any{
			"@odata.id":   "/redfish/v1/TaskService/Tasks/1",
			"@odata.type": "#Task.v1_4_3.Task",
			"TaskState":   "Running",
		},
	}, nil
}

var (
	_ PushFirmwareClient = (*client)(nil)
	_ PushFirmwareClient = (*Fake)(nil)
)
