// SPDX-License-Identifier: AGPL-3.0-or-later

package profiles

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

var (
	slugRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)
	semverRe = regexp.MustCompile(`^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$`)
)

var allowedPlaceholders = map[string]bool{
	"system":     true,
	"system_id":  true,
	"manager":    true,
	"manager_id": true,
	"drive":      true,
}

var allowedPrefixPlaceholders = []string{
	"{system}",
	"{manager}",
	"{drive}",
}

func ParseStrict(raw []byte) (Profile, error) {
	var p Profile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Profile{}, fmt.Errorf("%w: invalid json: %w", ErrValidation, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Profile{}, fmt.Errorf("%w: unexpected trailing data after json object", ErrValidation)
	}
	return p, nil
}

func Validate(p Profile) []string {
	var errs []string
	if p.Schema != "" && p.Schema != SchemaURI {
		errs = append(errs, fmt.Sprintf("$schema must be %q", SchemaURI))
	}
	if p.SchemaVersion != SchemaVersion {
		errs = append(errs, fmt.Sprintf("schema_version must be %d", SchemaVersion))
	}
	if !slugRe.MatchString(p.ID) {
		errs = append(errs, fmt.Sprintf("id %q must match %s", p.ID, slugRe.String()))
	}
	if !semverRe.MatchString(p.Version) {
		errs = append(errs, fmt.Sprintf("version %q must be valid SemVer", p.Version))
	}
	if p.Match.ModelRegex != "" {
		if _, err := regexp.Compile(p.Match.ModelRegex); err != nil {
			errs = append(errs, fmt.Sprintf("match.model_regex invalid RE2 pattern: %v", err))
		}
	}
	errs = append(errs, validateBootActions("boot.one_time_cd", p.Boot.OneTimeCD)...)
	errs = append(errs, validateBootActions("boot.one_time_pxe", p.Boot.OneTimePXE)...)
	errs = append(errs, validateBootActions("boot.one_time_bios_setup", p.Boot.OneTimeBIOSSetup)...)
	errs = append(errs, validateBootActions("boot.clear", p.Boot.Clear)...)
	errs = append(errs, validateSOL(p.SOL)...)
	errs = append(errs, validateScreenshotSteps("screenshot.current", p.Screenshot.Current)...)
	errs = append(errs, validateScreenshotSteps("screenshot.last_crash", p.Screenshot.LastCrash)...)
	for i, rp := range p.SecureBoot.ResourcePaths {
		if !isValidTemplatePath(rp) {
			errs = append(errs, fmt.Sprintf("secure_boot.resource_paths[%d] invalid path %q", i, rp))
		}
	}
	for i, dp := range p.SecureBoot.DatabasesPaths {
		if !isValidTemplatePath(dp) {
			errs = append(errs, fmt.Sprintf("secure_boot.databases_paths[%d] invalid path %q", i, dp))
		}
	}
	if p.SecureBoot.ResetKeysAction != "" && !isValidTemplatePath(p.SecureBoot.ResetKeysAction) {
		errs = append(errs, fmt.Sprintf("secure_boot.reset_keys_action invalid path %q", p.SecureBoot.ResetKeysAction))
	}
	for i, cp := range p.Certificate.CertificateServicePaths {
		if !isValidTemplatePath(cp) {
			errs = append(errs, fmt.Sprintf("certificate.certificate_service_paths[%d] invalid path %q", i, cp))
		}
	}
	for i, cp := range p.Certificate.HTTPSCertCollectionPaths {
		if !isValidTemplatePath(cp) {
			errs = append(errs, fmt.Sprintf("certificate.https_cert_collection_paths[%d] invalid path %q", i, cp))
		}
	}
	if p.Certificate.GenerateCSRAction != "" && !isValidTemplatePath(p.Certificate.GenerateCSRAction) {
		errs = append(errs, fmt.Sprintf("certificate.generate_csr_action invalid path %q", p.Certificate.GenerateCSRAction))
	}
	if p.Certificate.ReplaceCertificateAction != "" && !isValidTemplatePath(p.Certificate.ReplaceCertificateAction) {
		errs = append(errs, fmt.Sprintf("certificate.replace_certificate_action invalid path %q", p.Certificate.ReplaceCertificateAction))
	}
	if p.Certificate.RestartGraceSeconds < 0 {
		errs = append(errs, fmt.Sprintf("certificate.restart_grace_seconds must be >= 0, got %d", p.Certificate.RestartGraceSeconds))
	}
	for i, sp := range p.Sanitize.DriveSecureEraseActions {
		if !isValidTemplatePath(sp) {
			errs = append(errs, fmt.Sprintf("sanitize.drive_secure_erase_actions[%d] invalid path %q", i, sp))
		}
	}
	for i, sp := range p.Sanitize.OEMPurgeActions {
		if !isValidTemplatePath(sp) {
			errs = append(errs, fmt.Sprintf("sanitize.oem_purge_actions[%d] invalid path %q", i, sp))
		}
	}
	errs = append(errs, validateFirmwareMenu(p.FirmwareMenu)...)
	return errs
}

func validateFirmwareMenu(fm FirmwareMenuConfig) []string {
	var errs []string
	switch strings.ToLower(strings.TrimSpace(fm.TerminalMode)) {
	case "", "vt100", "vt100+", "vt-utf8", "xterm":
	default:
		errs = append(errs, fmt.Sprintf("firmware_menu.terminal_mode invalid value %q", fm.TerminalMode))
	}
	if fm.ScreenCols != 0 && (fm.ScreenCols < 40 || fm.ScreenCols > 160) {
		errs = append(errs, fmt.Sprintf("firmware_menu.screen_cols must be between 40 and 160 (got %d)", fm.ScreenCols))
	}
	if fm.ScreenRows != 0 && (fm.ScreenRows < 12 || fm.ScreenRows > 60) {
		errs = append(errs, fmt.Sprintf("firmware_menu.screen_rows must be between 12 and 60 (got %d)", fm.ScreenRows))
	}
	for i, pat := range fm.BIOSSetup.PostPromptPatterns {
		if _, err := regexp.Compile(pat); err != nil {
			errs = append(errs, fmt.Sprintf("firmware_menu.bios_setup.post_prompt_patterns[%d] invalid regex: %v", i, err))
		}
	}
	for i, pat := range fm.BIOSSetup.ReadyPatterns {
		if _, err := regexp.Compile(pat); err != nil {
			errs = append(errs, fmt.Sprintf("firmware_menu.bios_setup.ready_patterns[%d] invalid regex: %v", i, err))
		}
	}
	for i, rm := range fm.RAIDMenus {
		if strings.TrimSpace(rm.ID) == "" {
			errs = append(errs, fmt.Sprintf("firmware_menu.raid_menus[%d].id must not be empty", i))
		}
		if strings.TrimSpace(rm.Name) == "" {
			errs = append(errs, fmt.Sprintf("firmware_menu.raid_menus[%d].name must not be empty", i))
		}
		for j, pat := range rm.PostPromptPatterns {
			if _, err := regexp.Compile(pat); err != nil {
				errs = append(errs, fmt.Sprintf("firmware_menu.raid_menus[%d].post_prompt_patterns[%d] invalid regex: %v", i, j, err))
			}
		}
	}
	for k, v := range fm.KeyOverrides {
		if strings.TrimSpace(k) == "" {
			errs = append(errs, "firmware_menu.key_overrides contains empty key name")
			continue
		}
		b, err := hex.DecodeString(strings.TrimSpace(v))
		if err != nil {
			errs = append(errs, fmt.Sprintf("firmware_menu.key_overrides[%q] invalid hex %q: %v", k, v, err))
			continue
		}
		if len(b) == 0 || len(b) > 32 {
			errs = append(errs, fmt.Sprintf("firmware_menu.key_overrides[%q] decoded length %d must be between 1 and 32 bytes", k, len(b)))
		}
	}
	return errs
}

func validateBootActions(field string, actions []BootAction) []string {
	var errs []string
	for i, a := range actions {
		prefix := fmt.Sprintf("%s[%d]", field, i)
		switch a.Kind {
		case "manager_patch":
			if len(a.Paths) == 0 {
				errs = append(errs, prefix+".paths must not be empty for manager_patch")
			}
			for j, p := range a.Paths {
				if !isValidTemplatePath(p) {
					errs = append(errs, fmt.Sprintf("%s.paths[%d] invalid path %q", prefix, j, p))
				}
			}
			if len(a.Body) == 0 {
				errs = append(errs, prefix+".body must not be empty for manager_patch")
			}
		case "system_boot_override":
			switch a.Enabled {
			case "Once", "Continuous", "Disabled":
			default:
				errs = append(errs, fmt.Sprintf("%s.enabled must be Once, Continuous, or Disabled (got %q)", prefix, a.Enabled))
			}
			if len(a.Targets) == 0 {
				errs = append(errs, prefix+".targets must not be empty for system_boot_override")
			}
		default:
			errs = append(errs, fmt.Sprintf("%s.kind must be manager_patch or system_boot_override (got %q)", prefix, a.Kind))
		}
	}
	return errs
}

func validateSOL(sol SOLConfig) []string {
	var errs []string
	seen := make(map[string]bool, len(sol.Order))
	for i, entry := range sol.Order {
		switch entry {
		case "websocket", "ssh", "ipmi":
		default:
			errs = append(errs, fmt.Sprintf("sol.order[%d] invalid transport %q", i, entry))
		}
		if seen[entry] {
			errs = append(errs, fmt.Sprintf("sol.order[%d] duplicate transport %q", i, entry))
		}
		seen[entry] = true
	}
	if sol.WebSocket != nil {
		for i, p := range sol.WebSocket.Paths {
			if !isValidTemplatePath(p) {
				errs = append(errs, fmt.Sprintf("sol.websocket.paths[%d] invalid path %q", i, p))
			}
		}
	}
	if sol.SSH != nil {
		for i, probe := range sol.SSH.EligibilityProbes {
			prefix := fmt.Sprintf("sol.ssh.eligibility_probes[%d]", i)
			switch probe.Kind {
			case "network_protocol_ssh":
			case "manager_attributes_any":
				if len(probe.Paths) == 0 {
					errs = append(errs, prefix+".paths must not be empty for manager_attributes_any")
				}
				for j, p := range probe.Paths {
					if !isValidTemplatePath(p) {
						errs = append(errs, fmt.Sprintf("%s.paths[%d] invalid path %q", prefix, j, p))
					}
				}
				if len(probe.Keys) == 0 {
					errs = append(errs, prefix+".keys must not be empty for manager_attributes_any")
				}
				if strings.TrimSpace(probe.ExpectValue) == "" {
					errs = append(errs, prefix+".expect_value must not be empty for manager_attributes_any")
				}
			default:
				errs = append(errs, fmt.Sprintf("%s.kind invalid value %q", prefix, probe.Kind))
			}
		}
		if _, err := DecodeDetachSequences(sol.SSH.DetachSequencesHex); err != nil {
			errs = append(errs, "sol.ssh.detach_sequences_hex: "+err.Error())
		}
	}
	return errs
}

func validateScreenshotSteps(field string, steps []ScreenshotStep) []string {
	var errs []string
	for i, s := range steps {
		prefix := fmt.Sprintf("%s[%d]", field, i)
		switch strings.ToUpper(s.Method) {
		case "", "POST", "GET":
		default:
			errs = append(errs, fmt.Sprintf("%s.method must be POST or GET (got %q)", prefix, s.Method))
		}
		if len(s.Paths) == 0 {
			errs = append(errs, prefix+".paths must not be empty")
		}
		for j, p := range s.Paths {
			if !isValidTemplatePath(p) {
				errs = append(errs, fmt.Sprintf("%s.paths[%d] invalid path %q", prefix, j, p))
			}
		}
		if s.FallbackDownloadPath != "" && !isValidTemplatePath(s.FallbackDownloadPath) {
			errs = append(errs, fmt.Sprintf("%s.fallback_download_path invalid path %q", prefix, s.FallbackDownloadPath))
		}
	}
	return errs
}

func isValidTemplatePath(p string) bool {
	if p == "" {
		return false
	}
	for _, r := range p {
		if r <= 32 || r == 127 {
			return false
		}
	}
	lower := strings.ToLower(p)
	if strings.Contains(lower, "://") {
		return false
	}
	if strings.Contains(p, "..") {
		return false
	}
	validPrefix := strings.HasPrefix(p, "/")
	if !validPrefix {
		for _, pref := range allowedPrefixPlaceholders {
			if strings.HasPrefix(p, pref) {
				validPrefix = true
				break
			}
		}
	}
	if !validPrefix {
		return false
	}
	rest := p
	for {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			return !strings.ContainsRune(rest, '}')
		}
		if strings.ContainsRune(rest[:open], '}') {
			return false
		}
		closeIdx := strings.IndexByte(rest[open+1:], '}')
		if closeIdx < 0 {
			return false
		}
		name := rest[open+1 : open+1+closeIdx]
		if !allowedPlaceholders[name] {
			return false
		}
		rest = rest[open+1+closeIdx+1:]
	}
}

func DecodeDetachSequences(hexSeqs []string) ([][]byte, error) {
	if len(hexSeqs) == 0 {
		return nil, nil
	}
	out := make([][]byte, 0, len(hexSeqs))
	for i, raw := range hexSeqs {
		b, err := hex.DecodeString(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("entry %d invalid hex %q: %w", i, raw, err)
		}
		if len(b) == 0 || len(b) > 32 {
			return nil, fmt.Errorf("entry %d decoded length %d must be between 1 and 32 bytes", i, len(b))
		}
		out = append(out, b)
	}
	return out, nil
}
