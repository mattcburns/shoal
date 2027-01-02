// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

type capMockConfig struct {
	manufacturer     string
	bios403          bool
	storageWritable  bool
	bootSetupAllowed bool
	mu               sync.Mutex
	mutations        []string
}

func startCapMockServer(t *testing.T, cfg *capMockConfig) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			cfg.mu.Lock()
			cfg.mutations = append(cfg.mutations, r.Method+" "+r.URL.Path)
			cfg.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/redfish/v1/", "/redfish/v1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":             "RootService",
				"RedfishVersion": "1.15.0",
				"Systems":        map[string]any{"@odata.id": "/redfish/v1/Systems"},
				"Managers":       map[string]any{"@odata.id": "/redfish/v1/Managers"},
			})
		case "/redfish/v1/Systems":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Members": []map[string]any{{"@odata.id": "/redfish/v1/Systems/1"}},
			})
		case "/redfish/v1/Systems/1":
			if r.Method == http.MethodPatch {
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				return
			}
			allowTargets := []string{"Cd", "Pxe", "Hdd"}
			if cfg.bootSetupAllowed {
				allowTargets = append(allowTargets, "BiosSetup")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":    "/redfish/v1/Systems/1",
				"Id":           "1",
				"Name":         "System1",
				"Manufacturer": cfg.manufacturer,
				"Model":        "TestServer",
				"PowerState":   "On",
				"Boot": map[string]any{
					"BootSourceOverrideTarget@Redfish.AllowableValues": allowTargets,
				},
				"Bios":    map[string]any{"@odata.id": "/redfish/v1/Systems/1/Bios"},
				"Storage": map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage"},
			})
		case "/redfish/v1/Systems/1/Bios":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":         "Bios",
				"Attributes": map[string]any{"SriovGlobalEnable": "Disabled"},
				"@Redfish.Settings": map[string]any{
					"SettingsObject": map[string]any{"@odata.id": "/redfish/v1/Systems/1/Bios/Settings"},
				},
			})
		case "/redfish/v1/Systems/1/Bios/Settings":
			if cfg.bios403 {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "license required"})
				return
			}
			w.Header().Set("Allow", "GET, PATCH")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":         "Settings",
				"Attributes": map[string]any{"SriovGlobalEnable": "Disabled"},
			})
		case "/redfish/v1/Systems/1/Storage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Members": []map[string]any{{"@odata.id": "/redfish/v1/Systems/1/Storage/RAID.1"}},
			})
		case "/redfish/v1/Systems/1/Storage/RAID.1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":      "RAID.1",
				"Name":    "PERC H755",
				"Volumes": map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/RAID.1/Volumes"},
			})
		case "/redfish/v1/Systems/1/Storage/RAID.1/Volumes":
			if cfg.storageWritable {
				w.Header().Set("Allow", "GET, POST, DELETE")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Members": []any{},
					"Actions": map[string]any{
						"#VolumeCollection.Create": map[string]any{"target": "/redfish/v1/Systems/1/Storage/RAID.1/Volumes"},
					},
				})
				return
			}
			w.Header().Set("Allow", "GET")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Members": []any{},
				"Actions": map[string]any{},
			})
		case "/redfish/v1/Managers":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Members": []map[string]any{{"@odata.id": "/redfish/v1/Managers/BMC.1"}},
			})
		case "/redfish/v1/Managers/BMC.1":
			if r.Method == http.MethodPatch {
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				return
			}
			mgrName := "BMC"
			if strings.Contains(strings.ToLower(cfg.manufacturer), "dell") {
				mgrName = "iDRAC"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id": "/redfish/v1/Managers/BMC.1",
				"Id":        "BMC.1",
				"Name":      mgrName,
				"Model":     mgrName,
			})
		case "/redfish/v1/Managers/BMC.1/Oem/Dell/DellAttributes/BMC.1":
			if r.Method == http.MethodPatch {
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	return httptest.NewServer(mux)
}

func TestRedfishCapabilitiesWritableAndLicenseBlockedAndReadOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cfg := &capMockConfig{
		manufacturer:     "Dell Inc.",
		bios403:          false,
		storageWritable:  true,
		bootSetupAllowed: true,
	}
	ts := startCapMockServer(t, cfg)
	defer ts.Close()

	k, err := NewKernel(KernelOptions{
		Events: eventlog.NewMemoryStore(128),
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "cap-dell-1",
		BMCEndpoint:     ts.URL,
		Intent:          "capabilities probe",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	defer func() { _, _ = k.CancelJob(context.Background(), st.Job.ID, "done") }()

	caps, err := k.RedfishCapabilities(ctx, st.Job.ID, []string{"SriovGlobalEnable", "HiddenAttr"})
	if err != nil {
		t.Fatalf("RedfishCapabilities: %v", err)
	}
	if !caps.BIOS.Present || !caps.BIOS.Writable || caps.BIOS.LicenseBlocked {
		t.Fatalf("expected writable BIOS, got %+v", caps.BIOS)
	}
	if !caps.BIOS.RequestedAttributes["SriovGlobalEnable"].Writable || caps.BIOS.RequestedAttributes["HiddenAttr"].Present {
		t.Fatalf("unexpected requested attributes: %+v", caps.BIOS.RequestedAttributes)
	}
	if !caps.Storage.Present || len(caps.Storage.Controllers) != 1 || !caps.Storage.Controllers[0].CanCreateVolume || !caps.Storage.Controllers[0].CanDeleteVolume {
		t.Fatalf("unexpected storage surface: %+v", caps.Storage)
	}
	if !caps.Boot.BIOSSetupSupported {
		t.Fatalf("expected boot bios-setup supported: %+v", caps.Boot)
	}
	if caps.Console.VendorProfileID != "dell-idrac" || caps.Console.FirmwareMenu.TerminalMode != "vt100+" {
		t.Fatalf("unexpected console surface: %+v", caps.Console)
	}
	cfg.mu.Lock()
	muts := append([]string(nil), cfg.mutations...)
	cfg.mu.Unlock()
	if len(muts) != 0 {
		t.Fatalf("expected zero mutations during capabilities probe, got %v", muts)
	}

	smCfg := &capMockConfig{
		manufacturer:     "Supermicro",
		bios403:          true,
		storageWritable:  false,
		bootSetupAllowed: false,
	}
	ts2 := startCapMockServer(t, smCfg)
	defer ts2.Close()

	st2, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "cap-smci-1",
		BMCEndpoint:     ts2.URL,
		Intent:          "smci license block",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob 2: %v", err)
	}
	defer func() { _, _ = k.CancelJob(context.Background(), st2.Job.ID, "done") }()

	smCaps, err := k.RedfishCapabilities(ctx, st2.Job.ID, []string{"SRIOV"})
	if err != nil {
		t.Fatalf("RedfishCapabilities smci: %v", err)
	}
	if !smCaps.BIOS.LicenseBlocked || smCaps.BIOS.Writable {
		t.Fatalf("expected license-blocked BIOS for Supermicro 403, got %+v", smCaps.BIOS)
	}
	if len(smCaps.Storage.Controllers) != 1 || smCaps.Storage.Controllers[0].CanCreateVolume || smCaps.Storage.Controllers[0].CanDeleteVolume {
		t.Fatalf("expected read-only storage controller, got %+v", smCaps.Storage)
	}
}

func TestProfileOneTimeBIOSSetupAndKeyOverridesAndFallbackPolicy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cfg := &capMockConfig{
		manufacturer:     "Dell Inc.",
		bios403:          false,
		storageWritable:  false,
		bootSetupAllowed: true,
	}
	ts := startCapMockServer(t, cfg)
	defer ts.Close()

	reg, err := profiles.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dellRec, _ := reg.Get("dell-idrac")
	custom := dellRec.Profile
	custom.Boot.OneTimeBIOSSetup = []profiles.BootAction{
		{
			Kind:  "manager_patch",
			Paths: []string{"{manager}/Oem/Dell/DellAttributes/{manager_id}"},
			Body:  map[string]any{"Attributes": map[string]any{"ServerBoot.1.FirstBootDevice": "BIOS"}},
		},
	}
	custom.FirmwareMenu.KeyOverrides = map[string]string{"F2": "1b5b31327e"}
	if _, err := reg.Save(custom); err != nil {
		t.Fatalf("Save custom profile: %v", err)
	}

	h := &fakeSOLMenuHarness{screenText: "POST", highlighted: "Boot"}
	kStrict, err := NewKernel(KernelOptions{
		Events:             eventlog.NewMemoryStore(128),
		VendorProfiles:     reg,
		MenuFallbackPolicy: "strict_redfish_first",
		NewSOLTransport:    func(models.WatchSession) sol.Transport { return h.newTransport() },
	})
	if err != nil {
		t.Fatal(err)
	}

	st, err := kStrict.StartJob(ctx, StartJobInput{
		DeviceID:        "pol-dev-1",
		BMCEndpoint:     ts.URL,
		Intent:          "policy test",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	defer func() { _, _ = kStrict.CancelJob(context.Background(), st.Job.ID, "done") }()

	if _, err := kStrict.RedfishBootOverride(ctx, st.Job.ID, RedfishBootOverrideRequest{Target: "bios-setup", Enabled: "Once"}); err != nil {
		t.Fatalf("RedfishBootOverride bios-setup: %v", err)
	}
	cfg.mu.Lock()
	sawManagerPatch := false
	for _, m := range cfg.mutations {
		if strings.Contains(m, "DellAttributes") {
			sawManagerPatch = true
		}
	}
	cfg.mu.Unlock()
	if !sawManagerPatch {
		t.Fatalf("expected custom one_time_bios_setup manager_patch executed, got %v", cfg.mutations)
	}

	if _, err := kStrict.RedfishCapabilities(ctx, st.Job.ID, []string{"SriovGlobalEnable"}); err != nil {
		t.Fatalf("RedfishCapabilities: %v", err)
	}

	if _, err := kStrict.ConsoleSendWithOptions(ctx, st.Job.ID, ConsoleSendRequest{
		Key:                  "F2",
		TargetBIOSAttributes: []string{"SriovGlobalEnable"},
	}); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected strict_redfish_first to block writable BIOS attr without force_menu, got %v", err)
	}

	res, err := kStrict.ConsoleSendWithOptions(ctx, st.Job.ID, ConsoleSendRequest{
		Key:                  "F2",
		TargetBIOSAttributes: []string{"SriovGlobalEnable"},
		ForceMenu:            true,
		FallbackReason:       "verify vendor UI quirk",
	})
	if err != nil {
		t.Fatalf("expected force_menu + fallback_reason allowed, got %v", err)
	}
	if res.TerminalMode != "vt100+" {
		t.Fatalf("expected vendor profile default terminal_mode vt100+, got %q", res.TerminalMode)
	}
	h.mu.Lock()
	gotBytes := append([]byte(nil), h.lastSent...)
	h.mu.Unlock()
	if !bytes.Equal(gotBytes, []byte("\x1b[12~")) {
		t.Fatalf("expected key_overrides F2 bytes 1b5b31327e, got %x", gotBytes)
	}

	kReq, err := NewKernel(KernelOptions{
		Events:             eventlog.NewMemoryStore(128),
		VendorProfiles:     reg,
		MenuFallbackPolicy: "require_reason",
		NewSOLTransport:    func(models.WatchSession) sol.Transport { return h.newTransport() },
	})
	if err != nil {
		t.Fatal(err)
	}
	stReq, err := kReq.StartJob(ctx, StartJobInput{
		DeviceID:        "pol-dev-2",
		BMCEndpoint:     ts.URL,
		Intent:          "require reason test",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kReq.CancelJob(context.Background(), stReq.Job.ID, "done") }()
	if _, err := kReq.ConsoleSendWithOptions(ctx, stReq.Job.ID, ConsoleSendRequest{Key: "ENTER"}); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected require_reason to block empty fallback_reason, got %v", err)
	}
	if _, err := kReq.ConsoleSendWithOptions(ctx, stReq.Job.ID, ConsoleSendRequest{Key: "ENTER", FallbackReason: "license missing"}); err != nil {
		t.Fatalf("expected require_reason to allow non-empty fallback_reason, got %v", err)
	}

	tr, err := kStrict.ConsoleTrace(ctx, st.Job.ID, ConsoleTraceQuery{})
	if err != nil {
		t.Fatal(err)
	}
	sawCap := false
	sawOverride := false
	for _, step := range tr.Steps {
		if step.Op == "capabilities" && step.AccessMode == "redfish_probe" {
			sawCap = true
		}
		if step.Op == "send" && step.Input != nil && step.Input.Fallback == "verify vendor UI quirk" {
			sawOverride = true
		}
	}
	if !sawCap || !sawOverride {
		t.Fatalf("expected capabilities and fallback override in trace, got %+v", tr.Steps)
	}
}
