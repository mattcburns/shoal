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

	"github.com/mattcburns/shoal/internal/common/secrets"
)

type externalRequest struct {
	Kind     string          `json:"kind"`
	NonceHex string          `json:"nonce_hex,omitempty"`
	Evidence any             `json:"evidence,omitempty"`
	Policy   Policy          `json:"policy"`
	CC       json.RawMessage `json:"cc,omitempty"`
}

func (v *Verifier) VerifyExternal(ctx context.Context, kind string, ev any, nonceHex string, pol Policy, cc json.RawMessage) ExternalVerdict {
	if v == nil || v.Mode() == "builtin" {
		return ExternalVerdict{Verifier: "builtin", Passed: true, Detail: "builtin verifier does not delegate"}
	}
	payload, err := json.Marshal(externalRequest{Kind: kind, NonceHex: nonceHex, Evidence: ev, Policy: pol, CC: cc})
	if err != nil {
		return ExternalVerdict{Verifier: "external", Passed: false, Detail: err.Error()}
	}
	if v.Mode() == "http" {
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

	bin, args, err := secrets.ParseExecCommand(v.opts.ExternalCmd)
	if err != nil {
		return ExternalVerdict{Verifier: "cmd", Passed: false, Detail: err.Error()}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail == "" {
			detail = err.Error()
		}
		return ExternalVerdict{Verifier: bin, Passed: false, Detail: detail}
	}
	var out ExternalVerdict
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return ExternalVerdict{Verifier: bin, Passed: false, Detail: "invalid JSON output: " + err.Error()}
	}
	if out.Verifier == "" {
		out.Verifier = bin
	}
	return out
}
