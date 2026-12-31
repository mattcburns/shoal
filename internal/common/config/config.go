// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/netvrf"
)

type Config struct {
	HTTPAddr                  string
	HTTPVRF                   string
	ISOHTTPAddr               string
	ISOHTTPVRF                string
	BMCVRF                    string
	ArtifactVRF               string
	StorageProfile            string
	EphemeralDir              string
	TelemetryStore            string
	PassthroughBufferMB       int
	MaxConcurrentPolls        int
	MaxConcurrentJobs         int
	MaxConcurrentBoots        int
	HotJobCache               int
	LogLevel                  string
	LogFormat                 string
	DataDir                   string
	BackupDir                 string
	RedfishAuthMode           string
	RedfishTLSMode            string
	RedfishCAFile             string
	TLSPQCMode                string
	BMCTLSPQCMode             string
	TLSCertFile               string
	TLSKeyFile                string
	TLSClientCAFile           string
	BMCUsername               string
	BMCPassword               string
	BMCSSHHostKeyFingerprint  string
	BMCSSHStrictHostKey       bool
	BMCSSHRequirePQKEX        bool
	ISOBaseURL                string
	ISODir                    string
	LiveImageDir              string
	ISODebugDir               string
	OCICacheDir               string
	OCIUsername               string
	OCIPassword               string
	OCIInsecure               bool
	ArtifactCacheMaxGB        int64
	ArtifactAllowedHosts      []string
	ArtifactUser              string
	ArtifactPass              string
	ArtifactBearerToken       string
	ArtifactCAFile            string
	SecretsDir                string
	SecretsBackend            string
	SecretsKey                string
	SecretsKeyFile            string
	SecretsRequireExternalKey bool
	SecretsCmd                string
	SecretsCacheTTL           time.Duration
	VaultAddr                 string
	VaultToken                string
	VaultTokenFile            string
	VaultRoleID               string
	VaultSecretID             string
	VaultMount                string
	VaultPrefix               string
	VaultNamespace            string
	VaultCAFile               string
	JobsDir                   string
	SerialTransport           string
	GuestTransport            string
	GuestBaseURL              string
	GuestRPCMaxBytes          int64
	BlobsDir                  string
	KnowledgeDir              string
	VendorsDir                string
	AuthRequired              bool
	MetricsPublic             bool
	OIDCIssuer                string
	OIDCAudience              string
	OIDCJWKSURL               string
	OIDCRolesClaim            string
	OIDCScopeClaim            string
	OIDCCAFile                string
	OIDCAllowedAlgs           []string
	AuditRetentionDays        int
	AuditWebhookURL           string
	AuditWebhookToken         string
	AuditSyslogAddr           string
	ReceiptSigningKeyFile     string
	TrustBundlesDir           string
	AttestVerifierURL         string
	AttestVerifierCmd         string
	CertSignerCmd             string
	CertSignerTimeout         time.Duration
	APIToken                  string
	DrainTimeout              time.Duration
	OTLPEndpoint              string
	TraceRingSize             int
	PprofEnabled              bool
	MCPDisabled               bool
	PollIdleInterval          time.Duration
	PollWatchInterval         time.Duration
	EventRetentionDays        int
	TelemetryRetentionDays    int
}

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
		HTTPAddr:                 envOr("SHOAL_HTTP_ADDR", ":8088"),
		HTTPVRF:                  strings.TrimSpace(os.Getenv("SHOAL_HTTP_VRF")),
		ISOHTTPAddr:              strings.TrimSpace(os.Getenv("SHOAL_ISO_HTTP_ADDR")),
		ISOHTTPVRF:               strings.TrimSpace(os.Getenv("SHOAL_ISO_HTTP_VRF")),
		BMCVRF:                   strings.TrimSpace(os.Getenv("SHOAL_BMC_VRF")),
		ArtifactVRF:              strings.TrimSpace(os.Getenv("SHOAL_ARTIFACT_VRF")),
		StorageProfile:           strings.ToLower(envOr("SHOAL_STORAGE_PROFILE", "standard")),
		EphemeralDir:             strings.TrimSpace(os.Getenv("SHOAL_EPHEMERAL_DIR")),
		TelemetryStore:           strings.ToLower(envOr("SHOAL_TELEMETRY_STORE", "sqlite")),
		PassthroughBufferMB:      4,
		MaxConcurrentPolls:       32,
		HotJobCache:              500,
		LogLevel:                 strings.ToLower(envOr("SHOAL_LOG_LEVEL", "info")),
		LogFormat:                strings.ToLower(envOr("SHOAL_LOG_FORMAT", "json")),
		DataDir:                  dataDir,
		BackupDir:                sub("SHOAL_BACKUP_DIR", "backups"),
		RedfishAuthMode:          strings.ToLower(envOr("SHOAL_REDFISH_AUTH_MODE", "basic")),
		RedfishTLSMode:           strings.ToLower(envOr("SHOAL_REDFISH_TLS_MODE", "off")),
		RedfishCAFile:            os.Getenv("SHOAL_REDFISH_CA_FILE"),
		TLSPQCMode:               strings.ToLower(envOr("SHOAL_TLS_PQC_MODE", "hybrid")),
		BMCTLSPQCMode:            strings.ToLower(envOr("SHOAL_BMC_TLS_PQC_MODE", "hybrid")),
		TLSCertFile:              strings.TrimSpace(os.Getenv("SHOAL_TLS_CERT_FILE")),
		TLSKeyFile:               strings.TrimSpace(os.Getenv("SHOAL_TLS_KEY_FILE")),
		TLSClientCAFile:          strings.TrimSpace(os.Getenv("SHOAL_TLS_CLIENT_CA_FILE")),
		BMCUsername:              os.Getenv("SHOAL_BMC_USERNAME"),
		BMCPassword:              os.Getenv("SHOAL_BMC_PASSWORD"),
		BMCSSHHostKeyFingerprint: strings.TrimSpace(os.Getenv("SHOAL_BMC_SSH_HOST_KEY_FINGERPRINT")),
		ISOBaseURL:               os.Getenv("SHOAL_ISO_BASE_URL"),
		ISODir:                   strings.TrimSpace(os.Getenv("SHOAL_ISO_DIR")),
		LiveImageDir:             strings.TrimSpace(os.Getenv("SHOAL_LIVE_IMAGE_DIR")),
		ISODebugDir:              strings.TrimSpace(os.Getenv("SHOAL_ISO_DEBUG_DIR")),
		OCICacheDir:              sub("SHOAL_OCI_CACHE_DIR", "oci-cache"),
		OCIUsername:              os.Getenv("SHOAL_OCI_USERNAME"),
		OCIPassword:              os.Getenv("SHOAL_OCI_PASSWORD"),
		ArtifactUser:             os.Getenv("SHOAL_ARTIFACT_USER"),
		ArtifactPass:             os.Getenv("SHOAL_ARTIFACT_PASS"),
		ArtifactBearerToken:      os.Getenv("SHOAL_ARTIFACT_BEARER_TOKEN"),
		ArtifactCAFile:           strings.TrimSpace(os.Getenv("SHOAL_ARTIFACT_CA_FILE")),
		SecretsDir:               sub("SHOAL_SECRETS_DIR", "secrets"),
		SecretsBackend:           strings.ToLower(envOr("SHOAL_SECRETS_BACKEND", "encrypted_file")),
		SecretsKey:               strings.TrimSpace(os.Getenv("SHOAL_SECRETS_KEY")),
		SecretsKeyFile:           strings.TrimSpace(os.Getenv("SHOAL_SECRETS_KEY_FILE")),
		SecretsCmd:               strings.TrimSpace(os.Getenv("SHOAL_SECRETS_CMD")),
		SecretsCacheTTL:          60 * time.Second,
		VaultAddr:                strings.TrimSpace(os.Getenv("SHOAL_VAULT_ADDR")),
		VaultToken:               strings.TrimSpace(os.Getenv("SHOAL_VAULT_TOKEN")),
		VaultTokenFile:           strings.TrimSpace(os.Getenv("SHOAL_VAULT_TOKEN_FILE")),
		VaultRoleID:              strings.TrimSpace(os.Getenv("SHOAL_VAULT_ROLE_ID")),
		VaultSecretID:            strings.TrimSpace(os.Getenv("SHOAL_VAULT_SECRET_ID")),
		VaultMount:               strings.TrimSpace(envOr("SHOAL_VAULT_MOUNT", "secret")),
		VaultPrefix:              strings.TrimSpace(envOr("SHOAL_VAULT_PREFIX", "shoal/bmc")),
		VaultNamespace:           strings.TrimSpace(os.Getenv("SHOAL_VAULT_NAMESPACE")),
		VaultCAFile:              strings.TrimSpace(os.Getenv("SHOAL_VAULT_CA_FILE")),
		JobsDir:                  sub("SHOAL_JOBS_DIR", "jobs"),
		SerialTransport:          strings.ToLower(envOr("SHOAL_SERIAL_TRANSPORT", "redfish_sol")),
		GuestTransport:           strings.ToLower(envOr("SHOAL_GUEST_TRANSPORT", "sol")),
		GuestBaseURL:             strings.TrimSpace(os.Getenv("SHOAL_GUEST_BASE_URL")),
		GuestRPCMaxBytes:         16 << 20,
		BlobsDir:                 sub("SHOAL_BLOBS_DIR", "blobs"),
		KnowledgeDir:             sub("SHOAL_KNOWLEDGE_DIR", "knowledge"),
		VendorsDir:               sub("SHOAL_VENDORS_DIR", "vendors"),
		OIDCIssuer:               strings.TrimSpace(os.Getenv("SHOAL_OIDC_ISSUER")),
		OIDCAudience:             strings.TrimSpace(os.Getenv("SHOAL_OIDC_AUDIENCE")),
		OIDCJWKSURL:              strings.TrimSpace(os.Getenv("SHOAL_OIDC_JWKS_URL")),
		OIDCRolesClaim:           strings.TrimSpace(envOr("SHOAL_OIDC_ROLES_CLAIM", "roles")),
		OIDCScopeClaim:           strings.TrimSpace(os.Getenv("SHOAL_OIDC_SCOPE_CLAIM")),
		OIDCCAFile:               strings.TrimSpace(os.Getenv("SHOAL_OIDC_CA_FILE")),
		AuditRetentionDays:       365,
		AuditWebhookURL:          strings.TrimSpace(os.Getenv("SHOAL_AUDIT_WEBHOOK_URL")),
		AuditWebhookToken:        strings.TrimSpace(os.Getenv("SHOAL_AUDIT_WEBHOOK_TOKEN")),
		AuditSyslogAddr:          strings.TrimSpace(os.Getenv("SHOAL_AUDIT_SYSLOG_ADDR")),
		ReceiptSigningKeyFile:    strings.TrimSpace(os.Getenv("SHOAL_RECEIPT_SIGNING_KEY_FILE")),
		TrustBundlesDir:          sub("SHOAL_TRUST_BUNDLES_DIR", "trust-bundles"),
		AttestVerifierURL:        strings.TrimSpace(os.Getenv("SHOAL_ATTEST_VERIFIER_URL")),
		AttestVerifierCmd:        strings.TrimSpace(os.Getenv("SHOAL_ATTEST_VERIFIER_CMD")),
		CertSignerCmd:            strings.TrimSpace(os.Getenv("SHOAL_CERT_SIGNER_CMD")),
		CertSignerTimeout:        30 * time.Second,
		APIToken:                 os.Getenv("SHOAL_API_TOKEN"),
		OTLPEndpoint:             strings.TrimSpace(os.Getenv("SHOAL_OTLP_ENDPOINT")),
		TraceRingSize:            200,
		EventRetentionDays:       30,
		TelemetryRetentionDays:   14,
	}
	if rawAlgs := strings.TrimSpace(os.Getenv("SHOAL_OIDC_ALLOWED_ALGS")); rawAlgs != "" {
		for a := range strings.SplitSeq(rawAlgs, ",") {
			if sa := strings.TrimSpace(a); sa != "" {
				c.OIDCAllowedAlgs = append(c.OIDCAllowedAlgs, sa)
			}
		}
	}
	if rawHosts := strings.TrimSpace(os.Getenv("SHOAL_ARTIFACT_ALLOWED_HOSTS")); rawHosts != "" {
		for h := range strings.SplitSeq(rawHosts, ",") {
			if sh := strings.ToLower(strings.TrimSpace(h)); sh != "" {
				c.ArtifactAllowedHosts = append(c.ArtifactAllowedHosts, sh)
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_GUEST_RPC_MAX_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("config: SHOAL_GUEST_RPC_MAX_BYTES must be > 0")
		}
		c.GuestRPCMaxBytes = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_ARTIFACT_CACHE_MAX_GB")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("config: SHOAL_ARTIFACT_CACHE_MAX_GB must be >= 0")
		}
		c.ArtifactCacheMaxGB = n
	}
	explicitTelemetry := strings.TrimSpace(os.Getenv("SHOAL_TELEMETRY_STORE")) != ""
	explicitPolls := strings.TrimSpace(os.Getenv("SHOAL_MAX_CONCURRENT_POLLS")) != ""
	explicitTrace := strings.TrimSpace(os.Getenv("SHOAL_TRACE_RING_SIZE")) != ""
	if v := strings.TrimSpace(os.Getenv("SHOAL_PASSTHROUGH_BUFFER_MB")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 64 {
			return Config{}, fmt.Errorf("config: SHOAL_PASSTHROUGH_BUFFER_MB must be between 1 and 64")
		}
		c.PassthroughBufferMB = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_MAX_CONCURRENT_POLLS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("config: SHOAL_MAX_CONCURRENT_POLLS must be > 0")
		}
		c.MaxConcurrentPolls = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_MAX_CONCURRENT_JOBS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("config: SHOAL_MAX_CONCURRENT_JOBS must be >= 0")
		}
		c.MaxConcurrentJobs = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_MAX_CONCURRENT_BOOTS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("config: SHOAL_MAX_CONCURRENT_BOOTS must be >= 0")
		}
		c.MaxConcurrentBoots = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_HOT_JOB_CACHE")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("config: SHOAL_HOT_JOB_CACHE must be > 0")
		}
		c.HotJobCache = n
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_TRACE_RING_SIZE")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("config: SHOAL_TRACE_RING_SIZE must be > 0")
		}
		c.TraceRingSize = n
	}
	c.ApplySwitchDefaults(explicitTelemetry, explicitPolls, explicitTrace)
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
	if v := os.Getenv("SHOAL_BMC_SSH_STRICT_HOST_KEY"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_BMC_SSH_STRICT_HOST_KEY: %w", err)
		}
		c.BMCSSHStrictHostKey = b
	}
	if v := os.Getenv("SHOAL_BMC_SSH_REQUIRE_PQ_KEX"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_BMC_SSH_REQUIRE_PQ_KEX: %w", err)
		}
		c.BMCSSHRequirePQKEX = b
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
	if v := strings.TrimSpace(os.Getenv("SHOAL_AUTH_REQUIRED")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_AUTH_REQUIRED: %w", err)
		}
		c.AuthRequired = b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_METRICS_PUBLIC")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_METRICS_PUBLIC: %w", err)
		}
		c.MetricsPublic = b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_AUDIT_RETENTION_DAYS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("config: SHOAL_AUDIT_RETENTION_DAYS must be >= 0")
		}
		c.AuditRetentionDays = n
	}
	if v := os.Getenv("SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY: %w", err)
		}
		c.SecretsRequireExternalKey = b
	}
	if v := strings.TrimSpace(os.Getenv("SHOAL_SECRETS_CACHE_TTL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_SECRETS_CACHE_TTL: %w", err)
		}
		if d < 0 {
			return Config{}, fmt.Errorf("config: SHOAL_SECRETS_CACHE_TTL must be >= 0")
		}
		c.SecretsCacheTTL = d
	}
	if raw := strings.TrimSpace(os.Getenv("SHOAL_CERT_SIGNER_TIMEOUT")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return Config{}, fmt.Errorf("config: invalid SHOAL_CERT_SIGNER_TIMEOUT %q: %w", raw, err)
		}
		if d <= 0 {
			return Config{}, fmt.Errorf("config: SHOAL_CERT_SIGNER_TIMEOUT must be > 0")
		}
		c.CertSignerTimeout = d
	}

	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c *Config) ApplySwitchDefaults(explicitTelemetry, explicitPolls, explicitTrace bool) {
	if c.StorageProfile != "switch" {
		return
	}
	if !explicitTelemetry {
		c.TelemetryStore = "sqlite"
	}
	if !explicitPolls {
		c.MaxConcurrentPolls = 8
	}
	if !explicitTrace {
		c.TraceRingSize = 50
	}
}

func (c Config) Validate() error {
	return c.validateBasics()
}

func (c Config) validateBasics() error {
	switch c.StorageProfile {
	case "standard", "switch":
	default:
		return fmt.Errorf("config: invalid SHOAL_STORAGE_PROFILE %q", c.StorageProfile)
	}
	switch c.TelemetryStore {
	case "sqlite", "memory":
	default:
		return fmt.Errorf("config: invalid SHOAL_TELEMETRY_STORE %q", c.TelemetryStore)
	}
	if c.PassthroughBufferMB < 1 || c.PassthroughBufferMB > 64 {
		return fmt.Errorf("config: SHOAL_PASSTHROUGH_BUFFER_MB must be between 1 and 64")
	}
	if c.MaxConcurrentPolls <= 0 {
		return fmt.Errorf("config: SHOAL_MAX_CONCURRENT_POLLS must be > 0")
	}
	if c.MaxConcurrentJobs < 0 {
		return fmt.Errorf("config: SHOAL_MAX_CONCURRENT_JOBS must be >= 0")
	}
	if c.MaxConcurrentBoots < 0 {
		return fmt.Errorf("config: SHOAL_MAX_CONCURRENT_BOOTS must be >= 0")
	}
	if c.HotJobCache <= 0 {
		return fmt.Errorf("config: SHOAL_HOT_JOB_CACHE must be > 0")
	}
	for _, item := range []struct {
		key string
		val string
	}{
		{"SHOAL_HTTP_VRF", c.HTTPVRF},
		{"SHOAL_ISO_HTTP_VRF", c.ISOHTTPVRF},
		{"SHOAL_BMC_VRF", c.BMCVRF},
		{"SHOAL_ARTIFACT_VRF", c.ArtifactVRF},
	} {
		if err := netvrf.ValidateName(item.val); err != nil {
			return fmt.Errorf("config: %s: %w", item.key, err)
		}
	}
	if c.ISOHTTPVRF != "" && c.ISOHTTPAddr == "" {
		return fmt.Errorf("config: SHOAL_ISO_HTTP_ADDR required when SHOAL_ISO_HTTP_VRF is set")
	}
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
	switch c.TLSPQCMode {
	case "hybrid", "strict_pq", "cnsa2":
	default:
		return fmt.Errorf("config: invalid SHOAL_TLS_PQC_MODE %q", c.TLSPQCMode)
	}
	switch c.BMCTLSPQCMode {
	case "hybrid", "strict_pq", "cnsa2":
	default:
		return fmt.Errorf("config: invalid SHOAL_BMC_TLS_PQC_MODE %q", c.BMCTLSPQCMode)
	}
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		return fmt.Errorf("config: SHOAL_TLS_CERT_FILE and SHOAL_TLS_KEY_FILE must both be set")
	}
	if c.TLSClientCAFile != "" && c.TLSCertFile == "" {
		return fmt.Errorf("config: SHOAL_TLS_CLIENT_CA_FILE requires SHOAL_TLS_CERT_FILE and SHOAL_TLS_KEY_FILE")
	}
	switch c.SecretsBackend {
	case "encrypted_file", "vault", "exec":
	default:
		return fmt.Errorf("config: invalid SHOAL_SECRETS_BACKEND %q", c.SecretsBackend)
	}
	if c.SecretsBackend == "vault" && c.VaultAddr == "" {
		return fmt.Errorf("config: SHOAL_VAULT_ADDR required when SHOAL_SECRETS_BACKEND is vault")
	}
	if c.SecretsBackend == "exec" && c.SecretsCmd == "" {
		return fmt.Errorf("config: SHOAL_SECRETS_CMD required when SHOAL_SECRETS_BACKEND is exec")
	}
	switch c.SerialTransport {
	case "redfish_sol", "tcp_sol":
	default:
		return fmt.Errorf("config: invalid SHOAL_SERIAL_TRANSPORT %q", c.SerialTransport)
	}
	switch c.GuestTransport {
	case "sol", "dual", "https":
	default:
		return fmt.Errorf("config: invalid SHOAL_GUEST_TRANSPORT %q", c.GuestTransport)
	}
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
