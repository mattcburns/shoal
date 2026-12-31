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

	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/primitives"
)

var (
	slugRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)
	stepIDRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	semverRe   = regexp.MustCompile(`^\d+\.\d+\.\d+([+-][0-9A-Za-z.-]+)?$`)
	templateRe = regexp.MustCompile(`\{\{\s*(param|var|secret)\.([a-zA-Z0-9_.-]+)\s*\}\}`)
)

var stepEligibleCatalogGroups = map[string]bool{
	"redfish": true,
	"blob":    true,
	"media":   true,
	"console": true,
	"guest":   true,
	"attest":  true,
	"cc":      true,
	"verify":  true,
}

var excludedCatalogPrimitives = map[string]bool{
	"blob.list":        true,
	"blob.evict":       true,
	"blob.inspect-iso": true,
	"guest.ready":      true,
	"guest.poll":       true,
	"guest.rpc.result": true,
	"guest.blob.get":   true,
	"guest.blob.put":   true,
}

var extraRunnerPrimitives = map[string]bool{
	"redfish.power":        true,
	"redfish.cert.inspect": true,
	"redfish.cert.csr":     true,
	"redfish.cert.install": true,
	"verify.all-oob":       true,
}

func buildAllowedPrimitives() map[string]bool {
	out := make(map[string]bool, len(extraRunnerPrimitives)+32)
	for name := range extraRunnerPrimitives {
		out[name] = true
	}
	for _, spec := range primitives.Catalog() {
		if !stepEligibleCatalogGroups[spec.Group] || excludedCatalogPrimitives[spec.Name] {
			continue
		}
		if strings.Count(spec.Name, ".") != 1 {
			continue
		}
		out[spec.Name] = true
	}
	return out
}

var allowedPrimitives = buildAllowedPrimitives()

var requiredWithFields = map[string][]string{
	"redfish.request":       {"path"},
	"redfish.wait-task":     {"task_uri"},
	"redfish.push-firmware": {"blob_id"},
	"blob.fetch":            {"source"},
	"blob.put":              {"filename"},
	"blob.pull-oci":         {"image_ref"},
	"blob.expose":           {"blob_id"},
	"media.insert":          {"url"},
	"console.expect":        {"patterns"},
	"console.send":          {"text"},
	"guest.exec":            {"command"},
	"guest.stream-image":    {"source", "target"},
	"guest.put-file":        {"path"},
	"guest.get-file":        {"path"},
	"verify.redfish":        {"path", "expect"},
	"verify.inband":         {"checks"},
	"cc.configure":          {"technology"},
}

var credentialMutationPrimitives = map[string]bool{
	"redfish.rotate-password": true,
	"redfish.cert.csr":        true,
	"redfish.cert.install":    true,
}

var disruptivePrimitives = map[string]bool{
	"redfish.power":         true,
	"redfish.push-firmware": true,
	"redfish.secure-boot":   true,
	"redfish.sanitize":      true,
	"media.insert":          true,
	"console.send":          true,
	"guest.boot-live":       true,
	"guest.exec":            true,
	"guest.stream-image":    true,
	"guest.put-file":        true,
	"guest.sanitize":        true,
	"cc.configure":          true,
}

var destructivePrimitives = map[string]bool{
	"guest.stream-image": true,
	"guest.sanitize":     true,
	"redfish.sanitize":   true,
}

var sanitizePrimitives = map[string]bool{
	"guest.sanitize":   true,
	"redfish.sanitize": true,
}

func ParseStrict(raw []byte) (Script, error) {
	var s Script
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Script{}, fmt.Errorf("parse script.json: %w", err)
	}
	return s, nil
}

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
		errs = append(errs, checkTemplateRefs(rel, content, s.Params, nil, true)...)
	}

	seenSteps := make(map[string]bool, len(s.Steps))
	definedVars := make(map[string]bool)
	hasHygiene := false
	needsDisruptive := false
	needsDestructive := false
	needsSanitize := false
	needsCredMut := false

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
		if st.When != "" {
			errs = append(errs, checkTemplateRefs(loc, st.When, s.Params, definedVars, false)...)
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
		if sanitizePrimitives[st.Primitive] {
			needsSanitize = true
		}
		if credentialMutationPrimitives[st.Primitive] {
			needsCredMut = true
		}
		if isDestructiveRedfishVolumeStep(st) {
			needsDisruptive = true
			needsDestructive = true
		}
		if reqFields, ok := requiredWithFields[st.Primitive]; ok {
			for _, rf := range reqFields {
				val, exists := st.With[rf]
				if !exists || val == nil {
					errs = append(errs, fmt.Sprintf("%s: primitive %q requires with.%s", loc, st.Primitive, rf))
				} else if str, isStr := val.(string); isStr && strings.TrimSpace(str) == "" {
					errs = append(errs, fmt.Sprintf("%s: primitive %q requires non-empty with.%s", loc, st.Primitive, rf))
				}
			}
		}
		if st.Primitive == "verify.bmc-hygiene" || st.Primitive == "verify.all-oob" {
			hasHygiene = true
		}

		errs = append(errs, inspectWithMap(loc, st.With, s.Params, definedVars, pkg.Files)...)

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
	if needsSanitize && !s.Capabilities.AllowSanitize {
		errs = append(errs, "script invokes sanitization primitives but capabilities.allow_sanitize is false")
	}
	if needsCredMut && !s.Capabilities.AllowCredentialMutation {
		errs = append(errs, "script invokes credential mutation primitives but capabilities.allow_credential_mutation is false")
	}
	if !hasHygiene {
		errs = append(errs, "script must include a verify.bmc-hygiene or verify.all-oob step")
	}

	return errs
}

func isDestructiveRedfishVolumeStep(st Step) bool {
	if st.Primitive != "redfish.request" {
		return false
	}
	rawPath, _ := st.With["path"].(string)
	lp := strings.ToLower(rawPath)
	if !strings.Contains(lp, "/volumes") {
		return false
	}
	rawMethod, _ := st.With["method"].(string)
	method := strings.ToUpper(strings.TrimSpace(rawMethod))
	return method == "DELETE" || method == "POST" || strings.Contains(lp, "initialize")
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
			if key == "file" {
				if !isSafeCompanionPath(x) {
					errs = append(errs, fmt.Sprintf("%s: file reference %q must be under files/", loc, x))
				} else if _, ok := files[x]; !ok {
					errs = append(errs, fmt.Sprintf("%s: companion file %q not found in script package", loc, x))
				}
			}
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
		}
	}
	return errs
}
