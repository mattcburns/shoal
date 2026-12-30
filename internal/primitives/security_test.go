// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/security"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func TestPhase5SecurityGatesAndSecureBoot(t *testing.T) {
	fakeBMC := redfish.NewFake()
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       t.TempDir(),
		NewBMC:        func(_ redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
		ReceiptSigner: security.NewDisabledSigner(),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	startRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:           "sec-node-1",
		BMCEndpoint:        "http://127.0.0.1:8000",
		Intent:             "test phase 5 gates",
		AllowDisruptive:    true,
		RequireAttestation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID := startRes.Job.ID
	defer func() { _, _ = k.CancelJob(ctx, jobID, "cleanup") }()

	if _, err := k.BlobPut(ctx, jobID, "secret.txt", []byte("top-secret"), true); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected require_attestation to block secret blob, got %v", err)
	}
	if _, err := k.GuestSanitize(ctx, jobID, primitives.GuestSanitizeRequest{Level: "clear"}); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected sanitize gate without allow_sanitize/allow_destructive, got %v", err)
	}
	if _, err := k.RedfishSanitize(ctx, jobID, primitives.RedfishSanitizeRequest{Level: "purge"}); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected redfish sanitize gate, got %v", err)
	}

	sbRes, err := k.RedfishSecureBoot(ctx, jobID, primitives.RedfishSecureBootRequest{Action: "status"})
	if err != nil {
		t.Fatal(err)
	}
	if sbRes.Action != "status" || sbRes.StatusCode == 0 {
		t.Fatalf("unexpected secure-boot status: %+v", sbRes)
	}

	untrustedCtx := auth.WithPrincipal(ctx, auth.Principal{
		ID:          "op-1",
		Type:        "api_key",
		Permissions: []string{auth.PermJobManage},
	})
	if _, err := k.RedfishSecureBoot(untrustedCtx, jobID, primitives.RedfishSecureBootRequest{Action: "reset-keys"}); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected trust write gate on reset-keys, got %v", err)
	}

	verRes, err := k.VerifyConfidentialCompute(ctx, jobID, primitives.VerifyConfidentialComputeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if verRes.Receipt.Passed || !slices.Contains(verRes.Receipt.Warnings, security.ReceiptSigningDisabledWarning) {
		t.Fatalf("expected unsigned failed composite receipt warning, got %+v", verRes.Receipt)
	}

	scStore, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := scStore.Get("deprovision-sanitize-nist800-88")
	if err != nil {
		t.Fatal(err)
	}
	if errs := script.Validate(pkg); len(errs) > 0 {
		t.Fatalf("deprovision-sanitize-nist800-88 validation failed: %v", errs)
	}
	if !pkg.Script.Capabilities.AllowSanitize {
		t.Fatal("expected allow_sanitize=true on deprovision-sanitize-nist800-88")
	}

	raw, _ := json.Marshal(verRes.Receipt)
	if len(raw) == 0 {
		t.Fatal("empty receipt JSON")
	}
	_ = http.StatusOK
}
