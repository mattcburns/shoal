// Package config loads process environment for the Shoal app.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the app configuration contract (env-backed).
type Config struct {
	HTTPAddr             string
	LogLevel             string
	DataDir              string // optional root directory for local file stores (devices, jobs, telemetry, secrets, profiles, fewshot)
	AIProvider           string
	AIModel              string
	AIVisionModel        string // optional; CompleteVision
	OllamaURL            string
	CloudAIBaseURL       string
	CloudAIAPIKey        string
	RedfishAuthMode      string
	RedfishTLSMode       string
	RedfishCAFile        string
	BMCUsername          string
	BMCPassword          string
	ISOBaseURL           string // public HTTP prefix for Virtual Media (e.g. http://192.168.1.10:8088/iso)
	ISODir               string // optional local directory served at /iso/ by shoal serve (SHOAL_ISO_DIR)
	LiveImageDir         string // optional extracted shoal-live-image-amd64 dir for zero-copy single-ISO VirtualISOs (SHOAL_LIVE_IMAGE_DIR)
	ISODebugDir          string // optional debug dump directory for generated VirtualISOs + layout maps (SHOAL_ISO_DEBUG_DIR; off by default)
	OCICacheDir          string // local cache for pulled OCI container tarballs (SHOAL_OCI_CACHE_DIR)
	OCIUsername          string // optional registry username (SHOAL_OCI_USERNAME)
	OCIPassword          string // optional registry password/token (SHOAL_OCI_PASSWORD)
	OCIInsecure          bool   // allow insecure TLS for lab OCI registries (SHOAL_OCI_INSECURE)
	ReconcileFailOrphans bool
	SecretsDir           string
	JobsDir              string
	TelemetryDir         string
	// SerialTransport is the orchestrator-wide default serial transport ("redfish_sol").
	SerialTransport string
	// FewShotDir is append-only learned few-shot JSONL storage (empty = learning disabled unless DataDir set).
	FewShotDir string
	// ProfileDir is JSON profile store (empty disables profile load/approve unless DataDir set).
	ProfileDir string
	// DeviceStoreDir is the local file-backed device directory store.
	DeviceStoreDir string
	// Experimental agentic primitives stores (populated when DataDir or explicit env vars are set).
	EventsDir    string
	BlobsDir     string
	KnowledgeDir string
	AgentJobsDir string
	// APIToken protects /v1/* and /ui/* when non-empty (Bearer). Empty = open.
	APIToken string
	// PollIdleInterval is the background SEL/sensor poll period when no SOL watch is active.
	PollIdleInterval time.Duration
	// PollWatchInterval is the elevated poll period while a SOL watch is active.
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
		HTTPAddr:             envOr("SHOAL_HTTP_ADDR", ":8088"),
		LogLevel:             strings.ToLower(envOr("SHOAL_LOG_LEVEL", "info")),
		DataDir:              dataDir,
		AIProvider:           strings.ToLower(envOr("SHOAL_AI_PROVIDER", "")),
		AIModel:              os.Getenv("SHOAL_AI_MODEL"),
		AIVisionModel:        os.Getenv("SHOAL_AI_VISION_MODEL"),
		OllamaURL:            os.Getenv("SHOAL_OLLAMA_URL"),
		CloudAIBaseURL:       os.Getenv("SHOAL_CLOUD_AI_BASE_URL"),
		CloudAIAPIKey:        os.Getenv("SHOAL_CLOUD_AI_API_KEY"),
		RedfishAuthMode:      strings.ToLower(envOr("SHOAL_REDFISH_AUTH_MODE", "basic")),
		RedfishTLSMode:       strings.ToLower(envOr("SHOAL_REDFISH_TLS_MODE", "off")),
		RedfishCAFile:        os.Getenv("SHOAL_REDFISH_CA_FILE"),
		BMCUsername:          os.Getenv("SHOAL_BMC_USERNAME"),
		BMCPassword:          os.Getenv("SHOAL_BMC_PASSWORD"),
		ISOBaseURL:           os.Getenv("SHOAL_ISO_BASE_URL"),
		ISODir:               strings.TrimSpace(os.Getenv("SHOAL_ISO_DIR")),
		LiveImageDir:         strings.TrimSpace(os.Getenv("SHOAL_LIVE_IMAGE_DIR")),
		ISODebugDir:          strings.TrimSpace(os.Getenv("SHOAL_ISO_DEBUG_DIR")),
		OCICacheDir:          sub("SHOAL_OCI_CACHE_DIR", "oci-cache"),
		OCIUsername:          os.Getenv("SHOAL_OCI_USERNAME"),
		OCIPassword:          os.Getenv("SHOAL_OCI_PASSWORD"),
		ReconcileFailOrphans: true,
		SecretsDir:           sub("SHOAL_SECRETS_DIR", "secrets"),
		JobsDir:              sub("SHOAL_JOBS_DIR", "jobs"),
		TelemetryDir:         sub("SHOAL_TELEMETRY_DIR", "telemetry"),
		SerialTransport:      strings.ToLower(envOr("SHOAL_SERIAL_TRANSPORT", "redfish_sol")),
		FewShotDir:           sub("SHOAL_FEWSHOT_DIR", "fewshot"),
		ProfileDir:           sub("SHOAL_PROFILE_DIR", "profiles"),
		DeviceStoreDir:       sub("SHOAL_DEVICE_STORE_DIR", "devices"),
		EventsDir:            sub("SHOAL_EVENTS_DIR", "events"),
		BlobsDir:             sub("SHOAL_BLOBS_DIR", "blobs"),
		KnowledgeDir:         sub("SHOAL_KNOWLEDGE_DIR", "knowledge"),
		AgentJobsDir:         sub("SHOAL_AGENT_JOBS_DIR", "agent-jobs"),
		APIToken:             os.Getenv("SHOAL_API_TOKEN"),
	}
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

	if v := os.Getenv("SHOAL_RECONCILE_FAIL_ORPHANS"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_RECONCILE_FAIL_ORPHANS: %w", err)
		}
		c.ReconcileFailOrphans = b
	}
	if v := os.Getenv("SHOAL_OCI_INSECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: SHOAL_OCI_INSECURE: %w", err)
		}
		c.OCIInsecure = b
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
