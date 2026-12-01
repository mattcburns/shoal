// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	vaultRenewNumer = 2
	vaultRenewDenom = 3
	// maxVaultLease caps a lease so a huge lease_duration cannot overflow
	// time.Duration and schedule renewal in the past.
	maxVaultLease = 10 * 365 * 24 * time.Hour
)

const (
	vaultAuthStatic = "static"
	vaultAuthFile   = "file"
	vaultAuthApp    = "approle"
)

// errVaultRenewForbidden is an internal signal that renew-self was
// rejected. The caller logs in again. It is not returned to Backend users.
var errVaultRenewForbidden = errors.New("secrets: vault: renew forbidden")

// vaultTokenSource supplies the X-Vault-Token header.
// refresh is true after a 403: file auth re-reads the file, AppRole
// logs in again, and a static token comes back unchanged.
type vaultTokenSource interface {
	token(ctx context.Context, refresh bool) (string, error)
	setClock(now func() time.Time)
}

type preparedAuth struct {
	mode     string
	token    string
	path     string
	roleID   string
	secretID string
}

func (p preparedAuth) source(v *Vault) vaultTokenSource {
	switch p.mode {
	case vaultAuthFile:
		return &fileToken{path: p.path, cached: p.token}
	case vaultAuthApp:
		return &appRoleAuth{
			v:        v,
			roleID:   p.roleID,
			secretID: p.secretID,
			now:      time.Now,
		}
	default:
		return staticToken(p.token)
	}
}

// prepareVaultAuth checks that cfg sets one auth method.
// A token file is read here so a missing file fails at construction.
func prepareVaultAuth(cfg VaultConfig) (preparedAuth, error) {
	token := strings.TrimSpace(cfg.Token)
	file := strings.TrimSpace(cfg.TokenFile)
	role := strings.TrimSpace(cfg.RoleID)
	secret := strings.TrimSpace(cfg.SecretID)

	n := 0
	if token != "" {
		n++
	}
	if file != "" {
		n++
	}
	if role != "" || secret != "" {
		n++
	}
	if n > 1 {
		return preparedAuth{}, fmt.Errorf("secrets: multiple vault auth methods")
	}
	if n == 0 {
		return preparedAuth{}, fmt.Errorf("secrets: empty vault token")
	}
	if token != "" {
		if strings.ContainsAny(token, "\r\n") {
			return preparedAuth{}, fmt.Errorf("secrets: invalid vault token")
		}
		return preparedAuth{mode: vaultAuthStatic, token: token}, nil
	}
	if file != "" {
		tok, err := readVaultTokenFile(file)
		if err != nil {
			return preparedAuth{}, err
		}
		return preparedAuth{mode: vaultAuthFile, token: tok, path: file}, nil
	}
	if role == "" {
		return preparedAuth{}, fmt.Errorf("secrets: empty vault role id")
	}
	if secret == "" {
		return preparedAuth{}, fmt.Errorf("secrets: empty vault secret id")
	}
	if strings.ContainsAny(role, "\r\n") {
		return preparedAuth{}, fmt.Errorf("secrets: invalid vault role id")
	}
	if strings.ContainsAny(secret, "\r\n") {
		return preparedAuth{}, fmt.Errorf("secrets: invalid vault secret id")
	}
	return preparedAuth{mode: vaultAuthApp, roleID: role, secretID: secret}, nil
}

func readVaultTokenFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("secrets: vault token file: %w", err)
	}
	defer wipe(b)
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("secrets: empty vault token")
	}
	if strings.ContainsAny(tok, "\r\n") {
		return "", fmt.Errorf("secrets: invalid vault token")
	}
	return tok, nil
}

type staticToken string

func (s staticToken) token(context.Context, bool) (string, error) { return string(s), nil }
func (staticToken) setClock(func() time.Time)                     {}

type fileToken struct {
	mu     sync.Mutex
	path   string
	cached string
}

func (f *fileToken) setClock(func() time.Time) {}

func (f *fileToken) token(_ context.Context, refresh bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !refresh {
		return f.cached, nil
	}
	tok, err := readVaultTokenFile(f.path)
	if err != nil {
		return "", err
	}
	f.cached = tok
	return tok, nil
}

type appRoleAuth struct {
	v        *Vault
	roleID   string
	secretID string

	mu          sync.Mutex
	now         func() time.Time
	clientToken string
	renewAt     time.Time
	expires     time.Time
}

func (a *appRoleAuth) setClock(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	a.mu.Lock()
	a.now = now
	a.mu.Unlock()
}

func (a *appRoleAuth) token(ctx context.Context, refresh bool) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if refresh || a.clientToken == "" || a.expired(now) {
		return a.login(ctx, now)
	}
	if a.due(now) {
		err := a.renew(ctx, now)
		if errors.Is(err, errVaultRenewForbidden) {
			return a.login(ctx, now)
		}
		if err != nil {
			return "", err
		}
	}
	return a.clientToken, nil
}

func (a *appRoleAuth) expired(now time.Time) bool {
	return !a.expires.IsZero() && !now.Before(a.expires)
}

func (a *appRoleAuth) due(now time.Time) bool {
	return !a.renewAt.IsZero() && !now.Before(a.renewAt)
}

type vaultAppRoleLogin struct {
	RoleID   string `json:"role_id"`
	SecretID string `json:"secret_id"`
}

func (a *appRoleAuth) login(ctx context.Context, now time.Time) (string, error) {
	plain, err := json.Marshal(vaultAppRoleLogin{RoleID: a.roleID, SecretID: a.secretID})
	if err != nil {
		return "", fmt.Errorf("secrets: vault login: request failed")
	}
	defer wipe(plain)
	body, status, err := a.v.raw(ctx, http.MethodPost, "login", a.v.base+"/v1/auth/approle/login", plain, "")
	if err != nil {
		return "", err
	}
	defer wipe(body)
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("secrets: vault login: status %d", status)
	}
	tok, lease, renewable, ok := parseVaultAuth(body)
	if !ok {
		return "", fmt.Errorf("secrets: vault login: invalid json")
	}
	a.store(now, tok, lease, renewable)
	return tok, nil
}

func (a *appRoleAuth) renew(ctx context.Context, now time.Time) error {
	body, status, err := a.v.raw(ctx, http.MethodPost, "renew", a.v.base+"/v1/auth/token/renew-self", nil, a.clientToken)
	if err != nil {
		return err
	}
	defer wipe(body)
	if status == http.StatusForbidden {
		return errVaultRenewForbidden
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("secrets: vault renew: status %d", status)
	}
	tok, lease, renewable, ok := parseVaultAuth(body)
	if !ok {
		return fmt.Errorf("secrets: vault renew: invalid json")
	}
	a.store(now, tok, lease, renewable)
	return nil
}

func (a *appRoleAuth) store(now time.Time, tok string, lease int, renewable bool) {
	a.clientToken = tok
	a.renewAt, a.expires = vaultLeaseWindow(now, lease, renewable)
}

func vaultLeaseWindow(now time.Time, leaseSeconds int, renewable bool) (renewAt, expires time.Time) {
	if leaseSeconds <= 0 {
		return time.Time{}, time.Time{}
	}
	maxSeconds := int(maxVaultLease / time.Second)
	if leaseSeconds > maxSeconds {
		leaseSeconds = maxSeconds
	}
	life := time.Duration(leaseSeconds) * time.Second
	expires = now.Add(life)
	if !renewable {
		return time.Time{}, expires
	}
	return now.Add(life * vaultRenewNumer / vaultRenewDenom), expires
}

func parseVaultAuth(body []byte) (token string, lease int, renewable bool, ok bool) {
	var env struct {
		Auth *struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
			Renewable     bool   `json:"renewable"`
		} `json:"auth"`
	}
	if json.Unmarshal(body, &env) != nil || env.Auth == nil {
		return "", 0, false, false
	}
	tok := env.Auth.ClientToken
	if tok == "" || strings.ContainsAny(tok, "\r\n") {
		return "", 0, false, false
	}
	return tok, env.Auth.LeaseDuration, env.Auth.Renewable, true
}

// SetClock sets the clock used for AppRole renewal.
// A nil clock restores time.Now.
// now must not call methods on this Vault.
// Static-token and token-file clients ignore the clock.
func (v *Vault) SetClock(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	v.auth.setClock(now)
}

var (
	_ vaultTokenSource = staticToken("")
	_ vaultTokenSource = (*fileToken)(nil)
	_ vaultTokenSource = (*appRoleAuth)(nil)
)
