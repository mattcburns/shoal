// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultVaultMount   = "secret"
	defaultVaultPrefix  = "shoal/bmc"
	defaultVaultTimeout = 10 * time.Second
	maxVaultBodyBytes   = 1 << 20
)

type VaultOptions struct {
	Addr       string
	Token      string
	TokenFile  string
	RoleID     string
	SecretID   string
	Mount      string
	Prefix     string
	Namespace  string
	CAFile     string
	Timeout    time.Duration
	HTTPClient *http.Client
}

type Vault struct {
	baseURL    string
	token      string
	tokenFile  string
	roleID     string
	secretID   string
	mount      string
	prefix     string
	namespace  string
	httpClient *http.Client

	mu           sync.Mutex
	cachedToken  string
	tokenExpires time.Time
}

func NewVault(opts VaultOptions) (*Vault, error) {
	addr := strings.TrimRight(strings.TrimSpace(opts.Addr), "/")
	if addr == "" {
		return nil, fmt.Errorf("secrets: vault addr is required")
	}
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("secrets: invalid vault addr %q", opts.Addr)
	}
	token := strings.TrimSpace(opts.Token)
	tokenFile := strings.TrimSpace(opts.TokenFile)
	roleID := strings.TrimSpace(opts.RoleID)
	secretID := strings.TrimSpace(opts.SecretID)
	hasAppRole := roleID != "" && secretID != ""
	if token == "" && tokenFile == "" && !hasAppRole {
		return nil, fmt.Errorf("secrets: vault requires token, token_file, or role_id+secret_id")
	}
	if (roleID == "") != (secretID == "") {
		return nil, fmt.Errorf("secrets: vault approle requires both role_id and secret_id")
	}

	mount := strings.Trim(strings.TrimSpace(opts.Mount), "/")
	if mount == "" {
		mount = defaultVaultMount
	}
	prefix := strings.Trim(strings.TrimSpace(opts.Prefix), "/")
	if prefix == "" {
		prefix = defaultVaultPrefix
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultVaultTimeout
	}

	hc := opts.HTTPClient
	if hc == nil {
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		}
		if caFile := strings.TrimSpace(opts.CAFile); caFile != "" {
			pem, rerr := os.ReadFile(caFile)
			if rerr != nil {
				return nil, fmt.Errorf("secrets: read vault ca file: %w", rerr)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("secrets: invalid vault ca pem")
			}
			tr.TLSClientConfig.RootCAs = pool
		}
		hc = &http.Client{Transport: tr, Timeout: timeout}
	}

	return &Vault{
		baseURL:    addr,
		token:      token,
		tokenFile:  tokenFile,
		roleID:     roleID,
		secretID:   secretID,
		mount:      mount,
		prefix:     prefix,
		namespace:  strings.TrimSpace(opts.Namespace),
		httpClient: hc,
	}, nil
}

func (v *Vault) dataURL(ref string) string {
	return v.baseURL + "/v1/" + escapePath(v.mount) + "/data/" + escapePath(v.prefix) + "/" + url.PathEscape(ref)
}

func (v *Vault) metadataURL(ref string) string {
	return v.baseURL + "/v1/" + escapePath(v.mount) + "/metadata/" + escapePath(v.prefix) + "/" + url.PathEscape(ref)
}

func escapePath(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func (v *Vault) authToken(ctx context.Context) (string, error) {
	if v.tokenFile != "" {
		data, err := os.ReadFile(v.tokenFile)
		if err != nil {
			return "", fmt.Errorf("secrets: read vault token file: %w", err)
		}
		tok := strings.TrimSpace(string(data))
		if tok == "" {
			return "", fmt.Errorf("secrets: empty vault token file")
		}
		return tok, nil
	}
	if v.token != "" {
		return v.token, nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.cachedToken != "" && (v.tokenExpires.IsZero() || time.Now().Before(v.tokenExpires)) {
		return v.cachedToken, nil
	}
	return v.loginAppRoleLocked(ctx)
}

func (v *Vault) loginAppRoleLocked(ctx context.Context) (string, error) {
	payload, err := json.Marshal(map[string]string{
		"role_id":   v.roleID,
		"secret_id": v.secretID,
	})
	if err != nil {
		return "", fmt.Errorf("secrets: vault approle marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.baseURL+"/v1/auth/approle/login", bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("secrets: vault approle request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if v.namespace != "" {
		req.Header.Set("X-Vault-Namespace", v.namespace)
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("secrets: vault approle login: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxVaultBodyBytes))
	if err != nil {
		return "", fmt.Errorf("secrets: vault approle read: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("secrets: vault approle login failed with status %d", resp.StatusCode)
	}
	var out struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("secrets: vault approle decode: %w", err)
	}
	if out.Auth.ClientToken == "" {
		return "", fmt.Errorf("secrets: vault approle returned empty token")
	}
	v.cachedToken = out.Auth.ClientToken
	if out.Auth.LeaseDuration > 0 {
		ttl := time.Duration(out.Auth.LeaseDuration) * time.Second
		renewAfter := ttl * 4 / 5
		if renewAfter < time.Second {
			renewAfter = ttl
		}
		v.tokenExpires = time.Now().Add(renewAfter)
	} else {
		v.tokenExpires = time.Time{}
	}
	return v.cachedToken, nil
}

func (v *Vault) clearCachedToken() {
	v.mu.Lock()
	v.cachedToken = ""
	v.tokenExpires = time.Time{}
	v.mu.Unlock()
}

func (v *Vault) doKV(ctx context.Context, method, targetURL string, payload []byte) (status int, respBody []byte, err error) {
	for attempt := range 2 {
		tok, err := v.authToken(ctx)
		if err != nil {
			return 0, nil, err
		}
		var bodyReader io.Reader
		if payload != nil {
			bodyReader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
		if err != nil {
			return 0, nil, fmt.Errorf("secrets: vault request: %w", err)
		}
		req.Header.Set("X-Vault-Token", tok)
		if v.namespace != "" {
			req.Header.Set("X-Vault-Namespace", v.namespace)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := v.httpClient.Do(req)
		if err != nil {
			return 0, nil, fmt.Errorf("secrets: vault http: %w", err)
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxVaultBodyBytes))
		_ = resp.Body.Close()
		if rerr != nil {
			return 0, nil, fmt.Errorf("secrets: vault read: %w", rerr)
		}
		if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && attempt == 0 && v.roleID != "" && v.token == "" && v.tokenFile == "" {
			v.clearCachedToken()
			continue
		}
		return resp.StatusCode, body, nil
	}
	return 0, nil, fmt.Errorf("secrets: vault auth failed")
}

func (v *Vault) Get(ctx context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	status, body, err := v.doKV(ctx, http.MethodGet, v.dataURL(ref), nil)
	if err != nil {
		return Credential{}, err
	}
	if status == http.StatusNotFound {
		return Credential{}, ErrNotFound
	}
	if status < 200 || status >= 300 {
		return Credential{}, fmt.Errorf("secrets: vault get status %d", status)
	}
	var env struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return Credential{}, fmt.Errorf("secrets: vault decode: %w", err)
	}
	if env.Data.Data == nil {
		return Credential{}, ErrNotFound
	}
	user, _ := env.Data.Data["username"].(string)
	pass, _ := env.Data.Data["password"].(string)
	return Credential{Username: user, Password: pass}, nil
}

func (v *Vault) Put(ctx context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{
		"data": map[string]string{
			"username": cred.Username,
			"password": cred.Password,
		},
	})
	if err != nil {
		return fmt.Errorf("secrets: vault marshal: %w", err)
	}
	status, _, err := v.doKV(ctx, http.MethodPost, v.dataURL(ref), payload)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("secrets: vault put status %d", status)
	}
	return nil
}

func (v *Vault) Delete(ctx context.Context, ref string) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	status, _, err := v.doKV(ctx, http.MethodDelete, v.metadataURL(ref), nil)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound || (status >= 200 && status < 300) {
		return nil
	}
	return fmt.Errorf("secrets: vault delete status %d", status)
}
