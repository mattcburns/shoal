// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/primitives"
)

func TestCatalogCompletenessAndUniqueness(t *testing.T) {
	all := primitives.Catalog()
	if len(all) == 0 {
		t.Fatal("catalog must not be empty")
	}
	seen := make(map[string]struct{}, len(all))
	for _, sp := range all {
		isProtocolRoute := strings.HasPrefix(sp.HTTPPath, "/v1/guest/") || strings.HasPrefix(sp.HTTPPath, "/v1/boot/")
		if sp.Name == "" || sp.Group == "" || (sp.CLI == "" && !isProtocolRoute) || sp.HTTPMethod == "" || sp.HTTPPath == "" || sp.Summary == "" {
			t.Fatalf("incomplete spec: %+v", sp)
		}
		if len(sp.ExitCodes) == 0 {
			t.Fatalf("spec %s missing exit codes", sp.Name)
		}
		if _, dup := seen[sp.Name]; dup {
			t.Fatalf("duplicate spec name %q", sp.Name)
		}
		seen[sp.Name] = struct{}{}
	}
	groups := primitives.CatalogGroups()
	if !slices.IsSorted(groups) {
		t.Fatalf("CatalogGroups not sorted: %v", groups)
	}
	for _, want := range []string{"admin", "blob", "bundle", "console", "device", "discover", "events", "guest", "guidance", "guide", "job", "mcp", "media", "observe", "plan", "primitives", "redfish", "script", "secrets", "verify"} {
		if !slices.Contains(groups, want) {
			t.Errorf("missing catalog group %q in %v", want, groups)
		}
	}
}

func TestBuildGuideAndRenderMarkdown(t *testing.T) {
	doc, err := primitives.BuildGuide(primitives.GuideBuildInput{
		ShoalVersion: "1.2.3",
		Mode:         "online",
		Scripts: []primitives.GuideScriptSummary{
			{ID: "inspect-hardware", Version: "1.0.0", Title: "Inspect Hardware", Layer: "builtin", StepCount: 3},
		},
		Guidance: []primitives.GuideMemorySummary{
			{ID: "dell-r750-vcd", Kind: "quirk", Title: "Dell iDRAC9 Virtual CD", Tags: []string{"vendor:dell"}, VerifiedCount: 2, Body: "Use FirstBootDevice=VCD-DVD."},
		},
		Devices: []primitives.GuideDeviceSummary{
			{ID: "node-1", Name: "r750-01", Vendor: "Dell", Model: "R750", LifecycleState: "available", HasBMCIP: true},
		},
		ActiveJob: &primitives.GuideJobSummary{
			ID: "agjob_1", DeviceID: "node-1", State: "active", Intent: "Inspect", LatestSeq: 9,
			FingerprintTags: []string{"vendor:dell"}, PlanRevision: 1, PlanTotal: 2, PlanDone: 1,
		},
		Runtime: &primitives.GuideRuntimeStatus{
			LiveImageConfigured: true, ActiveJobs: 1, TLSPQCMode: "hybrid", BMCTLSPQCMode: "hybrid", SecretsBackend: "encrypted_file",
		},
	})
	if err != nil {
		t.Fatalf("BuildGuide: %v", err)
	}
	if doc.SchemaVersion != primitives.GuideSchemaVersion || doc.Mode != "online" {
		t.Fatalf("unexpected header: %+v", doc)
	}
	if len(doc.Sections) != len(primitives.ValidGuideSections()) {
		t.Fatalf("expected all sections, got %v", doc.Sections)
	}

	md := primitives.RenderGuideMarkdown(doc)
	for _, want := range []string{
		"# Shoal Agent Guide",
		"## Overview",
		"## Workflow",
		"## Safety Invariants",
		"## Runtime",
		"## Active Job",
		"## Exit Codes",
		"## Configuration (SHOAL_*)",
		"## Primitives & Commands",
		"## Operator Scripts",
		"inspect-hardware",
		"## In-Context Guidance",
		"Use FirstBootDevice=VCD-DVD.",
		"## Devices",
		"node-1 (r750-01)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q", want)
		}
	}
}

func TestBuildGuideFilteringAndValidation(t *testing.T) {
	doc, err := primitives.BuildGuide(primitives.GuideBuildInput{
		Sections: []string{"primitives", "safety"},
		Group:    "media",
	})
	if err != nil {
		t.Fatalf("BuildGuide filtered: %v", err)
	}
	if doc.Mode != "offline" {
		t.Fatalf("expected default mode offline, got %q", doc.Mode)
	}
	if doc.Overview != "" || len(doc.Workflow) != 0 || len(doc.ConfigEnv) != 0 {
		t.Fatalf("unexpected unrequested sections populated: %+v", doc)
	}
	if len(doc.SafetyRules) == 0 || len(doc.Primitives) == 0 {
		t.Fatalf("expected safety rules and media primitives: %+v", doc)
	}
	for _, sp := range doc.Primitives {
		if sp.Group != "media" {
			t.Fatalf("expected only media group, got %s", sp.Name)
		}
	}
	if _, err := primitives.BuildGuide(primitives.GuideBuildInput{Sections: []string{"nope"}}); !errors.Is(err, primitives.ErrValidation) {
		t.Fatalf("expected ErrValidation for unknown section, got %v", err)
	}
}
