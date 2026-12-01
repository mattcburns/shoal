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

// FirmwarePusher is an optional capability implemented by open BMC clients
// that support Redfish UpdateService push-mode firmware uploads
// (MultipartHttpPushUri preferred, falling back to HttpPushUri).
type FirmwarePusher interface {
	PushFirmware(ctx context.Context, r io.Reader, size int64, targets []string) (taskURI string, err error)
}

const pushStreamBufBytes = 64 * 1024 // ~64 KiB copy buffer; constant memory well under 1 MiB

// PushFirmware streams a firmware image from r to the BMC's Redfish UpdateService,
// preferring MultipartHttpPushUri and falling back to HttpPushUri.
// It returns the resulting Redfish Task URI (from Location header or response body),
// or "" if the BMC accepted the upload without returning a task URI.
func (c *client) PushFirmware(ctx context.Context, r io.Reader, size int64, targets []string) (string, error) {
	if r == nil {
		return "", fmt.Errorf("redfish: push-firmware: image reader is required")
	}
	api, err := c.apiClient()
	if err != nil {
		return "", err
	}

	usPath := strings.TrimSpace(c.root.UpdateService.ODataID)
	if usPath == "" {
		usPath = "/redfish/v1/UpdateService"
	}
	usPath, err = validateRedfishSubPath(usPath)
	if err != nil {
		return "", err
	}

	var usDoc struct {
		MultipartHttpPushUri string `json:"MultipartHttpPushUri"`
		HttpPushUri          string `json:"HttpPushUri"`
	}
	usRes, err := doRawOnce(ctx, api, http.MethodGet, usPath, nil, nil)
	if err != nil {
		return "", scrubErr(fmt.Errorf("redfish: push-firmware: read %s: %w", usPath, err), api.password)
	}
	if usRes.StatusCode < 200 || usRes.StatusCode >= 300 {
		return "", pushStatusError(http.MethodGet, usPath, usRes.StatusCode, usRes.BodyText, api.password)
	}
	if usRes.BodyJSON != nil {
		if raw, merr := json.Marshal(usRes.BodyJSON); merr == nil {
			_ = json.Unmarshal(raw, &usDoc)
		}
	}

	multipartURI := strings.TrimSpace(usDoc.MultipartHttpPushUri)
	httpPushURI := strings.TrimSpace(usDoc.HttpPushUri)
	if multipartURI == "" && httpPushURI == "" {
		return "", fmt.Errorf("redfish: push-firmware: UpdateService advertises neither MultipartHttpPushUri nor HttpPushUri")
	}

	// Build a streaming-safe HTTP client reusing the BMC's TLS transport without
	// the short RequestTimeout so multi-minute firmware uploads are governed by ctx.
	streamClient := &http.Client{
		Transport: api.httpClient.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	var (
		pushPath    string
		req         *http.Request
		pipeReader  *io.PipeReader
		pipeDone    chan struct{}
	)

	if multipartURI != "" {
		pushPath, err = validateRedfishSubPath(multipartURI)
		if err != nil {
			return "", fmt.Errorf("redfish: push-firmware: invalid MultipartHttpPushUri: %w", err)
		}
		pr, pw := io.Pipe()
		pipeReader = pr
		pipeDone = make(chan struct{})
		mw := multipart.NewWriter(pw)
		contentType := mw.FormDataContentType()

		go func() {
			defer close(pipeDone)
			paramsPayload, merr := json.Marshal(struct {
				Targets []string `json:"Targets,omitempty"`
			}{Targets: targets})
			if merr != nil {
				_ = pw.CloseWithError(fmt.Errorf("redfish: push-firmware: encode UpdateParameters: %w", merr))
				return
			}
			ph := make(textproto.MIMEHeader)
			ph.Set("Content-Disposition", `form-data; name="UpdateParameters"`)
			ph.Set("Content-Type", "application/json")
			pwPart, perr := mw.CreatePart(ph)
			if perr != nil {
				_ = pw.CloseWithError(perr)
				return
			}
			if _, werr := pwPart.Write(paramsPayload); werr != nil {
				_ = pw.CloseWithError(werr)
				return
			}

			filePart, ferr := mw.CreateFormFile("UpdateFile", "firmware.bin")
			if ferr != nil {
				_ = pw.CloseWithError(ferr)
				return
			}
			buf := make([]byte, pushStreamBufBytes)
			if _, cerr := io.CopyBuffer(filePart, r, buf); cerr != nil {
				_ = pw.CloseWithError(cerr)
				return
			}
			if cerr := mw.Close(); cerr != nil {
				_ = pw.CloseWithError(cerr)
				return
			}
			_ = pw.Close()
		}()

		req, err = http.NewRequestWithContext(ctx, http.MethodPost, api.resolve(pushPath), pr)
		if err != nil {
			_ = pr.Close()
			<-pipeDone
			return "", scrubErr(err, api.password)
		}
		req.Header.Set("Content-Type", contentType)
	} else {
		pushPath, err = validateRedfishSubPath(httpPushURI)
		if err != nil {
			return "", fmt.Errorf("redfish: push-firmware: invalid HttpPushUri: %w", err)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, api.resolve(pushPath), r)
		if err != nil {
			return "", scrubErr(err, api.password)
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		if size >= 0 {
			req.ContentLength = size
		}
	}

	req.Header.Set("Accept", "application/json")
	if api.sessionToken != "" {
		req.Header.Set("X-Auth-Token", api.sessionToken)
	} else if api.basicAuth && api.username != "" {
		req.SetBasicAuth(api.username, api.password)
	}

	if err := api.acquire(); err != nil {
		if pipeReader != nil {
			_ = pipeReader.Close()
			<-pipeDone
		}
		return "", err
	}
	resp, doErr := streamClient.Do(req)
	api.release()
	if pipeReader != nil {
		_ = pipeReader.Close()
		<-pipeDone
	}
	if doErr != nil {
		return "", scrubErr(fmt.Errorf("redfish: push-firmware POST %s: %w", pushPath, doErr), api.password)
	}
	defer resp.Body.Close()

	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return "", scrubErr(fmt.Errorf("redfish: push-firmware read response: %w", readErr), api.password)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", pushStatusError(http.MethodPost, pushPath, resp.StatusCode, string(rawBody), api.password)
	}

	return extractPushTaskURI(resp.Header.Get("Location"), rawBody), nil
}

func extractPushTaskURI(location string, rawBody []byte) string {
	if loc := strings.TrimSpace(location); loc != "" {
		if u, err := url.ParseRequestURI(loc); err == nil && strings.HasPrefix(u.Path, "/redfish") {
			return u.RequestURI()
		}
		if strings.HasPrefix(loc, "/redfish") {
			return loc
		}
	}
	if len(bytes.TrimSpace(rawBody)) == 0 {
		return ""
	}
	var doc map[string]any
	if err := json.Unmarshal(rawBody, &doc); err != nil {
		return ""
	}
	if tm, _ := doc["TaskMonitor"].(string); strings.HasPrefix(tm, "/redfish") {
		return tm
	}
	if id, _ := doc["@odata.id"].(string); strings.HasPrefix(id, "/redfish") {
		if odataType, _ := doc["@odata.type"].(string); strings.Contains(odataType, "Task") || strings.Contains(id, "/Task") || strings.Contains(id, "/Jobs/") {
			return id
		}
	}
	return ""
}

func pushStatusError(method, path string, status int, body, secret string) error {
	snippet := strings.TrimSpace(body)
	if len(snippet) > 512 {
		snippet = snippet[:512] + "...(truncated)"
	}
	if secret != "" {
		snippet = strings.ReplaceAll(snippet, secret, "[REDACTED]")
	}
	hint := ""
	switch status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotImplemented:
		hint = " (BMC rejected OOB firmware push; if this is an unlicensed BMC such as Supermicro without SFT-OOB-LIC, fall back to guest.boot-live in-band)"
	}
	if snippet != "" {
		return fmt.Errorf("redfish: push-firmware %s %s returned HTTP %d: %s%s", method, path, status, snippet, hint)
	}
	return fmt.Errorf("redfish: push-firmware %s %s returned HTTP %d%s", method, path, status, hint)
}

var _ FirmwarePusher = (*client)(nil)
