// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/redfish"
)

// VerifyInband evaluates deterministic read-only checks inside shoal-guestd over SOL
// (e.g. GPT/MBR partition table signature, JSON config syntax, SHA-256, partition labels)
// and records a SchemeOOBInbandGuest VerificationAssertion on the Job.
func (k *Kernel) VerifyInband(ctx context.Context, jobID string, checks []agent.InbandCheckSpec, serialTarget string) (VerificationAssertion, error) {
	if len(checks) == 0 {
		return VerificationAssertion{}, fmt.Errorf("%w: at least one inband check is required", ErrValidation)
	}
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return VerificationAssertion{}, err
	}

	// Note: inband_check is strictly read-only, so permit it even on non-destructive jobs
	// as long as shoal-guestd is running.
	sess, err := k.ensureSOLSession(ctx, j, serialTarget)
	if err != nil {
		return VerificationAssertion{}, err
	}
	resp, err := k.sendGuestRPCOnSession(ctx, sess, agent.GuestRPCRequest{
		Method: "inband_check",
		Checks: checks,
	})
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

// kvmOCRVerifier implements VerifierProvider for SchemeOOBKVM ("oob.kvm"), capturing a
// live BMC virtual KVM screenshot, running Core vision OCR, and matching kvm_ocr_pattern.
type kvmOCRVerifier struct {
	k *Kernel
}

func (v *kvmOCRVerifier) Scheme() string { return SchemeOOBKVM }

func (v *kvmOCRVerifier) Verify(ctx context.Context, job *AgentJob, params map[string]any) (VerificationAssertion, error) {
	pattern, _ := params["kvm_ocr_pattern"].(string)
	if strings.TrimSpace(pattern) == "" {
		pattern = `.*`
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: invalid kvm_ocr_pattern %q: %v", ErrValidation, pattern, err)
	}

	shotRes, err := v.k.ConsoleScreenshot(ctx, job.ID, redfish.ScreenshotCurrent, true)
	if err != nil {
		return VerificationAssertion{}, err
	}
	hay := ""
	if shotRes.OCR != nil {
		hay = strings.TrimSpace(shotRes.OCR.RawText + "\n" + shotRes.OCR.Summary)
	}
	matched := re.MatchString(hay)
	summary := fmt.Sprintf("OOB KVM screenshot OCR matched %q", pattern)
	if !matched {
		summary = fmt.Sprintf("OOB KVM screenshot OCR did not match %q (text=%q)", pattern, hay)
	}
	return VerificationAssertion{
		Scheme:  SchemeOOBKVM,
		Passed:  matched,
		Summary: summary,
		Details: map[string]any{
			"blob_id":         shotRes.Blob.ID,
			"kvm_ocr_pattern": pattern,
			"ocr":             shotRes.OCR,
		},
	}, nil
}
