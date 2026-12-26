// SPDX-License-Identifier: AGPL-3.0-or-later

package profiles

import (
	"regexp"
	"sort"
	"strings"
)

func matchAll(records []Record, fp Fingerprint) MatchResult {
	var candidates []MatchSummary
	byID := make(map[string]Record, len(records))
	for _, rec := range records {
		byID[rec.Profile.ID] = rec
		spec, reason, matched := evaluateMatch(rec.Profile.Match, fp)
		if !matched {
			continue
		}
		candidates = append(candidates, MatchSummary{
			ID:          rec.Profile.ID,
			Version:     rec.Profile.Version,
			Layer:       rec.Layer,
			LayerNum:    rec.LayerNum,
			Priority:    rec.Profile.Priority,
			Specificity: spec,
			MatchReason: reason,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.Specificity != b.Specificity {
			return a.Specificity > b.Specificity
		}
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		if a.LayerNum != b.LayerNum {
			return a.LayerNum > b.LayerNum
		}
		return a.ID < b.ID
	})
	if len(candidates) == 0 {
		fallback := Profile{
			Schema:        SchemaURI,
			SchemaVersion: SchemaVersion,
			ID:            "generic-redfish",
			Version:       "1.0.0",
			Priority:      0,
		}
		sum := MatchSummary{
			ID:          fallback.ID,
			Version:     fallback.Version,
			Layer:       LayerBuiltin,
			LayerNum:    LayerNumBuiltin,
			Priority:    0,
			Specificity: 0,
			MatchReason: "catch-all fallback",
		}
		return MatchResult{
			Matched:    sum,
			Profile:    fallback,
			Candidates: []MatchSummary{sum},
		}
	}
	top := candidates[0]
	return MatchResult{
		Matched:    top,
		Profile:    cloneProfile(byID[top.ID].Profile),
		Candidates: candidates,
	}
}

func evaluateMatch(rules MatchRules, fp Fingerprint) (specificity int, reason string, matched bool) {
	hasRegex := rules.ModelRegex != ""
	hasHints := len(rules.OEMKeysAny) > 0 || len(rules.ManagerAny) > 0 || len(rules.ManufacturerAny) > 0
	if !hasRegex && !hasHints {
		return 0, "catch-all fallback", true
	}

	var reasons []string
	if hasRegex {
		re, err := regexp.Compile(rules.ModelRegex)
		if err != nil || !re.MatchString(fp.Model) {
			return 0, "", false
		}
		specificity += 1000
		reasons = append(reasons, "model_regex")
	}

	hintMatched := false
	for _, want := range rules.OEMKeysAny {
		lw := strings.ToLower(strings.TrimSpace(want))
		if lw == "" {
			continue
		}
		for _, got := range fp.OEMKeys {
			if strings.EqualFold(strings.TrimSpace(got), lw) {
				specificity += 100
				reasons = append(reasons, "oem_keys_any:"+want)
				hintMatched = true
				break
			}
		}
		if hintMatched {
			break
		}
	}

	mgrMatched := false
	for _, want := range rules.ManagerAny {
		lw := strings.ToLower(strings.TrimSpace(want))
		if lw == "" {
			continue
		}
		if containsAnyFold(fp.ManagerNames, lw) || containsAnyFold(fp.ManagerModels, lw) || containsAnyFold(fp.ManagerIDs, lw) {
			specificity += 10
			reasons = append(reasons, "manager_any:"+want)
			mgrMatched = true
			hintMatched = true
			break
		}
	}
	_ = mgrMatched

	mfgLower := strings.ToLower(fp.Manufacturer)
	for _, want := range rules.ManufacturerAny {
		lw := strings.ToLower(strings.TrimSpace(want))
		if lw == "" {
			continue
		}
		if strings.Contains(mfgLower, lw) {
			specificity++
			reasons = append(reasons, "manufacturer_any:"+want)
			hintMatched = true
			break
		}
	}

	if hasHints && !hintMatched {
		return 0, "", false
	}
	return specificity, strings.Join(reasons, ","), true
}

func containsAnyFold(items []string, needleLower string) bool {
	for _, item := range items {
		if strings.Contains(strings.ToLower(item), needleLower) {
			return true
		}
	}
	return false
}
