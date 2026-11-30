// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Vault is a HashiCorp Vault or OpenBao KV client. It uses net/http only.
type Vault struct {
	addr     string
	mount    string
	kv       int
	roleID   string
	secretID string
	http     *http.Client

	mu    sync.Mutex
	token string
}

// VaultConfig configures NewVault.
type VaultConfig struct {
	Addr      string
	Token     string
	RoleID    string
	SecretID  string
	Mount     string
	KVVersion int
	HTTP      *http.Client
}

// NewVault validates the address and auth and returns a KV client.
func NewVault(cfg VaultConfig) (*Vault, error) {
	addr := strings.TrimRight(strings.TrimSpace(cfg.Addr), "/")
	if addr == "" {
		return nil, fmt.Errorf("secrets: SHOAL_VAULT_ADDR is required")
	}
	token := strings.TrimSpace(cfg.Token)
	roleID := strings.TrimSpace(cfg.RoleID)
	secretID := strings.TrimSpace(cfg.SecretID)
	if token == "" && (roleID == "" || secretID == "") {
		return nil, fmt.Errorf("secrets: vault requires SHOAL_VAULT_TOKEN or SHOAL_VAULT_ROLE_ID and SHOAL_VAULT_SECRET_ID")
	}
	mount := strings.Trim(cfg.Mount, "/")
	if mount == "" {
		mount = "secret"
	}
	kv := cfg.KVVersion
	if kv == 0 {
		kv = 2
	}
	if kv != 1 && kv != 2 {
		return nil, fmt.Errorf("secrets: SHOAL_VAULT_KV_VERSION must be 1 or 2")
	}
	hc := cfg.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second, CheckRedirect: refuseRedirect}
	}
	return &Vault{
		addr: addr, mount: mount, kv: kv,
		roleID: roleID, secretID: secretID, token: token, http: hc,
	}, nil
}

func refuseRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func (v *Vault) Put(ctx context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	var body any
	if v.kv == 2 {
		body = map[string]any{"data": cred}
	} else {
		body = cred
	}
	_, err := v.call(ctx, http.MethodPost, v.dataPath(ref), body, true)
	return err
}

func (v *Vault) Get(ctx context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	raw, err := v.call(ctx, http.MethodGet, v.dataPath(ref), nil, true)
	if err != nil {
		return Credential{}, err
	}
	var cred Credential
	if v.kv == 2 {
		var wrap struct {
			Data struct {
				Data Credential `json:"data"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &wrap); err != nil {
			return Credential{}, fmt.Errorf("secrets: vault response")
		}
		cred = wrap.Data.Data
	} else {
		var wrap struct {
			Data Credential `json:"data"`
		}
		if err := json.Unmarshal(raw, &wrap); err != nil {
			return Credential{}, fmt.Errorf("secrets: vault response")
		}
		cred = wrap.Data
	}
	return cred, nil
}

func (v *Vault) Delete(ctx context.Context, ref string) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	path := v.dataPath(ref)
	if v.kv == 2 {
		path = v.join(v.mount, "metadata", ref)
	}
	_, err := v.call(ctx, http.MethodDelete, path, nil, true)
	if err == ErrNotFound {
		return nil
	}
	return err
}

func (v *Vault) dataPath(ref string) string {
	if v.kv == 2 {
		return v.join(v.mount, "data", ref)
	}
	return v.join(v.mount, ref)
}

func (v *Vault) join(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		for _, seg := range strings.Split(p, "/") {
			if seg == "" {
				continue
			}
			b.WriteByte('/')
			b.WriteString(url.PathEscape(seg))
		}
	}
	return b.String()
}

func (v *Vault) call(ctx context.Context, method, rel string, body any, retry bool) ([]byte, error) {
	if err := v.ensureToken(ctx); err != nil {
		return nil, err
	}
	raw, status, err := v.do(ctx, method, rel, body)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized && retry && v.roleID != "" {
		v.mu.Lock()
		v.token = ""
		v.mu.Unlock()
		if err := v.login(ctx); err != nil {
			return nil, err
		}
		return v.call(ctx, method, rel, body, false)
	}
	switch status {
	case http.StatusOK, http.StatusNoContent, http.StatusCreated:
		return raw, nil
	case http.StatusNotFound:
		return nil, ErrNotFound
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("%w", ErrUnauthorized)
	default:
		return nil, fmt.Errorf("secrets: vault status %d", status)
	}
}

func (v *Vault) ensureToken(ctx context.Context) error {
	v.mu.Lock()
	has := v.token != ""
	v.mu.Unlock()
	if has {
		return nil
	}
	return v.login(ctx)
}

func (v *Vault) login(ctx context.Context) error {
	if v.roleID == "" || v.secretID == "" {
		return fmt.Errorf("%w", ErrUnauthorized)
	}
	payload, _ := json.Marshal(map[string]string{"role_id": v.roleID, "secret_id": v.secretID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.addr+"/v1/auth/approle/login", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := v.http.Do(req)
	if err != nil {
		return fmt.Errorf("secrets: vault login: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("secrets: vault login status %d", resp.StatusCode)
	}
	var parsed struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.Auth.ClientToken == "" {
		return fmt.Errorf("secrets: vault login response")
	}
	v.mu.Lock()
	v.token = parsed.Auth.ClientToken
	v.mu.Unlock()
	return nil
}

func (v *Vault) do(ctx context.Context, method, rel string, body any) ([]byte, int, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, v.addr+"/v1"+rel, rdr)
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	v.mu.Lock()
	tok := v.token
	v.mu.Unlock()
	if tok != "" {
		req.Header.Set("X-Vault-Token", tok)
	}
	resp, err := v.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("secrets: vault: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return raw, resp.StatusCode, nil
}
