// SPDX-License-Identifier: AGPL-3.0-or-later

package bundle

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func TestBundleExportImportOverlayFeedbackAndRollback(t *testing.T) {
	srcScripts, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srcGUID, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = srcScripts.Save(script.Package{
		Script: script.Script{
			SchemaVersion: 1,
			ID:            "custom-lab-check",
			Version:       "1.2.0",
			Title:         "Lab Custom Check",
			Tags:          []string{"vendor:dell", "lifecycle:inspect"},
			Steps: []script.Step{
				{ID: "map", Title: "Map", Primitive: "redfish.map"},
				{ID: "hyg", Title: "Hygiene", Primitive: "verify.bmc-hygiene"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = srcGUID.Save(guidance.Entry{
		ID:   "dell-idrac9-quirk",
		Kind: guidance.KindQuirk,
		Tags: []string{"vendor:dell"},
		Body: "# Dell iDRAC9 Quirk\nAlways eject VirtualMedia before reboot.",
	})
	if err != nil {
		t.Fatal(err)
	}

	srcBundles, err := NewStore(t.TempDir(), "0.8.0", srcScripts, srcGUID)
	if err != nil {
		t.Fatal(err)
	}
	tarGz, manifest, err := srcBundles.Export(ExportOptions{
		ID:          "dell-pack",
		Version:     "1.0.0",
		Description: "Dell lab pack",
	})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(manifest.Entries) != 2 {
		t.Fatalf("expected 2 entries in bundle, got %d", len(manifest.Entries))
	}

	dstBundlesDir := t.TempDir()
	dstScripts, _ := script.NewStore(t.TempDir())
	dstGUID, _ := guidance.New(t.TempDir())
	dstBundles, err := NewStore(dstBundlesDir, "0.8.0", dstScripts, dstGUID)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(tarGz)
	}))
	defer srv.Close()

	info, err := dstBundles.ImportURL(context.Background(), srv.URL+"/dell-pack@1.0.0.tar.gz", "")
	if err != nil {
		t.Fatalf("ImportURL: %v", err)
	}
	if info.Ref != "dell-pack@1.0.0" || info.EntryCount != 2 {
		t.Fatalf("unexpected bundle info: %+v", info)
	}

	ents, _ := os.ReadDir(dstBundlesDir)
	if len(ents) != 1 || ents[0].Name() != "dell-pack@1.0.0.tar.gz" {
		t.Fatalf("expected single unextracted tar.gz in bundles dir, got %v", ents)
	}

	gotSc, err := dstScripts.Get("custom-lab-check")
	if err != nil || gotSc.Layer != script.LayerBundle || gotSc.Script.Version != "1.2.0" {
		t.Fatalf("expected Layer 1 script from bundle, got %+v err=%v", gotSc, err)
	}
	gotG, ok := dstGUID.Get("dell-idrac9-quirk")
	if !ok || !strings.Contains(gotG.Body, "iDRAC9") {
		t.Fatalf("expected Layer 1 guidance from bundle, got %+v ok=%v", gotG, ok)
	}

	beforeStat, _ := os.Stat(filepath.Join(dstBundlesDir, "dell-pack@1.0.0.tar.gz"))
	updatedG, err := dstGUID.Feedback("dell-idrac9-quirk", "job_1", "helped", "")
	if err != nil || updatedG.VerifiedCount != 2 {
		t.Fatalf("Feedback on Layer 1 guidance: %+v err=%v", updatedG, err)
	}
	afterStat, _ := os.Stat(filepath.Join(dstBundlesDir, "dell-pack@1.0.0.tar.gz"))
	if !beforeStat.ModTime().Equal(afterStat.ModTime()) {
		t.Fatalf("bundle archive should remain untouched after guidance feedback")
	}

	removed, err := dstBundles.Remove("dell-pack@1.0.0")
	if err != nil || len(removed) != 1 {
		t.Fatalf("Remove: %v %v", removed, err)
	}
	if _, err := dstScripts.Get("custom-lab-check"); !errors.Is(err, script.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after bundle removal, got %v", err)
	}
}

func TestBundleMinVersionIncompatible(t *testing.T) {
	srcScripts, _ := script.NewStore(t.TempDir())
	srcBundles, _ := NewStore(t.TempDir(), "2.0.0", srcScripts, nil)
	tarGz, _, err := srcBundles.Export(ExportOptions{ID: "future-pack", Version: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}

	oldBundles, _ := NewStore(t.TempDir(), "0.8.0", nil, nil)
	_, err = oldBundles.Import(tarGz)
	if !errors.Is(err, ErrIncompatible) {
		t.Fatalf("expected ErrIncompatible for shoal_min_version 2.0.0 on 0.8.0, got %v", err)
	}
}

func TestBundleVendorProfileOverlayAndRollback(t *testing.T) {
	srcReg, err := profiles.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcReg.Save(profiles.Profile{
		SchemaVersion: 1,
		ID:            "lenovo-xcc",
		Version:       "1.0.0",
		Priority:      110,
		Match:         profiles.MatchRules{ManufacturerAny: []string{"lenovo"}},
	}); err != nil {
		t.Fatal(err)
	}

	srcBundles, err := NewStore(t.TempDir(), "0.8.0", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srcBundles.SetVendorRegistry(srcReg)
	tarGz, manifest, err := srcBundles.Export(ExportOptions{
		ID:      "vendor-pack",
		Version: "1.0.0",
	})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(manifest.Entries) != 1 || manifest.Entries[0].Kind != "vendor_profile" {
		t.Fatalf("expected 1 vendor_profile entry, got %+v", manifest.Entries)
	}

	dstReg, err := profiles.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dstBundles, err := NewStore(t.TempDir(), "0.8.0", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	dstBundles.SetVendorRegistry(dstReg)

	if _, err := dstBundles.Import(tarGz); err != nil {
		t.Fatalf("Import: %v", err)
	}
	rec, err := dstReg.Get("lenovo-xcc")
	if err != nil || rec.Layer != profiles.LayerBundle || rec.Profile.Priority != 110 {
		t.Fatalf("expected bundle lenovo-xcc overlay, got err=%v rec=%+v", err, rec)
	}
	if _, err := dstReg.Delete("lenovo-xcc"); !errors.Is(err, profiles.ErrBundleReadOnly) {
		t.Fatalf("expected ErrBundleReadOnly, got %v", err)
	}
	if res := dstReg.Match(profiles.Fingerprint{Manufacturer: "Lenovo"}); res.Matched.ID != "lenovo-xcc" {
		t.Fatalf("expected match lenovo-xcc, got %+v", res.Matched)
	}

	if _, err := dstBundles.Remove("vendor-pack@1.0.0"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := dstReg.Get("lenovo-xcc"); !errors.Is(err, profiles.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after bundle removal, got %v", err)
	}
}
