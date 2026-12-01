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
	"path"
	"strings"
	"time"
)

const probeLoginTimeout = 30 * time.Second

// Account is a Redfish ManagerAccount matched by UserName.
type Account struct {
	// URI is the account @odata.id.
	URI string
	// ETag is the account ETag header, or @odata.etag when the header is empty.
	ETag string
	// ID is the account Id.
	ID string
	// Username is the UserName property that matched.
	Username string
}

// AccountClient is the AccountService capability of an open BMC client.
type AccountClient interface {
	FindAccount(ctx context.Context, username string) (Account, error)
	SetAccountPassword(ctx context.Context, uri, etag, password string) error
}

// rfManagerAccount is the subset of ManagerAccount this helper reads.
type rfManagerAccount struct {
	ODataID   string `json:"@odata.id"`
	ODataETag string `json:"@odata.etag"`
	ID        string `json:"Id"`
	UserName  string `json:"UserName"`
}

// FindAccount returns the AccountService account whose UserName equals username.
// The match is exact. The client must already be open.
func (c *client) FindAccount(ctx context.Context, username string) (Account, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return Account{}, fmt.Errorf("redfish: account username is required")
	}
	api, err := c.apiClient()
	if err != nil {
		return Account{}, err
	}
	svc := strings.TrimSpace(c.root.AccountService.ODataID)
	if svc == "" {
		svc = "/redfish/v1/AccountService"
	}
	svcPath, err := canonicalRedfishPath(svc)
	if err != nil {
		return Account{}, err
	}
	body, _, err := api.getAccountOK(ctx, svcPath)
	if err != nil {
		return Account{}, err
	}
	var doc struct {
		Accounts rfLink `json:"Accounts"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return Account{}, scrubErr(fmt.Errorf("redfish: decode %s: %w", svcPath, err), api.password)
	}
	accounts := strings.TrimSpace(doc.Accounts.ODataID)
	if accounts == "" {
		accounts = joinRedfish(svcPath, "Accounts")
	}
	links, err := api.accountMembers(ctx, accounts)
	if err != nil {
		return Account{}, err
	}
	for _, link := range links {
		acctPath, err := canonicalRedfishPath(link)
		if err != nil {
			return Account{}, err
		}
		body, etag, err := api.getAccountOK(ctx, acctPath)
		if err != nil {
			return Account{}, err
		}
		var acct rfManagerAccount
		if err := json.Unmarshal(body, &acct); err != nil {
			return Account{}, scrubErr(fmt.Errorf("redfish: decode %s: %w", acctPath, err), api.password)
		}
		if acct.UserName != username {
			continue
		}
		if etag == "" {
			etag = acct.ODataETag
		}
		uri := acct.ODataID
		if uri == "" {
			uri = stripQuery(acctPath)
		}
		id := acct.ID
		if id == "" {
			id = path.Base(stripQuery(uri))
		}
		return Account{URI: uri, ETag: etag, ID: id, Username: acct.UserName}, nil
	}
	return Account{}, fmt.Errorf("redfish: account %q not found", username)
}

// SetAccountPassword PATCHes the account with {"Password": password}.
// A non-empty etag is sent as If-Match. The password is never included in the error.
func (c *client) SetAccountPassword(ctx context.Context, uri, etag, password string) error {
	if password == "" {
		return fmt.Errorf("redfish: password is required")
	}
	if strings.ContainsAny(etag, "\r\n") {
		return fmt.Errorf("redfish: invalid etag")
	}
	acctPath, err := canonicalRedfishPath(uri)
	if err != nil {
		return err
	}
	api, err := c.apiClient()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(struct {
		Password string `json:"Password"`
	}{Password: password})
	if err != nil {
		return fmt.Errorf("redfish: encode password update")
	}
	var hdr map[string]string
	if etag != "" {
		hdr = map[string]string{"If-Match": etag}
	}
	status, body, _, err := api.accountDo(ctx, http.MethodPatch, acctPath, payload, hdr)
	if err != nil {
		return scrubErr(err, password)
	}
	if status < 200 || status >= 300 {
		return accountStatusError(http.MethodPatch, acctPath, status, body, api.password, password)
	}
	return nil
}

// ProbeLogin checks cfg's Username and Password against accountURI on cfg.BaseURL,
// honoring cfg.TLSMode, cfg.CAFile, and cfg.AuthMode ("basic" default, or
// "session" with immediate session logout). Redirects are not followed.
// A 401 satisfies IsUnauthorized. The password is never included in the error.
func ProbeLogin(ctx context.Context, cfg Config, accountURI string) error {
	username := strings.TrimSpace(cfg.Username)
	if username == "" {
		return fmt.Errorf("redfish: probe: username is required")
	}
	if cfg.Password == "" {
		return fmt.Errorf("redfish: probe: password is required")
	}
	acctPath, err := probeAccountPath(accountURI)
	if err != nil {
		return err
	}
	origin, err := probeOrigin(cfg.BaseURL)
	if err != nil {
		return err
	}
	authMode := strings.ToLower(strings.TrimSpace(cfg.AuthMode))
	if authMode == "" {
		authMode = "basic"
	}
	if authMode != "basic" && authMode != "session" {
		return fmt.Errorf("redfish: probe: unknown auth mode")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	transport, err := newHTTPTransport(cfg.TLSMode, cfg.CAFile)
	if err != nil {
		return scrubErr(err, cfg.Password)
	}
	transport.DisableKeepAlives = true
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = probeLoginTimeout
	}
	httpClient := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	if authMode == "session" {
		return probeSessionLogin(ctx, httpClient, origin, acctPath, username, cfg.Password)
	}
	return probeBasicLogin(ctx, httpClient, origin+acctPath, username, cfg.Password)
}

func probeAccountPath(accountURI string) (string, error) {
	p := strings.TrimSpace(accountURI)
	if p == "" || strings.ContainsAny(p, "?#\\\x00") || strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return "", fmt.Errorf("redfish: probe: invalid account uri")
	}
	clean, err := validateRedfishSubPath(p)
	if err != nil || !strings.HasPrefix(clean, "/redfish/") {
		return "", fmt.Errorf("redfish: probe: invalid account uri")
	}
	return clean, nil
}

func probeOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return "", fmt.Errorf("redfish: probe: invalid endpoint")
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("redfish: probe: invalid endpoint")
	}
	return u.Scheme + "://" + u.Host, nil
}

func probeBasicLogin(ctx context.Context, httpClient *http.Client, accountURL, username, password string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, accountURL, nil)
	if err != nil {
		return fmt.Errorf("redfish: probe: invalid endpoint")
	}
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(username, password)
	resp, err := httpClient.Do(req)
	if err != nil {
		return scrubErr(err, password)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return accountStatusError(http.MethodGet, accountURL, resp.StatusCode, body, password)
}

func probeSessionLogin(ctx context.Context, httpClient *http.Client, origin, acctPath, username, password string) error {
	rootURL := origin + "/redfish/v1/"
	rootReq, err := http.NewRequestWithContext(ctx, http.MethodGet, rootURL, nil)
	if err != nil {
		return fmt.Errorf("redfish: probe: invalid endpoint")
	}
	rootReq.Header.Set("Accept", "application/json")
	rootResp, err := httpClient.Do(rootReq)
	if err != nil {
		return scrubErr(err, password)
	}
	rootBody, _ := io.ReadAll(io.LimitReader(rootResp.Body, 1<<20))
	_ = rootResp.Body.Close()
	if rootResp.StatusCode < 200 || rootResp.StatusCode >= 300 {
		return accountStatusError(http.MethodGet, rootURL, rootResp.StatusCode, rootBody, password)
	}
	var root rfServiceRoot
	if err := json.Unmarshal(rootBody, &root); err != nil {
		return scrubErr(fmt.Errorf("redfish: probe: decode service root: %w", err), password)
	}
	sessionsRaw := strings.TrimSpace(root.Links.Sessions.ODataID)
	if sessionsRaw == "" {
		return fmt.Errorf("redfish: service root did not advertise a Sessions link (Links.Sessions)")
	}
	sessionsPath, err := canonicalRedfishPath(sessionsRaw)
	if err != nil {
		return fmt.Errorf("redfish: probe: invalid sessions path")
	}

	loginPayload, err := json.Marshal(map[string]string{"UserName": username, "Password": password})
	if err != nil {
		return fmt.Errorf("redfish: probe: encode session login")
	}
	sessionsURL := origin + sessionsPath
	loginReq, err := http.NewRequestWithContext(ctx, http.MethodPost, sessionsURL, bytes.NewReader(loginPayload))
	if err != nil {
		return fmt.Errorf("redfish: probe: invalid endpoint")
	}
	loginReq.Header.Set("Accept", "application/json")
	loginReq.Header.Set("Content-Type", "application/json")
	loginResp, err := httpClient.Do(loginReq)
	if err != nil {
		return scrubErr(err, password)
	}
	loginBody, _ := io.ReadAll(io.LimitReader(loginResp.Body, 1<<20))
	_ = loginResp.Body.Close()
	if loginResp.StatusCode < 200 || loginResp.StatusCode >= 300 {
		return accountStatusError(http.MethodPost, sessionsURL, loginResp.StatusCode, loginBody, password)
	}
	token := strings.TrimSpace(loginResp.Header.Get("X-Auth-Token"))
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return fmt.Errorf("redfish: create session: no X-Auth-Token in response")
	}
	if loc := strings.TrimSpace(loginResp.Header.Get("Location")); loc != "" {
		if sessPath, err := canonicalRedfishPath(loc); err == nil {
			defer func() {
				delCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				delReq, derr := http.NewRequestWithContext(delCtx, http.MethodDelete, origin+sessPath, nil)
				if derr != nil {
					return
				}
				delReq.Header.Set("X-Auth-Token", token)
				if delResp, derr := httpClient.Do(delReq); derr == nil {
					_ = delResp.Body.Close()
				}
			}()
		}
	}

	accountURL := origin + acctPath
	acctReq, err := http.NewRequestWithContext(ctx, http.MethodGet, accountURL, nil)
	if err != nil {
		return fmt.Errorf("redfish: probe: invalid endpoint")
	}
	acctReq.Header.Set("Accept", "application/json")
	acctReq.Header.Set("X-Auth-Token", token)
	acctResp, err := httpClient.Do(acctReq)
	if err != nil {
		return scrubErr(err, password)
	}
	defer func() { _ = acctResp.Body.Close() }()
	acctBody, _ := io.ReadAll(io.LimitReader(acctResp.Body, 1<<20))
	if acctResp.StatusCode >= 200 && acctResp.StatusCode < 300 {
		return nil
	}
	return accountStatusError(http.MethodGet, accountURL, acctResp.StatusCode, acctBody, password, token)
}

func (a *rfAPI) accountMembers(ctx context.Context, first string) ([]string, error) {
	var out []string
	next := first
	for pages := 0; next != ""; pages++ {
		if pages >= maxCollectionPages {
			return nil, fmt.Errorf("redfish: account collection exceeded %d pages", maxCollectionPages)
		}
		acctPath, err := canonicalRedfishPath(next)
		if err != nil {
			return nil, err
		}
		body, _, err := a.getAccountOK(ctx, acctPath)
		if err != nil {
			return nil, err
		}
		var col rfCollection
		if err := json.Unmarshal(body, &col); err != nil {
			return nil, scrubErr(fmt.Errorf("redfish: decode %s: %w", acctPath, err), a.password)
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

func (a *rfAPI) getAccountOK(ctx context.Context, path string) ([]byte, string, error) {
	status, body, etag, err := a.accountDo(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, "", err
	}
	if status < 200 || status >= 300 {
		return nil, "", accountStatusError(http.MethodGet, path, status, body, a.password)
	}
	return body, etag, nil
}

// accountDo performs one authenticated Redfish call with the caller's context.
// HTTP statuses are returned to the caller. Transport errors never include a.password.
func (a *rfAPI) accountDo(ctx context.Context, method, path string, body []byte, headers map[string]string) (int, []byte, string, error) {
	if path == "" {
		return 0, nil, "", fmt.Errorf("redfish: unable to execute request, no target provided")
	}
	callCtx, cancel := joinCtx(a.ctx, ctx)
	defer cancel()
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(callCtx, method, a.resolve(path), reader)
	if err != nil {
		return 0, nil, "", scrubErr(err, a.password)
	}
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "authorization" || lk == "x-auth-token" || lk == "host" {
			continue
		}
		req.Header.Set(k, v)
	}
	if a.sessionToken != "" {
		req.Header.Set("X-Auth-Token", a.sessionToken)
	} else if a.basicAuth && a.username != "" {
		req.SetBasicAuth(a.username, a.password)
	}
	select {
	case <-callCtx.Done():
		return 0, nil, "", callCtx.Err()
	case a.sem <- struct{}{}:
	}
	defer func() { <-a.sem }()
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return 0, nil, "", scrubErr(err, a.password)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, "", scrubErr(err, a.password)
	}
	return resp.StatusCode, respBody, resp.Header.Get("ETag"), nil
}

func canonicalRedfishPath(link string) (string, error) {
	link = strings.TrimSpace(link)
	if link == "" || strings.Contains(link, "\x00") {
		return "", fmt.Errorf("redfish: invalid path")
	}
	if strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://") {
		u, err := url.Parse(link)
		if err != nil || u.User != nil {
			return "", fmt.Errorf("redfish: invalid path")
		}
		link = u.RequestURI()
	}
	return validateRedfishSubPath(link)
}

func joinRedfish(base, suffix string) string {
	return strings.TrimRight(stripQuery(base), "/") + "/" + strings.TrimLeft(suffix, "/")
}

func stripQuery(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		return p[:i]
	}
	return p
}

// joinCtx is cancelled when either parent is done.
func joinCtx(a, b context.Context) (context.Context, context.CancelFunc) {
	if a == nil {
		a = context.Background()
	}
	if b == nil {
		b = context.Background()
	}
	ctx, cancel := context.WithCancel(a)
	stop := context.AfterFunc(b, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func accountStatusError(method, rawURL string, status int, body []byte, secrets ...string) error {
	loc := rawURL
	for _, secret := range secrets {
		loc = scrubSecret(loc, secret)
	}
	// Drop userinfo if a transport URL was passed through.
	if u, err := url.Parse(loc); err == nil && u.User != nil {
		u.User = nil
		loc = u.String()
	}
	return &rfHTTPError{
		Method:     method,
		URL:        loc,
		StatusCode: status,
		Body:       scrubBody(string(body), secrets...),
	}
}

func scrubBody(body string, secrets ...string) string {
	trimmed := strings.TrimSpace(body)
	if trimmed != "" {
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			// sanitizeAny redacts password-like keys through redact.Map.
			if redacted, err := json.Marshal(sanitizeAny(parsed)); err == nil {
				trimmed = string(redacted)
			}
		}
	}
	for _, secret := range secrets {
		trimmed = scrubSecret(trimmed, secret)
	}
	if len(trimmed) > 300 {
		trimmed = trimmed[:300] + "…"
	}
	return trimmed
}

func scrubErr(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	msg := scrubSecret(err.Error(), secret)
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

func scrubSecret(s, secret string) string {
	if s == "" || secret == "" {
		return s
	}
	s = strings.ReplaceAll(s, secret, "[REDACTED]")
	quoted, err := json.Marshal(secret)
	if err != nil || len(quoted) < 2 {
		return s
	}
	escaped := string(quoted[1 : len(quoted)-1])
	if escaped != secret {
		s = strings.ReplaceAll(s, escaped, "[REDACTED]")
	}
	return s
}

var _ AccountClient = (*client)(nil)
