// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/state"
)

// Options selects a Backend. Key material is not logged by Open.
type Options struct {
	Backend     string
	DB          *state.DB
	Key         string
	KeyFile     string
	AllowDevKey bool
	Cmd         string
	VaultAddr   string
	VaultToken  string
	VaultRoleID string
	VaultSecret string
	VaultMount  string
	VaultKV     int
	CacheTTL    time.Duration
}

// Open builds the configured backend. local refuses to start without a key
// unless AllowDevKey is set. vault and exec are wrapped in a 60s RAM cache.
func Open(opt Options) (Backend, error) {
	switch strings.ToLower(strings.TrimSpace(opt.Backend)) {
	case "", "local":
		key, err := resolveKey(opt)
		if err != nil {
			return nil, err
		}
		return NewLocal(opt.DB, key)
	case "vault":
		v, err := NewVault(VaultConfig{
			Addr:      opt.VaultAddr,
			Token:     opt.VaultToken,
			RoleID:    opt.VaultRoleID,
			SecretID:  opt.VaultSecret,
			Mount:     opt.VaultMount,
			KVVersion: opt.VaultKV,
		})
		if err != nil {
			return nil, err
		}
		return newCache(v, opt.CacheTTL), nil
	case "exec":
		ex, err := NewExec(opt.Cmd)
		if err != nil {
			return nil, err
		}
		return newCache(ex, opt.CacheTTL), nil
	default:
		return nil, fmt.Errorf("secrets: unknown SHOAL_SECRETS_BACKEND %q", opt.Backend)
	}
}

func resolveKey(opt Options) ([]byte, error) {
	material := strings.TrimSpace(opt.Key)
	if material == "" && strings.TrimSpace(opt.KeyFile) != "" {
		b, err := os.ReadFile(opt.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("secrets: read SHOAL_SECRETS_KEY_FILE: %w", err)
		}
		material = strings.TrimSpace(string(b))
	}
	if material != "" {
		return ParseKey(material)
	}
	if opt.AllowDevKey {
		return devKey(), nil
	}
	return nil, fmt.Errorf("secrets: local backend requires SHOAL_SECRETS_KEY or SHOAL_SECRETS_KEY_FILE (set SHOAL_SECRETS_ALLOW_DEV_KEY=true only for labs)")
}
