// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	defaultVaultMount   = "secret"
	defaultVaultPrefix  = "shoal/bmc"
	defaultVaultTimeout = 30 * time.Second
	// maxVaultBody bounds a Vault response so a bad peer cannot grow
	// memory without limit. Credentials are far smaller.
	maxVaultBody = 256 << 10
)

// errVaultRedirect is returned by CheckRedirect so a redirect is never
// followed. The token would otherwise be sent to the next URL.
var errVaultRedirect = errors.New("secrets: vault: redirect")

// VaultConfig configures the KV v2 client.
// NewVault does not read the process environment. Callers pass the
// SHOAL_VAULT_* values.
type VaultConfig struct {
	// Addr is SHOAL_VAULT_ADDR, an http or https origin with no path.
	Addr string
	// Token is SHOAL_VAULT_TOKEN. It is sent as X-Vault-Token.
	Token string
	// Mount is SHOAL_VAULT_MOUNT. Empty uses "secret".
	Mount string
	// Prefix is SHOAL_VAULT_PREFIX. Empty uses "shoal/bmc".
	Prefix string
	// Namespace is SHOAL_VAULT_NAMESPACE. Empty omits X-Vault-Namespace.
	Namespace string
	// CAFile is SHOAL_VAULT_CA_FILE, a PEM bundle used as the only
	// trust roots for Addr. Empty uses the system trust store.
	CAFile string
}

// Vault is a Backend for a Vault or OpenBao KV v2 mount.
//
//	GET    /v1/<mount>/data/<prefix>/<ref>
//	POST   /v1/<mount>/data/<prefix>/<ref>
//	DELETE /v1/<mount>/metadata/<prefix>/<ref>
//
// The credential JSON is {"username","password"} inside the KV v2 data
// object. The token is sent only in the X-Vault-Token header.
type Vault struct {
	base      string
	mount     string
	prefix    string
	token     string
	namespace string
	client    *http.Client
}

// NewVault returns a KV v2 client that uses the static token in cfg.
// An empty mount uses "secret". An empty prefix uses "shoal/bmc".
func NewVault(cfg VaultConfig) (*Vault, error) {
	base, err := parseVaultAddr(cfg.Addr)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil, fmt.Errorf("secrets: empty vault token")
	}
	if strings.ContainsAny(token, "\r\n") {
		return nil, fmt.Errorf("secrets: invalid vault token")
	}
	namespace := strings.TrimSpace(cfg.Namespace)
	if strings.ContainsAny(namespace, "\r\n") {
		return nil, fmt.Errorf("secrets: invalid vault namespace")
	}
	mount, err := vaultPath(cfg.Mount, defaultVaultMount)
	if err != nil {
		return nil, fmt.Errorf("secrets: invalid vault mount")
	}
	prefix, err := vaultPath(cfg.Prefix, defaultVaultPrefix)
	if err != nil {
		return nil, fmt.Errorf("secrets: invalid vault prefix")
	}
	client, err := newVaultClient(strings.TrimSpace(cfg.CAFile))
	if err != nil {
		return nil, err
	}
	return &Vault{
		base:      base,
		mount:     mount,
		prefix:    prefix,
		token:     token,
		namespace: namespace,
		client:    client,
	}, nil
}

func parseVaultAddr(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("secrets: empty vault address")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("secrets: vault address must be an http or https URL")
	}
	if u.User != nil {
		return "", fmt.Errorf("secrets: vault address must not include userinfo")
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("secrets: vault address must not include a path, query, or fragment")
	}
	return u.Scheme + "://" + u.Host, nil
}

// vaultPath returns an escaped mount or prefix. An empty value uses fallback.
// fallback is a constant and is not revalidated.
func vaultPath(raw, fallback string) (string, error) {
	raw = strings.Trim(strings.TrimSpace(raw), "/")
	if raw == "" {
		raw = fallback
	}
	parts := strings.Split(raw, "/")
	esc := make([]string, len(parts))
	for i, p := range parts {
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, "\r\n") {
			return "", fmt.Errorf("secrets: invalid vault path")
		}
		esc[i] = url.PathEscape(p)
	}
	return strings.Join(esc, "/"), nil
}

func newVaultClient(caFile string) (*http.Client, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("secrets: vault: unexpected http transport")
	}
	tr := base.Clone()
	// Dial Addr directly. A proxy would see the token on plain HTTP.
	tr.Proxy = nil
	if caFile != "" {
		pool, err := loadVaultCA(caFile)
		if err != nil {
			return nil, err
		}
		tr.TLSClientConfig = &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		}
	}
	return &http.Client{
		Timeout:   defaultVaultTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errVaultRedirect
		},
	}, nil
}

func loadVaultCA(path string) (*x509.CertPool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("secrets: vault ca: %w", err)
	}
	// Keep only CERTIFICATE blocks. ParseCertificate retains subslices
	// of its input, so the pool must not alias the file buffer: that
	// buffer may also hold a private key, and it is wiped below.
	defer wipe(b)
	var certs []byte
	rest := b
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			continue
		}
		certs = append(certs, pem.EncodeToMemory(block)...)
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("secrets: vault ca: no certificates")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certs) {
		return nil, fmt.Errorf("secrets: vault ca: no certificates")
	}
	return pool, nil
}

var _ Backend = (*Vault)(nil)

// String omits the token so a log of the client does not reveal it.
func (v *Vault) String() string { return "secrets.Vault" }

func (v *Vault) Put(ctx context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	plain, err := json.Marshal(struct {
		Data credentialWire `json:"data"`
	}{Data: credentialWire{Username: cred.Username, Password: cred.Password}})
	if err != nil {
		// Do not wrap err. Marshal's error text can include the value.
		return fmt.Errorf("secrets: marshal: invalid credential")
	}
	defer wipe(plain)
	body, err := v.do(ctx, http.MethodPost, "put", v.resource("data", ref), plain)
	wipe(body)
	return err
}

func (v *Vault) Get(ctx context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	body, err := v.do(ctx, http.MethodGet, "get", v.resource("data", ref), nil)
	if err != nil {
		return Credential{}, err
	}
	defer wipe(body)
	var env struct {
		Data struct {
			Data *credentialWire `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil || env.Data.Data == nil {
		return Credential{}, fmt.Errorf("secrets: vault get: invalid json")
	}
	return Credential{Username: env.Data.Data.Username, Password: env.Data.Data.Password}, nil
}

func (v *Vault) Delete(ctx context.Context, ref string) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	body, err := v.do(ctx, http.MethodDelete, "delete", v.resource("metadata", ref), nil)
	wipe(body)
	return err
}

func (v *Vault) resource(kind, ref string) string {
	return v.base + "/v1/" + v.mount + "/" + kind + "/" + v.prefix + "/" + url.PathEscape(ref)
}

func (v *Vault) do(ctx context.Context, method, op, rawURL string, payload []byte) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("secrets: vault %s: request failed", op)
	}
	req.Header.Set("X-Vault-Token", v.token)
	if v.namespace != "" {
		req.Header.Set("X-Vault-Namespace", v.namespace)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := v.client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return nil, v.requestError(op, err)
	}
	defer resp.Body.Close()

	respBody, err := readVaultBody(resp.Body)
	if err != nil {
		wipe(respBody)
		if errors.Is(err, errVaultBodyLimit) {
			return nil, fmt.Errorf("secrets: vault %s: response too large", op)
		}
		return nil, v.requestError(op, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		wipe(respBody)
		return nil, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		wipe(respBody)
		return nil, fmt.Errorf("secrets: vault %s: status %d", op, resp.StatusCode)
	}
	return respBody, nil
}

func (v *Vault) requestError(op string, err error) error {
	if errors.Is(err, errVaultRedirect) {
		return fmt.Errorf("secrets: vault %s: redirect refused", op)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("secrets: vault %s: %w", op, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("secrets: vault %s: %w", op, context.DeadlineExceeded)
	}
	// url.Error quotes the request URL. The token is not part of that
	// URL. Redirects are handled above so Location is not quoted either.
	return fmt.Errorf("secrets: vault %s: %w", op, err)
}

var errVaultBodyLimit = errors.New("secrets: vault: response too large")

func readVaultBody(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxVaultBody+1))
	if err != nil {
		return b, err
	}
	if len(b) > maxVaultBody {
		return b, errVaultBodyLimit
	}
	return b, nil
}
