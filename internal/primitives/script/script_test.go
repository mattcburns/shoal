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

	// Cannot delete built-in seed script.
	if err := st.Delete("inspect-hardware"); !errors.Is(err, ErrBuiltinReadOnly) {
		t.Fatalf("Delete builtin err=%v, want ErrBuiltinReadOnly", err)
	}

	// Save a Layer 2 local override of inspect-hardware.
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

	// Deleting the Layer 2 override restores the Layer 0 builtin.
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

	// 1. Run built-in inspect-hardware end-to-end against fake BMC.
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

	// 2. Save a custom script whose second step fails, and verify -on-error pause parks job in awaiting_approval.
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
