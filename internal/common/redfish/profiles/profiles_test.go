// SPDX-License-Identifier: AGPL-3.0-or-later

package profiles_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

func TestBuiltinsLoadAndValidate(t *testing.T) {
	reg := profiles.DefaultRegistry()
	items, err := reg.List("")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	wantIDs := map[string]bool{
		"dell-idrac":      false,
		"hpe-ilo":         false,
		"supermicro":      false,
		"openbmc":         false,
		"generic-redfish": false,
	}
	for _, it := range items {
		if _, ok := wantIDs[it.ID]; ok {
			wantIDs[it.ID] = true
		}
		if it.Layer != profiles.LayerBuiltin || it.LayerNum != profiles.LayerNumBuiltin {
			t.Fatalf("builtin %s had unexpected layer %s/%d", it.ID, it.Layer, it.LayerNum)
		}
		rec, err := reg.Get(it.ID)
		if err != nil {
			t.Fatalf("Get(%s): %v", it.ID, err)
		}
		if errs := profiles.Validate(rec.Profile); len(errs) > 0 {
			t.Fatalf("Validate(%s) failed: %v", it.ID, errs)
		}
	}
	for id, seen := range wantIDs {
		if !seen {
			t.Fatalf("missing builtin profile %q", id)
		}
	}
	if !strings.Contains(reg.Schema(), "vendor_profile.v1.json") {
		t.Fatalf("unexpected schema: %s", reg.Schema())
	}
}

func TestValidateRejectsInvalidProfiles(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "unknown_field",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"extra":true}`,
			want: "unknown field",
		},
		{
			name: "bad_id",
			raw:  `{"schema_version":1,"id":"Bad_ID","version":"1.0.0","priority":10}`,
			want: "id",
		},
		{
			name: "bad_semver",
			raw:  `{"schema_version":1,"id":"ok-id","version":"v1","priority":10}`,
			want: "SemVer",
		},
		{
			name: "bad_regex",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"match":{"model_regex":"[unclosed"}}`,
			want: "model_regex",
		},
		{
			name: "path_traversal",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"secure_boot":{"resource_paths":["{system}/../secret"]}}`,
			want: "invalid path",
		},
		{
			name: "absolute_url_path",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"sol":{"websocket":{"paths":["https://evil.example/console"]}}}`,
			want: "invalid path",
		},
		{
			name: "unknown_placeholder",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"sanitize":{"drive_secure_erase_actions":["{unknown}/erase"]}}`,
			want: "invalid path",
		},
		{
			name: "invalid_sol_order",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"sol":{"order":["telnet"]}}`,
			want: "sol.order",
		},
		{
			name: "duplicate_sol_order",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"sol":{"order":["ssh","ssh"]}}`,
			want: "duplicate",
		},
		{
			name: "invalid_detach_hex",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"sol":{"ssh":{"detach_sequences_hex":["zz"]}}}`,
			want: "detach_sequences_hex",
		},
		{
			name: "invalid_boot_action_kind",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"boot":{"one_time_cd":[{"kind":"shell"}]}}`,
			want: "boot.one_time_cd",
		},
		{
			name: "invalid_boot_enabled",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"boot":{"one_time_cd":[{"kind":"system_boot_override","enabled":"Always","targets":["Cd"]}]}}`,
			want: "enabled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := profiles.ParseStrict([]byte(tc.raw))
			if err != nil {
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("ParseStrict error %q does not contain %q", err.Error(), tc.want)
				}
				return
			}
			errs := profiles.Validate(p)
			joined := strings.Join(errs, "; ")
			if len(errs) == 0 || !strings.Contains(joined, tc.want) {
				t.Fatalf("Validate errs=%q, want substring %q", joined, tc.want)
			}
		})
	}
}

func TestExpandPath(t *testing.T) {
	vars := profiles.TemplateVars{
		System:    "/redfish/v1/Systems/System.Embedded.1/",
		SystemID:  "System.Embedded.1",
		Manager:   "/redfish/v1/Managers/iDRAC.Embedded.1/",
		ManagerID: "iDRAC.Embedded.1",
		Drive:     "/redfish/v1/Systems/1/Storage/1/Drives/0",
	}
	got, ok := profiles.ExpandPath("{manager}/Oem/Dell/DellAttributes/{manager_id}", vars)
	want := "/redfish/v1/Managers/iDRAC.Embedded.1/Oem/Dell/DellAttributes/iDRAC.Embedded.1"
	if !ok || got != want {
		t.Fatalf("ExpandPath got=(%q,%v) want=(%q,true)", got, ok, want)
	}
	if _, ok := profiles.ExpandPath("{drive}/Actions/Drive.SecureErase", profiles.TemplateVars{}); ok {
		t.Fatal("expected failure when placeholder value is missing")
	}
	if _, ok := profiles.ExpandPath("{system}/foo", profiles.TemplateVars{System: "/redfish/../etc"}); ok {
		t.Fatal("expected failure on traversal in template variable")
	}
}

func TestDeterministicMatchRanking(t *testing.T) {
	reg, err := profiles.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res := reg.Match(profiles.Fingerprint{Manufacturer: "Unknown Corp", Model: "XYZ-1"})
	if res.Matched.ID != "generic-redfish" {
		t.Fatalf("expected generic-redfish fallback, got %+v", res.Matched)
	}
	res = reg.Match(profiles.Fingerprint{Manufacturer: "Dell Inc.", Model: "PowerEdge R750", OEMKeys: []string{"Dell"}})
	if res.Matched.ID != "dell-idrac" {
		t.Fatalf("expected dell-idrac, got %+v", res.Matched)
	}

	if _, err := reg.Save(profiles.Profile{
		SchemaVersion: 1,
		ID:            "dell-r750-exact",
		Version:       "1.0.0",
		Priority:      50,
		Match: profiles.MatchRules{
			ManufacturerAny: []string{"dell"},
			ModelRegex:      `^PowerEdge R750$`,
		},
	}); err != nil {
		t.Fatal(err)
	}
	res = reg.Match(profiles.Fingerprint{Manufacturer: "Dell Inc.", Model: "PowerEdge R750", OEMKeys: []string{"Dell"}})
	if res.Matched.ID != "dell-r750-exact" || res.Matched.Layer != profiles.LayerLocal {
		t.Fatalf("expected model_regex match dell-r750-exact to win, got %+v", res.Matched)
	}
}

func TestLocalCRUDAndFallback(t *testing.T) {
	dir := t.TempDir()
	reg, err := profiles.NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := reg.Delete("dell-idrac"); !errors.Is(err, profiles.ErrBuiltinReadOnly) {
		t.Fatalf("expected ErrBuiltinReadOnly, got %v", err)
	}
	if _, err := reg.Delete("does-not-exist"); !errors.Is(err, profiles.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	override := profiles.Profile{
		SchemaVersion: 1,
		ID:            "dell-idrac",
		Version:       "1.1.0",
		Priority:      100,
		Match:         profiles.MatchRules{ManufacturerAny: []string{"dell"}},
	}
	if _, err := reg.Save(override); err != nil {
		t.Fatalf("Save local override: %v", err)
	}
	rec, err := reg.Get("dell-idrac")
	if err != nil || rec.Layer != profiles.LayerLocal || rec.Profile.Version != "1.1.0" {
		t.Fatalf("expected local override v1.1.0, got err=%v rec=%+v", err, rec)
	}

	localOnly, err := reg.List("2")
	if err != nil || len(localOnly) != 1 || localOnly[0].ID != "dell-idrac" {
		t.Fatalf("List layer 2 unexpected: err=%v items=%+v", err, localOnly)
	}
	if _, err := reg.List("1"); !errors.Is(err, profiles.ErrValidation) {
		t.Fatalf("expected ErrValidation on removed bundle layer filter, got %v", err)
	}
	if _, err := reg.List("bogus"); !errors.Is(err, profiles.ErrValidation) {
		t.Fatalf("expected ErrValidation on bad layer filter, got %v", err)
	}

	delRes, err := reg.Delete("dell-idrac")
	if err != nil || !delRes.FallbackActive || delRes.FallbackLayer != profiles.LayerBuiltin {
		t.Fatalf("expected fallback to builtin, got err=%v res=%+v", err, delRes)
	}

	rawOnDisk := `{"schema_version":1,"id":"disk-drop","version":"1.0.0","priority":90,"match":{"manufacturer_any":["acme"]}}`
	if err := os.WriteFile(filepath.Join(dir, "disk-drop.json"), []byte(rawOnDisk), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := reg.Match(profiles.Fingerprint{Manufacturer: "Acme Corp"}); res.Matched.ID != "disk-drop" {
		t.Fatalf("expected direct disk drop match, got %+v", res.Matched)
	}
}

func TestBuiltinsFirmwareMenuAndValidation(t *testing.T) {
	reg := profiles.DefaultRegistry()
	for _, id := range []string{"dell-idrac", "hpe-ilo", "supermicro", "openbmc", "generic-redfish"} {
		rec, err := reg.Get(id)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		if rec.Profile.FirmwareMenu.TerminalMode == "" {
			t.Fatalf("builtin %s missing firmware_menu.terminal_mode", id)
		}
		if len(rec.Profile.FirmwareMenu.BIOSSetup.EntryKeys) == 0 {
			t.Fatalf("builtin %s missing firmware_menu.bios_setup.entry_keys", id)
		}
		if errs := profiles.Validate(rec.Profile); len(errs) > 0 {
			t.Fatalf("Validate(%s) failed: %v", id, errs)
		}
	}

	dell, _ := reg.Get("dell-idrac")
	if dell.Profile.FirmwareMenu.TerminalMode != "vt100+" {
		t.Fatalf("expected dell-idrac vt100+, got %q", dell.Profile.FirmwareMenu.TerminalMode)
	}
	if len(dell.Profile.FirmwareMenu.RAIDMenus) < 2 {
		t.Fatalf("expected dell-idrac raid_menus populated, got %+v", dell.Profile.FirmwareMenu.RAIDMenus)
	}

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "invalid_terminal_mode",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"firmware_menu":{"terminal_mode":"ansi-bogus"}}`,
			want: "terminal_mode",
		},
		{
			name: "cols_out_of_range",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"firmware_menu":{"screen_cols":20}}`,
			want: "screen_cols",
		},
		{
			name: "rows_out_of_range",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"firmware_menu":{"screen_rows":99}}`,
			want: "screen_rows",
		},
		{
			name: "bad_bios_prompt_regex",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"firmware_menu":{"bios_setup":{"post_prompt_patterns":["[bad"]}}}`,
			want: "post_prompt_patterns",
		},
		{
			name: "bad_bios_ready_regex",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"firmware_menu":{"bios_setup":{"ready_patterns":["(bad"]}}}`,
			want: "ready_patterns",
		},
		{
			name: "raid_missing_id",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"firmware_menu":{"raid_menus":[{"name":"PERC"}]}}`,
			want: "raid_menus",
		},
		{
			name: "raid_missing_name",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"firmware_menu":{"raid_menus":[{"id":"perc"}]}}`,
			want: "raid_menus",
		},
		{
			name: "bad_key_override_hex",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"firmware_menu":{"key_overrides":{"F2":"zz"}}}`,
			want: "key_overrides",
		},
		{
			name: "invalid_one_time_bios_setup",
			raw:  `{"schema_version":1,"id":"ok-id","version":"1.0.0","priority":10,"boot":{"one_time_bios_setup":[{"kind":"invalid"}]}}`,
			want: "boot.one_time_bios_setup",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := profiles.ParseStrict([]byte(tc.raw))
			if err != nil {
				t.Fatalf("ParseStrict failed: %v", err)
			}
			errs := profiles.Validate(p)
			joined := strings.Join(errs, "; ")
			if len(errs) == 0 || !strings.Contains(joined, tc.want) {
				t.Fatalf("Validate errs=%q, want substring %q", joined, tc.want)
			}
		})
	}

	dir := t.TempDir()
	localReg, err := profiles.NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	custom := dell.Profile
	custom.Version = "1.2.0"
	custom.FirmwareMenu.KeyOverrides = map[string]string{"F2": "1b5b31327e"}
	if _, err := localReg.Save(custom); err != nil {
		t.Fatalf("Save local override: %v", err)
	}
	got, err := localReg.Get("dell-idrac")
	if err != nil || got.Layer != profiles.LayerLocal || got.Profile.FirmwareMenu.KeyOverrides["F2"] != "1b5b31327e" {
		t.Fatalf("expected local firmware_menu override, got err=%v rec=%+v", err, got)
	}
	sm, _ := localReg.Get("supermicro")
	if sm.Layer != profiles.LayerBuiltin {
		t.Fatalf("expected unrelated builtin supermicro untouched, got layer %s", sm.Layer)
	}
}
