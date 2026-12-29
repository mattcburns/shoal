// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package cc

import (
	"context"
	"errors"
)

func CollectEvidence(_ context.Context, req AttestRequest) (AttestEvidence, error) {
	var out AttestEvidence
	loadStagedEvidence(candidateEvidenceDirs(req.EvidenceDir), req.Technology, &out)
	if out.HasAny() {
		return out, nil
	}
	return AttestEvidence{}, errors.New("in-band cc_attest hardware collection requires Linux; supply evidence_dir or offline evidence bundle")
}
