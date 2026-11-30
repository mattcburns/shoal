// SPDX-License-Identifier: AGPL-3.0-or-later

package config_test

import (
	"path/filepath"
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
		"SHOAL_SECRETS_BACKEND", "SHOAL_SECRETS_KEY", "SHOAL_SECRETS_KEY_FILE",
		"SHOAL_SECRETS_ALLOW_DEV_KEY", "SHOAL_SECRETS_CMD",
		"SHOAL_VAULT_ADDR", "SHOAL_VAULT_TOKEN", "SHOAL_VAULT_ROLE_ID",
		"SHOAL_VAULT_SECRET_ID", "SHOAL_VAULT_MOUNT", "SHOAL_VAULT_KV_VERSION",
		"SHOAL_TELEMETRY_DIR", "SHOAL_DEVICE_STORE_DIR",
		"SHOAL_STATE_PATH", "SHOAL_SITE_ID", "SHOAL_TENANT_ID",
		"SHOAL_EVENT_RETENTION_DAYS", "SHOAL_TELEMETRY_RETENTION_DAYS",
		"SHOAL_FEWSHOT_DIR", "SHOAL_SERIAL_TRANSPORT",
		"SHOAL_POLL_IDLE_INTERVAL", "SHOAL_POLL_WATCH_INTERVAL",
		"SHOAL_MCP_ENABLED",
		"SHOAL_HUB_CAPABILITY_PUB",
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
	if c.MCPDisabled {
		t.Fatal("MCPDisabled defaulted on")
	}
}

func TestLoadMCPEnabled(t *testing.T) {
	t.Setenv("SHOAL_MCP_ENABLED", "false")
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.MCPDisabled {
		t.Fatal("SHOAL_MCP_ENABLED=false left MCP on")
	}
	t.Setenv("SHOAL_MCP_ENABLED", "nope")
	if _, err := config.Load(); err == nil {
		t.Fatal("invalid SHOAL_MCP_ENABLED was accepted")
	}
}

func TestLoadCustom(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("SHOAL_STATE_PATH", "")
	t.Setenv("SHOAL_SITE_ID", "")
	t.Setenv("SHOAL_TENANT_ID", "")
	t.Setenv("SHOAL_EVENT_RETENTION_DAYS", "")
	t.Setenv("SHOAL_TELEMETRY_RETENTION_DAYS", "")
	t.Setenv("SHOAL_SECRETS_BACKEND", "")
	t.Setenv("SHOAL_SECRETS_ALLOW_DEV_KEY", "")
	t.Setenv("SHOAL_VAULT_ADDR", "")
	t.Setenv("SHOAL_VAULT_TOKEN", "")
	t.Setenv("SHOAL_VAULT_MOUNT", "")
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
	if c.StatePath != filepath.Join(dataDir, "state.db") {
		t.Fatalf("StatePath=%q", c.StatePath)
	}
	if c.SiteID != "local" || c.TenantID != "default" {
		t.Fatalf("site=%q tenant=%q", c.SiteID, c.TenantID)
	}
	if c.EventRetentionDays != 30 || c.TelemetryRetentionDays != 14 {
		t.Fatalf("retention events=%d telemetry=%d", c.EventRetentionDays, c.TelemetryRetentionDays)
	}
	if c.SecretsBackend != "local" || c.SecretsAllowDevKey || c.VaultKVVersion != 2 || c.VaultMount != "secret" {
		t.Fatalf("secrets backend=%q dev=%v kv=%d mount=%q", c.SecretsBackend, c.SecretsAllowDevKey, c.VaultKVVersion, c.VaultMount)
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

func TestLoadRetentionZeroDisables(t *testing.T) {
	t.Setenv("SHOAL_EVENT_RETENTION_DAYS", "0")
	t.Setenv("SHOAL_TELEMETRY_RETENTION_DAYS", "0")
	t.Setenv("SHOAL_SITE_ID", "lab")
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.EventRetentionDays != 0 || c.TelemetryRetentionDays != 0 {
		t.Fatalf("retention events=%d telemetry=%d", c.EventRetentionDays, c.TelemetryRetentionDays)
	}
	if c.SiteID != "lab" {
		t.Fatalf("SiteID=%q", c.SiteID)
	}
	t.Setenv("SHOAL_EVENT_RETENTION_DAYS", "-1")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadSecretsBackend(t *testing.T) {
	t.Setenv("SHOAL_SECRETS_BACKEND", "vault")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected vault config error")
	}
	t.Setenv("SHOAL_VAULT_ADDR", "http://127.0.0.1:8200")
	t.Setenv("SHOAL_VAULT_TOKEN", "tok")
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.SecretsBackend != "vault" || c.VaultToken != "tok" {
		t.Fatal("vault config mismatch")
	}
	t.Setenv("SHOAL_SECRETS_BACKEND", "nope")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected invalid backend")
	}
}

func TestLoadInvalidLogLevel(t *testing.T) {
	t.Setenv("SHOAL_LOG_LEVEL", "verbose")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error")
	}
}
