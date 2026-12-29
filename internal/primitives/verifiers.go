// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/agent"
)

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
