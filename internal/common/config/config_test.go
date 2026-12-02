// SPDX-License-Identifier: AGPL-3.0-or-later

package config_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
)

func TestLoadDefaults(t *testing.T) {
	for _, k := range []string{
		"SHOAL_HTTP_ADDR", "SHOAL_LOG_LEVEL", "SHOAL_DATA_DIR",
		"SHOAL_AI_PROVIDER", "SHOAL_AI_MODEL",
		"SHOAL_OLLAMA_URL", "SHOAL_CLOUD_AI_BASE_URL", "SHOAL_CLOUD_AI_API_KEY",
		"SHOAL_REDFISH_AUTH_MODE", "SHOAL_REDFISH_TLS_MODE", "SHOAL_REDFISH_CA_FILE",
		"SHOAL_BMC_USERNAME", "SHOAL_BMC_PASSWORD", "SHOAL_ISO_BASE_URL",
		"SHOAL_SECRETS_DIR", "SHOAL_JOBS_DIR",
		"SHOAL_TELEMETRY_DIR", "SHOAL_DEVICE_STORE_DIR",
		"SHOAL_FEWSHOT_DIR", "SHOAL_SERIAL_TRANSPORT",
		"SHOAL_POLL_IDLE_INTERVAL", "SHOAL_POLL_WATCH_INTERVAL",
		"SHOAL_SECRETS_BACKEND", "SHOAL_SECRETS_CMD", "SHOAL_SECRETS_CACHE_TTL",
		"SHOAL_SECRETS_KEY", "SHOAL_SECRETS_KEY_FILE", "SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY",
		"SHOAL_VAULT_ADDR", "SHOAL_VAULT_TOKEN", "SHOAL_VAULT_TOKEN_FILE",
		"SHOAL_VAULT_ROLE_ID", "SHOAL_VAULT_SECRET_ID", "SHOAL_VAULT_MOUNT",
		"SHOAL_VAULT_PREFIX", "SHOAL_VAULT_NAMESPACE", "SHOAL_VAULT_CA_FILE",
		"SHOAL_EVENT_RETENTION_DAYS", "SHOAL_TELEMETRY_RETENTION_DAYS",
		"SHOAL_MCP_ENABLED", "SHOAL_MCP_ALLOWED_ORIGINS",
		"SHOAL_TLS_CERT_FILE", "SHOAL_TLS_KEY_FILE",
		"SHOAL_GUEST_URL", "SHOAL_GUEST_CA_SHA256",
	} {
		t.Setenv(k, "")
	}

	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8088" {
		t.Fatalf("HTTPAddr=%q", c.HTTPAddr)
	}
	if c.LogLevel != "info" {
		t.Fatalf("LogLevel=%q", c.LogLevel)
	}
	if c.RedfishAuthMode != "basic" {
		t.Fatalf("RedfishAuthMode=%q", c.RedfishAuthMode)
	}
	if c.SerialTransport != "redfish_sol" {
		t.Fatalf("SerialTransport=%q", c.SerialTransport)
	}
	if c.PollIdleInterval != 5*time.Minute {
		t.Fatalf("PollIdleInterval=%s", c.PollIdleInterval)
	}
	if c.PollWatchInterval != 30*time.Second {
		t.Fatalf("PollWatchInterval=%s", c.PollWatchInterval)
	}
	if c.SecretsBackend != "encrypted_file" {
		t.Fatalf("SecretsBackend=%q", c.SecretsBackend)
	}
	if c.SecretsCmd != "" || c.SecretsKey != "" || c.SecretsKeyFile != "" || c.SecretsRequireExternalKey {
		t.Fatalf("secrets key config cmd=%q keyfile=%q require=%v", c.SecretsCmd, c.SecretsKeyFile, c.SecretsRequireExternalKey)
	}
	if c.SecretsCacheTTL != 60*time.Second {
		t.Fatalf("SecretsCacheTTL=%s", c.SecretsCacheTTL)
	}
	if c.VaultAddr != "" || c.VaultToken != "" || c.VaultTokenFile != "" || c.VaultRoleID != "" || c.VaultSecretID != "" || c.VaultNamespace != "" || c.VaultCAFile != "" {
		t.Fatal("vault config should be empty by default")
	}
	if c.VaultMount != "secret" || c.VaultPrefix != "shoal/bmc" {
		t.Fatalf("vault defaults mount=%q prefix=%q", c.VaultMount, c.VaultPrefix)
	}
	if c.EventRetentionDays != 30 || c.TelemetryRetentionDays != 14 {
		t.Fatalf("retention defaults event=%d telemetry=%d", c.EventRetentionDays, c.TelemetryRetentionDays)
	}
	if c.MCPDisabled || len(c.MCPAllowedOrigins) != 0 {
		t.Fatalf("mcp defaults disabled=%v origins=%v", c.MCPDisabled, c.MCPAllowedOrigins)
	}
	if c.TLSCertFile != "" || c.TLSKeyFile != "" || c.GuestURL != "" || c.GuestCASHA256 != "" {
		t.Fatalf("tls/guest defaults cert=%q key=%q url=%q pin=%q", c.TLSCertFile, c.TLSKeyFile, c.GuestURL, c.GuestCASHA256)
	}
}

func TestLoadMCPConfig(t *testing.T) {
	t.Setenv("SHOAL_MCP_ENABLED", "false")
	t.Setenv("SHOAL_MCP_ALLOWED_ORIGINS", "https://a.example, https://b.example")
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.MCPDisabled {
		t.Fatal("expected MCPDisabled=true")
	}
	if len(c.MCPAllowedOrigins) != 2 || c.MCPAllowedOrigins[0] != "https://a.example" || c.MCPAllowedOrigins[1] != "https://b.example" {
		t.Fatalf("MCPAllowedOrigins = %v", c.MCPAllowedOrigins)
	}
	t.Setenv("SHOAL_MCP_ENABLED", "not-a-bool")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for invalid SHOAL_MCP_ENABLED")
	}
}

func TestLoadRetentionDays(t *testing.T) {
	t.Setenv("SHOAL_EVENT_RETENTION_DAYS", "0")
	t.Setenv("SHOAL_TELEMETRY_RETENTION_DAYS", "7")
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.EventRetentionDays != 0 || c.TelemetryRetentionDays != 7 {
		t.Fatalf("got event=%d telemetry=%d", c.EventRetentionDays, c.TelemetryRetentionDays)
	}

	t.Setenv("SHOAL_EVENT_RETENTION_DAYS", "-1")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for negative SHOAL_EVENT_RETENTION_DAYS")
	}
	t.Setenv("SHOAL_EVENT_RETENTION_DAYS", "30")
	t.Setenv("SHOAL_TELEMETRY_RETENTION_DAYS", "-5")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for negative SHOAL_TELEMETRY_RETENTION_DAYS")
	}
	t.Setenv("SHOAL_TELEMETRY_RETENTION_DAYS", "abc")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for non-integer SHOAL_TELEMETRY_RETENTION_DAYS")
	}
}

func TestLoadCustom(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("SHOAL_HTTP_ADDR", ":9090")
	t.Setenv("SHOAL_LOG_LEVEL", "debug")
	t.Setenv("SHOAL_DATA_DIR", dataDir)
	t.Setenv("SHOAL_AI_PROVIDER", "ollama")
	t.Setenv("SHOAL_POLL_IDLE_INTERVAL", "2m")
	t.Setenv("SHOAL_POLL_WATCH_INTERVAL", "10s")
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":9090" {
		t.Fatalf("HTTPAddr=%q", c.HTTPAddr)
	}
	if c.LogLevel != "debug" {
		t.Fatalf("LogLevel=%q", c.LogLevel)
	}
	if c.JobsDir != filepath.Join(dataDir, "jobs") || c.TelemetryDir != filepath.Join(dataDir, "telemetry") {
		t.Fatalf("derived dirs: jobs=%q telemetry=%q", c.JobsDir, c.TelemetryDir)
	}
	if c.PollIdleInterval != 2*time.Minute || c.PollWatchInterval != 10*time.Second {
		t.Fatalf("poll intervals idle=%s watch=%s", c.PollIdleInterval, c.PollWatchInterval)
	}
}

func TestLoadInvalidPollInterval(t *testing.T) {
	t.Setenv("SHOAL_POLL_IDLE_INTERVAL", "nope")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error")
	}
	t.Setenv("SHOAL_POLL_IDLE_INTERVAL", "0s")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for zero")
	}
}

func TestLoadInvalidLogLevel(t *testing.T) {
	t.Setenv("SHOAL_LOG_LEVEL", "verbose")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadSecretsConfig(t *testing.T) {
	dataDir := t.TempDir()
	const (
		key      = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		token    = "hvs.config-token-sentinel"
		secretID = "config-secret-id-sentinel"
	)
	t.Setenv("SHOAL_DATA_DIR", dataDir)
	t.Setenv("SHOAL_SECRETS_BACKEND", " Vault ")
	t.Setenv("SHOAL_SECRETS_CMD", " /usr/local/bin/get-bmc-cred ")
	t.Setenv("SHOAL_SECRETS_CACHE_TTL", "15s")
	t.Setenv("SHOAL_SECRETS_KEY", key)
	t.Setenv("SHOAL_SECRETS_KEY_FILE", "/etc/shoal/secrets.key")
	t.Setenv("SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY", "true")
	t.Setenv("SHOAL_VAULT_ADDR", " https://vault.example:8200 ")
	t.Setenv("SHOAL_VAULT_TOKEN", " "+token+" ")
	t.Setenv("SHOAL_VAULT_TOKEN_FILE", "/etc/shoal/vault-token")
	t.Setenv("SHOAL_VAULT_ROLE_ID", "role-id-sentinel")
	t.Setenv("SHOAL_VAULT_SECRET_ID", secretID)
	t.Setenv("SHOAL_VAULT_MOUNT", "kv")
	t.Setenv("SHOAL_VAULT_PREFIX", "lab/bmc")
	t.Setenv("SHOAL_VAULT_NAMESPACE", "ns-lab")
	t.Setenv("SHOAL_VAULT_CA_FILE", "/etc/shoal/vault-ca.pem")

	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.SecretsDir != filepath.Join(dataDir, "secrets") {
		t.Fatalf("SecretsDir=%q", c.SecretsDir)
	}
	if c.SecretsBackend != "vault" {
		t.Fatalf("SecretsBackend=%q", c.SecretsBackend)
	}
	if c.SecretsCmd != "/usr/local/bin/get-bmc-cred" {
		t.Fatalf("SecretsCmd=%q", c.SecretsCmd)
	}
	if c.SecretsCacheTTL != 15*time.Second {
		t.Fatalf("SecretsCacheTTL=%s", c.SecretsCacheTTL)
	}
	if c.SecretsKey != key || c.SecretsKeyFile != "/etc/shoal/secrets.key" || !c.SecretsRequireExternalKey {
		t.Fatal("secrets key fields were not loaded")
	}
	if c.VaultAddr != "https://vault.example:8200" || c.VaultToken != token {
		t.Fatal("vault address or token was not loaded")
	}
	if c.VaultTokenFile != "/etc/shoal/vault-token" || c.VaultRoleID != "role-id-sentinel" || c.VaultSecretID != secretID {
		t.Fatal("vault auth fields were not loaded")
	}
	if c.VaultMount != "kv" || c.VaultPrefix != "lab/bmc" || c.VaultNamespace != "ns-lab" || c.VaultCAFile != "/etc/shoal/vault-ca.pem" {
		t.Fatalf("vault path mount=%q prefix=%q ns=%q ca=%q", c.VaultMount, c.VaultPrefix, c.VaultNamespace, c.VaultCAFile)
	}
}

func TestLoadInvalidSecretsConfig(t *testing.T) {
	t.Setenv("SHOAL_SECRETS_BACKEND", "memory")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOAL_SECRETS_BACKEND") {
		t.Fatal("expected invalid backend")
	}
	t.Setenv("SHOAL_SECRETS_BACKEND", "encrypted_file")
	t.Setenv("SHOAL_SECRETS_CACHE_TTL", "nope")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOAL_SECRETS_CACHE_TTL") {
		t.Fatal("expected invalid cache ttl")
	}
	t.Setenv("SHOAL_SECRETS_CACHE_TTL", "0s")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected zero cache ttl to fail")
	}
	t.Setenv("SHOAL_SECRETS_CACHE_TTL", "60s")
	t.Setenv("SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY", "maybe")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY") {
		t.Fatal("expected invalid require-external flag")
	}
}
