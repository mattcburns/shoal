// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads process environment for the Shoal app.
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the app configuration contract (env-backed).
type Config struct {
	HTTPAddr                  string
	LogLevel                  string
	LogFormat                 string // "json" (default) | "text"
	DataDir                   string // optional root directory for local file stores (devices, jobs, events, blobs, knowledge, telemetry, secrets, oci-cache)
	RedfishAuthMode           string
	RedfishTLSMode            string
	RedfishCAFile             string
	BMCUsername               string
	BMCPassword               string
	ISOBaseURL                string   // public HTTP prefix for Virtual Media (e.g. http://192.168.1.10:8088/iso)
	ISODir                    string   // optional local directory served at /iso/ by shoal serve (SHOAL_ISO_DIR)
	LiveImageDir              string   // extracted shoal-live-image-amd64 dir for zero-copy single-ISO VirtualISOs (SHOAL_LIVE_IMAGE_DIR)
	ISODebugDir               string   // optional debug dump directory for generated VirtualISOs + layout maps (SHOAL_ISO_DEBUG_DIR; off by default)
	OCICacheDir               string   // local cache for pulled OCI container tarballs (SHOAL_OCI_CACHE_DIR)
	OCIUsername               string   // optional registry username (SHOAL_OCI_USERNAME)
	OCIPassword               string   // optional registry password/token (SHOAL_OCI_PASSWORD)
	OCIInsecure               bool     // allow insecure TLS for lab OCI registries (SHOAL_OCI_INSECURE)
	ArtifactCacheMaxGB        int64    // optional max CAS disk cache size in GiB (SHOAL_ARTIFACT_CACHE_MAX_GB; 0 = unlimited)
	ArtifactAllowedHosts      []string // optional SSRF hostname/suffix allowlist for remote blob.fetch (SHOAL_ARTIFACT_ALLOWED_HOSTS)
	ArtifactUser              string   // optional Basic Auth username for remote blob.fetch
	ArtifactPass              string   // optional Basic Auth password for remote blob.fetch
	ArtifactBearerToken       string   // optional Bearer token for remote blob.fetch
	ArtifactCAFile            string   // optional PEM CA bundle for remote blob.fetch
	SecretsDir                string
	SecretsBackend            string        // SHOAL_SECRETS_BACKEND: encrypted_file (default), vault, or exec
	SecretsCmd                string        // SHOAL_SECRETS_CMD, exec helper path
	SecretsCacheTTL           time.Duration // SHOAL_SECRETS_CACHE_TTL, default 60s; vault and exec only
	SecretsKey                string        // SHOAL_SECRETS_KEY, 64 hex chars or base64 of 32 bytes
	SecretsKeyFile            string        // SHOAL_SECRETS_KEY_FILE
	SecretsRequireExternalKey bool          // SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY
	VaultAddr                 string        // SHOAL_VAULT_ADDR
	VaultToken                string        // SHOAL_VAULT_TOKEN
	VaultTokenFile            string        // SHOAL_VAULT_TOKEN_FILE
	VaultRoleID               string        // SHOAL_VAULT_ROLE_ID
	VaultSecretID             string        // SHOAL_VAULT_SECRET_ID
	VaultMount                string        // SHOAL_VAULT_MOUNT, default secret
	VaultPrefix               string        // SHOAL_VAULT_PREFIX, default shoal/bmc
	VaultNamespace            string        // SHOAL_VAULT_NAMESPACE
	VaultCAFile               string        // SHOAL_VAULT_CA_FILE
	JobsDir                   string
	TelemetryDir              string
	SerialTransport           string // default serial transport ("redfish_sol" | "tcp_sol")
	DeviceStoreDir            string // local file-backed device directory store
	EventsDir                 string // segmented causal event log store
	BlobsDir                  string // content-addressed blob & artifact store
	KnowledgeDir              string // Markdown guidance store (quirks & runbooks)
	APIToken                  string // optional Bearer token protecting /v1/*
	DrainTimeout              time.Duration
	OTLPEndpoint              string // optional OTLP/HTTP collector base URL (SHOAL_OTLP_ENDPOINT)
	TraceRingSize             int    // in-memory completed job trace ring size (SHOAL_TRACE_RING_SIZE; default 200)
	PprofEnabled              bool   // opt-in /debug/pprof/* mount (SHOAL_PPROF_ENABLED; default false)
	// PollIdleInterval is the background SEL/sensor poll period when no job lease is active.
	PollIdleInterval time.Duration
	// PollWatchInterval is the elevated poll period while a job lease is active on the device.
	PollWatchInterval time.Duration
	// EventRetentionDays is the age threshold in days for pruning closed eventlog segments (0 disables).
	EventRetentionDays int
	// TelemetryRetentionDays is the age threshold in days for pruning telemetry JSONL files (0 disables).
	TelemetryRetentionDays int
	// MCPDisabled disables POST /mcp when SHOAL_MCP_ENABLED=false.
	MCPDisabled bool
	// MCPAllowedOrigins is an optional allowlist of Origin header values permitted on /mcp.
	MCPAllowedOrigins []string
	// TLSCertFile and TLSKeyFile enable optional native HTTPS on shoal serve
	// (SHOAL_TLS_CERT_FILE and SHOAL_TLS_KEY_FILE). Both must be set together.
	TLSCertFile string
	TLSKeyFile  string
	// GuestURL is the externally reachable base URL dialed by in-band shoal-guestd
	// over HTTP/HTTPS (SHOAL_GUEST_URL).
	GuestURL string
	// GuestCASHA256 is the optional lowercase 64-hex SHA-256 certificate pin enforced
	// by shoal-guestd over HTTPS (SHOAL_GUEST_CA_SHA256). When empty and native TLS
	// is enabled, the pin is derived from TLSCertFile.
	GuestCASHA256 string
	// UIDisabled disables the embedded web UI (/, /ui/*) when SHOAL_UI_ENABLED=false.
	UIDisabled bool
	// UIReadOnly hides/disables mutating controls in the embedded web UI (SHOAL_UI_READONLY=true).
	UIReadOnly bool
	// UIDemoEnabled enables the opt-in Demo & Fault Injection pane in the web UI (SHOAL_UI_DEMO_ENABLED=true).
	UIDemoEnabled bool
}

// Load reads SHOAL_* environment variables with cross-platform defaults.
func Load() (Config, error) {
	dataDir := strings.TrimSpace(os.Getenv("SHOAL_DATA_DIR"))
	sub := func(envKey, name string) string {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			return v
		}
		if dataDir != "" {
			return filepath.Join(dataDir, name)
		}
		return ""
	}

	c := Config{
		HTTPAddr:            envOr("SHOAL_HTTP_ADDR", ":8088"),
		LogLevel:            strings.ToLower(envOr("SHOAL_LOG_LEVEL", "info")),
		LogFormat:           strings.ToLower(envOr("SHOAL_LOG_FORMAT", "json")),
		DataDir:             dataDir,
		RedfishAuthMode:     strings.ToLower(envOr("SHOAL_REDFISH_AUTH_MODE", "basic")),
		RedfishTLSMode:      strings.ToLower(envOr("SHOAL_REDFISH_TLS_MODE", "off")),
		RedfishCAFile:       os.Getenv("SHOAL_REDFISH_CA_FILE"),
		BMCUsername:         os.Getenv("SHOAL_BMC_USERNAME"),
		BMCPassword:         os.Getenv("SHOAL_BMC_PASSWORD"),
		ISOBaseURL:          os.Getenv("SHOAL_ISO_BASE_URL"),
		ISODir:              strings.TrimSpace(os.Getenv("SHOAL_ISO_DIR")),
		LiveImageDir:        strings.TrimSpace(os.Getenv("SHOAL_LIVE_IMAGE_DIR")),
		ISODebugDir:         strings.TrimSpace(os.Getenv("SHOAL_ISO_DEBUG_DIR")),
		OCICacheDir:         sub("SHOAL_OCI_CACHE_DIR", "oci-cache"),
		OCIUsername:         os.Getenv("SHOAL_OCI_USERNAME"),
		OCIPassword:         os.Getenv("SHOAL_OCI_PASSWORD"),
		ArtifactUser:        os.Getenv("SHOAL_ARTIFACT_USER"),
		ArtifactPass:        os.Getenv("SHOAL_ARTIFACT_PASS"),
		ArtifactBearerToken: os.Getenv("SHOAL_ARTIFACT_BEARER_TOKEN"),
		ArtifactCAFile:      strings.TrimSpace(os.Getenv("SHOAL_ARTIFACT_CA_FILE")),
		SecretsDir:          sub("SHOAL_SECRETS_DIR", "secrets"),
		JobsDir:             sub("SHOAL_JOBS_DIR", "jobs"),
		TelemetryDir:        sub("SHOAL_TELEMETRY_DIR", "telemetry"),
		SerialTransport:     strings.ToLower(envOr("SHOAL_SERIAL_TRANSPORT", "redfish_sol")),
		DeviceStoreDir:      sub("SHOAL_DEVICE_STORE_DIR", "devices"),
		EventsDir:           sub("SHOAL_EVENTS_DIR", "events"),
		BlobsDir:            sub("SHOAL_BLOBS_DIR", "blobs"),
		KnowledgeDir:        sub("SHOAL_KNOWLEDGE_DIR", "knowledge"),
		APIToken:            os.Getenv("SHOAL_API_TOKEN"),
		OTLPEndpoint:           strings.TrimSpace(os.Getenv("SHOAL_OTLP_ENDPOINT")),
		TraceRingSize:          200,
		EventRetentionDays:     30,
		TelemetryRetentionDays: 14,
		TLSCertFile:            strings.TrimSpace(os.Getenv("SHOAL_TLS_CERT_FILE")),
		TLSKeyFile:             strings.TrimSpace(os.Getenv("SHOAL_TLS_KEY_FILE")),
		GuestURL:               strings.TrimRight(strings.TrimSpace(os.Getenv("SHOAL_GUEST_URL")), "/"),
		GuestCASHA256:          strings.ToLower(strings.TrimSpace(os.Getenv("SHOAL_GUEST_CA_SHA256"))),
	}
	if rawHosts := strings.TrimSpace(os.Getenv("SHOAL_ARTIFACT_ALLOWED_HOSTS")); rawHosts != "" {
		for _, h := range strings.Split(rawHosts, ",") {
			if sh := strings.ToLower(strings.TrimSpace(h)); sh != "" {
				c.ArtifactAllowedHosts = append(c.ArtifactAllowedHosts, sh)
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_ARTIFACT_CACHE_MAX_GB")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("config: SHOAL_ARTIFACT_CACHE_MAX_GB must be >= 0")
		}
		c.ArtifactCacheMaxGB = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_TRACE_RING_SIZE")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("config: SHOAL_TRACE_RING_SIZE must be > 0")
		}
		c.TraceRingSize = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_EVENT_RETENTION_DAYS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("config: SHOAL_EVENT_RETENTION_DAYS must be >= 0")
		}
		c.EventRetentionDays = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_TELEMETRY_RETENTION_DAYS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("config: SHOAL_TELEMETRY_RETENTION_DAYS must be >= 0")
		}
		c.TelemetryRetentionDays = n
	}
	if v := os.Getenv("SHOAL_PPROF_ENABLED"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_PPROF_ENABLED: %w", err)
		}
		c.PprofEnabled = b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_MCP_ENABLED")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_MCP_ENABLED: %w", err)
		}
		c.MCPDisabled = !b
	}
	if rawOrigins := strings.TrimSpace(os.Getenv("SHOAL_MCP_ALLOWED_ORIGINS")); rawOrigins != "" {
		for _, o := range strings.Split(rawOrigins, ",") {
			if so := strings.TrimSpace(o); so != "" {
				c.MCPAllowedOrigins = append(c.MCPAllowedOrigins, so)
			}
		}
	}
	drain, err := envDuration("SHOAL_DRAIN_TIMEOUT", 30*time.Minute)
	if err != nil {
		return Config{}, err
	}
	c.DrainTimeout = drain
	idle, err := envDuration("SHOAL_POLL_IDLE_INTERVAL", 5*time.Minute)
	if err != nil {
		return Config{}, err
	}
	c.PollIdleInterval = idle
	watch, err := envDuration("SHOAL_POLL_WATCH_INTERVAL", 30*time.Second)
	if err != nil {
		return Config{}, err
	}
	c.PollWatchInterval = watch

	if v := os.Getenv("SHOAL_OCI_INSECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_OCI_INSECURE: %w", err)
		}
		c.OCIInsecure = b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_UI_ENABLED")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_UI_ENABLED: %w", err)
		}
		c.UIDisabled = !b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_UI_READONLY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_UI_READONLY: %w", err)
		}
		c.UIReadOnly = b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_UI_DEMO_ENABLED")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_UI_DEMO_ENABLED: %w", err)
		}
		c.UIDemoEnabled = b
	}

	if err := c.loadSecrets(); err != nil {
		return Config{}, err
	}

	if err := c.validateBasics(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c Config) validateBasics() error {
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("config: invalid SHOAL_LOG_LEVEL %q", c.LogLevel)
	}
	switch c.RedfishAuthMode {
	case "basic", "session":
	default:
		return fmt.Errorf("config: invalid SHOAL_REDFISH_AUTH_MODE %q", c.RedfishAuthMode)
	}
	switch c.RedfishTLSMode {
	case "off", "insecure", "custom_ca":
	default:
		return fmt.Errorf("config: invalid SHOAL_REDFISH_TLS_MODE %q", c.RedfishTLSMode)
	}
	if c.RedfishTLSMode == "custom_ca" && c.RedfishCAFile == "" {
		return fmt.Errorf("config: SHOAL_REDFISH_CA_FILE required when TLS mode is custom_ca")
	}
	switch c.SerialTransport {
	case "redfish_sol", "tcp_sol":
	default:
		return fmt.Errorf("config: invalid SHOAL_SERIAL_TRANSPORT %q", c.SerialTransport)
	}
	switch c.SecretsBackend {
	case "encrypted_file", "vault", "exec":
	default:
		return fmt.Errorf("config: invalid SHOAL_SECRETS_BACKEND %q", c.SecretsBackend)
	}
	if (c.TLSCertFile != "") != (c.TLSKeyFile != "") {
		return fmt.Errorf("config: SHOAL_TLS_CERT_FILE and SHOAL_TLS_KEY_FILE must both be set")
	}
	if c.GuestURL != "" {
		u, err := url.Parse(c.GuestURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("config: invalid SHOAL_GUEST_URL %q (must be http:// or https:// with host)", c.GuestURL)
		}
		if u.User != nil {
			return fmt.Errorf("config: SHOAL_GUEST_URL must not contain userinfo")
		}
	}
	if c.GuestCASHA256 != "" && !IsValidSHA256Hex(c.GuestCASHA256) {
		return fmt.Errorf("config: invalid SHOAL_GUEST_CA_SHA256 (must be 64 hex characters)")
	}
	return nil
}

func (c *Config) loadSecrets() error {
	c.SecretsBackend = "encrypted_file"
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("SHOAL_SECRETS_BACKEND"))); v != "" {
		c.SecretsBackend = v
	}
	c.SecretsCmd = strings.TrimSpace(os.Getenv("SHOAL_SECRETS_CMD"))
	c.SecretsKey = strings.TrimSpace(os.Getenv("SHOAL_SECRETS_KEY"))
	c.SecretsKeyFile = strings.TrimSpace(os.Getenv("SHOAL_SECRETS_KEY_FILE"))
	if v := strings.TrimSpace(os.Getenv("SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("config: SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY: %w", err)
		}
		c.SecretsRequireExternalKey = b
	}
	ttl, err := envDuration("SHOAL_SECRETS_CACHE_TTL", 60*time.Second)
	if err != nil {
		return err
	}
	c.SecretsCacheTTL = ttl

	c.VaultAddr = strings.TrimSpace(os.Getenv("SHOAL_VAULT_ADDR"))
	c.VaultToken = strings.TrimSpace(os.Getenv("SHOAL_VAULT_TOKEN"))
	c.VaultTokenFile = strings.TrimSpace(os.Getenv("SHOAL_VAULT_TOKEN_FILE"))
	c.VaultRoleID = strings.TrimSpace(os.Getenv("SHOAL_VAULT_ROLE_ID"))
	c.VaultSecretID = strings.TrimSpace(os.Getenv("SHOAL_VAULT_SECRET_ID"))
	c.VaultMount = "secret"
	if v := strings.TrimSpace(os.Getenv("SHOAL_VAULT_MOUNT")); v != "" {
		c.VaultMount = v
	}
	c.VaultPrefix = "shoal/bmc"
	if v := strings.TrimSpace(os.Getenv("SHOAL_VAULT_PREFIX")); v != "" {
		c.VaultPrefix = v
	}
	c.VaultNamespace = strings.TrimSpace(os.Getenv("SHOAL_VAULT_NAMESPACE"))
	c.VaultCAFile = strings.TrimSpace(os.Getenv("SHOAL_VAULT_CA_FILE"))
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("config: %s: %w", key, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("config: %s must be > 0", key)
	}
	return d, nil
}
