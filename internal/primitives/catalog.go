// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"maps"
	"slices"
	"strings"
)

type FlagSpec struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description"`
}

type PrimitiveSpec struct {
	Name         string         `json:"name"`
	Group        string         `json:"group"`
	CLI          string         `json:"cli"`
	HTTPMethod   string         `json:"http_method"`
	HTTPPath     string         `json:"http_path"`
	Summary      string         `json:"summary"`
	Capabilities []string       `json:"capabilities_required,omitempty"`
	Flags        []FlagSpec     `json:"flags,omitempty"`
	Examples     []string       `json:"examples,omitempty"`
	ExitCodes    map[int]string `json:"exit_codes,omitempty"`
}

var stdExitCodes = map[int]string{
	0: "OK",
	2: "Validation / usage / not-found error",
	3: "Blocked by Safety Kernel policy gate (allow_disruptive / allow_destructive / flash_lock)",
	4: "Device lease conflict (409)",
	5: "Wait / task timeout",
	6: "Hardware / BMC transport error",
	7: "Rate / admission limited (429, retryable)",
}

var catalogProvider func() []PrimitiveSpec

func SetCatalogProvider(fn func() []PrimitiveSpec) {
	catalogProvider = fn
}

func StdExitCodes() map[int]string {
	return maps.Clone(stdExitCodes)
}

func Catalog() []PrimitiveSpec {
	if catalogProvider == nil {
		return nil
	}
	return catalogProvider()
}

func CatalogGroups() []string {
	seen := make(map[string]struct{})
	var groups []string
	for _, sp := range Catalog() {
		if _, ok := seen[sp.Group]; ok {
			continue
		}
		seen[sp.Group] = struct{}{}
		groups = append(groups, sp.Group)
	}
	slices.Sort(groups)
	return groups
}

func Describe(name string) (PrimitiveSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(name))
	norm = strings.ReplaceAll(norm, " ", ".")
	for _, sp := range Catalog() {
		if strings.EqualFold(sp.Name, norm) {
			return sp, true
		}
	}
	return PrimitiveSpec{}, false
}
