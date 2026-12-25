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
	if len(matches) != 1 || matches[0].ID != "dell-r750-vcd-boot" {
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
	if got := st2.Match([]string{"vendor:dell"}, "boot", 5); len(got) != 0 {
		t.Fatalf("expected outdated entry excluded from Match, got %+v", got)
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
