// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var (
	slugRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)
	validPermSet = toStringSet(AllPermissions())
	validCapSet  = toStringSet(AllCapabilities())
)

func toStringSet(items []string) map[string]bool {
	s := make(map[string]bool, len(items))
	for _, it := range items {
		s[it] = true
	}
	return s
}

func builtinRoles() map[string]Role {
	viewerPerms := []string{
		PermDeviceRead,
		PermJobRead,
		PermEventRead,
		PermObserveRead,
		PermScriptRead,
		PermGuidanceRead,
		PermVendorRead,
		PermBundleRead,
		PermMetricsRead,
		PermSecurityAttestRead,
		PermSecuritySanitizeRead,
	}
	operatorPerms := append(slices.Clone(viewerPerms),
		PermObservePoll,
		PermDevicePower,
		PermDeviceWrite,
		PermDiscoverWrite,
		PermJobStart,
		PermJobManage,
		PermGuidanceFeedback,
		PermGuidanceWrite,
	)
	provisionerPerms := append(slices.Clone(operatorPerms),
		PermScriptRun,
		PermScriptWrite,
	)
	secOfficerPerms := append(slices.Clone(viewerPerms),
		PermJobStart,
		PermJobManage,
		PermDeviceAuthRead,
		PermDeviceAuthWrite,
		PermSecuritySanitize,
		PermSecurityAttest,
		PermSecurityTrustWrite,
	)
	auditorPerms := append(slices.Clone(viewerPerms),
		PermAuditRead,
	)
	return map[string]Role{
		RoleViewer: {
			ID:          RoleViewer,
			Description: "Read-only access to fleet inventory, events, jobs, traces, scripts, guidance, vendors, and bundles",
			Builtin:     true,
			Permissions: viewerPerms,
		},
		RoleOperator: {
			ID:              RoleOperator,
			Description:     "Viewer plus polling, power actions, non-destructive jobs, rescue console, and guidance writes",
			Builtin:         true,
			Permissions:     operatorPerms,
			MaxCapabilities: []string{CapDisruptive},
		},
		RoleProvisioner: {
			ID:              RoleProvisioner,
			Description:     "Operator plus OS provisioning, script execution, and destructive jobs",
			Builtin:         true,
			Permissions:     provisionerPerms,
			MaxCapabilities: []string{CapDisruptive, CapDestructive},
		},
		RoleSecurityOfficer: {
			ID:              RoleSecurityOfficer,
			Description:     "Viewer plus attestation, sanitization, credential rotation, and trust bundle writes",
			Builtin:         true,
			Permissions:     secOfficerPerms,
			MaxCapabilities: AllCapabilities(),
		},
		RoleAuditor: {
			ID:          RoleAuditor,
			Description: "Viewer plus read access to the dedicated append-only audit log",
			Builtin:     true,
			Permissions: auditorPerms,
		},
		RoleAdmin: {
			ID:              RoleAdmin,
			Description:     "Full uncapped administrative access across all resources, auth, audit, and system drain",
			Builtin:         true,
			Permissions:     AllPermissions(),
			MaxCapabilities: AllCapabilities(),
			Uncapped:        true,
		},
	}
}

func WildcardScope() Scope {
	return Scope{DeviceSelector: map[string]string{"*": "*"}}
}

func cloneScopes(scopes []Scope) []Scope {
	if scopes == nil {
		return nil
	}
	out := make([]Scope, len(scopes))
	for i, sc := range scopes {
		out[i] = Scope{
			DeviceSelector:  maps.Clone(sc.DeviceSelector),
			MaxCapabilities: slices.Clone(sc.MaxCapabilities),
		}
	}
	return out
}

func cloneRole(r Role) Role {
	r.Permissions = slices.Clone(r.Permissions)
	r.MaxCapabilities = slices.Clone(r.MaxCapabilities)
	return r
}

func validateRole(r Role) error {
	if !slugRe.MatchString(r.ID) {
		return fmt.Errorf("%w: role id %q must match %s", ErrValidation, r.ID, slugRe.String())
	}
	if len(r.Permissions) == 0 {
		return fmt.Errorf("%w: role %q requires at least one permission", ErrValidation, r.ID)
	}
	for _, perm := range r.Permissions {
		if !validPermSet[perm] {
			return fmt.Errorf("%w: unknown permission %q", ErrValidation, perm)
		}
	}
	for _, capName := range r.MaxCapabilities {
		if !validCapSet[capName] {
			return fmt.Errorf("%w: unknown capability %q", ErrValidation, capName)
		}
	}
	return nil
}

func validateScopes(scopes []Scope) error {
	for i, sc := range scopes {
		for _, capName := range sc.MaxCapabilities {
			if !validCapSet[capName] {
				return fmt.Errorf("%w: scopes[%d] unknown capability %q", ErrValidation, i, capName)
			}
		}
		for k, v := range sc.DeviceSelector {
			if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
				return fmt.Errorf("%w: scopes[%d] device_selector keys and values must be non-empty", ErrValidation, i)
			}
		}
	}
	return nil
}

func (p Principal) HasPermission(perm string) bool {
	if p.Uncapped {
		return true
	}
	return slices.Contains(p.Permissions, perm)
}

func scopeMatchesDevice(sc Scope, labels map[string]string) bool {
	if len(sc.DeviceSelector) == 0 {
		return false
	}
	if v, ok := sc.DeviceSelector["*"]; ok && v == "*" {
		return true
	}
	for k, want := range sc.DeviceSelector {
		got, exists := labels[k]
		if !exists || got == "" {
			return false
		}
		if want != "*" && got != want {
			return false
		}
	}
	return true
}

func (p Principal) MatchesDevice(labels map[string]string) bool {
	if p.Uncapped {
		for _, sc := range p.Scopes {
			if scopeMatchesDevice(sc, labels) {
				return true
			}
		}
		return len(p.Scopes) == 0
	}
	for _, sc := range p.Scopes {
		if scopeMatchesDevice(sc, labels) {
			return true
		}
	}
	return false
}

func (p Principal) AllowsCapabilities(labels map[string]string, reqCaps []string) (allowed bool, reason string) {
	if len(reqCaps) == 0 {
		if p.MatchesDevice(labels) {
			return true, ""
		}
		return false, "device outside principal scope"
	}
	if p.Uncapped {
		for _, sc := range p.Scopes {
			if !scopeMatchesDevice(sc, labels) {
				continue
			}
			if len(sc.MaxCapabilities) == 0 {
				return true, ""
			}
			ok := true
			for _, rc := range reqCaps {
				if !slices.Contains(sc.MaxCapabilities, rc) {
					ok = false
					break
				}
			}
			if ok {
				return true, ""
			}
		}
		if len(p.Scopes) == 0 {
			return true, ""
		}
		return false, "requested capability exceeds scope ceiling"
	}
	for _, rc := range reqCaps {
		if !slices.Contains(p.Capabilities, rc) {
			return false, fmt.Sprintf("role lacks capability %s", rc)
		}
	}
	matchedAny := false
	for _, sc := range p.Scopes {
		if !scopeMatchesDevice(sc, labels) {
			continue
		}
		matchedAny = true
		if len(sc.MaxCapabilities) == 0 {
			return true, ""
		}
		ok := true
		for _, rc := range reqCaps {
			if !slices.Contains(sc.MaxCapabilities, rc) {
				ok = false
				break
			}
		}
		if ok {
			return true, ""
		}
	}
	if !matchedAny {
		return false, "device outside principal scope"
	}
	return false, "requested capability exceeds scope ceiling"
}

func buildPrincipal(id, typ, name, mode string, roles []Role, scopes []Scope) Principal {
	permSet := make(map[string]bool)
	capSet := make(map[string]bool)
	roleIDs := make([]string, 0, len(roles))
	uncapped := false
	for _, r := range roles {
		roleIDs = append(roleIDs, r.ID)
		if r.Uncapped {
			uncapped = true
		}
		for _, perm := range r.Permissions {
			permSet[perm] = true
		}
		for _, capName := range r.MaxCapabilities {
			capSet[capName] = true
		}
	}
	sort.Strings(roleIDs)
	perms := sortedKeys(permSet)
	caps := sortedKeys(capSet)
	return Principal{
		ID:           id,
		Type:         typ,
		Name:         name,
		Roles:        roleIDs,
		Scopes:       cloneScopes(scopes),
		Permissions:  perms,
		Capabilities: caps,
		Uncapped:     uncapped,
		AuthMode:     mode,
	}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
