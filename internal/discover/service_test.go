// SPDX-License-Identifier: AGPL-3.0-or-later

package discover_test

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"testing"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/core/ai"
	"github.com/mattcburns/shoal/internal/core/reconcile"
	"github.com/mattcburns/shoal/internal/discover"
)

func TestIngestDeterministic(t *testing.T) {
	dir := directory.NewMemory()
	sec := secrets.NewMemory()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := discover.New(log, nil, sec, dir)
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
	if got.UsedAI {
		t.Fatal("expected deterministic path")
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
	svc := discover.New(nil, nil, sec, dir)
	bmc := redfish.NewFake()
	bmc.Systems[0].Serial = "SN-PROBE-1"
	bmc.Systems[0].Manufacturer = "Dell Inc."
	bmc.Systems[0].Model = "PowerEdge R750"
	got, err := svc.Probe(context.Background(), bmc, "", "10.0.0.50", "root", "calvin")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if got.UsedAI {
		t.Fatal("expected deterministic probe")
	}
	if got.DeviceID == "" || got.Asset.BMCIP != "10.0.0.50" || got.Asset.CredentialRef == "" {
		t.Fatalf("unexpected probe result: %+v", got)
	}
	if _, err := dir.GetDevice(context.Background(), got.DeviceID); err != nil {
		t.Fatalf("expected device persisted in directory: %v", err)
	}
}

func TestIngestAIFallback(t *testing.T) {
	fake := &ai.Fake{
		Content: `{
  "asset": {"serial":"SN-AI","model":"X","vendor":"Y","bmc_ip":"10.1.1.1"},
  "confidences": [
    {"field":"serial","confidence":0.8,"source":"ai","evidence":"Id"},
    {"field":"bmc_ip","confidence":0.8,"source":"ai","evidence":"10.1.1.1"}
  ],
  "needs_review": true
}`,
	}
	rec, err := reconcile.New(fake, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := directory.NewMemory()
	svc := discover.New(nil, rec, secrets.NewMemory(), dir)
	got, err := svc.Ingest(context.Background(), models.RawAssetInput{
		Kind: "redfish_json",
		RedfishJSON: map[string]any{
			"Id":   "1",
			"Name": "weird",
		},
		BMCIP: "10.1.1.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.UsedAI {
		t.Fatal("expected AI path")
	}
	if got.Asset.Serial != "SN-AI" {
		t.Fatalf("%+v", got.Asset)
	}
}

func TestIngestPhotoOCR(t *testing.T) {
	fake := &ai.Fake{
		VisionFn: func(req ai.VisionRequest) (ai.CompletionResponse, error) {
			return ai.CompletionResponse{
				Content: "SERIAL: P1\nVENDOR: V\nMODEL: M",
				Model:   "deepseek-ocr",
			}, nil
		},
	}
	rec, err := reconcile.New(fake, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := discover.New(nil, rec, secrets.NewMemory(), directory.NewMemory())
	img := base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, 0x00})
	got, err := svc.Ingest(context.Background(), models.RawAssetInput{
		Kind:        "photo",
		PhotoBase64: img,
		BMCIP:       "2.2.2.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.UsedAI || got.Asset.Serial != "P1" || got.Asset.BMCIP != "2.2.2.2" {
		t.Fatalf("%+v", got)
	}
	if len(fake.VisCalls) != 1 {
		t.Fatal("expected vision call")
	}
}
