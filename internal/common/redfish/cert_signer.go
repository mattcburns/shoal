// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

const defaultCertSignerTimeout = 30 * time.Second

type CertSignRequest struct {
	DeviceID string   `json:"device_id,omitempty"`
	BMCIP    string   `json:"bmc_ip,omitempty"`
	Vendor   string   `json:"vendor,omitempty"`
	CSRPEM   string   `json:"csr_pem"`
	SANs     []string `json:"sans,omitempty"`
	Profile  string   `json:"profile,omitempty"`
}

type CertSignResponse struct {
	CertPEM  string `json:"cert_pem"`
	ChainPEM string `json:"chain_pem,omitempty"`
}

func SignCSRWithExec(ctx context.Context, rawCmd string, timeout time.Duration, req CertSignRequest) (CertSignResponse, error) {
	bin, args, err := secrets.ParseExecCommand(rawCmd)
	if err != nil {
		return CertSignResponse{}, fmt.Errorf("cert signer command: %w", err)
	}
	if strings.TrimSpace(req.CSRPEM) == "" {
		return CertSignResponse{}, fmt.Errorf("cert signer: csr_pem is required")
	}
	if timeout <= 0 {
		timeout = defaultCertSignerTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stdinBytes, err := json.Marshal(req)
	if err != nil {
		return CertSignResponse{}, fmt.Errorf("cert signer: marshal request: %w", err)
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(cctx, bin, args...)
	cmd.Stdin = bytes.NewReader(stdinBytes)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(redact.Text(stderr.String()))
		if len(msg) > 400 {
			msg = msg[:400] + "…"
		}
		if msg != "" {
			return CertSignResponse{}, fmt.Errorf("cert signer failed: %w: %s", err, msg)
		}
		return CertSignResponse{}, fmt.Errorf("cert signer failed: %w", err)
	}

	var resp CertSignResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return CertSignResponse{}, fmt.Errorf("cert signer: decode response: %w", err)
	}
	if err := ValidateCertPEM(resp.CertPEM); err != nil {
		return CertSignResponse{}, fmt.Errorf("cert signer: invalid cert_pem: %w", err)
	}
	return resp, nil
}

func ValidateCertPEM(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("empty certificate PEM")
	}
	block, _ := pem.Decode([]byte(trimmed))
	if block == nil || block.Type != "CERTIFICATE" {
		return fmt.Errorf("missing CERTIFICATE PEM block")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return fmt.Errorf("parse X.509 certificate: %w", err)
	}
	return nil
}
