// SPDX-License-Identifier: AGPL-3.0-or-later

package discover_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/discover"
)

func TestIngestDeterministic(t *testing.T) {
	dir := directory.NewMemory()
	sec := secrets.NewMemory()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := discover.New(log, sec, dir)
	got, err := svc.Ingest(context.Background(), models.RawAssetInput{
		Kind: "redfish_json",
		RedfishJSON: map[string]any{
			"SerialNumber": "SN-DET",
			"Manufacturer": "Dell",
			"Model":        "R640",
		},
		BMCIP:       "10.0.0.9",
		BMCUsername: "admin",
		BMCPassword: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.NeedsReview {
		t.Fatal("expected clean deterministic accept")
	}
	if got.Asset.CredentialRef == "" {
		t.Fatal("expected credential_ref")
	}
	if got.DeviceID == "" {
		t.Fatal("expected device id")
	}
	if got.Asset.Serial != "SN-DET" {
		t.Fatalf("%+v", got.Asset)
	}
}

func TestProbeLiveBMC(t *testing.T) {
	dir := directory.NewMemory()
	sec := secrets.NewMemory()
	svc := discover.New(nil, sec, dir)
	bmc := redfish.NewFake()
	bmc.Systems[0].Serial = "SN-PROBE-1"
	bmc.Systems[0].Manufacturer = "Dell Inc."
	bmc.Systems[0].Model = "PowerEdge R750"
	got, err := svc.Probe(context.Background(), bmc, "", "10.0.0.50", "root", "calvin")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if got.DeviceID == "" || got.Asset.BMCIP != "10.0.0.50" || got.Asset.CredentialRef == "" {
		t.Fatalf("unexpected probe result: %+v", got)
	}
	if _, err := dir.GetDevice(context.Background(), got.DeviceID); err != nil {
		t.Fatalf("expected device persisted in directory: %v", err)
	}
}
