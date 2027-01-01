// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/agent/tpm"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/trustdir"
)

func TestAttestTPMInlineAndFilePolicy(t *testing.T) {
	trustRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(trustRoot, "policies"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trustRoot, "policies", "file-pol.json"), []byte(`{"id":"file-pol","pcr_bank":"sha256"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	td, err := trustdir.Load(trustRoot)
	if err != nil {
		t.Fatal(err)
	}
	ev := eventlog.NewMemoryStore(32)
	defer func() { _ = ev.Close() }()
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:  t.TempDir(),
		Events:   ev,
		TrustDir: td,
		NewBMC:   func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := k.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    "pol-node",
		BMCEndpoint: "http://fake",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = k.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	_, _, err = k.AttestTPM(t.Context(), started.Job.ID, primitives.AttestTPMRequest{
		PolicyID: "missing-pol",
		Evidence: &tpm.AttestEvidence{},
	})
	if err == nil {
		t.Fatal("expected missing file policy to fail")
	}

	rec, _, err := k.AttestTPM(t.Context(), started.Job.ID, primitives.AttestTPMRequest{
		PolicyID: "file-pol",
		Evidence: &tpm.AttestEvidence{},
	})
	if err != nil {
		t.Fatalf("file policy resolve failed: %v", err)
	}
	if rec.PolicyID != "file-pol" {
		t.Fatalf("file policy id=%q", rec.PolicyID)
	}

	inline := attest.Policy{ID: "inline-pol", PCRBank: "sha256", RequireSecureBoot: true}
	rec, _, err = k.AttestTPM(t.Context(), started.Job.ID, primitives.AttestTPMRequest{
		Policy:   &inline,
		Evidence: &tpm.AttestEvidence{},
	})
	if err != nil {
		t.Fatalf("inline policy resolve failed: %v", err)
	}
	if rec.PolicyID != "inline-pol" {
		t.Fatalf("inline policy id=%q", rec.PolicyID)
	}
}
