// SPDX-License-Identifier: AGPL-3.0-or-later

package profiles

import (
	"errors"
	"time"
)

const (
	SchemaURI     = "shoal://schemas/vendor_profile.v1.json"
	SchemaVersion = 1

	LayerBuiltin = "builtin"
	LayerLocal   = "local"

	LayerNumBuiltin = 0
	LayerNumLocal   = 2
)

var (
	ErrNotFound        = errors.New("vendor profile not found")
	ErrValidation      = errors.New("vendor profile validation failed")
	ErrBuiltinReadOnly = errors.New("cannot delete built-in vendor profile")
)

type Profile struct {
	Schema        string                    `json:"$schema,omitempty"`
	SchemaVersion int                       `json:"schema_version"`
	ID            string                    `json:"id"`
	Version       string                    `json:"version"`
	Priority      int                       `json:"priority"`
	VendorHint    string                    `json:"vendor_hint,omitempty"`
	Description   string                    `json:"description,omitempty"`
	Notes         string                    `json:"notes,omitempty"`
	Quirks        []string                  `json:"quirks,omitempty"`
	Match         MatchRules                `json:"match,omitzero"`
	Boot          BootConfig                `json:"boot,omitzero"`
	SOL           SOLConfig                 `json:"sol,omitzero"`
	Screenshot    ScreenshotConfig          `json:"screenshot,omitzero"`
	SecureBoot    SecureBootConfig          `json:"secure_boot,omitzero"`
	Certificate   CertificateConfig         `json:"certificate,omitzero"`
	BIOSProfiles  map[string]map[string]any `json:"bios_profiles,omitempty"`
	Sanitize      SanitizeConfig            `json:"sanitize,omitzero"`
	FirmwareMenu  FirmwareMenuConfig        `json:"firmware_menu,omitzero"`
}

type MatchRules struct {
	ManufacturerAny []string `json:"manufacturer_any,omitempty"`
	ModelRegex      string   `json:"model_regex,omitempty"`
	ManagerAny      []string `json:"manager_any,omitempty"`
	OEMKeysAny      []string `json:"oem_keys_any,omitempty"`
}

type BootConfig struct {
	OneTimeCD        []BootAction `json:"one_time_cd,omitempty"`
	OneTimePXE       []BootAction `json:"one_time_pxe,omitempty"`
	OneTimeBIOSSetup []BootAction `json:"one_time_bios_setup,omitempty"`
	Clear            []BootAction `json:"clear,omitempty"`
}

type BootAction struct {
	Kind    string         `json:"kind"`
	Paths   []string       `json:"paths,omitempty"`
	Body    map[string]any `json:"body,omitempty"`
	Enabled string         `json:"enabled,omitempty"`
	Targets []string       `json:"targets,omitempty"`
}

type SOLConfig struct {
	Order     []string            `json:"order,omitempty"`
	WebSocket *SOLWebSocketConfig `json:"websocket,omitempty"`
	SSH       *SOLSSHConfig       `json:"ssh,omitempty"`
}

type SOLWebSocketConfig struct {
	Paths []string `json:"paths,omitempty"`
}

type SOLSSHConfig struct {
	EligibilityProbes  []SSHEligibilityProbe `json:"eligibility_probes,omitempty"`
	EntryCommands      []string              `json:"entry_commands,omitempty"`
	ShellFallbackStdin string                `json:"shell_fallback_stdin,omitempty"`
	DetachSequencesHex []string              `json:"detach_sequences_hex,omitempty"`
}

type SSHEligibilityProbe struct {
	Kind        string   `json:"kind"`
	Paths       []string `json:"paths,omitempty"`
	Keys        []string `json:"keys,omitempty"`
	ExpectValue string   `json:"expect_value,omitempty"`
}

type ScreenshotConfig struct {
	Current   []ScreenshotStep `json:"current,omitempty"`
	LastCrash []ScreenshotStep `json:"last_crash,omitempty"`
}

type ScreenshotStep struct {
	Source               string         `json:"source,omitempty"`
	Method               string         `json:"method,omitempty"`
	Paths                []string       `json:"paths"`
	Body                 map[string]any `json:"body,omitempty"`
	ResponseFields       []string       `json:"response_fields,omitempty"`
	DownloadURLFields    []string       `json:"download_url_fields,omitempty"`
	FallbackDownloadPath string         `json:"fallback_download_path,omitempty"`
}

type SecureBootConfig struct {
	ResourcePaths   []string `json:"resource_paths,omitempty"`
	DatabasesPaths  []string `json:"databases_paths,omitempty"`
	ResetKeysAction string   `json:"reset_keys_action,omitempty"`
}

type CertificateConfig struct {
	CertificateServicePaths  []string `json:"certificate_service_paths,omitempty"`
	HTTPSCertCollectionPaths []string `json:"https_cert_collection_paths,omitempty"`
	GenerateCSRAction        string   `json:"generate_csr_action,omitempty"`
	ReplaceCertificateAction string   `json:"replace_certificate_action,omitempty"`
	CertTypes                []string `json:"cert_types,omitempty"`
	RequiresBMCReset         bool     `json:"requires_bmc_reset,omitempty"`
	RestartGraceSeconds      int      `json:"restart_grace_seconds,omitempty"`
}

type SanitizeConfig struct {
	DriveSecureEraseActions []string `json:"drive_secure_erase_actions,omitempty"`
	OEMPurgeActions         []string `json:"oem_purge_actions,omitempty"`
}

type FirmwareMenuConfig struct {
	TerminalMode string              `json:"terminal_mode,omitempty"`
	ScreenCols   int                 `json:"screen_cols,omitempty"`
	ScreenRows   int                 `json:"screen_rows,omitempty"`
	BIOSSetup    BIOSSetupMenuConfig `json:"bios_setup,omitzero"`
	RAIDMenus    []RAIDMenuConfig    `json:"raid_menus,omitempty"`
	KeyOverrides map[string]string   `json:"key_overrides,omitempty"`
}

type BIOSSetupMenuConfig struct {
	RedfishBootOverride bool     `json:"redfish_boot_override,omitempty"`
	EntryKeys           []string `json:"entry_keys,omitempty"`
	PostPromptPatterns  []string `json:"post_prompt_patterns,omitempty"`
	ReadyPatterns       []string `json:"ready_patterns,omitempty"`
	SaveExitKeys        []string `json:"save_exit_keys,omitempty"`
	SupportsSerial      bool     `json:"supports_serial"`
}

type RAIDMenuConfig struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	EntryKeys          []string `json:"entry_keys,omitempty"`
	PostPromptPatterns []string `json:"post_prompt_patterns,omitempty"`
	SupportsSerial     bool     `json:"supports_serial"`
}

type Record struct {
	Profile   Profile   `json:"profile"`
	Layer     string    `json:"layer"`
	LayerNum  int       `json:"layer_num"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

type Summary struct {
	ID          string    `json:"id"`
	Version     string    `json:"version"`
	Priority    int       `json:"priority"`
	VendorHint  string    `json:"vendor_hint,omitempty"`
	Description string    `json:"description,omitempty"`
	Layer       string    `json:"layer"`
	LayerNum    int       `json:"layer_num"`
	UpdatedAt   time.Time `json:"updated_at,omitzero"`
}

type DeleteResult struct {
	Deleted        string `json:"deleted"`
	FallbackLayer  string `json:"fallback_layer,omitempty"`
	FallbackActive bool   `json:"fallback_active"`
}

type Fingerprint struct {
	Manufacturer  string   `json:"manufacturer,omitempty"`
	Model         string   `json:"model,omitempty"`
	ManagerNames  []string `json:"manager_names,omitempty"`
	ManagerModels []string `json:"manager_models,omitempty"`
	ManagerIDs    []string `json:"manager_ids,omitempty"`
	OEMKeys       []string `json:"oem_keys,omitempty"`
}

type MatchSummary struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	Layer       string `json:"layer"`
	LayerNum    int    `json:"layer_num"`
	Priority    int    `json:"priority"`
	Specificity int    `json:"specificity"`
	MatchReason string `json:"match_reason"`
}

type MatchResult struct {
	Matched    MatchSummary   `json:"matched"`
	Profile    Profile        `json:"profile"`
	Candidates []MatchSummary `json:"candidates"`
}
