// SPDX-License-Identifier: AGPL-3.0-or-later

// Package discover owns deterministic asset ingestion (Redfish/CSV -> secrets -> directory).
package discover

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/validate"
	"github.com/mattcburns/shoal/internal/discover/adapters"
	"github.com/mattcburns/shoal/internal/discover/gate"
	"github.com/mattcburns/shoal/internal/discover/merge"
)

// IngestResult is returned to CLI/API callers.
type IngestResult struct {
	DeviceID    string                   `json:"device_id"`
	Asset       models.NormalizedAsset   `json:"asset"`
	Confidences []models.FieldConfidence `json:"confidences"`
	NeedsReview bool                     `json:"needs_review"`
}

// Service runs the deterministic discovery pipeline.
type Service struct {
	Log       *slog.Logger
	Adapters  []adapters.Adapter
	Secrets   secrets.Backend
	Directory directory.Store
}

// New constructs a Service with default adapters.
func New(log *slog.Logger, sec secrets.Backend, dir directory.Store) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		Log:       log,
		Adapters:  []adapters.Adapter{adapters.RedfishAdapter{}, adapters.CSVAdapter{}},
		Secrets:   sec,
		Directory: dir,
	}
}

// Probe connects to a live BMC over Redfish, reads its primary ComputerSystem,
// and ingests the resulting asset through the standard discovery pipeline.
func (s *Service) Probe(ctx context.Context, bmc redfish.BMC, systemID, bmcIP, username, password string) (IngestResult, error) {
	if bmc == nil {
		return IngestResult{}, fmt.Errorf("discover: bmc required")
	}
	if err := bmc.Open(ctx); err != nil {
		return IngestResult{}, fmt.Errorf("discover: bmc open: %w", err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	sys, err := bmc.GetSystem(ctx, systemID)
	if err != nil {
		return IngestResult{}, fmt.Errorf("discover: redfish get system: %w", err)
	}
	raw := map[string]any{
		"Id":           sys.ID,
		"Name":         sys.Name,
		"Manufacturer": sys.Manufacturer,
		"Model":        sys.Model,
		"SerialNumber": sys.Serial,
		"PowerState":   sys.PowerState,
	}
	return s.Ingest(ctx, models.RawAssetInput{
		Kind:        "redfish_json",
		RedfishJSON: raw,
		BMCIP:       bmcIP,
		BMCUsername: username,
		BMCPassword: password,
	})
}

// Ingest runs deterministic adapter → gate → secrets → directory.
func (s *Service) Ingest(ctx context.Context, in models.RawAssetInput) (IngestResult, error) {
	if err := RawAssetInput(in); err != nil {
		return IngestResult{}, err
	}
	kind := strings.ToLower(in.Kind)

	var partial adapters.Partial
	var parsed bool
	for _, a := range s.Adapters {
		if a.Kind() != kind {
			continue
		}
		p, err := a.Parse(in)
		if err != nil {
			return IngestResult{}, err
		}
		partial = p
		parsed = true
		break
	}
	if !parsed {
		return IngestResult{}, fmt.Errorf("discover: no adapter for kind %q", in.Kind)
	}

	result := merge.Results(partial, nil)
	if !gate.Accept(partial) {
		result.NeedsReview = true
	}
	s.Log.Info("discover deterministic ingest", "serial", result.Asset.Serial, "needs_review", result.NeedsReview)

	return s.finalize(ctx, in, result)
}

func (s *Service) finalize(ctx context.Context, in models.RawAssetInput, result models.NormalizationResult) (IngestResult, error) {
	// Stash BMC credentials if provided.
	if in.BMCUsername != "" || in.BMCPassword != "" {
		if s.Secrets == nil {
			return IngestResult{}, fmt.Errorf("discover: secrets backend required for credentials")
		}
		ref := "bmc-" + sanitizeRef(result.Asset.Serial)
		if result.Asset.Serial == "" {
			ref = "bmc-unknown"
		}
		if err := s.Secrets.Put(ctx, ref, secrets.Credential{
			Username: in.BMCUsername,
			Password: in.BMCPassword,
		}); err != nil {
			return IngestResult{}, err
		}
		result.Asset.CredentialRef = ref
	}
	if result.Asset.BMCIP == "" && in.BMCIP != "" {
		result.Asset.BMCIP = in.BMCIP
	}
	if err := validate.NormalizationResult(result); err != nil {
		return IngestResult{}, err
	}

	deviceID := result.Asset.Serial
	if s.Directory != nil {
		id, err := s.Directory.UpsertDevice(ctx, models.DeviceIdentity{
			Name:           result.Asset.Serial,
			Serial:         result.Asset.Serial,
			Vendor:         result.Asset.Vendor,
			Model:          result.Asset.Model,
			LifecycleState: models.StateDiscovered,
			CredentialRef:  result.Asset.CredentialRef,
			BMCIP:          result.Asset.BMCIP,
		})
		if err != nil {
			return IngestResult{}, fmt.Errorf("discover: directory: %w", err)
		}
		deviceID = id
	}

	return IngestResult{
		DeviceID:    deviceID,
		Asset:       result.Asset,
		Confidences: result.Confidences,
		NeedsReview: result.NeedsReview,
	}, nil
}

func sanitizeRef(s string) string {
	s = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, s)
	if s == "" {
		return "x"
	}
	return s
}
