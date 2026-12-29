// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
)

func TestStoreBuiltinsAndLocalOverride(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if !strings.Contains(st.Schema(), `"shoal://schemas/script.v1.json"`) {
		t.Fatalf("embedded schema missing $id")
	}

	all := st.List("")
	if len(all) < 6 {
		t.Fatalf("expected >=6 builtin seed scripts, got %d", len(all))
	}
	for _, wantID := range []string{
		"inspect-hardware",
		"deprovision-wipe",
		"deploy-ubuntu-cloud",
		"deploy-flatcar",
		"deploy-esx",
		"deploy-windows-cloudbase",
	} {
		pkg, err := st.Get(wantID)
		if err != nil {
			t.Fatalf("Get(%q): %v", wantID, err)
		}
		if pkg.Layer != LayerBuiltin {
			t.Fatalf("Get(%q) layer=%q, want builtin", wantID, pkg.Layer)
		}
	}

	if err := st.Delete("inspect-hardware"); !errors.Is(err, ErrBuiltinReadOnly) {
		t.Fatalf("Delete builtin err=%v, want ErrBuiltinReadOnly", err)
	}

	override, _ := st.Get("inspect-hardware")
	override.Script.Version = "1.1.0"
	override.Script.Title = "Custom Hardware Inspect"
	saved, err := st.Save(override)
	if err != nil {
		t.Fatalf("Save override: %v", err)
	}
	if saved.Layer != LayerLocal {
		t.Fatalf("saved layer=%q, want local", saved.Layer)
	}
	got, err := st.Get("inspect-hardware")
	if err != nil || got.Layer != LayerLocal || got.Script.Version != "1.1.0" {
		t.Fatalf("expected local override v1.1.0, got %+v err=%v", got, err)
	}

	if err := st.Delete("inspect-hardware"); err != nil {
		t.Fatalf("Delete local override: %v", err)
	}
	restored, err := st.Get("inspect-hardware")
	if err != nil || restored.Layer != LayerBuiltin || restored.Script.Version != "1.0.0" {
		t.Fatalf("expected builtin v1.0.0 after delete, got %+v err=%v", restored, err)
	}
}

func TestValidateSemanticInvariants(t *testing.T) {
	bad := Package{
		Script: Script{
			SchemaVersion: 1,
			ID:            "bad-script",
			Version:       "1.0.0",
			Title:         "Bad Script",
			Capabilities:  Capabilities{AllowDisruptive: false, AllowDestructive: false},
			Params:        map[string]ParamSpec{},
			Steps: []Step{
				{
					ID:        "step1",
					Title:     "Stream without destructive cap and forward var ref",
					Primitive: "guest.stream-image",
					With: map[string]any{
						"source":   "{{param.undeclared}}",
						"target":   "{{var.future_disk}}",
						"password": "literal-plaintext-secret",
						"file":     "../etc/passwd",
					},
				},
			},
		},
	}
	errs := Validate(bad)
	joined := strings.Join(errs, "\n")
	for _, substr := range []string{
		"undeclared param",
		"before any prior step registers it",
		"sensitive key \"password\"",
		"must be under files/",
		"allow_disruptive is false",
		"allow_destructive is false",
		"verify.bmc-hygiene",
	} {
		if !strings.Contains(joined, substr) {
			t.Fatalf("expected validation error containing %q, got:\n%s", substr, joined)
		}
	}
}

func TestRunnerInspectHardwareAndPauseOnError(t *testing.T) {
	ctx := context.Background()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fakeBMC := redfish.NewFake()
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(128),
		Blobs:   blobs,
		NewBMC:  func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Store: st, Kernel: k, Secrets: secrets.NewMemory()}

	res, err := runner.Run(ctx, RunRequest{
		ScriptID:    "inspect-hardware",
		DeviceID:    "node-1",
		BMCEndpoint: "http://fake",
	})
	if err != nil {
		t.Fatalf("Run inspect-hardware: %v", err)
	}
	if res.Status != "completed" || res.StepsRun != 2 || res.JobID == "" {
		t.Fatalf("unexpected RunResult: %+v", res)
	}
	job, err := k.GetJob(res.JobID)
	if err != nil || job.State != primitives.JobStateCompleted || len(job.Plan.Tasks) != 2 {
		t.Fatalf("expected completed job with 2 plan tasks, got %+v err=%v", job, err)
	}

	_, err = st.Save(Package{
		Script: Script{
			SchemaVersion: 1,
			ID:            "pause-test",
			Version:       "1.0.0",
			Title:         "Pause Test",
			Steps: []Step{
				{ID: "map", Title: "Map BMC", Primitive: "redfish.map"},
				{ID: "bad-verify", Title: "Expect mismatch", Primitive: "verify.redfish", With: map[string]any{
					"path":   "/redfish/v1/Systems/1",
					"expect": map[string]any{"PowerState": "DefinitelyNotThis"},
				}},
				{ID: "hygiene", Title: "Hygiene", Primitive: "verify.bmc-hygiene"},
			},
			OnError: "pause",
		},
	})
	if err != nil {
		t.Fatalf("Save pause-test: %v", err)
	}
	pauseRes, err := runner.Run(ctx, RunRequest{
		ScriptID:    "pause-test",
		DeviceID:    "node-2",
		BMCEndpoint: "http://fake",
	})
	if err != nil {
		t.Fatalf("Run pause-test returned unexpected err: %v", err)
	}
	if pauseRes.Status != "paused" || pauseRes.FailedStep != "bad-verify" {
		t.Fatalf("expected paused at bad-verify, got %+v", pauseRes)
	}
	pausedJob, _ := k.GetJob(pauseRes.JobID)
	if pausedJob.State != primitives.JobStateAwaitingApproval {
		t.Fatalf("expected job state awaiting_approval, got %q", pausedJob.State)
	}
}

func TestBuiltinOSProvisionSeedsValidateAndInterpolateNetwork(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	for _, id := range []string{"inspect-hardware", "deprovision-wipe", "deprovision-sanitize-nist800-88", "deploy-ubuntu-cloud", "deploy-flatcar", "deploy-esx", "deploy-windows-cloudbase"} {
		pkg, err := st.Get(id)
		if err != nil {
			t.Fatalf("Get(%q): %v", id, err)
		}
		if errs := Validate(pkg); len(errs) > 0 {
			t.Fatalf("Validate(%q) failed: %s", id, strings.Join(errs, "; "))
		}
	}
	esxPkg, _ := st.Get("deploy-esx")
	hasESXBootCfg := false
	for _, step := range esxPkg.Script.Steps {
		if step.ID == "compose-iso-with-bootcfg" {
			hasESXBootCfg = strings.Contains(step.When, "boot_cfg_text")
		}
	}
	if !hasESXBootCfg {
		t.Fatal("deploy-esx missing boot_cfg_text guarded compose step")
	}
	winPkg, _ := st.Get("deploy-windows-cloudbase")
	for _, want := range []string{"files/meta_data.json.tmpl", "files/meta_data_ssh.json.tmpl", "files/network_data.json.tmpl", "files/user_data.ps1.tmpl", "files/seed-config2.sh"} {
		if _, ok := winPkg.Files[want]; !ok {
			t.Fatalf("deploy-windows-cloudbase missing companion file %q", want)
		}
	}
	for _, wantParam := range []string{"transport", "ssh_pubkey", "network_data_json", "user_data_ps1", "boot_timeout"} {
		if _, ok := winPkg.Script.Params[wantParam]; !ok {
			t.Fatalf("deploy-windows-cloudbase missing param %q", wantParam)
		}
	}
	if _, ok := winPkg.Files["files/unattend.xml.tmpl"]; ok {
		t.Fatal("deploy-windows-cloudbase should not ship unused unattend.xml.tmpl")
	}
	flatPkg, _ := st.Get("deploy-flatcar")
	hasSgdisk, hasFirstBoot := false, false
	for _, step := range flatPkg.Script.Steps {
		if step.ID == "mount-oem" {
			args, _ := step.With["args"].([]any)
			for _, a := range args {
				if strings.Contains(a.(string), "sgdisk -e") {
					hasSgdisk = true
				}
			}
		}
		if step.ID == "touch-first-boot" {
			args, _ := step.With["args"].([]any)
			for _, a := range args {
				if strings.Contains(a.(string), "flatcar/first_boot") {
					hasFirstBoot = true
				}
			}
		}
	}
	if !hasSgdisk || !hasFirstBoot {
		t.Fatalf("deploy-flatcar missing sgdisk=%t first_boot=%t", hasSgdisk, hasFirstBoot)
	}
	wipePkg, _ := st.Get("deprovision-wipe")
	hasPowerOffWhen := false
	for _, step := range wipePkg.Script.Steps {
		if step.ID == "power-off" && strings.Contains(step.When, "param.power_off") {
			hasPowerOffWhen = true
		}
	}
	if !hasPowerOffWhen {
		t.Fatal("deprovision-wipe power-off step missing when guard for param.power_off")
	}
	sanPkg, _ := st.Get("deprovision-sanitize-nist800-88")
	if _, ok := sanPkg.Script.Params["redfish_fallback"]; !ok {
		t.Fatal("deprovision-sanitize-nist800-88 missing redfish_fallback param")
	}
	hasRedfishFallback := false
	for _, step := range sanPkg.Script.Steps {
		if step.ID == "sanitize-oob-redfish" && step.Primitive == "redfish.sanitize" {
			hasRedfishFallback = strings.Contains(step.When, "param.redfish_fallback")
		}
	}
	if !hasRedfishFallback {
		t.Fatal("deprovision-sanitize-nist800-88 missing guarded sanitize-oob-redfish step")
	}

	for _, id := range []string{"deploy-ubuntu-cloud", "deploy-flatcar", "deploy-windows-cloudbase"} {
		pkg, err := st.Get(id)
		if err != nil {
			t.Fatalf("Get(%q): %v", id, err)
		}
		if errs := Validate(pkg); len(errs) > 0 {
			t.Fatalf("Validate(%q) failed: %s", id, strings.Join(errs, "; "))
		}
		for _, wantParam := range []string{"secure_boot", "attest_policy", "trust_bundle", "pcr_bank"} {
			if _, ok := pkg.Script.Params[wantParam]; !ok {
				t.Fatalf("%q missing param %q", id, wantParam)
			}
		}
		if id != "deploy-windows-cloudbase" {
			if _, ok := pkg.Script.Params["transport"]; !ok {
				t.Fatalf("%q missing transport param", id)
			}
		}
	}

	if evalWhen(" != ''") {
		t.Fatal("expected empty != '' to evaluate false")
	}
	if !evalWhen("policy-1 != ''") {
		t.Fatal("expected policy-1 != '' to evaluate true")
	}
	msg := failedAttestChecks([]attest.CheckDetail{
		{Name: "pcr0", Passed: true, Detail: "ok"},
		{Name: "secure_boot", Passed: false, Detail: "disabled"},
	})
	if msg != "secure_boot: disabled" {
		t.Fatalf("failedAttestChecks = %q, want %q", msg, "secure_boot: disabled")
	}

	r := &Runner{Secrets: secrets.NewMemory()}
	rawNet := map[string]any{
		"mode":      "{{param.net_mode}}",
		"interface": "{{param.net_interface}}",
		"address":   "{{param.net_addr}}",
		"gateway":   "{{param.net_gw}}",
	}
	emptyCfg, err := r.parseGuestNetworkConfig(t.Context(), rawNet, map[string]string{
		"net_mode":      "",
		"net_interface": "",
		"net_addr":      "",
		"net_gw":        "",
	}, nil)
	if err != nil {
		t.Fatalf("parseGuestNetworkConfig empty: %v", err)
	}
	if emptyCfg != nil {
		t.Fatalf("expected nil network config when all fields empty, got %+v", emptyCfg)
	}
	staticCfg, err := r.parseGuestNetworkConfig(t.Context(), rawNet, map[string]string{
		"net_mode":      "static",
		"net_interface": "eth0",
		"net_addr":      "192.168.124.51/24",
		"net_gw":        "192.168.124.1",
	}, nil)
	if err != nil {
		t.Fatalf("parseGuestNetworkConfig static: %v", err)
	}
	if staticCfg == nil || staticCfg.Mode != "static" || staticCfg.Interface != "eth0" || staticCfg.Address != "192.168.124.51/24" || staticCfg.Gateway != "192.168.124.1" {
		t.Fatalf("unexpected static network config: %+v", staticCfg)
	}
}

func TestH5ValidationAndPinnedVersion(t *testing.T) {
	rotatePkg := Package{
		Script: Script{
			SchemaVersion: 1,
			ID:            "rotate-bmc",
			Version:       "1.0.0",
			Title:         "Rotate BMC Password",
			Steps: []Step{
				{ID: "rot", Title: "Rotate", Primitive: "redfish.rotate-password"},
				{ID: "hyg", Title: "Hygiene", Primitive: "verify.bmc-hygiene"},
			},
		},
	}
	errs := Validate(rotatePkg)
	if !strings.Contains(strings.Join(errs, "\n"), "allow_credential_mutation is false") {
		t.Fatalf("expected allow_credential_mutation error, got %v", errs)
	}
	rotatePkg.Script.Capabilities.AllowCredentialMutation = true
	if errs := Validate(rotatePkg); len(errs) > 0 {
		t.Fatalf("expected rotate-bmc valid with capability, got %v", errs)
	}

	reqMissingPkg := Package{
		Script: Script{
			SchemaVersion: 1,
			ID:            "missing-with",
			Version:       "1.0.0",
			Title:         "Missing With Fields",
			Steps: []Step{
				{ID: "req", Title: "Req", Primitive: "redfish.request", With: map[string]any{}},
				{ID: "ver", Title: "Verify", Primitive: "verify.redfish", With: map[string]any{"path": "/redfish/v1/Systems/1"}},
				{ID: "stm", Title: "Stream", Primitive: "guest.stream-image", With: map[string]any{"source": "http://example/img"}},
				{ID: "hyg", Title: "Hygiene", Primitive: "verify.bmc-hygiene"},
			},
		},
	}
	joined := strings.Join(Validate(reqMissingPkg), "\n")
	for _, want := range []string{
		`primitive "redfish.request" requires with.path`,
		`primitive "verify.redfish" requires with.expect`,
		`primitive "guest.stream-image" requires with.target`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in validation errors:\n%s", want, joined)
		}
	}

	volPkg := Package{
		Script: Script{
			SchemaVersion: 1,
			ID:            "delete-volume",
			Version:       "1.0.0",
			Title:         "Delete Volume",
			Steps: []Step{
				{ID: "del", Title: "Delete", Primitive: "redfish.request", With: map[string]any{"method": "DELETE", "path": "/redfish/v1/Systems/1/Storage/1/Volumes/1"}},
				{ID: "hyg", Title: "Hygiene", Primitive: "verify.bmc-hygiene"},
			},
		},
	}
	volJoined := strings.Join(Validate(volPkg), "\n")
	if !strings.Contains(volJoined, "allow_destructive is false") || !strings.Contains(volJoined, "allow_disruptive is false") {
		t.Fatalf("expected destructive & disruptive errors for volume DELETE, got:\n%s", volJoined)
	}

	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.SetVersionedOverlay(func(id, version string) (Package, bool) {
		if id == "pinned-demo" && version == "1.2.3" {
			return Package{
				Script: Script{
					SchemaVersion: 1,
					ID:            "pinned-demo",
					Version:       "1.2.3",
					Title:         "Pinned Demo",
				},
			}, true
		}
		return Package{}, false
	})
	pinned, err := st.Get("pinned-demo@1.2.3")
	if err != nil {
		t.Fatalf("Get pinned-demo@1.2.3: %v", err)
	}
	if pinned.Layer != LayerBundle || pinned.Script.Version != "1.2.3" {
		t.Fatalf("unexpected pinned package: %+v", pinned)
	}
	if _, err := st.Get("pinned-demo@9.9.9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing version, got %v", err)
	}
	builtinPinned, err := st.Get("inspect-hardware@1.0.0")
	if err != nil || builtinPinned.Layer != LayerBuiltin {
		t.Fatalf("expected builtin pinned inspect-hardware@1.0.0, got %+v err=%v", builtinPinned, err)
	}

	pushPkg := Package{
		Script: Script{
			SchemaVersion: 1,
			ID:            "push-fw-demo",
			Version:       "1.0.0",
			Title:         "Push Firmware Demo",
			Steps: []Step{
				{ID: "push", Title: "Push", Primitive: "redfish.push-firmware", With: map[string]any{}},
				{ID: "hyg", Title: "Hygiene", Primitive: "verify.bmc-hygiene"},
			},
		},
	}
	pushJoined := strings.Join(Validate(pushPkg), "\n")
	if !strings.Contains(pushJoined, "allow_disruptive is false") || !strings.Contains(pushJoined, `requires with.blob_id`) {
		t.Fatalf("expected push-firmware disruptive & blob_id errors, got:\n%s", pushJoined)
	}
	pushPkg.Script.Capabilities.AllowDisruptive = true
	pushPkg.Script.Steps[0].With = map[string]any{"blob_id": "sha256:abc"}
	if errs := Validate(pushPkg); len(errs) > 0 {
		t.Fatalf("expected valid push-firmware script, got %v", errs)
	}
}
