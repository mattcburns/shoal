// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const maxCollectionPages = 1000

type rfAPI struct {
	httpClient *http.Client
	baseURL    string
	username   string
	password   string
	basicAuth  bool

	sessionToken string
	sessionPath  string

	sem chan struct{}
}

func newRFAPI(httpClient *http.Client, baseURL, username, password string, basicAuth bool, maxConcurrent int) (*rfAPI, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("redfish: parse BaseURL: %w", err)
	}
	if maxConcurrent <= 0 {
		maxConcurrent = 1
	}
	return &rfAPI{
		httpClient: httpClient,
		baseURL:    strings.TrimSuffix(u.String(), "/"),
		username:   username,
		password:   password,
		basicAuth:  basicAuth,
		sem:        make(chan struct{}, maxConcurrent),
	}, nil
}

func (a *rfAPI) resolve(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return a.baseURL + path
}

func (a *rfAPI) Get(ctx context.Context, path string) (*http.Response, error) {
	return a.do(ctx, http.MethodGet, path, nil, nil)
}

func (a *rfAPI) Post(ctx context.Context, path string, payload any) (*http.Response, error) {
	return a.do(ctx, http.MethodPost, path, payload, nil)
}

func (a *rfAPI) Patch(ctx context.Context, path string, payload any) (*http.Response, error) {
	resp, err := a.do(ctx, http.MethodPatch, path, payload, nil)
	if err == nil {
		return resp, nil
	}
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || (httpErr.StatusCode != http.StatusPreconditionFailed && httpErr.StatusCode != http.StatusPreconditionRequired) {
		return nil, err
	}
	getResp, gerr := a.Get(ctx, path)
	if gerr != nil {
		return nil, err
	}
	etag := strings.TrimSpace(getResp.Header.Get("ETag"))
	_ = getResp.Body.Close()
	if etag == "" {
		return nil, err
	}
	return a.do(ctx, http.MethodPatch, path, payload, map[string]string{"If-Match": etag})
}

func (a *rfAPI) Delete(ctx context.Context, path string) (*http.Response, error) {
	return a.do(ctx, http.MethodDelete, path, nil, nil)
}

func (a *rfAPI) acquire(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case a.sem <- struct{}{}:
		return nil
	}
}

func (a *rfAPI) release() { <-a.sem }

func (a *rfAPI) do(ctx context.Context, method, path string, payload any, extraHeaders map[string]string) (*http.Response, error) {
	if path == "" {
		return nil, fmt.Errorf("redfish: unable to execute request, no target provided")
	}
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("redfish: encode request body: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.resolve(path), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	if a.sessionToken != "" {
		req.Header.Set("X-Auth-Token", a.sessionToken)
	} else if a.basicAuth && a.username != "" {
		req.SetBasicAuth(a.username, a.password)
	}

	if err := a.acquire(ctx); err != nil {
		return nil, err
	}
	resp, err := a.httpClient.Do(req)
	a.release()
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent:
		return resp, nil
	default:
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		return nil, newHTTPError(method, req.URL.String(), resp.StatusCode, errBody)
	}
}

func (a *rfAPI) getJSON(ctx context.Context, path string, out any) error {
	resp, err := a.Get(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("redfish: decode %s: %w", path, err)
	}
	return nil
}

func (a *rfAPI) createSession(ctx context.Context, sessionsLink, username, password string) error {
	if sessionsLink == "" {
		return fmt.Errorf("redfish: service root did not advertise a Sessions link (Links.Sessions)")
	}
	resp, err := a.Post(ctx, sessionsLink, map[string]string{"UserName": username, "Password": password})
	if err != nil {
		return fmt.Errorf("redfish: create session: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	token := resp.Header.Get("X-Auth-Token")
	if token == "" {
		return fmt.Errorf("redfish: create session: no X-Auth-Token in response")
	}
	a.sessionToken = token
	if loc := resp.Header.Get("Location"); loc != "" {
		if u, err := url.ParseRequestURI(loc); err == nil {
			loc = u.RequestURI()
		}
		a.sessionPath = loc
	}
	return nil
}

func (a *rfAPI) logout(ctx context.Context) {
	if a == nil || a.sessionPath == "" {
		return
	}
	if resp, err := a.Delete(ctx, a.sessionPath); err == nil {
		_ = resp.Body.Close()
	}
}

type HTTPError struct {
	Method     string
	URL        string
	StatusCode int
	MessageID  string
	Message    string
	Resolution string
	Body       string
}

func newHTTPError(method, rawURL string, status int, body []byte) *HTTPError {
	he := &HTTPError{
		Method:     method,
		URL:        rawURL,
		StatusCode: status,
		Body:       string(body),
	}
	var env struct {
		Error struct {
			Code         string `json:"code"`
			Message      string `json:"message"`
			ExtendedInfo []struct {
				MessageID  string `json:"MessageId"`
				Message    string `json:"Message"`
				Resolution string `json:"Resolution"`
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if len(body) > 0 && json.Unmarshal(body, &env) == nil {
		if len(env.Error.ExtendedInfo) > 0 {
			info := env.Error.ExtendedInfo[0]
			he.MessageID = strings.TrimSpace(info.MessageID)
			he.Message = strings.TrimSpace(info.Message)
			he.Resolution = strings.TrimSpace(info.Resolution)
		}
		if he.MessageID == "" {
			he.MessageID = strings.TrimSpace(env.Error.Code)
		}
		if he.Message == "" {
			he.Message = strings.TrimSpace(env.Error.Message)
		}
	}
	return he
}

func (e *HTTPError) Retryable() bool {
	switch e.StatusCode {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func (e *HTTPError) Error() string {
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = strings.TrimSpace(e.Body)
	}
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	if msg == "" {
		return fmt.Sprintf("redfish: %s %s: HTTP %d", e.Method, e.URL, e.StatusCode)
	}
	if e.MessageID != "" {
		return fmt.Sprintf("redfish: %s %s: HTTP %d (%s): %s", e.Method, e.URL, e.StatusCode, e.MessageID, msg)
	}
	return fmt.Sprintf("redfish: %s %s: HTTP %d: %s", e.Method, e.URL, e.StatusCode, msg)
}

func IsUnauthorized(err error) bool {
	var httpErr *HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized
}

func fetchOne[T any](ctx context.Context, a *rfAPI, link string) (*T, error) {
	if link == "" {
		return nil, nil
	}
	var out T
	if err := a.getJSON(ctx, link, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func fetchCollectionLinks(ctx context.Context, a *rfAPI, link string) ([]string, error) {
	var out []string
	next := link
	for pages := 0; next != ""; pages++ {
		if pages >= maxCollectionPages {
			return nil, fmt.Errorf("redfish: collection %q exceeded %d pages (nextLink loop?)", link, maxCollectionPages)
		}
		var col rfCollection
		if err := a.getJSON(ctx, next, &col); err != nil {
			return nil, err
		}
		for _, m := range col.Members {
			if m.ODataID != "" {
				out = append(out, m.ODataID)
			}
		}
		next = col.NextLink
	}
	return out, nil
}

func fetchCollection[T any](ctx context.Context, a *rfAPI, link string) ([]*T, error) {
	if link == "" {
		return nil, nil
	}
	links, err := fetchCollectionLinks(ctx, a, link)
	if err != nil {
		return nil, err
	}
	out := make([]*T, 0, len(links))
	var firstErr error
	for _, l := range links {
		var item T
		if err := a.getJSON(ctx, l, &item); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out = append(out, &item)
	}
	return out, firstErr
}
