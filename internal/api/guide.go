// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/primitives"
)

func versionOrDev(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "dev"
	}
	return v
}

func (s *Server) resolveGuideFormat(r *http.Request) (string, bool) {
	f := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	switch f {
	case "":
		if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/markdown") {
			return "markdown", true
		}
		return "json", true
	case "json":
		return "json", true
	case "markdown", "md":
		return "markdown", true
	default:
		return "", false
	}
}

func toGuideDeviceSummary(d models.DeviceIdentity) primitives.GuideDeviceSummary {
	return primitives.GuideDeviceSummary{
		ID:              d.ID,
		Name:            d.Name,
		Serial:          d.Serial,
		Vendor:          d.Vendor,
		Model:           d.Model,
		LifecycleState:  string(d.LifecycleState),
		MaintenanceMode: d.MaintenanceMode,
		CleanupPending:  d.CleanupPending,
		HasBMCIP:        strings.TrimSpace(d.BMCIP) != "",
		Labels:          d.Labels,
	}
}

func toGuideJobSummary(j *primitives.AgentJob) *primitives.GuideJobSummary {
	return &primitives.GuideJobSummary{
		ID:                      j.ID,
		DeviceID:                j.DeviceID,
		State:                   j.State,
		Intent:                  j.Intent,
		HoldState:               j.HoldState,
		AllowDisruptive:         j.AllowDisruptive,
		AllowDestructive:        j.AllowDestructive,
		AllowCredentialMutation: j.AllowCredentialMutation,
		FlashLock:               j.FlashLock,
		LatestSeq:               j.LatestSeq,
		FingerprintTags:         j.FingerprintTags,
		MatchedVendorProfile:    j.MatchedVendorProfile,
		GuestTransport:          j.GuestTransport,
		ActiveTransports:        j.ActiveTransports,
	}
}

func (s *Server) buildGuideDocument(ctx context.Context, sections []string, group, deviceRef, jobID string) (primitives.GuideDocument, error) {
	var jobSummary *primitives.GuideJobSummary
	if jobID != "" {
		if s.primitives == nil {
			return primitives.GuideDocument{}, fmt.Errorf("%w: primitives kernel is not enabled on this server", primitives.ErrDraining)
		}
		j, err := s.primitives.GetJob(jobID)
		if err != nil {
			return primitives.GuideDocument{}, err
		}
		jobSummary = toGuideJobSummary(&j)
	}

	var devices []primitives.GuideDeviceSummary
	if deviceRef != "" {
		if s.directory != nil {
			d, err := s.directory.GetDevice(ctx, deviceRef)
			if err != nil {
				return primitives.GuideDocument{}, fmt.Errorf("%w: device not found: %s", primitives.ErrNotFound, deviceRef)
			}
			devices = []primitives.GuideDeviceSummary{toGuideDeviceSummary(d)}
		}
	} else if s.directory != nil {
		all, err := s.directory.ListDevices(ctx)
		if err == nil {
			p, hasPrincipal := auth.PrincipalFromContext(ctx)
			slices.SortFunc(all, func(a, b models.DeviceIdentity) int {
				return cmp.Compare(a.ID, b.ID)
			})
			devices = make([]primitives.GuideDeviceSummary, 0, len(all))
			for _, d := range all {
				if hasPrincipal && !p.MatchesDevice(d.Labels) {
					continue
				}
				devices = append(devices, toGuideDeviceSummary(d))
				if len(devices) >= 100 {
					break
				}
			}
		}
	}

	rt := &primitives.GuideRuntimeStatus{
		LiveImageConfigured:    strings.TrimSpace(s.cfg.LiveImageDir) != "",
		ISODirConfigured:       strings.TrimSpace(s.cfg.ISODir) != "",
		ISOBaseURLConfigured:   strings.TrimSpace(s.cfg.ISOBaseURL) != "",
		GuestBaseURLConfigured: strings.TrimSpace(s.cfg.GuestBaseURL) != "" || strings.TrimSpace(s.cfg.ISOBaseURL) != "",
		GuestTransport:         s.cfg.GuestTransport,
		StorageProfile:         s.cfg.StorageProfile,
		TelemetryStore:         s.cfg.TelemetryStore,
		SplitISOListener:       strings.TrimSpace(s.cfg.ISOHTTPAddr) != "",
		HTTPVRF:                s.cfg.HTTPVRF,
		ISOHTTPVRF:             s.cfg.ISOHTTPVRF,
		BMCVRF:                 s.cfg.BMCVRF,
		ArtifactVRF:            s.cfg.ArtifactVRF,
		AuthEnabled:            s.authActive(),
		TLSEnabled:             strings.TrimSpace(s.cfg.TLSCertFile) != "" && strings.TrimSpace(s.cfg.TLSKeyFile) != "",
		MCPEnabled:             s.mcpEnabled(),
		TLSPQCMode:             s.cfg.TLSPQCMode,
		SecretsBackend:         s.cfg.SecretsBackend,
	}
	if s.primitives != nil {
		rt.Draining = s.primitives.IsDraining()
		rt.ActiveJobs = s.primitives.ActiveJobCount()
		rt.ReceiptSigningEnabled = s.primitives.ReceiptSigner().Enabled()
		if td := s.primitives.TrustDir(); td != nil {
			rt.TrustBundleCount = td.CertCount()
		}
	}

	return primitives.BuildGuide(primitives.GuideBuildInput{
		ShoalVersion: versionOrDev(s.version),
		Mode:         "online",
		Sections:     sections,
		Group:        group,
		Devices:      devices,
		ActiveJob:    jobSummary,
		Runtime:      rt,
	})
}

func (s *Server) handleGuide(w http.ResponseWriter, r *http.Request) {
	format, ok := s.resolveGuideFormat(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "validation_error", "invalid format (want json or markdown)")
		return
	}
	q := r.URL.Query()
	doc, err := s.buildGuideDocument(
		r.Context(),
		parseCSVQuery(q.Get("sections")),
		strings.TrimSpace(q.Get("group")),
		strings.TrimSpace(q.Get("device")),
		strings.TrimSpace(q.Get("job")),
	)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	if format == "markdown" {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(primitives.RenderGuideMarkdown(doc)))
		return
	}
	writeJSON(w, http.StatusOK, doc)
}
