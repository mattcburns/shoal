// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func parseBoolQuery(v string) bool {
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	return err == nil && b
}

func versionOrDev(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "dev"
	}
	return v
}

func deviceFingerprintTags(d models.DeviceIdentity) []string {
	var tags []string
	if v := strings.ToLower(strings.TrimSpace(d.Vendor)); v != "" {
		tags = append(tags, "vendor:"+v)
	}
	if m := strings.ToLower(strings.TrimSpace(d.Model)); m != "" {
		tags = append(tags, "model:"+m)
	}
	return tags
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

func (s *Server) guideScripts(job *primitives.AgentJob, devTags []string) []primitives.GuideScriptSummary {
	st := s.scriptStore
	if st == nil {
		if builtin, err := script.NewStore(""); err == nil {
			st = builtin
		}
	}
	if st == nil {
		return nil
	}
	var list []script.Summary
	switch {
	case job != nil:
		list = st.Match(job.FingerprintTags, job.Intent, 25)
	case len(devTags) > 0:
		list = st.Match(devTags, "", 25)
		if len(list) == 0 {
			list = st.List("")
		}
	default:
		list = st.List("")
	}
	out := make([]primitives.GuideScriptSummary, 0, len(list))
	for _, sc := range list {
		out = append(out, primitives.GuideScriptSummary{
			ID:                      sc.ID,
			Version:                 sc.Version,
			Title:                   sc.Title,
			Description:             sc.Description,
			Layer:                   sc.Layer,
			Tags:                    sc.Tags,
			StepCount:               sc.StepCount,
			AllowDisruptive:         sc.Capabilities.AllowDisruptive,
			AllowDestructive:        sc.Capabilities.AllowDestructive,
			AllowCredentialMutation: sc.Capabilities.AllowCredentialMutation,
		})
	}
	return out
}

func (s *Server) guideGuidance(job *primitives.AgentJob, devTags []string, includeBody bool) []primitives.GuideMemorySummary {
	if s.primitives == nil || s.primitives.Guidance() == nil {
		return nil
	}
	g := s.primitives.Guidance()
	var entries []guidance.Entry
	switch {
	case job != nil:
		entries = g.Match(job.FingerprintTags, job.Intent, 25)
	case len(devTags) > 0:
		entries = g.Match(devTags, "", 25)
	default:
		entries = g.ListAll()
		slices.SortFunc(entries, func(a, b guidance.Entry) int {
			if c := cmp.Compare(b.VerifiedCount, a.VerifiedCount); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
		if len(entries) > 50 {
			entries = entries[:50]
		}
	}
	out := make([]primitives.GuideMemorySummary, 0, len(entries))
	for _, e := range entries {
		item := primitives.GuideMemorySummary{
			ID:            e.ID,
			Kind:          e.Kind,
			Title:         e.Title,
			Tags:          e.Tags,
			VerifiedCount: e.VerifiedCount,
			Outdated:      e.Outdated,
		}
		if includeBody {
			item.Body = e.Body
		}
		out = append(out, item)
	}
	return out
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
	done := 0
	for _, t := range j.Plan.Tasks {
		if t.Status == "done" {
			done++
		}
	}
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
		PlanRevision:            j.Plan.Revision,
		PlanTotal:               len(j.Plan.Tasks),
		PlanDone:                done,
	}
}

func (s *Server) buildGuideDocument(ctx context.Context, sections []string, group, deviceRef, jobID string, includeBody bool) (primitives.GuideDocument, error) {
	var job *primitives.AgentJob
	var jobSummary *primitives.GuideJobSummary
	if jobID != "" {
		if s.primitives == nil {
			return primitives.GuideDocument{}, fmt.Errorf("%w: primitives kernel is not enabled on this server", primitives.ErrDraining)
		}
		j, err := s.primitives.GetJob(jobID)
		if err != nil {
			return primitives.GuideDocument{}, err
		}
		job = &j
		jobSummary = toGuideJobSummary(job)
	}

	var devTags []string
	var devices []primitives.GuideDeviceSummary
	if deviceRef != "" {
		if s.directory != nil {
			d, err := s.directory.GetDevice(ctx, deviceRef)
			if err != nil {
				return primitives.GuideDocument{}, fmt.Errorf("%w: device not found: %s", primitives.ErrNotFound, deviceRef)
			}
			devTags = deviceFingerprintTags(d)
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
		BMCTLSPQCMode:          s.cfg.BMCTLSPQCMode,
		SecretsBackend:         s.cfg.SecretsBackend,
	}
	if s.primitives != nil {
		rt.Draining = s.primitives.IsDraining()
		rt.ActiveJobs = s.primitives.ActiveJobCount()
		rt.ReceiptSigningEnabled = s.primitives.ReceiptSigner().Enabled()
		rt.TrustBundleCount = len(s.primitives.TrustBundles().List())
	}

	return primitives.BuildGuide(primitives.GuideBuildInput{
		ShoalVersion: versionOrDev(s.version),
		Mode:         "online",
		Sections:     sections,
		Group:        group,
		Scripts:      s.guideScripts(job, devTags),
		Guidance:     s.guideGuidance(job, devTags, includeBody),
		Devices:      devices,
		ActiveJob:    jobSummary,
		Runtime:      rt,
	})
}

func (s *Server) handleGuide(w http.ResponseWriter, r *http.Request) {
	format, ok := s.resolveGuideFormat(r)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid format (want json or markdown)",
			"code":  "validation_error",
		})
		return
	}
	q := r.URL.Query()
	doc, err := s.buildGuideDocument(
		r.Context(),
		parseCSVQuery(q.Get("sections")),
		strings.TrimSpace(q.Get("group")),
		strings.TrimSpace(q.Get("device")),
		strings.TrimSpace(q.Get("job")),
		parseBoolQuery(q.Get("include_body")),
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
