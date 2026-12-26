// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent/tpm"
)

type externalRequest struct {
	Evidence tpm.AttestEvidence `json:"evidence"`
	Policy   Policy             `json:"policy"`
}

func (v *Verifier) runExternal(ctx context.Context, ev tpm.AttestEvidence, pol Policy) ExternalVerdict {
	payload, err := json.Marshal(externalRequest{Evidence: ev, Policy: pol})
	if err != nil {
		return ExternalVerdict{Verifier: "external", Passed: false, Detail: err.Error()}
	}
	if strings.TrimSpace(v.opts.ExternalURL) != "" {
		c := &http.Client{Timeout: 15 * time.Second}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(v.opts.ExternalURL), bytes.NewReader(payload))
		if err != nil {
			return ExternalVerdict{Verifier: "http", Passed: false, Detail: err.Error()}
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			return ExternalVerdict{Verifier: "http", Passed: false, Detail: err.Error()}
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return ExternalVerdict{Verifier: "http", Passed: false, Detail: strings.TrimSpace(string(body))}
		}
		var out ExternalVerdict
		if err := json.Unmarshal(body, &out); err != nil {
			return ExternalVerdict{Verifier: "http", Passed: false, Detail: "invalid JSON response: " + err.Error()}
		}
		if out.Verifier == "" {
			out.Verifier = v.opts.ExternalURL
		}
		return out
	}

	parts := strings.Fields(v.opts.ExternalCmd)
	if len(parts) == 0 {
		return ExternalVerdict{Verifier: "cmd", Passed: false, Detail: "empty external command"}
	}
	cmd := exec.CommandContext(ctx, parts[0], parts[1:]...)
	cmd.Stdin = bytes.NewReader(payload)
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		return ExternalVerdict{Verifier: parts[0], Passed: false, Detail: strings.TrimSpace(string(outBytes))}
	}
	var out ExternalVerdict
	if err := json.Unmarshal(outBytes, &out); err != nil {
		return ExternalVerdict{Verifier: parts[0], Passed: true, Detail: strings.TrimSpace(string(outBytes))}
	}
	if out.Verifier == "" {
		out.Verifier = parts[0]
	}
	return out
}
