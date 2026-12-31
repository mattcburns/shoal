// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

func (k *Kernel) jobCertificateConfig(j AgentJob) (profiles.CertificateConfig, profiles.TemplateVars) {
	vars := profiles.TemplateVars{
		Manager:   "/redfish/v1/Managers/1",
		ManagerID: "1",
	}
	if j.SystemID != "" {
		vars.System = "/redfish/v1/Systems/" + j.SystemID
		vars.SystemID = j.SystemID
	}
	var cfg profiles.CertificateConfig
	if k.vendorProfiles != nil && j.MatchedVendorProfile != nil && j.MatchedVendorProfile.ID != "" {
		if rec, err := k.vendorProfiles.Get(j.MatchedVendorProfile.ID); err == nil {
			cfg = rec.Profile.Certificate
		}
	}
	return cfg, vars
}

func (k *Kernel) RedfishCertInspect(ctx context.Context, jobID string) (_ RedfishCertInspectResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishCertInspectResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.cert.inspect", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("cert_inspect", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()

	cfg, vars := k.jobCertificateConfig(j)
	var out RedfishCertInspectResult
	out.DeviceID = j.DeviceID

	if strings.TrimSpace(j.BMCEndpoint) != "" {
		pqcMode, perr := tlsutil.ParsePQCMode(k.tlsPQCMode)
		if perr != nil {
			pqcMode = tlsutil.PQCMode("hybrid")
		}
		tlsCfg, terr := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface:            "bmc_cert_inspect",
			Mode:               pqcMode,
			CAFile:             k.caFile,
			IncludeSystemRoots: true,
		})
		if terr == nil {
			if tlsRes, lerr := redfish.InspectLiveTLS(ctx, j.BMCEndpoint, tlsCfg, 5*time.Second, time.Now()); lerr == nil {
				out.Subject = tlsRes.Subject
				out.SANs = tlsRes.SANs
				out.Issuer = tlsRes.Issuer
				out.SHA256Fingerprint = tlsRes.SHA256Fingerprint
				out.NotBefore = tlsRes.NotBefore
				out.NotAfter = tlsRes.NotAfter
				out.DaysRemaining = tlsRes.DaysRemaining
				out.ChainValid = tlsRes.ChainValid
				out.SelfSigned = tlsRes.SelfSigned
				out.PublicKeyAlgorithm = tlsRes.PublicKeyAlgorithm
				out.SignatureAlgorithm = tlsRes.SignatureAlgorithm
				out.TLSVersion = tlsRes.TLSVersion
				out.TLSCurveID = tlsRes.TLSCurveID
				out.CryptoWarnings = tlsRes.CryptoWarnings
			}
		}
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishCertInspectResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	if rc, ok := bmc.(redfish.RawClient); ok {
		colURI, certURI, count := redfish.DiscoverCertEndpoints(ctx, rc, cfg, vars)
		out.CollectionURI = colURI
		out.CertificateURI = certURI
		out.RedfishCertCount = count
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.cert_inspected",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("inspected BMC TLS cert (days_remaining=%d)", out.DaysRemaining),
		Data: map[string]any{
			"sha256_fingerprint": out.SHA256Fingerprint,
			"days_remaining":     out.DaysRemaining,
			"chain_valid":        out.ChainValid,
			"certificate_uri":    out.CertificateURI,
		},
	})
	out.LatestSeq = ev.Seq
	return out, nil
}

func (k *Kernel) RedfishCertCSR(ctx context.Context, jobID string, req RedfishCertCSRRequest) (_ RedfishCertCSRResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishCertCSRResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.cert.csr", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("cert_csr", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	if !j.AllowCredentialMutation {
		return RedfishCertCSRResult{}, fmt.Errorf("%w: certificate CSR generation requires allow_credential_mutation", ErrPolicyBlocked)
	}
	if strings.TrimSpace(req.CommonName) == "" {
		return RedfishCertCSRResult{}, fmt.Errorf("%w: common_name is required", ErrValidation)
	}
	if req.AutoSign && k.certSignerCmd == "" {
		return RedfishCertCSRResult{}, fmt.Errorf("%w: auto_sign requires SHOAL_CERT_SIGNER_CMD", ErrValidation)
	}

	cfg, vars := k.jobCertificateConfig(j)
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishCertCSRResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return RedfishCertCSRResult{}, fmt.Errorf("%w: BMC client lacks RawClient", ErrHardware)
	}
	csrRes, err := redfish.GenerateCSR(ctx, rc, cfg, vars, redfish.CertCSRRequest{
		CommonName:         req.CommonName,
		AlternativeNames:   req.AlternativeNames,
		Organization:       req.Organization,
		OrganizationalUnit: req.OrganizationalUnit,
		City:               req.City,
		State:              req.State,
		Country:            req.Country,
		KeyPairAlgorithm:   req.KeyPairAlgorithm,
		KeyBitLength:       req.KeyBitLength,
		CollectionURI:      req.CollectionURI,
	})
	if err != nil {
		return RedfishCertCSRResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}

	out := RedfishCertCSRResult{
		CSRPEM:                   csrRes.CSRPEM,
		CertificateCollectionURI: csrRes.CertificateCollectionURI,
		ActionURI:                csrRes.ActionURI,
		StatusCode:               csrRes.StatusCode,
	}
	if req.AutoSign {
		signed, serr := redfish.SignCSRWithExec(ctx, k.certSignerCmd, k.certSignerTimeout, redfish.CertSignRequest{
			DeviceID: j.DeviceID,
			BMCIP:    j.BMCEndpoint,
			Vendor:   vendor,
			CSRPEM:   csrRes.CSRPEM,
			SANs:     req.AlternativeNames,
			Profile:  req.SignProfile,
		})
		if serr != nil {
			return RedfishCertCSRResult{}, fmt.Errorf("%w: %w", ErrHardware, serr)
		}
		out.CertPEM = signed.CertPEM
		out.ChainPEM = signed.ChainPEM
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.cert_csr_generated",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("generated BMC TLS CSR for %s", req.CommonName),
		Data: map[string]any{
			"common_name":                req.CommonName,
			"certificate_collection_uri": out.CertificateCollectionURI,
			"auto_signed":                req.AutoSign,
		},
	})
	out.LatestSeq = ev.Seq
	return out, nil
}

func (k *Kernel) RedfishCertInstall(ctx context.Context, jobID string, req RedfishCertInstallRequest) (_ RedfishCertInstallResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishCertInstallResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.cert.install", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("cert_install", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	if !j.AllowCredentialMutation {
		return RedfishCertInstallResult{}, fmt.Errorf("%w: certificate install requires allow_credential_mutation", ErrPolicyBlocked)
	}
	if j.FlashLock {
		return RedfishCertInstallResult{}, fmt.Errorf("%w: flash_lock active; wait for firmware/certificate operation to complete", ErrPolicyBlocked)
	}

	certPEM := strings.TrimSpace(req.CertPEM)
	if certPEM == "" && strings.TrimSpace(req.CertBlobID) != "" {
		txt, rerr := k.readSecretBlobText(strings.TrimSpace(req.CertBlobID))
		if rerr != nil {
			return RedfishCertInstallResult{}, rerr
		}
		certPEM = strings.TrimSpace(txt)
	}
	if err := redfish.ValidateCertPEM(certPEM); err != nil {
		return RedfishCertInstallResult{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}

	privKeyPEM := ""
	if blobID := strings.TrimSpace(req.PrivateKeySecretBlob); blobID != "" {
		txt, rerr := k.readSecretBlobText(blobID)
		if rerr != nil {
			return RedfishCertInstallResult{}, rerr
		}
		privKeyPEM = strings.TrimSpace(txt)
	}

	cfg, vars := k.jobCertificateConfig(j)
	if cfg.RequiresBMCReset {
		k.mu.Lock()
		if live, ok := k.jobs[jobID]; ok {
			live.FlashLock = true
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()
		defer func() {
			k.mu.Lock()
			if live, ok := k.jobs[jobID]; ok {
				live.FlashLock = false
				_ = k.persistJobLocked(live)
			}
			k.mu.Unlock()
		}()
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishCertInstallResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return RedfishCertInstallResult{}, fmt.Errorf("%w: BMC client lacks RawClient", ErrHardware)
	}

	instRes, err := redfish.InstallCert(ctx, rc, cfg, vars, redfish.CertInstallRequest{
		CertPEM:         certPEM,
		ChainPEM:        req.ChainPEM,
		PrivateKeyPEM:   privKeyPEM,
		CertificateURI:  req.CertificateURI,
		CollectionURI:   req.CollectionURI,
		CertificateType: req.CertificateType,
	})
	if err != nil {
		return RedfishCertInstallResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}

	verifyTLS := req.VerifyTLS != nil && *req.VerifyTLS
	verifiedTLS := false
	if verifyTLS && strings.TrimSpace(j.BMCEndpoint) != "" {
		waitDur := 30 * time.Second
		if strings.TrimSpace(req.WaitReadyTimeout) != "" {
			if d, derr := time.ParseDuration(strings.TrimSpace(req.WaitReadyTimeout)); derr == nil && d > 0 {
				waitDur = d
			}
		}
		pqcMode, perr := tlsutil.ParsePQCMode(k.tlsPQCMode)
		if perr != nil {
			pqcMode = tlsutil.PQCMode("hybrid")
		}
		tlsCfg, terr := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface:            "bmc_cert_verify",
			Mode:               pqcMode,
			CAFile:             k.caFile,
			IncludeSystemRoots: true,
		})
		if terr == nil {
			deadline := time.Now().Add(waitDur)
			for {
				res, lerr := redfish.InspectLiveTLS(ctx, j.BMCEndpoint, tlsCfg, 5*time.Second, time.Now())
				if lerr == nil && res.SHA256Fingerprint == instRes.SHA256Fingerprint {
					verifiedTLS = true
					break
				}
				if time.Now().After(deadline) || ctx.Err() != nil {
					break
				}
				time.Sleep(time.Second)
			}
		}
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.cert_installed",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("installed BMC TLS cert via %s", instRes.Method),
		Data: map[string]any{
			"certificate_uri":    instRes.CertificateURI,
			"method":             instRes.Method,
			"sha256_fingerprint": instRes.SHA256Fingerprint,
			"verified_tls":       verifiedTLS,
		},
	})
	return RedfishCertInstallResult{
		CertificateURI:    instRes.CertificateURI,
		CollectionURI:     instRes.CollectionURI,
		ActionURI:         instRes.ActionURI,
		Method:            instRes.Method,
		SHA256Fingerprint: instRes.SHA256Fingerprint,
		VerifiedTLS:       verifiedTLS,
		StatusCode:        instRes.StatusCode,
		TaskURI:           instRes.TaskURI,
		LatestSeq:         ev.Seq,
	}, nil
}
