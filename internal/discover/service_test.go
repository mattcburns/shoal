// SPDX-License-Identifier: AGPL-3.0-or-later

package discover_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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
	log := slog.New(slog.DiscardHandler)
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

func TestIngestCSVDeterministic(t *testing.T) {
	dir := directory.NewMemory()
	svc := discover.New(slog.New(slog.DiscardHandler), secrets.NewMemory(), dir)
	got, err := svc.Ingest(context.Background(), models.RawAssetInput{
		Kind: "csv",
		CSVRow: map[string]string{
			"serial": "SN-CSV-1",
			"vendor": "Supermicro",
			"model":  "SYS-120U",
			"bmc_ip": "10.0.0.15",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Asset.Serial != "SN-CSV-1" || got.Asset.BMCIP != "10.0.0.15" {
		t.Fatalf("unexpected result: %+v", got)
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

func TestIngestMissingFieldsReturnsStructuredError(t *testing.T) {
	svc := discover.New(nil, secrets.NewMemory(), directory.NewMemory())
	_, err := svc.Ingest(context.Background(), models.RawAssetInput{
		Kind: "redfish_json",
		RedfishJSON: map[string]any{
			"Id":       "1",
			"Name":     "incomplete",
			"Password": "should-be-redacted",
		},
		BMCIP: "10.1.1.1",
	})
	var mfErr *discover.MissingFieldsError
	if !errors.As(err, &mfErr) {
		t.Fatalf("expected MissingFieldsError, got %T: %v", err, err)
	}
	if !slices.Contains(mfErr.MissingFields, "serial") {
		t.Fatalf("expected missing serial, got %v", mfErr.MissingFields)
	}
	if mfErr.RedactedInput["Password"] == "should-be-redacted" {
		t.Fatalf("expected sensitive key redacted, got %+v", mfErr.RedactedInput)
	}
}

func TestIngestRejectsPhotoKind(t *testing.T) {
	svc := discover.New(nil, secrets.NewMemory(), directory.NewMemory())
	_, err := svc.Ingest(context.Background(), models.RawAssetInput{
		Kind: "photo",
	})
	if err == nil {
		t.Fatal("expected error for removed photo kind")
	}
}
