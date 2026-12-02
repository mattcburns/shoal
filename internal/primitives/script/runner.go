// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
)

// Runner executes validated declarative Scripts directly against a Primitives Kernel.
type Runner struct {
	Store   *Store
	Kernel  *primitives.Kernel
	Secrets secrets.Backend
}

// Run resolves the script, validates parameters, acquires a Kernel lease, initializes
// the PlanLedger, executes each step in order with variable interpolation, and either
// completes with a VerificationReceipt or handles errors via cleanup_and_fail | pause.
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
		return RunResult{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}

	if req.DryRun {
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
		MaintenanceOverride:     req.MaintenanceOverride,
		IdempotencyKey:          req.IdempotencyKey,
	})
	if err != nil {
		return RunResult{}, err
	}
	jobID := startRes.Job.ID

	// Initialize PlanLedger 1:1 from script.steps[].
	planTasks := make([]primitives.PlanTask, 0, len(pkg.Script.Steps))
	for _, st := range pkg.Script.Steps {
		planTasks = append(planTasks, primitives.PlanTask{
			ID:     st.ID,
			Title:  st.Title,
			Status: "pending",
		})
	}
	_, _ = r.Kernel.SetPlan(ctx, jobID, planTasks, fmt.Sprintf("script %s@%s", pkg.Script.ID, pkg.Script.Version))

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
		_, _ = r.Kernel.CheckpointTask(ctx, jobID, st.ID, "in_progress", "")
		out, stepErr := r.execStep(ctx, jobID, req.SerialTarget, pkg, st, params, vars)
		if stepErr != nil {
			_, _ = r.Kernel.CheckpointTask(ctx, jobID, st.ID, "failed", stepErr.Error())
			if onError == "pause" {
				_, _ = r.Kernel.PauseForApproval(ctx, jobID,
					fmt.Sprintf("script %s step %q failed: %v", pkg.Script.ID, st.ID, stepErr),
					fmt.Sprintf("step=%s primitive=%s", st.ID, st.Primitive))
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
			_, _ = r.Kernel.CancelJob(context.Background(), jobID, fmt.Sprintf("script %s step %s failed: %v", pkg.Script.ID, st.ID, stepErr))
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

		// Extract registered variables from step output map.
		for varName, expr := range st.Register {
			if val, ok := extractDotPath(out, expr); ok {
				vars[varName] = val
			}
		}
		stepsRun++
		_, _ = r.Kernel.CheckpointTask(ctx, jobID, st.ID, "done", fmt.Sprintf("primitive=%s", st.Primitive))
	}

	if _, err := r.Kernel.CompleteJob(ctx, jobID, fmt.Sprintf("script %s@%s completed (%d steps)", pkg.Script.ID, pkg.Script.Version, stepsRun), false); err != nil {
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
			if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
				return d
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
		var targets []string
		if rawTargets, ok := st.With["targets"]; ok && rawTargets != nil {
			switch v := rawTargets.(type) {
			case []any:
				for _, elem := range v {
					s, err := interp(fmt.Sprint(elem))
					if err != nil {
						return nil, err
					}
					if st := strings.TrimSpace(s); st != "" {
						targets = append(targets, st)
					}
				}
			case []string:
				for _, elem := range v {
					s, err := interp(elem)
					if err != nil {
						return nil, err
					}
					if st := strings.TrimSpace(s); st != "" {
						targets = append(targets, st)
					}
				}
			case string:
				s, err := interp(v)
				if err != nil {
					return nil, err
				}
				for _, part := range strings.Split(s, ",") {
					if st := strings.TrimSpace(part); st != "" {
						targets = append(targets, st)
					}
				}
			}
		}
		res, err := r.Kernel.PushFirmware(ctx, jobID, blobID, targets)
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "redfish.rotate-password":
		fromSec, err := strField("from_secret")
		if err != nil {
			return nil, err
		}
		length := 0
		if rawLen, ok := st.With["length"]; ok && rawLen != nil {
			switch v := rawLen.(type) {
			case float64:
				length = int(v)
			case int:
				length = v
			case string:
				s, err := interp(v)
				if err != nil {
					return nil, err
				}
				if strings.TrimSpace(s) != "" {
					n, nerr := strconv.Atoi(strings.TrimSpace(s))
					if nerr != nil {
						return nil, fmt.Errorf("redfish.rotate-password: invalid length %q", s)
					}
					length = n
				}
			}
		}
		res, err := r.Kernel.RotatePassword(ctx, jobID, primitives.RotatePasswordOptions{
			Generate:   boolField("generate", false),
			FromSecret: fromSec,
			Length:     length,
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
		u, exp, err := r.Kernel.BlobExpose(jobID, blobID, fn)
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
		res, err := r.Kernel.ConsoleScreenshot(ctx, jobID, redfish.ScreenshotCurrent, boolField("run_ocr", false))
		if err != nil {
			return nil, err
		}
		return toMap(res), nil

	case "guest.boot-live":
		overlays, err := r.resolveOverlays(ctx, pkg, st.With["overlays"], params, vars)
		if err != nil {
			return nil, err
		}
		bootDelivery, _ := strField("boot_delivery")
		guestTransport, _ := strField("guest_transport")
		netCfg, err := r.resolveGuestNet(ctx, st.With["net"], params, vars)
		if err != nil {
			return nil, err
		}
		timeout := durField("timeout", 3*time.Minute)
		bctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		res, err := r.Kernel.GuestBootLive(bctx, primitives.GuestBootLiveRequest{
			JobID:          jobID,
			Overlays:       overlays,
			SerialTarget:   serialTarget,
			BootDelivery:   bootDelivery,
			GuestTransport: guestTransport,
			Net:            netCfg,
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

func (r *Runner) resolveGuestNet(ctx context.Context, raw any, params, vars map[string]string) (*agent.GuestNetConfig, error) {
	if raw == nil {
		return nil, nil
	}
	nm, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: guest.boot-live net must be an object", primitives.ErrValidation)
	}
	strVal := func(key string) (string, error) {
		v, ok := nm[key]
		if !ok || v == nil {
			return "", nil
		}
		return r.interpolate(ctx, fmt.Sprint(v), params, vars)
	}
	var nc agent.GuestNetConfig
	var err error
	if nc.Mode, err = strVal("mode"); err != nil {
		return nil, err
	}
	if nc.Address, err = strVal("address"); err != nil {
		return nil, err
	}
	if nc.Gateway, err = strVal("gateway"); err != nil {
		return nil, err
	}
	if nc.Interface, err = strVal("interface"); err != nil {
		return nil, err
	}
	if nc.MAC, err = strVal("mac"); err != nil {
		return nil, err
	}
	if rawDNS, ok := nm["dns"]; ok && rawDNS != nil {
		dns, derr := r.resolveStringSlice(ctx, rawDNS, params, vars)
		if derr != nil {
			return nil, derr
		}
		nc.DNS = dns
	}
	if rawVLAN, ok := nm["vlan"]; ok && rawVLAN != nil {
		switch v := rawVLAN.(type) {
		case float64:
			nc.VLAN = int(v)
		case int:
			nc.VLAN = v
		default:
			s, serr := r.interpolate(ctx, fmt.Sprint(v), params, vars)
			if serr != nil {
				return nil, serr
			}
			s = strings.TrimSpace(s)
			if s != "" {
				parsed, perr := strconv.Atoi(s)
				if perr != nil {
					return nil, fmt.Errorf("%w: invalid net.vlan %q: %v", primitives.ErrValidation, s, perr)
				}
				nc.VLAN = parsed
			}
		}
	}
	if verr := agent.ValidateGuestNetConfig(&nc); verr != nil {
		return nil, fmt.Errorf("%w: %v", primitives.ErrValidation, verr)
	}
	return &nc, nil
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
			if spec.Default != nil {
				val = spec.Default
			} else if spec.Required {
				return nil, fmt.Errorf("missing required parameter %q", name)
			} else {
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

func copyStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
