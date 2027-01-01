// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
)

func (k *Kernel) VerifyBMCHygiene(ctx context.Context, jobID string) (_ VerificationAssertion, retErr error) {
	sp := k.startSpan(jobID, "verify.bmc_hygiene", "CLIENT", nil)
	defer func() { sp.End(retErr) }()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return VerificationAssertion{}, err
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	sys, err := bmc.GetSystem(ctx, j.SystemID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: get system: %w", ErrHardware, err)
	}
	vms, err := bmc.ListVirtualMedia(ctx, sys.ID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: list virtual media: %w", ErrHardware, err)
	}
	var stillInserted []string
	for _, vm := range vms {
		if vm.Inserted {
			stillInserted = append(stillInserted, vm.URI)
		}
	}
	boot, err := bmc.GetBoot(ctx, sys.ID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: get boot: %w", ErrHardware, err)
	}
	bootClean := boot.OverrideEnabled == "" || strings.EqualFold(boot.OverrideEnabled, "Disabled") ||
		(strings.EqualFold(boot.OverrideEnabled, "Continuous") && strings.EqualFold(boot.OverrideTarget, "Hdd"))

	selEntries, _ := bmc.ListSEL(ctx, sys.ID, redfish.SELOptions{Since: j.CreatedAt, MaxEntries: 100})
	var critSEL []string
	for _, se := range selEntries {
		if strings.EqualFold(se.Severity, "Critical") {
			critSEL = append(critSEL, se.Message)
		}
	}

	passed := len(stillInserted) == 0 && bootClean && len(critSEL) == 0
	summary := "BMC hygiene verified: media ejected, boot override cleared, 0 critical SEL alerts"
	if !passed {
		summary = fmt.Sprintf("BMC hygiene failed: inserted=%v boot=%s/%s critical_sel=%d",
			stillInserted, boot.OverrideEnabled, boot.OverrideTarget, len(critSEL))
	}

	return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBBMCHygiene, passed, summary, map[string]any{
		"inserted_media":      stillInserted,
		"boot_override":       boot.OverrideEnabled,
		"boot_target":         boot.OverrideTarget,
		"critical_sel_alerts": critSEL,
	}, true)
}

func (k *Kernel) VerifyRedfish(ctx context.Context, jobID, path string, expectations map[string]string) (_ VerificationAssertion, retErr error) {
	sp := k.startSpan(jobID, "verify.redfish", "CLIENT", map[string]string{"redfish.path": path})
	defer func() { sp.End(retErr) }()
	if len(expectations) == 0 {
		return VerificationAssertion{}, fmt.Errorf("%w: at least one expectation (key=value) is required", ErrValidation)
	}
	resp, _, err := k.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: http.MethodGet,
		Path:   path,
	})
	if err != nil {
		return VerificationAssertion{}, err
	}
	j, _ := k.getActiveOrPausedJob(ctx, jobID)
	doc, ok := resp.BodyJSON.(map[string]any)
	if !ok {
		return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBRedfish, false,
			fmt.Sprintf("GET %s returned non-object HTTP %d", path, resp.StatusCode), nil, false)
	}

	mismatches := map[string]string{}
	actuals := map[string]string{}
	for dotPath, want := range expectations {
		got, found := lookupDotPath(doc, dotPath)
		actuals[dotPath] = got
		if !found || got != want {
			mismatches[dotPath] = fmt.Sprintf("got %q, want %q", got, want)
		}
	}
	passed := resp.StatusCode >= 200 && resp.StatusCode < 300 && len(mismatches) == 0
	summary := fmt.Sprintf("Redfish %s matched %d assertion(s)", path, len(expectations))
	if !passed {
		summary = fmt.Sprintf("Redfish %s failed assertions: %v", path, mismatches)
	}
	return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBRedfish, passed, summary, map[string]any{
		"path":       path,
		"actuals":    actuals,
		"mismatches": mismatches,
	}, false)
}

func (k *Kernel) VerifyBootEvidence(ctx context.Context, jobID, scheme, solPattern string, params map[string]any) (_ VerificationAssertion, retErr error) {
	sp := k.startSpan(jobID, "verify.boot-evidence", "CLIENT", map[string]string{"shoal.scheme": scheme})
	defer func() { sp.End(retErr) }()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return VerificationAssertion{}, err
	}
	if scheme == "" {
		scheme = SchemeOOBSOL
	}
	k.mu.Lock()
	customVerifier := k.verifiers[scheme]
	k.mu.Unlock()
	if customVerifier != nil {
		a, err := customVerifier.Verify(ctx, &j, params)
		if err != nil {
			return VerificationAssertion{}, err
		}
		return k.recordAssertion(ctx, jobID, j.DeviceID, a.Scheme, a.Passed, a.Summary, a.Details, false)
	}
	if scheme != SchemeOOBSOL {
		return VerificationAssertion{}, fmt.Errorf("%w: verifier scheme %q is not active in v1 OOB mode (reserved extension seam)", ErrValidation, scheme)
	}
	if strings.TrimSpace(solPattern) == "" {
		solPattern = `DONE|FIRSTBOOT_OK|login:`
	}
	re, err := regexp.Compile(solPattern)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: invalid sol_pattern regex: %w", ErrValidation, err)
	}

	sinceRes, err := k.events.Since(ctx, eventlog.SinceFilter{
		JobID:    jobID,
		AfterSeq: j.StartSeq,
		Limit:    eventlog.MaxQueryLimit,
	})
	if err != nil {
		return VerificationAssertion{}, err
	}
	matchedLine := ""
	var matchedSeq uint64
	for _, ev := range sinceRes.Events {
		if strings.HasPrefix(ev.Type, "sol.") || strings.HasPrefix(ev.Type, "console.") || strings.HasPrefix(ev.Type, "guest.") {
			raw, _ := json.Marshal(ev.Data)
			hay := ev.Summary + " " + string(raw)
			if re.MatchString(hay) {
				matchedLine = ev.Summary
				matchedSeq = ev.Seq
				break
			}
		}
	}
	passed := matchedSeq > 0
	summary := fmt.Sprintf("OOB SOL boot evidence matched %q at event seq %d", solPattern, matchedSeq)
	if !passed {
		summary = fmt.Sprintf("no SOL/console event matched boot pattern %q yet", solPattern)
	}
	return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBSOL, passed, summary, map[string]any{
		"pattern":      solPattern,
		"matched_line": matchedLine,
		"matched_seq":  matchedSeq,
	}, false)
}

func (k *Kernel) recordAssertion(ctx context.Context, jobID, devID, scheme string, passed bool, summary string, details map[string]any, isHygiene bool) (VerificationAssertion, error) {
	sev := eventlog.SeverityInfo
	if !passed {
		sev = eventlog.SeverityWarn
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "verify",
		Type:     "verify.assertion_recorded",
		Severity: sev,
		Summary:  summary,
		Data:     map[string]any{"scheme": scheme, "passed": passed, "details": details},
	})
	a := VerificationAssertion{
		ID:        "ver_" + randToken(6),
		Scheme:    scheme,
		Passed:    passed,
		Summary:   summary,
		Details:   details,
		EventSeq:  ev.Seq,
		CheckedAt: ev.TS,
	}
	k.mu.Lock()
	if j, ok := k.jobs[jobID]; ok {
		j.Assertions = append(j.Assertions, a)
		if isHygiene && passed {
			j.HygieneVerifiedSeq = ev.Seq
		}
		j.LatestSeq = ev.Seq
		j.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(j)
	}
	k.mu.Unlock()
	return a, nil
}

func (k *Kernel) VerifyInband(ctx context.Context, jobID string, checks []agent.InbandCheckSpec, serialTarget string) (_ VerificationAssertion, retErr error) {
	if len(checks) == 0 {
		return VerificationAssertion{}, fmt.Errorf("%w: at least one inband check is required", ErrValidation)
	}
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return VerificationAssertion{}, err
	}
	sp := k.startSpan(jobID, "verify.inband", "CLIENT", map[string]string{"shoal.check_count": fmt.Sprintf("%d", len(checks))})
	defer func() { sp.End(retErr) }()

	resp, _, err := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method: "inband_check",
		Checks: checks,
	}, false, serialTarget)
	if err != nil {
		return VerificationAssertion{}, err
	}

	var failed []string
	for _, cr := range resp.CheckResults {
		if !cr.Passed {
			failed = append(failed, fmt.Sprintf("%s(%s): %s", cr.Kind, cr.Target, cr.Detail))
		}
	}
	passed := resp.OK && len(failed) == 0
	summary := fmt.Sprintf("in-band guest verified %d check(s)", len(resp.CheckResults))
	if !passed {
		summary = fmt.Sprintf("in-band guest verification failed: %s", strings.Join(failed, "; "))
	}

	return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBInbandGuest, passed, summary, map[string]any{
		"checks": resp.CheckResults,
	}, false)
}
