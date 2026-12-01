// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

func TestOpenSecretsEncryptedFile(t *testing.T) {
	dir := t.TempDir()
	const (
		user = "user-open-secrets-sentinel"
		pass = "pw-open-secrets-sentinel"
		key  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	be, err := openSecrets(config.Config{
		SecretsBackend:  "encrypted_file",
		SecretsDir:      dir,
		SecretsKey:      key,
		SecretsCacheTTL: time.Minute,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := be.(*secrets.EncryptedFile); !ok {
		t.Fatalf("backend %T", be)
	}
	ref := "bmc-1.pending"
	if err := be.Put(context.Background(), ref, secrets.Credential{Username: user, Password: pass}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	sawEnc := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") || e.Name() == "master.key" {
			t.Fatalf("unexpected file %s", e.Name())
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(user)) || bytes.Contains(raw, []byte(pass)) || bytes.Contains(raw, []byte(key)) {
			t.Fatalf("plaintext in %s", e.Name())
		}
		if strings.HasSuffix(e.Name(), ".enc") {
			sawEnc = true
		}
	}
	if !sawEnc {
		t.Fatal("missing encrypted credential file")
	}
}

func TestOpenSecretsGeneratesMasterKey(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	be, err := openSecrets(config.Config{SecretsDir: dir}, log)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := be.(*secrets.EncryptedFile); !ok {
		t.Fatalf("backend %T", be)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	material := strings.TrimSpace(string(raw))
	if strings.Contains(buf.String(), material) {
		t.Fatal("master key leaked into the log")
	}
	if !strings.Contains(buf.String(), "generated local master.key") {
		t.Fatalf("log %s", buf.String())
	}
}

func TestOpenSecretsRejectsMisconfiguration(t *testing.T) {
	dir := t.TempDir()
	const (
		token    = "hvs.wire-token-sentinel"
		secretID = "wire-secret-id-sentinel"
	)
	cases := []config.Config{
		{SecretsBackend: "encrypted_file", SecretsDir: dir, SecretsRequireExternalKey: true},
		{SecretsBackend: "encrypted_file", SecretsDir: dir, SecretsKey: "abcd"},
		{SecretsBackend: "vault"},
		{SecretsBackend: "vault", VaultAddr: "https://vault.example", VaultToken: token, VaultTokenFile: filepath.Join(dir, "missing-token")},
		{SecretsBackend: "vault", VaultAddr: "https://vault.example", VaultToken: token, VaultRoleID: "role-id-sentinel", VaultSecretID: secretID},
		{SecretsBackend: "exec"},
		{SecretsBackend: "exec", SecretsCmd: "   "},
		{SecretsBackend: "memory", SecretsDir: dir},
	}
	for _, cfg := range cases {
		be, err := openSecrets(cfg, nil)
		if be != nil || err == nil {
			t.Fatalf("backend %q returned %T err=%v", cfg.SecretsBackend, be, err)
		}
		if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), secretID) || strings.Contains(err.Error(), "abcd") {
			t.Fatal("secret material leaked into the error")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "master.key")); !os.IsNotExist(err) {
		t.Fatal("misconfiguration created master.key")
	}
}

func TestOpenSecretsWrapsExternalBackends(t *testing.T) {
	const token = "hvs.wire-token-sentinel"
	vaultBE, err := openSecrets(config.Config{
		SecretsBackend:  "vault",
		SecretsCacheTTL: 45 * time.Second,
		VaultAddr:       "https://vault.example",
		VaultToken:      token,
		VaultMount:      "secret",
		VaultPrefix:     "shoal/bmc",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := vaultBE.(*secrets.Cached); !ok {
		t.Fatalf("vault backend %T", vaultBE)
	}
	execBE, err := openSecrets(config.Config{
		SecretsBackend:  "exec",
		SecretsCmd:      "bmc-cred-helper",
		SecretsCacheTTL: time.Minute,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := execBE.(*secrets.Cached); !ok {
		t.Fatalf("exec backend %T", execBE)
	}
}
