// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
)

type Runner struct {
	Store   *Store
	Kernel  *primitives.Kernel
	Secrets secrets.Backend
}

func (r *Runner) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	if r.Store == nil || r.Kernel == nil {
		return RunResult{}, fmt.Errorf("%w: script runner requires store and kernel", ErrValidation)
	}
	pkg, err := r.Store.Get(req.ScriptID)
	if err != nil {
		return RunResult{}, err
	}
	if errs := Validate(pkg); len(errs) > 0 {
		return RunResult{}, fmt.Errorf("%w: %s", ErrValidation, strings.Join(errs, "; "))
	}

	params, err := resolveParams(pkg.Script.Params, req.Params)
	if err != nil {
		return RunResult{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}

	if req.DryRun {
		observability.ObserveScriptRun(pkg.Script.ID, "dry_run", 0)
		return RunResult{
			ScriptID: pkg.Script.ID,
			Version:  pkg.Script.Version,
			Status:   "dry_run",
			StepsRun: 0,
		}, nil
	}

	startRes, err := r.Kernel.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                req.DeviceID,
		BMCEndpoint:             req.BMCEndpoint,
		SystemID:                req.SystemID,
		SerialTarget:            req.SerialTarget,
		Intent:                  fmt.Sprintf("script:%s@%s (%s)", pkg.Script.ID, pkg.Script.Version, pkg.Script.Title),
		AllowDisruptive:         pkg.Script.Capabilities.AllowDisruptive,
		AllowDestructive:        pkg.Script.Capabilities.AllowDestructive,
		AllowCredentialMutation: pkg.Script.Capabilities.AllowCredentialMutation,
		AllowSanitize:           pkg.Script.Capabilities.AllowSanitize,
		RequireAttestation:      pkg.Script.Capabilities.RequireAttestation,
		MaintenanceOverride:     req.MaintenanceOverride,
		IdempotencyKey:          req.IdempotencyKey,
	})
	if err != nil {
		return RunResult{}, err
	}
	jobID := startRes.Job.ID
	if startRes.Reused {
		status := "reused"
		if req.Async && (startRes.Job.State == primitives.JobStateActive || startRes.Job.State == primitives.JobStateAwaitingApproval) {
			status = "accepted"
		}
		return RunResult{
			JobID:    jobID,
			ScriptID: pkg.Script.ID,
			Version:  pkg.Script.Version,
			Status:   status,
		}, nil
	}
	if req.Async {
		bgCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		r.Kernel.BeginBackgroundJob(jobID, cancel)
		asyncReq := req
		asyncReq.Async = false
		go func() {
			defer func() {
				cancel()
				r.Kernel.EndBackgroundJob(jobID)
			}()
			if _, err := r.executeStarted(bgCtx, asyncReq, pkg, params, jobID); err != nil {
				observability.IncPersistenceError("script_async")
				slog.Warn("async script execution failed", "script_id", pkg.Script.ID, "job_id", jobID, "err", err)
			}
		}()
		return RunResult{
			JobID:    jobID,
			ScriptID: pkg.Script.ID,
			Version:  pkg.Script.Version,
			Status:   "accepted",
		}, nil
	}
	return r.executeStarted(ctx, req, pkg, params, jobID)
}

func (r *Runner) executeStarted(ctx context.Context, req RunRequest, pkg Package, params map[string]string, jobID string) (res RunResult, retErr error) {
	started := time.Now()
	defer func() {
		outcome := res.Status
		if outcome == "" {
			outcome = "failed"
		}
		observability.ObserveScriptRun(pkg.Script.ID, outcome, time.Since(started))
	}()
	planTasks := make([]primitives.PlanTask, 0, len(pkg.Script.Steps))
	for _, st := range pkg.Script.Steps {
		planTasks = append(planTasks, primitives.PlanTask{
			ID:     st.ID,
			Title:  st.Title,
			Status: "pending",
		})
	}
	if _, err := r.Kernel.SetPlan(ctx, jobID, planTasks, fmt.Sprintf("script %s@%s", pkg.Script.ID, pkg.Script.Version)); err != nil {
		observability.IncPersistenceError("script_state")
		slog.Warn("script SetPlan failed", "job_id", jobID, "err", err)
	}

	onError := strings.TrimSpace(req.OnError)
	if onError == "" {
		onError = strings.TrimSpace(pkg.Script.OnError)
	}
	if onError == "" {
		onError = "cleanup_and_fail"
	}

	vars := make(map[string]string)
	stepsRun := 0

	for _, st := range pkg.Script.Steps {
		if st.When != "" {
			condVal, cErr := r.interpolate(ctx, st.When, params, vars)
			if cErr != nil {
				return RunResult{JobID: jobID, ScriptID: pkg.Script.ID, Version: pkg.Script.Version, Status: "failed", FailedStep: st.ID, Error: cErr.Error(), StepsRun: stepsRun}, cErr
			}
			if !evalWhen(condVal) {
				if _, err := r.Kernel.CheckpointTask(ctx, jobID, st.ID, "skipped", "when="+condVal); err != nil {
					observability.IncPersistenceError("script_state")
					slog.Warn("script checkpoint skipped failed", "job_id", jobID, "step_id", st.ID, "err", err)
				}
				continue
			}
		}
		if st.RequireAttestation {
			j, jErr := r.Kernel.GetJob(jobID)
			if jErr != nil || !j.Attested {
				stepErr := fmt.Errorf("%w: step %q requires passing attestation", primitives.ErrPolicyBlocked, st.ID)
				if _, err := r.Kernel.CheckpointTask(ctx, jobID, st.ID, "failed", stepErr.Error()); err != nil {
					observability.IncPersistenceError("script_state")
					slog.Warn("script checkpoint failed error", "job_id", jobID, "step_id", st.ID, "err", err)
				}
				if _, err := r.Kernel.CancelJob(context.WithoutCancel(ctx), jobID, stepErr.Error()); err != nil {
					observability.IncPersistenceError("script_state")
					slog.Warn("script cancel job failed", "job_id", jobID, "err", err)
				}
				r.Kernel.MarkDeviceFailed(context.WithoutCancel(ctx), req.DeviceID)
				return RunResult{JobID: jobID, ScriptID: pkg.Script.ID, Version: pkg.Script.Version, Status: "failed", FailedStep: st.ID, Error: stepErr.Error(), StepsRun: stepsRun}, stepErr
			}
		}
		if _, err := r.Kernel.CheckpointTask(ctx, jobID, st.ID, "in_progress", ""); err != nil {
			observability.IncPersistenceError("script_state")
			slog.Warn("script checkpoint in_progress failed", "job_id", jobID, "step_id", st.ID, "err", err)
		}
		out, stepErr := r.execStep(ctx, jobID, req.SerialTarget, pkg, st, params, vars)
		if stepErr != nil {
			if _, err := r.Kernel.CheckpointTask(ctx, jobID, st.ID, "failed", stepErr.Error()); err != nil {
				observability.IncPersistenceError("script_state")
				slog.Warn("script checkpoint failed error", "job_id", jobID, "step_id", st.ID, "err", err)
			}
			if onError == "pause" {
				if _, err := r.Kernel.PauseForApproval(ctx, jobID,
					fmt.Sprintf("script %s step %q failed: %v", pkg.Script.ID, st.ID, stepErr),
					fmt.Sprintf("step=%s primitive=%s", st.ID, st.Primitive)); err != nil {
					observability.IncPersistenceError("script_state")
					slog.Warn("script pause for approval failed", "job_id", jobID, "err", err)
				}
				return RunResult{
					JobID:      jobID,
					ScriptID:   pkg.Script.ID,
					Version:    pkg.Script.Version,
					Status:     "paused",
					FailedStep: st.ID,
					Error:      stepErr.Error(),
					Vars:       copyStringMap(vars),
					StepsRun:   stepsRun,
				}, nil
			}
			if _, err := r.Kernel.CancelJob(context.WithoutCancel(ctx), jobID, fmt.Sprintf("script %s step %s failed: %v", pkg.Script.ID, st.ID, stepErr)); err != nil {
				observability.IncPersistenceError("script_state")
				slog.Warn("script cancel job failed", "job_id", jobID, "err", err)
			}
			r.Kernel.MarkDeviceFailed(context.WithoutCancel(ctx), req.DeviceID)
			return RunResult{
				JobID:      jobID,
				ScriptID:   pkg.Script.ID,
				Version:    pkg.Script.Version,
				Status:     "failed",
				FailedStep: st.ID,
				Error:      stepErr.Error(),
				Vars:       copyStringMap(vars),
				StepsRun:   stepsRun,
			}, stepErr
		}

		for varName, expr := range st.Register {
			if val, ok := extractDotPath(out, expr); ok {
				vars[varName] = val
			}
		}
		stepsRun++
		if _, err := r.Kernel.CheckpointTask(ctx, jobID, st.ID, "done", fmt.Sprintf("primitive=%s", st.Primitive)); err != nil {
			observability.IncPersistenceError("script_state")
			slog.Warn("script checkpoint done failed", "job_id", jobID, "step_id", st.ID, "err", err)
		}
	}

	if _, err := r.Kernel.CompleteJob(ctx, jobID, fmt.Sprintf("script %s@%s completed (%d steps)", pkg.Script.ID, pkg.Script.Version, stepsRun), false); err != nil {
		r.Kernel.MarkDeviceFailed(context.WithoutCancel(ctx), req.DeviceID)
		return RunResult{
			JobID:    jobID,
			ScriptID: pkg.Script.ID,
			Version:  pkg.Script.Version,
			Status:   "failed",
			Error:    err.Error(),
			Vars:     copyStringMap(vars),
			StepsRun: stepsRun,
		}, err
	}

	return RunResult{
		JobID:    jobID,
		ScriptID: pkg.Script.ID,
		Version:  pkg.Script.Version,
		Status:   "completed",
		Vars:     copyStringMap(vars),
		StepsRun: stepsRun,
	}, nil
}

func (r *Runner) execStep(ctx context.Context, jobID, serialTarget string, pkg Package, st Step, params, vars map[string]string) (map[string]any, error) {
	interp := func(s string) (string, error) {
		return r.interpolate(ctx, s, params, vars)
	}
	strField := func(k string) (string, error) {
		raw, _ := st.With[k].(string)
		return interp(raw)
	}
	boolField := func(k string, def bool) bool {
		if v, ok := st.With[k].(bool); ok {
			return v
		}
		return def
	}
	durField := func(k string, def time.Duration) time.Duration {
		if raw, ok := st.With[k].(string); ok && strings.TrimSpace(raw) != "" {
			if s, err := interp(raw); err == nil && strings.TrimSpace(s) != "" {
				if d, perr := time.ParseDuration(strings.TrimSpace(s)); perr == nil && d > 0 {
					return d
				}
			}
		}
		return def
	}

	switch st.Primitive {
	case "redfish.map":
		rm, err := r.Kernel.RedfishMap(ctx, jobID)
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"map": rm}), nil

	case "redfish.request":
		method, err := strField("method")
		if err != nil {
			return nil, err
		}
		p, err := strField("path")
		if err != nil {
			return nil, err
		}
		var bodyBytes []byte
		if b, ok := st.With["body"]; ok && b != nil {
			if bs, ok := b.(string); ok {
				s, err := interp(bs)
				if err != nil {
					return nil, err
				}
				bodyBytes = []byte(s)
			} else {
				raw, _ := json.Marshal(b)
				s, err := interp(string(raw))
				if err != nil {
					return nil, err
				}
				bodyBytes = []byte(s)
			}
		}
		resp, _, err := r.Kernel.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
			Method: method,
			Path:   p,
			Body:   bodyBytes,
		})
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"response": resp}), nil

	case "redfish.power":
		resetType, err := strField("reset_type")
		if err != nil {
			return nil, err
		}
		if resetType == "" {
			resetType = "ForceRestart"
		}
		j, err := r.Kernel.GetJob(jobID)
		if err != nil {
			return nil, err
		}
		sysID := j.SystemID
		if sysID == "" {
			rm, merr := r.Kernel.RedfishMap(ctx, jobID)
			if merr == nil && len(rm.Systems) > 0 {
				sysID = rm.Systems[0].ID
			}
		}
		if sysID == "" {
			return nil, fmt.Errorf("redfish.power: unable to determine target SystemID")
		}
		body, _ := json.Marshal(map[string]string{"ResetType": resetType})
		resp, _, err := r.Kernel.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
			Method: "POST",
			Path:   fmt.Sprintf("/redfish/v1/Systems/%s/Actions/ComputerSystem.Reset", sysID),
			Body:   body,
		})
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"response": resp}), nil

	case "redfish.secure-boot":
		action, _ := strField("action")
		rkType, _ := strField("reset_keys_type")
		db, _ := strField("database")
		certPEM, _ := strField("cert_pem")
		certID, _ := strField("cert_id")
		res, err := r.Kernel.RedfishSecureBoot(ctx, jobID, primitives.RedfishSecureBootRequest{
			Action:        action,
			ResetKeysType: rkType,
			Database:      db,
			CertPEM:       certPEM,
			CertID:        certID,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "attest.tpm":
		polID, _ := strField("policy_id")
		tbID, _ := strField("trust_bundle_id")
		bank, _ := strField("pcr_bank")
		rec, seq, err := r.Kernel.AttestTPM(ctx, jobID, primitives.AttestTPMRequest{
			PolicyID:      polID,
			TrustBundleID: tbID,
			PCRBank:       bank,
			SerialTarget:  serialTarget,
		})
		if err != nil {
			return nil, err
		}
		if !rec.Passed {
			return toMap(map[string]any{"receipt": rec, "latest_seq": seq}), fmt.Errorf("attest.tpm failed (receipt=%s): %s", rec.ReceiptID, failedAttestChecks(rec.Checks))
		}
		return toMap(map[string]any{"receipt": rec, "latest_seq": seq}), nil

	case "guest.sanitize":
		level, _ := strField("level")
		method, _ := strField("method")
		psidBlob, _ := strField("psid_secret_blob")
		incPlat := boolField("include_platform", true)
		if raw, ok := st.With["include_platform"].(string); ok {
			if v, e := interp(raw); e == nil {
				incPlat = evalWhen(v)
			}
		}
		sampleCount := 0
		switch v := st.With["sample_count"].(type) {
		case float64:
			sampleCount = int(v)
		case int:
			sampleCount = v
		case string:
			if s, e := interp(v); e == nil {
				if n, pe := strconv.Atoi(strings.TrimSpace(s)); pe == nil {
					sampleCount = n
				}
			}
		}
		var targets []string
		if rawT, ok := st.With["targets"].([]any); ok {
			for _, it := range rawT {
				if s, ok := it.(string); ok {
					if v, e := interp(s); e == nil && v != "" {
						targets = append(targets, v)
					}
				}
			}
		}
		res, err := r.Kernel.GuestSanitize(ctx, jobID, primitives.GuestSanitizeRequest{
			Targets:         targets,
			Level:           level,
			Method:          method,
			PSIDSecretBlob:  psidBlob,
			IncludePlatform: incPlat,
			SampleCount:     sampleCount,
			SerialTarget:    serialTarget,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "redfish.sanitize":
		level, _ := strField("level")
		incPlat := boolField("include_platform", false)
		res, err := r.Kernel.RedfishSanitize(ctx, jobID, primitives.RedfishSanitizeRequest{
			Level:           level,
			IncludePlatform: incPlat,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "cc.configure":
		tech, _ := strField("technology")
		reboot := boolField("reboot", false)
		attrs, _ := st.With["attributes"].(map[string]any)
		res, err := r.Kernel.CCConfigure(ctx, jobID, primitives.CCConfigureRequest{
			Technology: tech,
			Attributes: attrs,
			Reboot:     reboot,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "cc.probe":
		rep, seq, err := r.Kernel.CCProbe(ctx, jobID, serialTarget)
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"report": rep, "latest_seq": seq}), nil

	case "cc.attest":
		tbID, _ := strField("trust_bundle_id")
		rec, seq, err := r.Kernel.CCAttest(ctx, jobID, primitives.CCAttestRequest{
			TrustBundleID: tbID,
			SerialTarget:  serialTarget,
		})
		if err != nil {
			return nil, err
		}
		if !rec.Passed {
			return toMap(map[string]any{"receipt": rec, "latest_seq": seq}), fmt.Errorf("cc.attest failed (receipt=%s): %s", rec.ReceiptID, failedAttestChecks(rec.Checks))
		}
		return toMap(map[string]any{"receipt": rec, "latest_seq": seq}), nil

	case "verify.confidential-compute":
		polID, _ := strField("policy_id")
		tbID, _ := strField("trust_bundle_id")
		reqSB := boolField("require_secure_boot", false)
		res, err := r.Kernel.VerifyConfidentialCompute(ctx, jobID, primitives.VerifyConfidentialComputeRequest{
			PolicyID:          polID,
			TrustBundleID:     tbID,
			RequireSecureBoot: reqSB,
		})
		if err != nil {
			return nil, err
		}
		if !res.Assertion.Passed {
			return toMap(res), fmt.Errorf("verify.confidential-compute failed: %s", res.Assertion.Summary)
		}
		return toMap(res), nil

	case "redfish.wait-task":
		uri, err := strField("task_uri")
		if err != nil {
			return nil, err
		}
		res, err := r.Kernel.RedfishWaitTask(ctx, jobID, uri, boolField("bmc_reboot_expected", false), durField("poll_interval", 2*time.Second))
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"task": res}), nil

	case "redfish.push-firmware":
		blobID, err := strField("blob_id")
		if err != nil {
			return nil, err
		}
		pushURI, _ := strField("push_uri")
		applyTime, _ := strField("apply_time")
		var targets []string
		if rawTargets, ok := st.With["targets"].([]any); ok {
			for _, rt := range rawTargets {
				if s, ok := rt.(string); ok && strings.TrimSpace(s) != "" {
					targets = append(targets, strings.TrimSpace(s))
				}
			}
		}
		res, err := r.Kernel.RedfishPushFirmware(ctx, jobID, primitives.RedfishPushFirmwareRequest{
			BlobID:    blobID,
			PushURI:   pushURI,
			Targets:   targets,
			ApplyTime: applyTime,
			ForceRaw:  boolField("force_raw", false),
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "redfish.rotate-password":
		acctURI, _ := strField("account_uri")
		user, _ := strField("username")
		fromBlob, _ := strField("from_secret_blob")
		length := 0
		switch v := st.With["length"].(type) {
		case float64:
			length = int(v)
		case int:
			length = v
		}
		newRef, _ := strField("new_credential_ref")
		res, err := r.Kernel.RedfishRotatePassword(ctx, jobID, primitives.RedfishRotatePasswordRequest{
			AccountURI:       acctURI,
			Username:         user,
			Generate:         boolField("generate", false),
			Length:           length,
			FromSecretBlob:   fromBlob,
			NewCredentialRef: newRef,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "redfish.cert.inspect":
		res, err := r.Kernel.RedfishCertInspect(ctx, jobID)
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "redfish.cert.csr":
		cn, _ := strField("common_name")
		altNames, _ := r.resolveStringSlice(ctx, st.With["alternative_names"], params, vars)
		org, _ := strField("organization")
		country, _ := strField("country")
		colURI, _ := strField("collection_uri")
		signProfile, _ := strField("sign_profile")
		res, err := r.Kernel.RedfishCertCSR(ctx, jobID, primitives.RedfishCertCSRRequest{
			CommonName:       cn,
			AlternativeNames: altNames,
			Organization:     org,
			Country:          country,
			CollectionURI:    colURI,
			AutoSign:         boolField("auto_sign", false),
			SignProfile:      signProfile,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "redfish.cert.install":
		certPEM, _ := strField("cert_pem")
		certBlobID, _ := strField("cert_blob_id")
		chainPEM, _ := strField("chain_pem")
		privBlob, _ := strField("private_key_secret_blob")
		certURI, _ := strField("certificate_uri")
		colURI, _ := strField("collection_uri")
		certType, _ := strField("certificate_type")
		waitReady, _ := strField("wait_ready_timeout")
		res, err := r.Kernel.RedfishCertInstall(ctx, jobID, primitives.RedfishCertInstallRequest{
			CertPEM:              certPEM,
			CertBlobID:           certBlobID,
			ChainPEM:             chainPEM,
			PrivateKeySecretBlob: privBlob,
			CertificateURI:       certURI,
			CollectionURI:        colURI,
			CertificateType:      certType,
			WaitReadyTimeout:     waitReady,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "blob.put":
		fn, err := strField("filename")
		if err != nil {
			return nil, err
		}
		content, err := r.resolveTextOrFile(ctx, pkg, st.With, params, vars)
		if err != nil {
			return nil, err
		}
		m, err := r.Kernel.BlobPut(ctx, jobID, fn, []byte(content), boolField("secret", false))
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"blob": m}), nil

	case "blob.fetch":
		src, err := strField("source")
		if err != nil {
			return nil, err
		}
		sha, _ := strField("sha256")
		fn, _ := strField("filename")
		m, err := r.Kernel.BlobFetch(ctx, jobID, src, sha, fn)
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"blob": m}), nil

	case "blob.pull-oci":
		ref, err := strField("image_ref")
		if err != nil {
			return nil, err
		}
		m, err := r.Kernel.BlobPullOCI(ctx, jobID, ref)
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"blob": m}), nil

	case "blob.expose":
		blobID, err := strField("blob_id")
		if err != nil {
			return nil, err
		}
		fn, _ := strField("filename")
		u, exp, err := r.Kernel.BlobExpose(ctx, jobID, blobID, fn)
		if err != nil {
			return nil, err
		}
		return toMap(map[string]any{"url": u, "exposure": exp}), nil

	case "media.compose-iso":
		base, err := strField("base")
		if err != nil {
			return nil, err
		}
		vol, _ := strField("volume_label")
		overlays, err := r.resolveOverlays(ctx, pkg, st.With["overlays"], params, vars)
		if err != nil {
			return nil, err
		}
		res, err := r.Kernel.ComposeISO(ctx, primitives.ComposeISORequest{
			JobID:       jobID,
			Base:        base,
			VolumeLabel: vol,
			Overlays:    overlays,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "media.insert":
		u, err := strField("url")
		if err != nil {
			return nil, err
		}
		seq, err := r.Kernel.MediaInsert(ctx, jobID, u, boolField("boot_once", true))
		if err != nil {
			return nil, err
		}
		return map[string]any{"latest_seq": seq}, nil

	case "media.eject":
		seq, err := r.Kernel.MediaEject(ctx, jobID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"latest_seq": seq}, nil

	case "console.read":
		res, err := r.Kernel.ConsoleRead(ctx, jobID, 0, 100, serialTarget)
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "console.expect":
		pats, err := r.resolveStringSlice(ctx, st.With["patterns"], params, vars)
		if err != nil {
			return nil, err
		}
		errPats, err := r.resolveStringSlice(ctx, st.With["error_patterns"], params, vars)
		if err != nil {
			return nil, err
		}
		timeout := durField("timeout", 3*time.Minute)
		ectx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		res, err := r.Kernel.ConsoleExpect(ectx, jobID, pats, errPats, 0, serialTarget)
		if err != nil {
			return nil, err
		}
		if !res.Matched {
			if res.TimedOut {
				return toMap(res), fmt.Errorf("%w: console.expect did not match %v (error=%v timed_out=%v)", primitives.ErrTimeout, pats, res.ErrorMatched, res.TimedOut)
			}
			return toMap(res), fmt.Errorf("console.expect did not match %v (error=%v timed_out=%v)", pats, res.ErrorMatched, res.TimedOut)
		}
		return toMap(res), nil

	case "console.send":
		text, _ := strField("text")
		key, _ := strField("key")
		n, seq, err := r.Kernel.ConsoleSend(ctx, jobID, text, key, serialTarget)
		if err != nil {
			return nil, err
		}
		return map[string]any{"bytes": n, "latest_seq": seq}, nil

	case "console.screenshot":
		kind, _ := strField("kind")
		res, err := r.Kernel.ConsoleScreenshot(ctx, jobID, redfish.ScreenshotKind(kind), boolField("inline", false))
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "guest.boot-live":
		overlays, err := r.resolveOverlays(ctx, pkg, st.With["overlays"], params, vars)
		if err != nil {
			return nil, err
		}
		transport, _ := strField("transport")
		bootDelivery, _ := strField("boot_delivery")
		netCfg, nerr := r.parseGuestNetworkConfig(ctx, st.With["network"], params, vars)
		if nerr != nil {
			return nil, nerr
		}
		timeout := durField("timeout", 3*time.Minute)
		bctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		res, err := r.Kernel.GuestBootLive(bctx, primitives.GuestBootLiveRequest{
			JobID:        jobID,
			Overlays:     overlays,
			SerialTarget: serialTarget,
			Transport:    transport,
			BootDelivery: bootDelivery,
			Network:      netCfg,
		})
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "guest.exec":
		cmd, err := strField("command")
		if err != nil {
			return nil, err
		}
		args, err := r.resolveStringSlice(ctx, st.With["args"], params, vars)
		if err != nil {
			return nil, err
		}
		ctar, _ := strField("container_tar")
		resp, _, err := r.Kernel.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
			Method:       "exec",
			Command:      cmd,
			Args:         args,
			ContainerTar: ctar,
		}, boolField("firmware_flash", false), serialTarget)
		if err != nil {
			return nil, err
		}
		if !resp.OK || resp.ExitCode != 0 {
			return nil, fmt.Errorf("guest.exec %q failed (exit=%d): %s %s", cmd, resp.ExitCode, resp.Error, strings.TrimSpace(resp.Stderr))
		}
		rmap := toMap(resp)
		rmap["stdout_trimmed"] = strings.TrimSpace(resp.Stdout)
		return map[string]any{"response": rmap}, nil

	case "guest.stream-image":
		src, err := strField("source")
		if err != nil {
			return nil, err
		}
		tgt, err := strField("target")
		if err != nil {
			return nil, err
		}
		resp, _, err := r.Kernel.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
			Method: "stream_image",
			Source: src,
			Target: tgt,
		}, false, serialTarget)
		if err != nil {
			return nil, err
		}
		if !resp.OK {
			return nil, fmt.Errorf("guest.stream-image failed: %s", resp.Error)
		}
		return map[string]any{"response": toMap(resp)}, nil

	case "guest.put-file":
		dst, err := strField("path")
		if err != nil {
			return nil, err
		}
		content, err := r.resolveTextOrFile(ctx, pkg, st.With, params, vars)
		if err != nil {
			return nil, err
		}
		resp, _, err := r.Kernel.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
			Method:        "put_file",
			Path:          dst,
			ContentBase64: base64.StdEncoding.EncodeToString([]byte(content)),
		}, false, serialTarget)
		if err != nil {
			return nil, err
		}
		if !resp.OK {
			return nil, fmt.Errorf("guest.put-file %s failed: %s", dst, resp.Error)
		}
		return map[string]any{"response": toMap(resp)}, nil

	case "guest.get-file":
		src, err := strField("path")
		if err != nil {
			return nil, err
		}
		resp, _, err := r.Kernel.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
			Method: "get_file",
			Path:   src,
		}, false, serialTarget)
		if err != nil {
			return nil, err
		}
		if !resp.OK {
			return nil, fmt.Errorf("guest.get-file %s failed: %s", src, resp.Error)
		}
		return map[string]any{"response": toMap(resp)}, nil

	case "verify.bmc-hygiene":
		a, err := r.Kernel.VerifyBMCHygiene(ctx, jobID)
		if err != nil {
			return nil, err
		}
		if !a.Passed {
			return toMap(map[string]any{"assertion": a}), fmt.Errorf("verify.bmc-hygiene failed: %s", a.Summary)
		}
		return toMap(map[string]any{"assertion": a}), nil

	case "verify.redfish":
		p, err := strField("path")
		if err != nil {
			return nil, err
		}
		exp := make(map[string]string)
		if raw, ok := st.With["expect"].(map[string]any); ok {
			for k, v := range raw {
				s, err := interp(fmt.Sprint(v))
				if err != nil {
					return nil, err
				}
				exp[k] = s
			}
		}
		a, err := r.Kernel.VerifyRedfish(ctx, jobID, p, exp)
		if err != nil {
			return nil, err
		}
		if !a.Passed {
			return toMap(map[string]any{"assertion": a}), fmt.Errorf("verify.redfish failed: %s", a.Summary)
		}
		return toMap(map[string]any{"assertion": a}), nil

	case "verify.inband":
		rawChecks, _ := json.Marshal(st.With["checks"])
		s, err := interp(string(rawChecks))
		if err != nil {
			return nil, err
		}
		var checks []agent.InbandCheckSpec
		if err := json.Unmarshal([]byte(s), &checks); err != nil {
			return nil, fmt.Errorf("verify.inband checks: %w", err)
		}
		a, err := r.Kernel.VerifyInband(ctx, jobID, checks, serialTarget)
		if err != nil {
			return nil, err
		}
		if !a.Passed {
			return toMap(map[string]any{"assertion": a}), fmt.Errorf("verify.inband failed: %s", a.Summary)
		}
		return toMap(map[string]any{"assertion": a}), nil

	case "verify.boot-evidence":
		pat, err := strField("sol_pattern")
		if err != nil {
			return nil, err
		}
		scheme, _ := strField("scheme")
		a, err := r.Kernel.VerifyBootEvidence(ctx, jobID, scheme, pat, nil)
		if err != nil {
			return nil, err
		}
		if !a.Passed {
			return toMap(map[string]any{"assertion": a}), fmt.Errorf("verify.boot-evidence failed: %s", a.Summary)
		}
		return toMap(map[string]any{"assertion": a}), nil

	case "verify.all-oob":
		pat, _ := strField("sol_pattern")
		if pat != "" {
			a, err := r.Kernel.VerifyBootEvidence(ctx, jobID, primitives.SchemeOOBSOL, pat, nil)
			if err != nil {
				return nil, err
			}
			if !a.Passed {
				return nil, fmt.Errorf("verify.boot-evidence failed: %s", a.Summary)
			}
		}
		hyg, err := r.Kernel.VerifyBMCHygiene(ctx, jobID)
		if err != nil {
			return nil, err
		}
		if !hyg.Passed {
			return nil, fmt.Errorf("verify.bmc-hygiene failed: %s", hyg.Summary)
		}
		return toMap(map[string]any{"assertion": hyg}), nil

	default:
		return nil, fmt.Errorf("unsupported primitive %q", st.Primitive)
	}
}

func (r *Runner) parseGuestNetworkConfig(ctx context.Context, raw any, params, vars map[string]string) (*agent.GuestNetworkConfig, error) {
	rawNet, ok := raw.(map[string]any)
	if !ok {
		return nil, nil
	}
	nb, err := json.Marshal(rawNet)
	if err != nil {
		return nil, fmt.Errorf("guest.boot-live network marshal: %w", err)
	}
	interpNet, err := r.interpolate(ctx, string(nb), params, vars)
	if err != nil {
		return nil, err
	}
	var parsed agent.GuestNetworkConfig
	if err := json.Unmarshal([]byte(interpNet), &parsed); err != nil {
		return nil, fmt.Errorf("guest.boot-live network unmarshal: %w", err)
	}
	if parsed.Mode == "" && parsed.Interface == "" && parsed.Address == "" && parsed.Gateway == "" && parsed.VLAN == 0 {
		return nil, nil
	}
	return &parsed, nil
}

func (r *Runner) resolveOverlays(ctx context.Context, pkg Package, raw any, params, vars map[string]string) ([]primitives.OverlaySpec, error) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, nil
	}
	out := make([]primitives.OverlaySpec, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		isoPath, _ := m["iso_path"].(string)
		isoPath, err := r.interpolate(ctx, isoPath, params, vars)
		if err != nil {
			return nil, err
		}
		blobID, _ := m["blob_id"].(string)
		if blobID != "" {
			blobID, err = r.interpolate(ctx, blobID, params, vars)
			if err != nil {
				return nil, err
			}
			out = append(out, primitives.OverlaySpec{ISOPath: isoPath, BlobID: blobID})
			continue
		}
		text, err := r.resolveTextOrFile(ctx, pkg, m, params, vars)
		if err != nil {
			return nil, err
		}
		out = append(out, primitives.OverlaySpec{ISOPath: isoPath, InlineText: text})
	}
	return out, nil
}

func (r *Runner) resolveTextOrFile(ctx context.Context, pkg Package, m map[string]any, params, vars map[string]string) (string, error) {
	if rel, ok := m["file"].(string); ok && rel != "" {
		raw, exists := pkg.Files[rel]
		if !exists {
			return "", fmt.Errorf("companion file %q not found", rel)
		}
		return r.interpolate(ctx, raw, params, vars)
	}
	if inline, ok := m["inline_text"].(string); ok {
		return r.interpolate(ctx, inline, params, vars)
	}
	if content, ok := m["content"].(string); ok {
		return r.interpolate(ctx, content, params, vars)
	}
	return "", nil
}

func (r *Runner) resolveStringSlice(ctx context.Context, raw any, params, vars map[string]string) ([]string, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, err := r.interpolate(ctx, fmt.Sprint(it), params, vars)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func (r *Runner) interpolate(ctx context.Context, input string, params, vars map[string]string) (string, error) {
	var firstErr error
	out := templateRe.ReplaceAllStringFunc(input, func(tok string) string {
		if firstErr != nil {
			return tok
		}
		m := templateRe.FindStringSubmatch(tok)
		if len(m) != 3 {
			return tok
		}
		ns, name := m[1], m[2]
		switch ns {
		case "param":
			return params[name]
		case "var":
			val, ok := vars[name]
			if !ok {
				firstErr = fmt.Errorf("variable {{var.%s}} is undefined", name)
				return tok
			}
			return val
		case "secret":
			if r.Secrets == nil {
				firstErr = fmt.Errorf("secret backend unavailable for {{secret.%s}}", name)
				return tok
			}
			cred, err := r.Secrets.Get(ctx, name)
			if err != nil {
				firstErr = fmt.Errorf("resolve {{secret.%s}}: %w", name, err)
				return tok
			}
			return cred.Password
		default:
			return tok
		}
	})
	return out, firstErr
}

func resolveParams(specs map[string]ParamSpec, provided map[string]any) (map[string]string, error) {
	out := make(map[string]string, len(specs))
	for name, spec := range specs {
		val, ok := provided[name]
		if !ok || val == nil {
			switch {
			case spec.Default != nil:
				val = spec.Default
			case spec.Required:
				return nil, fmt.Errorf("missing required parameter %q", name)
			default:
				val = ""
			}
		}
		var str string
		switch spec.Type {
		case "integer":
			switch v := val.(type) {
			case float64:
				str = strconv.FormatInt(int64(v), 10)
			case int:
				str = strconv.Itoa(v)
			case string:
				if _, err := strconv.Atoi(strings.TrimSpace(v)); err != nil {
					return nil, fmt.Errorf("parameter %q must be an integer", name)
				}
				str = strings.TrimSpace(v)
			default:
				str = fmt.Sprint(v)
			}
		case "boolean":
			switch v := val.(type) {
			case bool:
				str = strconv.FormatBool(v)
			case string:
				b, err := strconv.ParseBool(strings.TrimSpace(v))
				if err != nil {
					return nil, fmt.Errorf("parameter %q must be a boolean", name)
				}
				str = strconv.FormatBool(b)
			default:
				str = fmt.Sprint(v)
			}
		default:
			str = fmt.Sprint(val)
		}
		if spec.Required && strings.TrimSpace(str) == "" {
			return nil, fmt.Errorf("required parameter %q cannot be empty", name)
		}
		if spec.Pattern != "" && str != "" {
			re, err := regexp.Compile(spec.Pattern)
			if err == nil && !re.MatchString(str) {
				return nil, fmt.Errorf("parameter %q value %q does not match pattern %q", name, str, spec.Pattern)
			}
		}
		out[name] = str
	}
	return out, nil
}

func toMap(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func extractDotPath(m map[string]any, expr string) (string, bool) {
	expr = strings.TrimSpace(expr)
	expr = strings.TrimPrefix(expr, "$.")
	if expr == "" || m == nil {
		return "", false
	}
	parts := strings.Split(expr, ".")
	var cur any = m
	for _, p := range parts {
		obj, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		cur, ok = obj[p]
		if !ok {
			return "", false
		}
	}
	if cur == nil {
		return "", false
	}
	return fmt.Sprint(cur), true
}

func failedAttestChecks(checks []attest.CheckDetail) string {
	var failed []string
	for _, c := range checks {
		if !c.Passed {
			failed = append(failed, fmt.Sprintf("%s: %s", c.Name, c.Detail))
		}
	}
	if len(failed) == 0 {
		return "policy check failed"
	}
	return strings.Join(failed, "; ")
}

func evalWhen(expr string) bool {
	s := strings.TrimSpace(expr)
	if s == "" {
		return true
	}
	if lhs, rhs, ok := strings.Cut(s, "=="); ok {
		return strings.EqualFold(strings.Trim(strings.TrimSpace(lhs), `"'`), strings.Trim(strings.TrimSpace(rhs), `"'`))
	}
	if lhs, rhs, ok := strings.Cut(s, "!="); ok {
		return !strings.EqualFold(strings.Trim(strings.TrimSpace(lhs), `"'`), strings.Trim(strings.TrimSpace(rhs), `"'`))
	}
	switch strings.ToLower(s) {
	case "false", "0", "no", "off", "null", "nil":
		return false
	default:
		return true
	}
}

func copyStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}
