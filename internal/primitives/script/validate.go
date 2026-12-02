// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/redact"
)

var (
	slugRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)
	stepIDRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	semverRe   = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$`)
	templateRe = regexp.MustCompile(`\{\{\s*(param|var|secret)\.([a-zA-Z0-9_.-]+)\s*\}\}`)
)

var allowedPrimitives = map[string]bool{
	"redfish.map":             true,
	"redfish.request":         true,
	"redfish.power":           true,
	"redfish.wait-task":       true,
	"redfish.push-firmware":   true,
	"redfish.rotate-password": true,
	"blob.put":            true,
	"blob.fetch":          true,
	"blob.pull-oci":       true,
	"blob.expose":         true,
	"media.compose-iso":   true,
	"media.insert":        true,
	"media.eject":         true,
	"console.read":        true,
	"console.expect":      true,
	"console.send":        true,
	"console.screenshot":  true,
	"guest.boot-live":     true,
	"guest.exec":          true,
	"guest.stream-image":  true,
	"guest.put-file":      true,
	"guest.get-file":      true,
	"verify.bmc-hygiene":  true,
	"verify.redfish":      true,
	"verify.inband":       true,
	"verify.boot-evidence": true,
	"verify.all-oob":      true,
}

var disruptivePrimitives = map[string]bool{
	"redfish.power":         true,
	"redfish.push-firmware": true,
	"media.insert":          true,
	"console.send":       true,
	"guest.boot-live":    true,
	"guest.exec":         true,
	"guest.stream-image": true,
	"guest.put-file":     true,
}

var destructivePrimitives = map[string]bool{
	"guest.stream-image": true,
}

var credentialMutationPrimitives = map[string]bool{
	"redfish.rotate-password": true,
}

// ParseStrict decodes script.json rejecting unknown fields (Layer 1 structural check).
func ParseStrict(raw []byte) (Script, error) {
	var s Script
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Script{}, fmt.Errorf("parse script.json: %w", err)
	}
	return s, nil
}

// Validate runs Layer 2 pure-Go semantic, DAG, companion-file, capability, and
// secret-leak validation on a Script Package.
func Validate(pkg Package) []string {
	var errs []string
	s := pkg.Script

	if s.Schema != "" && s.Schema != SchemaURI {
		errs = append(errs, fmt.Sprintf("$schema must be %q (got %q)", SchemaURI, s.Schema))
	}
	if s.SchemaVersion != SchemaVersion {
		errs = append(errs, fmt.Sprintf("schema_version must be %d (got %d)", SchemaVersion, s.SchemaVersion))
	}
	if !slugRe.MatchString(s.ID) {
		errs = append(errs, fmt.Sprintf("id %q must match %s", s.ID, slugRe.String()))
	}
	if !semverRe.MatchString(s.Version) {
		errs = append(errs, fmt.Sprintf("version %q must be valid SemVer", s.Version))
	}
	if strings.TrimSpace(s.Title) == "" {
		errs = append(errs, "title is required")
	}
	if s.OnError != "" && s.OnError != "cleanup_and_fail" && s.OnError != "pause" {
		errs = append(errs, fmt.Sprintf("on_error %q must be cleanup_and_fail or pause", s.OnError))
	}
	if len(s.Steps) == 0 {
		errs = append(errs, "steps must contain at least one step")
	}

	// Validate parameter declarations.
	for name, spec := range s.Params {
		if spec.Type != "" && spec.Type != "string" && spec.Type != "integer" && spec.Type != "boolean" {
			errs = append(errs, fmt.Sprintf("param %q has invalid type %q", name, spec.Type))
		}
		if spec.Pattern != "" {
			if _, err := regexp.Compile(spec.Pattern); err != nil {
				errs = append(errs, fmt.Sprintf("param %q has invalid regex pattern: %v", name, err))
			}
		}
	}

	// Validate companion files paths (no traversal, must live under files/) and optional SHA-256.
	for rel, content := range pkg.Files {
		if !isSafeCompanionPath(rel) {
			errs = append(errs, fmt.Sprintf("companion file %q must be a clean relative path under files/", rel))
			continue
		}
		if wantHex, ok := s.FilesSHA256[rel]; ok && wantHex != "" {
			sum := sha256.Sum256([]byte(content))
			gotHex := hex.EncodeToString(sum[:])
			if !strings.EqualFold(gotHex, wantHex) {
				errs = append(errs, fmt.Sprintf("companion file %q sha256 mismatch: got %s want %s", rel, gotHex, wantHex))
			}
		}
		// Check template references inside companion files too.
		errs = append(errs, checkTemplateRefs(rel, content, s.Params, nil, true)...)
	}

	seenSteps := make(map[string]bool, len(s.Steps))
	definedVars := make(map[string]bool)
	hasHygiene := false
	needsDisruptive := false
	needsDestructive := false
	needsCredMutation := false

	for idx, st := range s.Steps {
		loc := fmt.Sprintf("steps[%d] (%s)", idx, st.ID)
		if !stepIDRe.MatchString(st.ID) {
			errs = append(errs, fmt.Sprintf("%s: invalid step id %q", loc, st.ID))
		} else if seenSteps[st.ID] {
			errs = append(errs, fmt.Sprintf("%s: duplicate step id %q", loc, st.ID))
		}
		seenSteps[st.ID] = true

		if strings.TrimSpace(st.Title) == "" {
			errs = append(errs, fmt.Sprintf("%s: title is required", loc))
		}
		if !allowedPrimitives[st.Primitive] {
			errs = append(errs, fmt.Sprintf("%s: unknown primitive %q", loc, st.Primitive))
		}
		if disruptivePrimitives[st.Primitive] {
			needsDisruptive = true
		}
		if destructivePrimitives[st.Primitive] {
			needsDestructive = true
		}
		if credentialMutationPrimitives[st.Primitive] {
			needsCredMutation = true
		}
		if st.Primitive == "verify.bmc-hygiene" || st.Primitive == "verify.all-oob" {
			hasHygiene = true
		}

		// Inspect step.With for template refs, companion file refs, and raw secrets.
		errs = append(errs, inspectWithMap(loc, st.With, s.Params, definedVars, pkg.Files)...)
		if st.Primitive == "guest.boot-live" {
			errs = append(errs, validateGuestBootLiveWith(loc, st.With)...)
		}

		// Register variables produced by this step for subsequent steps.
		for varName, expr := range st.Register {
			if strings.TrimSpace(varName) == "" {
				errs = append(errs, fmt.Sprintf("%s: register variable name cannot be empty", loc))
			}
			if !strings.HasPrefix(strings.TrimSpace(expr), "$.") {
				errs = append(errs, fmt.Sprintf("%s: register %q expression %q must start with '$.'", loc, varName, expr))
			}
			definedVars[varName] = true
		}
	}

	if needsDisruptive && !s.Capabilities.AllowDisruptive {
		errs = append(errs, "script invokes disruptive primitives but capabilities.allow_disruptive is false")
	}
	if needsDestructive && !s.Capabilities.AllowDestructive {
		errs = append(errs, "script invokes destructive primitives (e.g. guest.stream-image) but capabilities.allow_destructive is false")
	}
	if needsCredMutation && !s.Capabilities.AllowCredentialMutation {
		errs = append(errs, "script invokes credential mutation primitives (e.g. redfish.rotate-password) but capabilities.allow_credential_mutation is false")
	}
	if !hasHygiene {
		errs = append(errs, "script must include a verify.bmc-hygiene or verify.all-oob step")
	}

	return errs
}

func isSafeCompanionPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return false
	}
	cleaned := path.Clean(rel)
	if cleaned != rel {
		return false
	}
	if !strings.HasPrefix(cleaned, "files/") || strings.Contains(cleaned, "..") {
		return false
	}
	return len(cleaned) > len("files/")
}

func inspectWithMap(loc string, m map[string]any, params map[string]ParamSpec, definedVars map[string]bool, files map[string]string) []string {
	var errs []string
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch x := v.(type) {
		case string:
			// Companion file path check when key == "file".
			if key == "file" {
				if !isSafeCompanionPath(x) {
					errs = append(errs, fmt.Sprintf("%s: file reference %q must be under files/", loc, x))
				} else if _, ok := files[x]; !ok {
					errs = append(errs, fmt.Sprintf("%s: companion file %q not found in script package", loc, x))
				}
			}
			// Secret leak check: disallow literal non-template values under sensitive keys.
			if key != "" && redact.IsSensitiveKey(key) && strings.TrimSpace(x) != "" && !templateRe.MatchString(x) {
				errs = append(errs, fmt.Sprintf("%s: sensitive key %q contains a literal value; use {{secret.*}} or a secret {{param.*}}", loc, key))
			}
			errs = append(errs, checkTemplateRefs(loc, x, params, definedVars, false)...)
		case map[string]any:
			for k, val := range x {
				walk(k, val)
			}
		case []any:
			for _, elem := range x {
				walk("", elem)
			}
		}
	}
	for k, val := range m {
		walk(k, val)
	}
	return errs
}

func validateGuestBootLiveWith(loc string, w map[string]any) []string {
	if len(w) == 0 {
		return nil
	}
	var errs []string
	if rawBD, ok := w["boot_delivery"]; ok && rawBD != nil {
		s, ok := rawBD.(string)
		if !ok {
			errs = append(errs, fmt.Sprintf("%s: boot_delivery must be a string", loc))
		} else if trimmed := strings.ToLower(strings.TrimSpace(s)); trimmed != "" && !templateRe.MatchString(trimmed) {
			if trimmed != "virtual_media" && trimmed != "ipxe" {
				errs = append(errs, fmt.Sprintf("%s: invalid boot_delivery %q (want virtual_media or ipxe)", loc, s))
			}
		}
	}
	if rawGT, ok := w["guest_transport"]; ok && rawGT != nil {
		s, ok := rawGT.(string)
		if !ok {
			errs = append(errs, fmt.Sprintf("%s: guest_transport must be a string", loc))
		} else if trimmed := strings.ToLower(strings.TrimSpace(s)); trimmed != "" && !templateRe.MatchString(trimmed) {
			if trimmed != "sol" && trimmed != "http" {
				errs = append(errs, fmt.Sprintf("%s: invalid guest_transport %q (want sol or http)", loc, s))
			}
		}
	}
	if rawNet, ok := w["net"]; ok && rawNet != nil {
		nm, ok := rawNet.(map[string]any)
		if !ok {
			errs = append(errs, fmt.Sprintf("%s: net must be an object", loc))
			return errs
		}
		var nc agent.GuestNetConfig
		hasTemplate := false
		if v, ok := nm["mode"].(string); ok {
			if templateRe.MatchString(v) {
				hasTemplate = true
			} else {
				nc.Mode = v
			}
		}
		if v, ok := nm["address"].(string); ok {
			if templateRe.MatchString(v) {
				hasTemplate = true
			} else {
				nc.Address = v
			}
		}
		if v, ok := nm["gateway"].(string); ok {
			if !templateRe.MatchString(v) {
				nc.Gateway = v
			}
		}
		if v, ok := nm["interface"].(string); ok {
			if !templateRe.MatchString(v) {
				nc.Interface = v
			}
		}
		if v, ok := nm["mac"].(string); ok {
			if !templateRe.MatchString(v) {
				nc.MAC = v
			}
		}
		if rawDNS, ok := nm["dns"]; ok && rawDNS != nil {
			if arr, ok := rawDNS.([]any); ok {
				for _, elem := range arr {
					if s, ok := elem.(string); ok && !templateRe.MatchString(s) {
						nc.DNS = append(nc.DNS, s)
					}
				}
			} else {
				errs = append(errs, fmt.Sprintf("%s: net.dns must be an array of strings", loc))
			}
		}
		if rawVLAN, ok := nm["vlan"]; ok && rawVLAN != nil {
			switch v := rawVLAN.(type) {
			case float64:
				nc.VLAN = int(v)
			case int:
				nc.VLAN = v
			case string:
				if !templateRe.MatchString(v) {
					errs = append(errs, fmt.Sprintf("%s: net.vlan must be an integer or template", loc))
				}
			default:
				errs = append(errs, fmt.Sprintf("%s: net.vlan must be an integer", loc))
			}
		}
		// Only require address on static mode at static-check time if address isn't templated.
		if hasTemplate && strings.EqualFold(strings.TrimSpace(nc.Mode), "static") && nc.Address == "" {
			nc.Address = "192.0.2.1/24"
		}
		if verr := agent.ValidateGuestNetConfig(&nc); verr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", loc, verr))
		}
	}
	return errs
}

func checkTemplateRefs(loc, text string, params map[string]ParamSpec, definedVars map[string]bool, allowUncheckedVars bool) []string {
	var errs []string
	for _, m := range templateRe.FindAllStringSubmatch(text, -1) {
		ns, name := m[1], m[2]
		switch ns {
		case "param":
			if _, ok := params[name]; !ok {
				errs = append(errs, fmt.Sprintf("%s: references undeclared param {{param.%s}}", loc, name))
			}
		case "var":
			if !allowUncheckedVars && !definedVars[name] {
				errs = append(errs, fmt.Sprintf("%s: references {{var.%s}} before any prior step registers it", loc, name))
			}
		case "secret":
			// Resolved from RAM secret store at runtime; allowed anywhere.
		}
	}
	return errs
}
