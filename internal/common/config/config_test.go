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
		"SHOAL_REDFISH_AUTH_MODE", "SHOAL_REDFISH_INSECURE", "SHOAL_REDFISH_CA_FILE",
		"SHOAL_TRUST_DIR", "SHOAL_TLS_PQC_MODE",
		"SHOAL_BMC_USERNAME", "SHOAL_BMC_PASSWORD", "SHOAL_ISO_BASE_URL",
		"SHOAL_SECRETS_DIR", "SHOAL_JOBS_DIR",
		"SHOAL_SERIAL_TRANSPORT",
		"SHOAL_POLL_IDLE_INTERVAL", "SHOAL_POLL_WATCH_INTERVAL",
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
	if c.RedfishInsecure {
		t.Fatalf("RedfishInsecure=%v want false", c.RedfishInsecure)
	}
	if c.TLSPQCMode != "hybrid" {
		t.Fatalf("TLSPQCMode=%q want hybrid", c.TLSPQCMode)
	}
	if c.SerialTransport != "redfish_sol" {
		t.Fatalf("SerialTransport=%q", c.SerialTransport)
	}
	if c.GuestTransport != "sol" {
		t.Fatalf("GuestTransport=%q", c.GuestTransport)
	}
	if c.GuestRPCMaxBytes != 16<<20 {
		t.Fatalf("GuestRPCMaxBytes=%d", c.GuestRPCMaxBytes)
	}
	if c.PollIdleInterval != 5*time.Minute {
		t.Fatalf("PollIdleInterval=%s", c.PollIdleInterval)
	}
	if c.PollWatchInterval != 30*time.Second {
		t.Fatalf("PollWatchInterval=%s", c.PollWatchInterval)
	}
}

func TestLoadCustom(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("SHOAL_HTTP_ADDR", ":9090")
	t.Setenv("SHOAL_LOG_LEVEL", "debug")
	t.Setenv("SHOAL_DATA_DIR", dataDir)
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
	if c.JobsDir != filepath.Join(dataDir, "jobs") {
		t.Fatalf("derived jobs dir: %q", c.JobsDir)
	}
	if c.BackupDir != filepath.Join(dataDir, "backups") {
		t.Fatalf("BackupDir=%q", c.BackupDir)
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

func TestLoadGuestTransportConfig(t *testing.T) {
	t.Setenv("SHOAL_GUEST_TRANSPORT", "DUAL")
	t.Setenv("SHOAL_GUEST_BASE_URL", "https://10.0.0.5:8088")
	t.Setenv("SHOAL_GUEST_RPC_MAX_BYTES", "33554432")
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.GuestTransport != "dual" || c.GuestBaseURL != "https://10.0.0.5:8088" || c.GuestRPCMaxBytes != 33554432 {
		t.Fatalf("unexpected guest config: %+v", c)
	}

	t.Setenv("SHOAL_GUEST_TRANSPORT", "ssh")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for invalid SHOAL_GUEST_TRANSPORT")
	}
	t.Setenv("SHOAL_GUEST_TRANSPORT", "sol")
	t.Setenv("SHOAL_GUEST_RPC_MAX_BYTES", "0")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for zero SHOAL_GUEST_RPC_MAX_BYTES")
	}
}

func TestLoadPhase5SecurityConfig(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("SHOAL_DATA_DIR", dataDir)
	t.Setenv("SHOAL_RECEIPT_SIGNING_KEY_FILE", "/etc/shoal/signing.key")
	t.Setenv("SHOAL_ATTEST_VERIFIER_URL", "https://verifier.example.com/v1/verify")
	t.Setenv("SHOAL_ATTEST_VERIFIER_CMD", "/usr/local/bin/verify-attest")
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ReceiptSigningKeyFile != "/etc/shoal/signing.key" {
		t.Fatalf("ReceiptSigningKeyFile=%q", c.ReceiptSigningKeyFile)
	}
	if c.TrustDir != filepath.Join(dataDir, "trust") {
		t.Fatalf("TrustDir=%q", c.TrustDir)
	}
	if c.AttestVerifier != "builtin" {
		t.Fatalf("AttestVerifier=%q", c.AttestVerifier)
	}
	t.Setenv("SHOAL_REDFISH_INSECURE", "true")
	c2, err := config.Load()
	if err != nil {
		t.Fatalf("Load with SHOAL_REDFISH_INSECURE=true: %v", err)
	}
	if !c2.RedfishInsecure {
		t.Fatal("expected RedfishInsecure=true")
	}
	t.Setenv("SHOAL_REDFISH_INSECURE", "notabool")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for invalid SHOAL_REDFISH_INSECURE")
	}
	if c.AttestVerifierURL != "https://verifier.example.com/v1/verify" {
		t.Fatalf("AttestVerifierURL=%q", c.AttestVerifierURL)
	}
	if c.AttestVerifierCmd != "/usr/local/bin/verify-attest" {
		t.Fatalf("AttestVerifierCmd=%q", c.AttestVerifierCmd)
	}
}

func TestLoadMenuControlConfig(t *testing.T) {
	t.Setenv("SHOAL_REDFISH_INSECURE", "")
	t.Setenv("SHOAL_MENU_FALLBACK_POLICY", "")
	t.Setenv("SHOAL_CONSOLE_TRACE_MAX_STEPS", "")
	def, err := config.Load()
	if err != nil {
		t.Fatalf("Load defaults: %v", err)
	}
	if def.MenuFallbackPolicy != "advisory" || def.ConsoleTraceMaxSteps != 256 {
		t.Fatalf("unexpected defaults: policy=%q max_steps=%d", def.MenuFallbackPolicy, def.ConsoleTraceMaxSteps)
	}

	t.Setenv("SHOAL_MENU_FALLBACK_POLICY", "STRICT_REDFISH_FIRST")
	t.Setenv("SHOAL_CONSOLE_TRACE_MAX_STEPS", "512")
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load custom: %v", err)
	}
	if c.MenuFallbackPolicy != "strict_redfish_first" || c.ConsoleTraceMaxSteps != 512 {
		t.Fatalf("unexpected custom menu config: policy=%q max_steps=%d", c.MenuFallbackPolicy, c.ConsoleTraceMaxSteps)
	}

	t.Setenv("SHOAL_MENU_FALLBACK_POLICY", "invalid")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for invalid SHOAL_MENU_FALLBACK_POLICY")
	}
	t.Setenv("SHOAL_MENU_FALLBACK_POLICY", "require_reason")
	t.Setenv("SHOAL_CONSOLE_TRACE_MAX_STEPS", "-1")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for negative SHOAL_CONSOLE_TRACE_MAX_STEPS")
	}
}
