// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads process environment for the Shoal app.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the app configuration contract (env-backed).
type Config struct {
	HTTPAddr               string
	LogLevel               string
	LogFormat              string // "json" (default) | "text"
	DataDir                string // optional root for state.db plus blobs, knowledge, secrets, fewshot, oci-cache
	AIProvider             string
	AIModel                string
	AIVisionModel          string // optional; CompleteVision
	OllamaURL              string
	CloudAIBaseURL         string
	CloudAIAPIKey          string
	RedfishAuthMode        string
	RedfishTLSMode         string
	RedfishCAFile          string
	BMCUsername            string
	BMCPassword            string
	ISOBaseURL             string   // public HTTP prefix for Virtual Media (e.g. http://192.168.1.10:8088/iso)
	ISODir                 string   // optional local directory served at /iso/ by shoal serve (SHOAL_ISO_DIR)
	LiveImageDir           string   // extracted shoal-live-image-amd64 dir for zero-copy single-ISO VirtualISOs (SHOAL_LIVE_IMAGE_DIR)
	ISODebugDir            string   // optional debug dump directory for generated VirtualISOs + layout maps (SHOAL_ISO_DEBUG_DIR; off by default)
	OCICacheDir            string   // local cache for pulled OCI container tarballs (SHOAL_OCI_CACHE_DIR)
	OCIUsername            string   // optional registry username (SHOAL_OCI_USERNAME)
	OCIPassword            string   // optional registry password/token (SHOAL_OCI_PASSWORD)
	OCIInsecure            bool     // allow insecure TLS for lab OCI registries (SHOAL_OCI_INSECURE)
	ArtifactCacheMaxGB     int64    // optional max CAS disk cache size in GiB (SHOAL_ARTIFACT_CACHE_MAX_GB; 0 = unlimited)
	ArtifactAllowedHosts   []string // optional SSRF hostname/suffix allowlist for remote blob.fetch (SHOAL_ARTIFACT_ALLOWED_HOSTS)
	ArtifactUser           string   // optional Basic Auth username for remote blob.fetch
	ArtifactPass           string   // optional Basic Auth password for remote blob.fetch
	ArtifactBearerToken    string   // optional Bearer token for remote blob.fetch
	ArtifactCAFile         string   // optional PEM CA bundle for remote blob.fetch
	SecretsDir             string   // ignored; plaintext secret files are not used
	SecretsBackend         string   // local | vault | exec (SHOAL_SECRETS_BACKEND, default local)
	SecretsKey             string   // SHOAL_SECRETS_KEY (32-byte hex or base64). Never log this.
	SecretsKeyFile         string   // SHOAL_SECRETS_KEY_FILE
	SecretsAllowDevKey     bool     // SHOAL_SECRETS_ALLOW_DEV_KEY lab opt-in
	SecretsCmd             string   // SHOAL_SECRETS_CMD for the exec backend
	VaultAddr              string
	VaultToken             string // never log
	VaultRoleID            string
	VaultSecretID          string // never log
	VaultMount             string
	VaultKVVersion         int
	JobsDir                string // SOL raw logs (job snapshots live in state.db)
	TelemetryDir           string // ignored by shoal serve; telemetry lives in state.db
	StatePath              string // bbolt file (SHOAL_STATE_PATH, default $SHOAL_DATA_DIR/state.db)
	SiteID                 string // SHOAL_SITE_ID, default local
	TenantID               string // SHOAL_TENANT_ID, default default
	EventRetentionDays     int    // SHOAL_EVENT_RETENTION_DAYS, default 30; 0 disables
	TelemetryRetentionDays int    // SHOAL_TELEMETRY_RETENTION_DAYS, default 14; 0 disables
	SerialTransport        string // default serial transport ("redfish_sol" | "tcp_sol")
	FewShotDir             string // append-only learned few-shot JSONL storage
	DeviceStoreDir         string // local file-backed device directory store
	EventsDir              string // segmented causal event log store
	BlobsDir               string // content-addressed blob & artifact store
	KnowledgeDir           string // Markdown guidance store (quirks & runbooks)
	APIToken               string // optional Bearer token protecting /v1/* and POST /mcp
	MCPDisabled            bool   // SHOAL_MCP_ENABLED=false. Zero value leaves POST /mcp on.
	HubCapabilityPub       []byte // SHOAL_HUB_CAPABILITY_PUB PEM. Empty leaves X-Shoal-Capability ignored.
	DrainTimeout           time.Duration
	OTLPEndpoint           string // optional OTLP/HTTP collector base URL (SHOAL_OTLP_ENDPOINT)
	TraceRingSize          int    // in-memory completed job trace ring size (SHOAL_TRACE_RING_SIZE; default 200)
	PprofEnabled           bool   // opt-in /debug/pprof/* mount (SHOAL_PPROF_ENABLED; default false)
	// PollIdleInterval is the background SEL/sensor poll period when no job lease is active.
	PollIdleInterval time.Duration
	// PollWatchInterval is the elevated poll period while a job lease is active on the device.
	PollWatchInterval time.Duration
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
		AIProvider:          strings.ToLower(envOr("SHOAL_AI_PROVIDER", "")),
		AIModel:             os.Getenv("SHOAL_AI_MODEL"),
		AIVisionModel:       os.Getenv("SHOAL_AI_VISION_MODEL"),
		OllamaURL:           os.Getenv("SHOAL_OLLAMA_URL"),
		CloudAIBaseURL:      os.Getenv("SHOAL_CLOUD_AI_BASE_URL"),
		CloudAIAPIKey:       os.Getenv("SHOAL_CLOUD_AI_API_KEY"),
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
		SecretsBackend:      strings.ToLower(envOr("SHOAL_SECRETS_BACKEND", "local")),
		SecretsKey:          strings.TrimSpace(os.Getenv("SHOAL_SECRETS_KEY")),
		SecretsKeyFile:      strings.TrimSpace(os.Getenv("SHOAL_SECRETS_KEY_FILE")),
		SecretsCmd:          strings.TrimSpace(os.Getenv("SHOAL_SECRETS_CMD")),
		VaultAddr:           strings.TrimRight(strings.TrimSpace(os.Getenv("SHOAL_VAULT_ADDR")), "/"),
		VaultToken:          strings.TrimSpace(os.Getenv("SHOAL_VAULT_TOKEN")),
		VaultRoleID:         strings.TrimSpace(os.Getenv("SHOAL_VAULT_ROLE_ID")),
		VaultSecretID:       strings.TrimSpace(os.Getenv("SHOAL_VAULT_SECRET_ID")),
		VaultMount:          strings.Trim(envOr("SHOAL_VAULT_MOUNT", "secret"), "/"),
		VaultKVVersion:      2,
		JobsDir:             sub("SHOAL_JOBS_DIR", "jobs"),
		TelemetryDir:        sub("SHOAL_TELEMETRY_DIR", "telemetry"),
		StatePath:           sub("SHOAL_STATE_PATH", "state.db"),
		SiteID:              envOr("SHOAL_SITE_ID", "local"),
		TenantID:            envOr("SHOAL_TENANT_ID", "default"),
		SerialTransport:     strings.ToLower(envOr("SHOAL_SERIAL_TRANSPORT", "redfish_sol")),
		FewShotDir:          sub("SHOAL_FEWSHOT_DIR", "fewshot"),
		DeviceStoreDir:      sub("SHOAL_DEVICE_STORE_DIR", "devices"),
		EventsDir:           sub("SHOAL_EVENTS_DIR", "events"),
		BlobsDir:            sub("SHOAL_BLOBS_DIR", "blobs"),
		KnowledgeDir:        sub("SHOAL_KNOWLEDGE_DIR", "knowledge"),
		APIToken:            os.Getenv("SHOAL_API_TOKEN"),
		OTLPEndpoint:        strings.TrimSpace(os.Getenv("SHOAL_OTLP_ENDPOINT")),
		TraceRingSize:       200,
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
	if v := os.Getenv("SHOAL_PPROF_ENABLED"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_PPROF_ENABLED: %w", err)
		}
		c.PprofEnabled = b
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

	eventDays, err := envNonNegInt("SHOAL_EVENT_RETENTION_DAYS", 30)
	if err != nil {
		return Config{}, err
	}
	c.EventRetentionDays = eventDays
	telemDays, err := envNonNegInt("SHOAL_TELEMETRY_RETENTION_DAYS", 14)
	if err != nil {
		return Config{}, err
	}
	c.TelemetryRetentionDays = telemDays

	if v := strings.TrimSpace(os.Getenv("SHOAL_SECRETS_ALLOW_DEV_KEY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_SECRETS_ALLOW_DEV_KEY: %w", err)
		}
		c.SecretsAllowDevKey = b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_VAULT_KV_VERSION")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || (n != 1 && n != 2) {
			return Config{}, fmt.Errorf("config: SHOAL_VAULT_KV_VERSION must be 1 or 2")
		}
		c.VaultKVVersion = n
	}

	if v := os.Getenv("SHOAL_OCI_INSECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_OCI_INSECURE: %w", err)
		}
		c.OCIInsecure = b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_MCP_ENABLED")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_MCP_ENABLED: %w", err)
		}
		c.MCPDisabled = !b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_HUB_CAPABILITY_PUB")); v != "" {
		b, err := os.ReadFile(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_HUB_CAPABILITY_PUB: %w", err)
		}
		if len(bytes.TrimSpace(b)) == 0 {
			return Config{}, fmt.Errorf("config: SHOAL_HUB_CAPABILITY_PUB is empty")
		}
		c.HubCapabilityPub = b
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
	if c.AIProvider != "" {
		switch c.AIProvider {
		case "ollama", "cloud":
		default:
			return fmt.Errorf("config: invalid SHOAL_AI_PROVIDER %q", c.AIProvider)
		}
	}
	switch c.SecretsBackend {
	case "local", "vault", "exec":
	default:
		return fmt.Errorf("config: invalid SHOAL_SECRETS_BACKEND %q", c.SecretsBackend)
	}
	if c.SecretsBackend == "vault" {
		if c.VaultAddr == "" {
			return fmt.Errorf("config: SHOAL_VAULT_ADDR is required when SHOAL_SECRETS_BACKEND=vault")
		}
		if c.VaultToken == "" && (c.VaultRoleID == "" || c.VaultSecretID == "") {
			return fmt.Errorf("config: vault requires SHOAL_VAULT_TOKEN or SHOAL_VAULT_ROLE_ID and SHOAL_VAULT_SECRET_ID")
		}
	}
	if c.SecretsBackend == "exec" && c.SecretsCmd == "" {
		return fmt.Errorf("config: SHOAL_SECRETS_CMD is required when SHOAL_SECRETS_BACKEND=exec")
	}
	if c.VaultKVVersion != 1 && c.VaultKVVersion != 2 {
		return fmt.Errorf("config: SHOAL_VAULT_KV_VERSION must be 1 or 2")
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envNonNegInt(key string, def int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("config: %s must be >= 0", key)
	}
	return n, nil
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
