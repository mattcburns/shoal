// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/agent"
)

func (k *Kernel) VerifyInband(ctx context.Context, jobID string, checks []agent.InbandCheckSpec, serialTarget string) (VerificationAssertion, error) {
	if len(checks) == 0 {
		return VerificationAssertion{}, fmt.Errorf("%w: at least one inband check is required", ErrValidation)
	}
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return VerificationAssertion{}, err
	}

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
