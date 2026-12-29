// SPDX-License-Identifier: AGPL-3.0-or-later

package guidance

import (
	"errors"
	"testing"
)

func TestGuidanceSaveMatchFeedbackAndSecretGuard(t *testing.T) {
	dir := t.TempDir()
	st, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.Save(Entry{
		ID:   "bad-entry",
		Kind: KindQuirk,
		Tags: []string{"vendor:dell"},
		Body: "# Bad\nUse password=SuperSecret123 on iDRAC",
	}); err == nil {
		t.Fatalf("expected secret leak rejection")
	}

	saved, err := st.Save(Entry{
		ID:              "dell-r750-vcd-boot",
		Kind:            KindQuirk,
		Tags:            []string{"vendor:dell", "model:poweredge r750", "bmc:idrac9"},
		LastVerifiedJob: "agjob-1",
		Body:            "# Dell R750 Virtual CD Boot\nUse ServerBoot.1.FirstBootDevice=VCD-DVD with {{secret:esx_hash}}.",
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if saved.Title != "Dell R750 Virtual CD Boot" || saved.VerifiedCount != 1 {
		t.Fatalf("unexpected saved metadata: %+v", saved)
	}

	st2, err := New(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	matches := st2.Match([]string{"vendor:dell", "model:poweredge r750"}, "boot Ubuntu live image", 5)
	if len(matches) < 1 || matches[0].ID != "dell-r750-vcd-boot" {
		t.Fatalf("unexpected Match result: %+v", matches)
	}

	updated, err := st2.Feedback("dell-r750-vcd-boot", "agjob-2", "helped", "")
	if err != nil || updated.VerifiedCount != 2 {
		t.Fatalf("Feedback helped: %+v, err=%v", updated, err)
	}

	outdated, err := st2.Feedback("dell-r750-vcd-boot", "agjob-3", "outdated", "iDRAC 7.20 fixed UsbCd")
	if err != nil || !outdated.Outdated {
		t.Fatalf("Feedback outdated: %+v, err=%v", outdated, err)
	}
	for _, m := range st2.Match([]string{"vendor:dell"}, "boot", 5) {
		if m.ID == "dell-r750-vcd-boot" {
			t.Fatalf("expected outdated entry excluded from Match, got %+v", m)
		}
	}
}

func TestStoreDelete(t *testing.T) {
	dir := t.TempDir()
	st, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := st.Save(Entry{
		ID:   "local-quirk",
		Kind: KindQuirk,
		Tags: []string{"vendor:dell"},
		Body: "local quirk body",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := st.Feedback("local-quirk", "job-1", "helped", ""); err != nil {
		t.Fatalf("Feedback: %v", err)
	}
	st.SetOverlay(func() map[string]Entry {
		return map[string]Entry{
			"bundle-quirk": {ID: "bundle-quirk", Kind: KindQuirk, Body: "from bundle"},
		}
	})
	if err := st.Delete("local-quirk"); err != nil {
		t.Fatalf("Delete local: %v", err)
	}
	if _, ok := st.Get("local-quirk"); ok {
		t.Fatalf("expected local-quirk deleted")
	}
	if err := st.Delete("missing-quirk"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := st.Delete("bundle-quirk"); !errors.Is(err, ErrBundleReadOnly) {
		t.Fatalf("expected ErrBundleReadOnly, got %v", err)
	}
}

func TestH5FeedbackCountsBMCFWFilterAndBuiltins(t *testing.T) {
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"dell-idrac-bios-jobs", "hpe-ilo-fwpkg", "supermicro-sft-oob-lic"} {
		e, ok := st.Get(id)
		if !ok {
			t.Fatalf("missing builtin firmware quirk %q", id)
		}
		if e.Kind != KindQuirk || e.Body == "" {
			t.Fatalf("invalid builtin quirk %q: %+v", id, e)
		}
	}

	if _, err := st.Save(Entry{
		ID:       "dell-fw-scoped",
		Kind:     KindQuirk,
		Tags:     []string{"vendor:dell", "firmware"},
		BMCFWMin: "6.00.00",
		BMCFWMax: "7.10.00",
		Body:     "Applies only to iDRAC 6.00..7.10",
	}); err != nil {
		t.Fatal(err)
	}
	inRange := st.Match([]string{"vendor:dell", "bmc_fw:7.00.30"}, "firmware", 10)
	foundIn := false
	for _, e := range inRange {
		if e.ID == "dell-fw-scoped" {
			foundIn = true
		}
	}
	if !foundIn {
		t.Fatalf("expected dell-fw-scoped in range, got %+v", inRange)
	}
	outOfRange := st.Match([]string{"vendor:dell", "bmc_fw:7.20.00"}, "firmware", 10)
	for _, e := range outOfRange {
		if e.ID == "dell-fw-scoped" {
			t.Fatalf("expected dell-fw-scoped excluded for bmc_fw 7.20.00, got %+v", outOfRange)
		}
	}
	if !IsStaleForBMCFW(Entry{BMCFWMin: "6.00"}, "5.99") {
		t.Fatal("expected 5.99 stale for min 6.00")
	}

	e1, err := st.Feedback("dell-fw-scoped", "job-1", "helped", "")
	if err != nil || e1.HelpedCount != 1 || e1.OutdatedCount != 0 {
		t.Fatalf("unexpected helped feedback: %+v err=%v", e1, err)
	}
	e2, err := st.Feedback("dell-fw-scoped", "job-2", "outdated", "fixed")
	if err != nil || e2.HelpedCount != 1 || e2.OutdatedCount != 1 || !e2.Outdated {
		t.Fatalf("unexpected outdated feedback: %+v err=%v", e2, err)
	}
}
