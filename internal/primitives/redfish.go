// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

type BIOSAttributeSurface struct {
	Present      bool `json:"present"`
	CurrentValue any  `json:"current_value,omitempty"`
	Writable     bool `json:"writable"`
}

type BIOSSurfaceStatus struct {
	Present             bool                            `json:"present"`
	URI                 string                          `json:"uri,omitempty"`
	SettingsURI         string                          `json:"settings_uri,omitempty"`
	Writable            bool                            `json:"writable"`
	LicenseBlocked      bool                            `json:"license_blocked,omitempty"`
	Notes               string                          `json:"notes,omitempty"`
	RequestedAttributes map[string]BIOSAttributeSurface `json:"requested_attributes,omitempty"`
}

type StorageControllerSurface struct {
	ID               string   `json:"id"`
	Name             string   `json:"name,omitempty"`
	VolumesURI       string   `json:"volumes_uri,omitempty"`
	CanCreateVolume  bool     `json:"can_create_volume"`
	CanDeleteVolume  bool     `json:"can_delete_volume"`
	SupportedActions []string `json:"supported_actions,omitempty"`
}

type StorageSurfaceStatus struct {
	Present     bool                       `json:"present"`
	Controllers []StorageControllerSurface `json:"controllers,omitempty"`
}

type BootSurfaceStatus struct {
	BIOSSetupSupported bool     `json:"bios_setup_supported"`
	AllowedTargets     []string `json:"allowed_targets,omitempty"`
}

type ConsoleSurfaceStatus struct {
	VendorProfileID     string                      `json:"vendor_profile_id"`
	SOLOrder            []string                    `json:"sol_order,omitempty"`
	ScreenshotSupported bool                        `json:"screenshot_supported"`
	FirmwareMenu        profiles.FirmwareMenuConfig `json:"firmware_menu,omitzero"`
}

type RedfishCapabilitiesResult struct {
	SystemID  string               `json:"system_id"`
	BIOS      BIOSSurfaceStatus    `json:"bios"`
	Storage   StorageSurfaceStatus `json:"storage"`
	Boot      BootSurfaceStatus    `json:"boot"`
	Console   ConsoleSurfaceStatus `json:"console"`
	LatestSeq uint64               `json:"latest_seq"`
}

func (k *Kernel) effectiveMenuFallbackPolicy() string {
	switch k.menuFallbackPolicy {
	case "require_reason", "strict_redfish_first":
		return k.menuFallbackPolicy
	default:
		return "advisory"
	}
}

func (k *Kernel) matchedProfileForJob(j AgentJob) (prof profiles.Profile, profileID string) {
	if k.vendorProfiles == nil {
		return profiles.Profile{}, "generic-redfish"
	}
	id := ""
	if j.MatchedVendorProfile != nil {
		id = strings.TrimSpace(j.MatchedVendorProfile.ID)
	}
	if id == "" {
		id = "generic-redfish"
	}
	rec, err := k.vendorProfiles.Get(id)
	if err != nil {
		return profiles.Profile{}, id
	}
	return rec.Profile, rec.Profile.ID
}

func headerAllowsMethod(headers map[string]string, method string) bool {
	for k, v := range headers {
		if strings.EqualFold(k, "Allow") {
			for part := range strings.SplitSeq(v, ",") {
				if strings.EqualFold(strings.TrimSpace(part), method) {
					return true
				}
			}
		}
	}
	return false
}

func (k *Kernel) RedfishCapabilities(ctx context.Context, jobID string, biosAttributes []string) (_ RedfishCapabilitiesResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishCapabilitiesResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.capabilities", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("capabilities", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishCapabilitiesResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return RedfishCapabilitiesResult{}, fmt.Errorf("%w: BMC client does not implement RawClient", ErrHardware)
	}

	sysID := strings.TrimSpace(j.SystemID)
	if sysID == "" {
		if systems, serr := bmc.ListSystems(ctx); serr == nil && len(systems) > 0 {
			sysID = systems[0].ID
		}
	}
	if sysID == "" {
		return RedfishCapabilitiesResult{}, fmt.Errorf("%w: unable to determine target system_id", ErrHardware)
	}

	prof, profID := k.matchedProfileForJob(j)
	res := RedfishCapabilitiesResult{
		SystemID: sysID,
		Console: ConsoleSurfaceStatus{
			VendorProfileID:     profID,
			SOLOrder:            append([]string(nil), prof.SOL.Order...),
			ScreenshotSupported: len(prof.Screenshot.Current) > 0,
			FirmwareMenu:        prof.FirmwareMenu,
		},
		LatestSeq: k.events.LatestSeq(),
	}

	sysResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: "/redfish/v1/Systems/" + sysID})
	if err != nil {
		return RedfishCapabilitiesResult{}, fmt.Errorf("%w: get system: %w", ErrHardware, err)
	}
	sysDoc, _ := sysResp.BodyJSON.(map[string]any)
	if sysDoc != nil {
		if bootDoc, ok := sysDoc["Boot"].(map[string]any); ok {
			if rawAllow, ok := bootDoc["BootSourceOverrideTarget@Redfish.AllowableValues"].([]any); ok {
				for _, av := range rawAllow {
					if s, ok := av.(string); ok {
						res.Boot.AllowedTargets = append(res.Boot.AllowedTargets, s)
						if strings.EqualFold(s, "BiosSetup") {
							res.Boot.BIOSSetupSupported = true
						}
					}
				}
			}
		}
		if biosRef, ok := sysDoc["Bios"].(map[string]any); ok {
			if biosURI, _ := biosRef["@odata.id"].(string); strings.HasPrefix(biosURI, "/redfish/") {
				res.BIOS.Present = true
				res.BIOS.URI = biosURI
			}
		}
		if storRef, ok := sysDoc["Storage"].(map[string]any); ok {
			if storURI, _ := storRef["@odata.id"].(string); strings.HasPrefix(storURI, "/redfish/") {
				res.Storage.Present = true
				res.Storage.Controllers = probeStorageControllers(ctx, rc, storURI)
			}
		}
	}

	if res.BIOS.Present {
		biosResp, berr := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: res.BIOS.URI})
		if berr == nil {
			if biosResp.StatusCode == http.StatusForbidden {
				res.BIOS.LicenseBlocked = true
				res.BIOS.Notes = "BIOS resource returned HTTP 403 (license required or restricted)"
			}
			biosDoc, _ := biosResp.BodyJSON.(map[string]any)
			var curAttrs map[string]any
			if biosDoc != nil {
				curAttrs, _ = biosDoc["Attributes"].(map[string]any)
				if settingsWrap, ok := biosDoc["@Redfish.Settings"].(map[string]any); ok {
					if settingsObj, ok := settingsWrap["SettingsObject"].(map[string]any); ok {
						if su, _ := settingsObj["@odata.id"].(string); strings.HasPrefix(su, "/redfish/") {
							res.BIOS.SettingsURI = su
						}
					}
				}
			}
			if res.BIOS.SettingsURI != "" {
				sResp, serr := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: res.BIOS.SettingsURI})
				if serr == nil {
					switch sResp.StatusCode {
					case http.StatusForbidden:
						res.BIOS.LicenseBlocked = true
						res.BIOS.Writable = false
						res.BIOS.Notes = "BIOS Settings returned HTTP 403 (license required or restricted)"
					case http.StatusOK:
						res.BIOS.Writable = headerAllowsMethod(sResp.Headers, http.MethodPatch) || headerAllowsMethod(sResp.Headers, http.MethodPut)
						if !res.BIOS.Writable && len(sResp.Headers) == 0 {
							res.BIOS.Writable = true
						}
						if sDoc, ok := sResp.BodyJSON.(map[string]any); ok && curAttrs == nil {
							curAttrs, _ = sDoc["Attributes"].(map[string]any)
						}
					}
				}
			} else if headerAllowsMethod(biosResp.Headers, http.MethodPatch) {
				res.BIOS.Writable = true
			}
			if len(biosAttributes) > 0 {
				res.BIOS.RequestedAttributes = make(map[string]BIOSAttributeSurface, len(biosAttributes))
				for _, rawAttr := range biosAttributes {
					name := strings.TrimSpace(rawAttr)
					if name == "" {
						continue
					}
					val, exists := curAttrs[name]
					res.BIOS.RequestedAttributes[name] = BIOSAttributeSurface{
						Present:      exists,
						CurrentValue: val,
						Writable:     exists && res.BIOS.Writable && !res.BIOS.LicenseBlocked,
					}
				}
			}
		}
	}

	k.mu.Lock()
	if k.lastCapabilities == nil {
		k.lastCapabilities = make(map[string]RedfishCapabilitiesResult)
	}
	k.lastCapabilities[j.ID] = res
	k.mu.Unlock()

	rfStatus := "unavailable"
	switch {
	case res.BIOS.LicenseBlocked:
		rfStatus = "license_blocked"
	case res.BIOS.Writable:
		rfStatus = "writable"
	case res.BIOS.Present:
		rfStatus = "read_only"
	}
	k.recordConsoleTraceStep(ctx, j.ID, ConsoleTraceStep{
		Op:         "capabilities",
		AccessMode: "redfish_probe",
		Input:      &ConsoleTraceInput{Target: strings.Join(biosAttributes, ",")},
		Decision: &ConsoleTraceDecision{
			FallbackPolicy: k.effectiveMenuFallbackPolicy(),
			RedfishStatus:  rfStatus,
		},
		EventSeq:   res.LatestSeq,
		Outcome:    "ok",
		DurationMS: time.Since(started).Milliseconds(),
	})
	return res, nil
}

func probeStorageControllers(ctx context.Context, rc redfish.RawClient, storageColURI string) []StorageControllerSurface {
	colResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: storageColURI})
	if err != nil || colResp.StatusCode != http.StatusOK {
		return nil
	}
	colDoc, _ := colResp.BodyJSON.(map[string]any)
	members, _ := colDoc["Members"].([]any)
	out := make([]StorageControllerSurface, 0, len(members))
	for _, m := range members {
		mObj, _ := m.(map[string]any)
		ctrlURI, _ := mObj["@odata.id"].(string)
		if !strings.HasPrefix(ctrlURI, "/redfish/") {
			continue
		}
		cResp, cerr := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: ctrlURI})
		if cerr != nil || cResp.StatusCode != http.StatusOK {
			continue
		}
		cDoc, _ := cResp.BodyJSON.(map[string]any)
		id, _ := cDoc["Id"].(string)
		name, _ := cDoc["Name"].(string)
		cs := StorageControllerSurface{ID: id, Name: name}
		if volRef, ok := cDoc["Volumes"].(map[string]any); ok {
			if volURI, _ := volRef["@odata.id"].(string); strings.HasPrefix(volURI, "/redfish/") {
				cs.VolumesURI = volURI
				vResp, verr := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: volURI})
				if verr == nil && vResp.StatusCode == http.StatusOK {
					cs.CanCreateVolume = headerAllowsMethod(vResp.Headers, http.MethodPost)
					cs.CanDeleteVolume = headerAllowsMethod(vResp.Headers, http.MethodDelete)
					if vDoc, ok := vResp.BodyJSON.(map[string]any); ok {
						if acts, ok := vDoc["Actions"].(map[string]any); ok {
							for actName := range acts {
								if !strings.HasPrefix(actName, "@") {
									cs.SupportedActions = append(cs.SupportedActions, actName)
								}
							}
						}
					}
					if len(cs.SupportedActions) > 0 {
						for _, a := range cs.SupportedActions {
							if strings.Contains(strings.ToLower(a), "create") {
								cs.CanCreateVolume = true
							}
						}
					}
				}
			}
		}
		out = append(out, cs)
	}
	return out
}

func (k *Kernel) RedfishMap(ctx context.Context, jobID string) (_ redfish.ResourceMap, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return redfish.ResourceMap{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.map", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("map", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return redfish.ResourceMap{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return redfish.ResourceMap{}, fmt.Errorf("%w: BMC client does not implement RawClient", ErrHardware)
	}
	rm, err := rc.DiscoverMap(ctx)
	if err != nil {
		return redfish.ResourceMap{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	return rm, nil
}

func (k *Kernel) RedfishRequest(ctx context.Context, jobID string, req redfish.RawHTTPRequest) (_ redfish.RawHTTPResponse, _ uint64, retErr error) {
	started := time.Now()
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	req.Method = method
	subPath := strings.TrimSpace(req.Path)

	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return redfish.RawHTTPResponse{}, 0, err
	}
	sp := k.startSpan(jobID, "redfish.request", "CLIENT", map[string]string{"http.method": method, "redfish.path": subPath})
	vendor := "unknown"
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("request", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return redfish.RawHTTPResponse{}, 0, err
	}
	vendor = jobVendorID(*j)
	if err := evaluateRedfishPolicy(j, method, subPath, req.Body); err != nil {
		k.mu.Unlock()
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: j.DeviceID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "policy.blocked",
			Severity: eventlog.SeverityWarn,
			Summary:  err.Error(),
			Data:     map[string]any{"method": method, "path": subPath},
		})
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), err
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: BMC client does not implement RawClient", ErrHardware)
	}
	resp, err := rc.RawRequest(ctx, req)
	if err != nil {
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %w", ErrHardware, err)
	}
	if resp.StatusCode == http.StatusUnauthorized && jobCopy.CredentialRef != "" && k.secrets != nil {
		if inv, ok := k.secrets.(secrets.Invalidator); ok {
			inv.Invalidate(jobCopy.CredentialRef)
			_ = bmc.Close(context.WithoutCancel(ctx))
			retryBMC, reopenErr := k.openJobBMC(ctx, jobCopy)
			if reopenErr != nil {
				return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %w", ErrHardware, reopenErr)
			}
			bmc = retryBMC
			retryRC, ok := bmc.(redfish.RawClient)
			if !ok {
				return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: BMC client does not implement RawClient", ErrHardware)
			}
			resp, err = retryRC.RawRequest(ctx, req)
			if err != nil {
				return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %w", ErrHardware, err)
			}
		}
	}

	if method != http.MethodGet && method != http.MethodHead {
		ev, _ := k.events.Append(ctx, eventlog.Event{
			DeviceID: jobCopy.DeviceID,
			JobID:    jobID,
			Source:   "redfish",
			Type:     "redfish.mutated",
			Summary:  fmt.Sprintf("%s %s -> HTTP %d", method, subPath, resp.StatusCode),
			Data: map[string]any{
				"method":      method,
				"path":        subPath,
				"status_code": resp.StatusCode,
				"task_uri":    resp.TaskURI,
			},
		})

		isFlash := isFirmwareUpdatePath(subPath) && resp.StatusCode >= 200 && resp.StatusCode < 300
		isMediaOrBoot := isMediaOrBootMutation(method, subPath, req.Body) && resp.StatusCode >= 200 && resp.StatusCode < 300

		k.mu.Lock()
		if live, ok := k.jobs[jobID]; ok {
			live.LatestSeq = ev.Seq
			if isMediaOrBoot {
				live.LastMediaBootMutSeq = ev.Seq
			}
			if isFlash {
				live.FlashLock = true
				live.FlashTaskURI = resp.TaskURI
			}
			live.UpdatedAt = time.Now().UTC()
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()

		if isFlash {
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: jobCopy.DeviceID,
				JobID:    jobID,
				Source:   "lease",
				Type:     "lease.flash_lock_changed",
				Severity: eventlog.SeverityWarn,
				Summary:  "engaged anti-bricking flash_lock during firmware update",
				Data:     map[string]any{"flash_lock": true, "task_uri": resp.TaskURI},
			})
		}
	}
	return resp, k.events.LatestSeq(), nil
}

func evaluateRedfishPolicy(j *AgentJob, method, subPath string, body []byte) error {
	if strings.HasPrefix(subPath, "http://") || strings.HasPrefix(subPath, "https://") || !strings.HasPrefix(subPath, "/redfish") {
		return fmt.Errorf("%w: path %q must be a relative /redfish/... URI on the leased BMC", ErrValidation, subPath)
	}
	if method == http.MethodGet || method == http.MethodHead {
		return nil
	}
	lp := strings.ToLower(subPath)

	if strings.Contains(lp, "/accountservice") && !j.AllowCredentialMutation {
		return fmt.Errorf("%w: AccountService mutation requires allow_credential_mutation", ErrPolicyBlocked)
	}

	if strings.Contains(lp, "computersystem.reset") || strings.HasSuffix(lp, "/actions/chassis.reset") {
		if j.FlashLock {
			return fmt.Errorf("%w: flash_lock is active (%s); power resets are blocked to prevent hardware bricking", ErrPolicyBlocked, j.FlashTaskURI)
		}
		if !j.AllowDisruptive {
			return fmt.Errorf("%w: ComputerSystem.Reset requires allow_disruptive", ErrPolicyBlocked)
		}
		return nil
	}

	if strings.Contains(lp, "/volumes") && (method == http.MethodDelete || method == http.MethodPost || strings.Contains(lp, "initialize")) {
		if !j.AllowDisruptive || !j.AllowDestructive {
			return fmt.Errorf("%w: storage volume mutation requires allow_disruptive and allow_destructive", ErrPolicyBlocked)
		}
		return nil
	}

	if isBMCOnlyUpdate(method, subPath, body) {
		return nil
	}
	if !j.AllowDisruptive {
		return fmt.Errorf("%w: mutating %s %s requires allow_disruptive", ErrPolicyBlocked, method, subPath)
	}
	return nil
}

func isBMCOnlyUpdate(method, subPath string, body []byte) bool {
	if method != http.MethodPost && method != http.MethodPatch {
		return false
	}
	lp := strings.ToLower(subPath)
	if strings.Contains(lp, "/accountservice") || strings.Contains(lp, "/systems/") || strings.Contains(lp, "/bios") || strings.Contains(lp, "/chassis/") {
		return false
	}
	if strings.HasPrefix(lp, "/redfish/v1/managers/") && !strings.Contains(lp, "virtualmedia") {
		return true
	}
	if strings.Contains(lp, "updateservice.simpleupdate") && len(body) > 0 {
		var payload struct {
			Targets []string `json:"Targets"`
		}
		if json.Unmarshal(body, &payload) == nil && len(payload.Targets) > 0 {
			for _, tgt := range payload.Targets {
				lt := strings.ToLower(strings.TrimSpace(tgt))
				if !strings.HasPrefix(lt, "/redfish/v1/managers/") {
					return false
				}
			}
			return true
		}
	}
	return false
}

func isFirmwareUpdatePath(subPath string) bool {
	lp := strings.ToLower(subPath)
	return strings.Contains(lp, "updateservice.simpleupdate") || strings.Contains(lp, "updateservice") && !strings.HasSuffix(lp, "/firmwareinventory")
}

func isMediaOrBootMutation(method, subPath string, body []byte) bool {
	lp := strings.ToLower(subPath)
	if strings.Contains(lp, "insertmedia") {
		return true
	}
	if method == http.MethodPatch && (strings.Contains(lp, "/systems/") || strings.Contains(lp, "dellattributes") || strings.Contains(lp, "/attributes")) {
		lb := strings.ToLower(string(body))
		if strings.Contains(lb, "bootsourceoverride") || strings.Contains(lb, "firstbootdevice") || strings.Contains(lb, "bootonce") {
			return true
		}
	}
	return false
}

func (k *Kernel) RedfishWaitTask(ctx context.Context, jobID, taskURI string, bmcRebootExpected bool, pollInterval time.Duration) (_ map[string]any, retErr error) {
	started := time.Now()
	taskURI = strings.TrimSpace(taskURI)
	if !strings.HasPrefix(taskURI, "/redfish/") {
		return nil, fmt.Errorf("%w: task_uri must start with /redfish/", ErrValidation)
	}
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.wait-task", "CLIENT", map[string]string{"redfish.task_uri": taskURI, "shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("wait_task", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()

	lastState := ""
	lastPct := -1
	for {
		resp, err := k.pollTaskOnce(ctx, j, taskURI)
		if err != nil {
			if !bmcRebootExpected {
				return nil, fmt.Errorf("%w: poll task %s: %w", ErrHardware, taskURI, err)
			}
		} else if m, ok := resp.BodyJSON.(map[string]any); ok {
			state, _ := m["TaskState"].(string)
			if state == "" {
				state, _ = m["JobState"].(string)
			}
			pct := -1
			if f, ok := m["PercentComplete"].(float64); ok {
				pct = int(f)
			}
			if state != lastState || pct != lastPct {
				lastState = state
				lastPct = pct
				_, _ = k.events.Append(ctx, eventlog.Event{
					DeviceID: j.DeviceID,
					JobID:    jobID,
					Source:   "redfish",
					Type:     "redfish.task_updated",
					Summary:  fmt.Sprintf("task %s state=%s (%d%%)", taskURI, state, pct),
					Data:     map[string]any{"task_uri": taskURI, "task_state": state, "percent": pct},
				})
			}
			if isTerminalRedfishTaskState(state) {
				k.clearFlashLockIfMatch(ctx, jobID, j.DeviceID, taskURI)
				_, _ = k.events.Append(ctx, eventlog.Event{
					DeviceID: j.DeviceID,
					JobID:    jobID,
					Source:   "redfish",
					Type:     "redfish.task_completed",
					Summary:  fmt.Sprintf("task %s finished with state=%s", taskURI, state),
					Data:     map[string]any{"task_uri": taskURI, "task_state": state, "percent": pct},
				})
				return m, nil
			}
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: waiting for task %s: %w", ErrTimeout, taskURI, ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}

func (k *Kernel) pollTaskOnce(ctx context.Context, j AgentJob, taskURI string) (redfish.RawHTTPResponse, error) {
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return redfish.RawHTTPResponse{}, err
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return redfish.RawHTTPResponse{}, fmt.Errorf("BMC client lacks RawClient")
	}
	return rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: taskURI})
}

type RedfishPushFirmwareRequest struct {
	BlobID    string   `json:"blob_id"`
	PushURI   string   `json:"push_uri,omitempty"`
	Targets   []string `json:"targets,omitempty"`
	ApplyTime string   `json:"apply_time,omitempty"`
	ForceRaw  bool     `json:"force_raw,omitempty"`
}

type RedfishPushFirmwareResult struct {
	PushURI    string `json:"push_uri,omitempty"`
	Multipart  bool   `json:"multipart"`
	StatusCode int    `json:"status_code"`
	TaskURI    string `json:"task_uri,omitempty"`
	BodyJSON   any    `json:"body_json,omitempty"`
	BodyText   string `json:"body_text,omitempty"`
	FlashLock  bool   `json:"flash_lock"`
	LatestSeq  uint64 `json:"latest_seq"`
}

func isBMCOnlyTargets(targets []string) bool {
	if len(targets) == 0 {
		return false
	}
	for _, tgt := range targets {
		lt := strings.ToLower(strings.TrimSpace(tgt))
		if !strings.HasPrefix(lt, "/redfish/v1/managers/") {
			return false
		}
	}
	return true
}

func (k *Kernel) RedfishPushFirmware(ctx context.Context, jobID string, req RedfishPushFirmwareRequest) (_ RedfishPushFirmwareResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishPushFirmwareResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.push_firmware", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("push_firmware", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()

	blobID := strings.TrimSpace(req.BlobID)
	if blobID == "" {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: blob_id is required", ErrValidation)
	}
	if !isBMCOnlyTargets(req.Targets) && !j.AllowDisruptive {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: firmware push requires allow_disruptive unless all targets are under /redfish/v1/Managers/", ErrPolicyBlocked)
	}
	if k.blobs == nil {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: blob store not configured", ErrValidation)
	}
	resolved, err := k.blobs.Resolve(blobID)
	if err != nil {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: blob %q: %w", ErrNotFound, blobID, err)
	}
	var (
		dataReader io.Reader
		contentLen = resolved.Meta.SizeBytes
	)
	switch {
	case resolved.DiskPath != "":
		root, oerr := os.OpenRoot(filepath.Dir(resolved.DiskPath))
		if oerr != nil {
			return RedfishPushFirmwareResult{}, fmt.Errorf("%w: open blob dir: %w", ErrValidation, oerr)
		}
		f, oerr := root.Open(filepath.Base(resolved.DiskPath))
		if oerr != nil {
			_ = root.Close()
			return RedfishPushFirmwareResult{}, fmt.Errorf("%w: open blob file: %w", ErrValidation, oerr)
		}
		defer func() {
			_ = f.Close()
			_ = root.Close()
		}()
		dataReader = f
	case resolved.ReaderAt != nil:
		dataReader = io.NewSectionReader(resolved.ReaderAt, 0, resolved.Meta.SizeBytes)
	default:
		dataReader = bytes.NewReader(resolved.RAMData)
		contentLen = int64(len(resolved.RAMData))
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	pc, ok := bmc.(redfish.PushFirmwareClient)
	if !ok {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: BMC client lacks PushFirmwareClient", ErrHardware)
	}

	filename := resolved.Meta.Filename
	if strings.TrimSpace(filename) == "" {
		filename = "firmware.bin"
	}
	resp, err := pc.PushFirmware(ctx, redfish.PushFirmwareRequest{
		PushURI:       strings.TrimSpace(req.PushURI),
		ForceRaw:      req.ForceRaw,
		Filename:      filename,
		Data:          dataReader,
		ContentLength: contentLen,
		Targets:       req.Targets,
		ApplyTime:     strings.TrimSpace(req.ApplyTime),
	})
	if err != nil {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: push firmware: %w", ErrHardware, err)
	}

	flashLocked := false
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		flashLocked = true
		k.mu.Lock()
		if cur, ok := k.jobs[jobID]; ok {
			cur.FlashLock = true
			if resp.TaskURI != "" {
				cur.FlashTaskURI = resp.TaskURI
			}
			cur.UpdatedAt = time.Now().UTC()
			_ = k.persistJobLocked(cur)
		}
		k.mu.Unlock()
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.firmware_pushed",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("redfish.push-firmware %s (HTTP %d)", filename, resp.StatusCode),
		Data: map[string]any{
			"blob_id":     blobID,
			"filename":    filename,
			"push_uri":    req.PushURI,
			"multipart":   !req.ForceRaw,
			"status_code": resp.StatusCode,
			"task_uri":    resp.TaskURI,
			"flash_lock":  flashLocked,
			"targets":     req.Targets,
		},
	})
	return RedfishPushFirmwareResult{
		PushURI:    strings.TrimSpace(req.PushURI),
		Multipart:  !req.ForceRaw,
		StatusCode: resp.StatusCode,
		TaskURI:    resp.TaskURI,
		BodyJSON:   resp.BodyJSON,
		BodyText:   resp.BodyText,
		FlashLock:  flashLocked,
		LatestSeq:  ev.Seq,
	}, nil
}

var validResetTypes = map[string]bool{
	"On":               true,
	"ForceOff":         true,
	"GracefulShutdown": true,
	"GracefulRestart":  true,
	"ForceRestart":     true,
	"Nmi":              true,
	"ForceOn":          true,
	"PushPowerButton":  true,
	"PowerCycle":       true,
}

func (k *Kernel) RedfishPower(ctx context.Context, jobID string, req RedfishPowerRequest) (_ RedfishPowerResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishPowerResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.power", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("power", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	if j.FlashLock {
		return RedfishPowerResult{}, fmt.Errorf("%w: power action blocked while flash_lock is active (%s)", ErrFlashLocked, j.FlashTaskURI)
	}
	if !j.AllowDisruptive {
		return RedfishPowerResult{}, fmt.Errorf("%w: redfish.power requires allow_disruptive", ErrPolicyBlocked)
	}
	resetType := strings.TrimSpace(req.ResetType)
	if resetType == "" {
		resetType = "ForceRestart"
	}
	if !validResetTypes[resetType] {
		return RedfishPowerResult{}, fmt.Errorf("%w: unsupported reset_type %q", ErrValidation, resetType)
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishPowerResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	sysID := strings.TrimSpace(j.SystemID)
	if sysID == "" {
		if systems, serr := bmc.ListSystems(ctx); serr == nil && len(systems) > 0 {
			sysID = systems[0].ID
		}
	}
	if sysID == "" {
		return RedfishPowerResult{}, fmt.Errorf("%w: unable to determine target system_id", ErrHardware)
	}
	if err := bmc.Power(ctx, sysID, resetType); err != nil {
		return RedfishPowerResult{}, fmt.Errorf("%w: power %s on %s: %w", ErrHardware, resetType, sysID, err)
	}
	powerState := ""
	if sysInfo, serr := bmc.GetSystem(ctx, sysID); serr == nil {
		powerState = sysInfo.PowerState
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.power",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("executed %s on system %s", resetType, sysID),
		Data: map[string]any{
			"system_id":   sysID,
			"reset_type":  resetType,
			"power_state": powerState,
		},
	})
	return RedfishPowerResult{
		SystemID:   sysID,
		ResetType:  resetType,
		PowerState: powerState,
		LatestSeq:  ev.Seq,
	}, nil
}

func (k *Kernel) RedfishBootOverride(ctx context.Context, jobID string, req RedfishBootOverrideRequest) (_ RedfishBootOverrideResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishBootOverrideResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.boot-override", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("boot_override", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	if j.FlashLock {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: boot override blocked while flash_lock is active (%s)", ErrFlashLocked, j.FlashTaskURI)
	}
	if !j.AllowDisruptive {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: redfish.boot-override requires allow_disruptive", ErrPolicyBlocked)
	}
	var rfTarget string
	switch strings.ToLower(strings.TrimSpace(req.Target)) {
	case "cd", "dvd":
		rfTarget = "Cd"
	case "pxe":
		rfTarget = "Pxe"
	case "hdd", "disk":
		rfTarget = "Hdd"
	case "bios-setup", "biossetup", "bios":
		rfTarget = "BiosSetup"
	case "none", "clear", "":
		rfTarget = "None"
	default:
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: unsupported boot target %q (want cd, pxe, hdd, bios-setup, or none)", ErrValidation, req.Target)
	}
	enabled := strings.TrimSpace(req.Enabled)
	if rfTarget == "None" {
		if enabled == "" {
			enabled = "Disabled"
		}
	} else if enabled == "" {
		enabled = "Once"
	}
	switch enabled {
	case "Once", "Continuous", "Disabled":
	default:
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: unsupported boot override enabled value %q (want Once, Continuous, or Disabled)", ErrValidation, enabled)
	}
	if enabled == "Disabled" {
		rfTarget = "None"
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	sysID := strings.TrimSpace(j.SystemID)
	if sysID == "" {
		if systems, serr := bmc.ListSystems(ctx); serr == nil && len(systems) > 0 {
			sysID = systems[0].ID
		}
	}
	if sysID == "" {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: unable to determine target system_id", ErrHardware)
	}

	switch {
	case rfTarget == "None":
		err = bmc.ClearBootOverride(ctx, sysID)
	case rfTarget == "Cd" && enabled == "Once":
		err = bmc.SetBootOverrideOnceCD(ctx, sysID)
	case rfTarget == "Pxe" && enabled == "Once":
		err = bmc.SetBootOverrideOncePXE(ctx, sysID)
	case rfTarget == "BiosSetup" && enabled == "Once":
		if bc, ok := bmc.(redfish.BIOSSetupBootClient); ok {
			err = bc.SetBootOverrideOnceBIOSSetup(ctx, sysID)
		} else {
			err = patchRawBootOverride(ctx, bmc, sysID, enabled, rfTarget)
		}
	default:
		err = patchRawBootOverride(ctx, bmc, sysID, enabled, rfTarget)
	}
	if err != nil {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: boot override %s/%s on %s: %w", ErrHardware, enabled, rfTarget, sysID, err)
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.boot_override",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("set boot override to %s (%s) on system %s", rfTarget, enabled, sysID),
		Data: map[string]any{
			"system_id": sysID,
			"target":    rfTarget,
			"enabled":   enabled,
		},
	})
	if rfTarget == "BiosSetup" {
		k.recordConsoleTraceStep(ctx, jobID, ConsoleTraceStep{
			Op:         "boot_override",
			AccessMode: "redfish_probe",
			EventSeq:   ev.Seq,
			Input:      &ConsoleTraceInput{Target: rfTarget},
			Outcome:    "ok",
			DurationMS: time.Since(started).Milliseconds(),
		})
	}
	if rfTarget != "None" {
		k.mu.Lock()
		if live, ok := k.jobs[jobID]; ok {
			live.LastMediaBootMutSeq = ev.Seq
			live.LatestSeq = ev.Seq
			live.UpdatedAt = time.Now().UTC()
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()
	}
	return RedfishBootOverrideResult{
		SystemID:  sysID,
		Target:    rfTarget,
		Enabled:   enabled,
		LatestSeq: ev.Seq,
	}, nil
}

func patchRawBootOverride(ctx context.Context, bmc redfish.BMC, sysID, enabled, rfTarget string) error {
	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return fmt.Errorf("%w: BMC client lacks RawClient for boot override %s/%s", ErrHardware, enabled, rfTarget)
	}
	body, _ := json.Marshal(map[string]any{
		"Boot": map[string]any{
			"BootSourceOverrideEnabled": enabled,
			"BootSourceOverrideTarget":  rfTarget,
		},
	})
	resp, rerr := rc.RawRequest(ctx, redfish.RawHTTPRequest{
		Method: http.MethodPatch,
		Path:   "/redfish/v1/Systems/" + sysID,
		Body:   body,
	})
	if rerr != nil {
		return rerr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("patch boot override returned HTTP %d", resp.StatusCode)
	}
	return nil
}

var rotatedRefSuffixRe = regexp.MustCompile(`\.r\d{14}-[0-9a-f]{4}$`)

func nextCredentialRef(base string, now time.Time) string {
	stem := rotatedRefSuffixRe.ReplaceAllString(strings.TrimSpace(base), "")
	if stem == "" {
		stem = "bmc"
	}
	return fmt.Sprintf("%s.r%s-%s", stem, now.UTC().Format("20060102150405"), randToken(2))
}

func (k *Kernel) RedfishRotatePassword(ctx context.Context, jobID string, req RedfishRotatePasswordRequest) (_ RedfishRotatePasswordResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishRotatePasswordResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.rotate-password", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("rotate_password", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	if !j.AllowCredentialMutation {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: password rotation requires allow_credential_mutation", ErrPolicyBlocked)
	}
	if k.secrets == nil {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: secrets backend not configured", ErrValidation)
	}
	credRef := strings.TrimSpace(j.CredentialRef)
	if credRef == "" {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: job has no credential_ref", ErrValidation)
	}
	if err := secrets.ValidateRef(credRef); err != nil {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}

	blobID := strings.TrimSpace(req.FromSecretBlob)
	fromCredRef := strings.TrimSpace(req.FromCredentialRef)
	srcCount := 0
	if req.Generate {
		srcCount++
	}
	if blobID != "" {
		srcCount++
	}
	if fromCredRef != "" {
		srcCount++
	}
	if srcCount != 1 {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: specify exactly one of generate, from_secret_blob, or from_credential_ref", ErrValidation)
	}

	var newPass string
	var fromCredUser string
	switch {
	case req.Generate:
		newPass, err = generateBMCPassword(req.Length)
		if err != nil {
			return RedfishRotatePasswordResult{}, err
		}
	case fromCredRef != "":
		if err := secrets.ValidateRef(fromCredRef); err != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: from_credential_ref: %w", ErrValidation, err)
		}
		prev, gerr := k.secrets.Get(ctx, fromCredRef)
		if gerr != nil {
			if errors.Is(gerr, secrets.ErrNotFound) {
				return RedfishRotatePasswordResult{}, fmt.Errorf("%w: from_credential_ref %q: %w", ErrNotFound, fromCredRef, gerr)
			}
			return RedfishRotatePasswordResult{}, fmt.Errorf("read from_credential_ref %q: %w", fromCredRef, gerr)
		}
		if prev.Password == "" {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: from_credential_ref %q has empty password", ErrValidation, fromCredRef)
		}
		newPass = prev.Password
		fromCredUser = strings.TrimSpace(prev.Username)
	default:
		res, rerr := k.blobs.Resolve(blobID)
		if rerr != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: secret blob %q: %w", ErrNotFound, blobID, rerr)
		}
		var data []byte
		if len(res.RAMData) > 0 {
			data = res.RAMData
		} else if res.DiskPath != "" {
			root, oerr := os.OpenRoot(filepath.Dir(res.DiskPath))
			if oerr != nil {
				return RedfishRotatePasswordResult{}, fmt.Errorf("%w: open secret blob dir: %w", ErrValidation, oerr)
			}
			data, rerr = root.ReadFile(filepath.Base(res.DiskPath))
			_ = root.Close()
			if rerr != nil {
				return RedfishRotatePasswordResult{}, fmt.Errorf("%w: read secret blob: %w", ErrValidation, rerr)
			}
		}
		newPass = strings.TrimRight(string(data), "\r\n")
		if newPass == "" {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: secret blob %q is empty", ErrValidation, blobID)
		}
	}

	targetUser := strings.TrimSpace(req.Username)
	if targetUser == "" && fromCredUser != "" {
		targetUser = fromCredUser
	}
	var existingCredUser string
	if existing, gerr := k.secrets.Get(ctx, credRef); gerr == nil {
		existingCredUser = strings.TrimSpace(existing.Username)
		if targetUser == "" {
			targetUser = existingCredUser
		}
	}
	if targetUser == "" {
		targetUser = strings.TrimSpace(k.defBMCUser)
	}
	if targetUser == "" {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: unable to determine BMC username to rotate", ErrValidation)
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: BMC client lacks RawClient", ErrHardware)
	}

	accountURI, etag, err := resolveAccountURI(ctx, rc, req.AccountURI, targetUser)
	if err != nil {
		return RedfishRotatePasswordResult{}, err
	}

	now := time.Now().UTC()
	var finalRef string
	switch {
	case strings.TrimSpace(req.NewCredentialRef) != "":
		finalRef = strings.TrimSpace(req.NewCredentialRef)
		if err := secrets.ValidateRef(finalRef); err != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: new_credential_ref: %w", ErrValidation, err)
		}
	case fromCredRef != "":
		finalRef = fromCredRef
	default:
		finalRef = nextCredentialRef(credRef, now)
	}
	skipPersistFinal := fromCredRef != "" && finalRef == fromCredRef

	suffix := strings.TrimSpace(req.RunID)
	if suffix == "" {
		suffix = jobID
	}
	pendingRef := finalRef + ".pending." + suffix
	if err := secrets.ValidateRef(pendingRef); err != nil {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: pending credential ref: %w", ErrValidation, err)
	}

	if !skipPersistFinal {
		if err := k.secrets.Put(ctx, pendingRef, secrets.Credential{Username: targetUser, Password: newPass}); err != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("stage rotated credential: %w", err)
		}
	}

	payload, err := json.Marshal(map[string]string{"Password": newPass})
	if err != nil {
		if !skipPersistFinal {
			_ = k.secrets.Delete(context.WithoutCancel(ctx), pendingRef)
		}
		return RedfishRotatePasswordResult{}, fmt.Errorf("marshal password payload: %w", err)
	}
	patchReq := redfish.RawHTTPRequest{
		Method: http.MethodPatch,
		Path:   accountURI,
		Body:   payload,
	}
	if etag != "" {
		patchReq.Headers = map[string]string{"If-Match": etag}
	}
	resp, err := rc.RawRequest(ctx, patchReq)
	if err != nil {
		if !skipPersistFinal {
			_ = k.secrets.Delete(context.WithoutCancel(ctx), pendingRef)
		}
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: patch account %s: %w", ErrHardware, accountURI, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if !skipPersistFinal {
			_ = k.secrets.Delete(context.WithoutCancel(ctx), pendingRef)
		}
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: patch account %s returned HTTP %d", ErrHardware, accountURI, resp.StatusCode)
	}

	verifyLogin := true
	if req.VerifyLogin != nil {
		verifyLogin = *req.VerifyLogin
	}
	verifiedLogin := false
	if verifyLogin && k.newBMC != nil && strings.TrimSpace(j.BMCEndpoint) != "" {
		vBMC, verr := k.openBMCOnce(ctx, j.BMCEndpoint, targetUser, newPass)
		if verr != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: verify login with rotated password failed (recovery ref %s preserved): %w", ErrHardware, pendingRef, verr)
		}
		_ = vBMC.Close(context.WithoutCancel(ctx))
		verifiedLogin = true
	}

	if !skipPersistFinal {
		if err := k.secrets.Put(ctx, finalRef, secrets.Credential{Username: targetUser, Password: newPass}); err != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("persist rotated credential (recovery ref %s preserved): %w", pendingRef, err)
		}
	}
	if inv, ok := k.secrets.(secrets.Invalidator); ok {
		inv.Invalidate(credRef)
		if finalRef != credRef {
			inv.Invalidate(finalRef)
		}
	}
	if k.dir != nil {
		if dev, found, derr := k.lookupDevice(ctx, j.DeviceID); derr == nil && found {
			changed := false
			if finalRef != credRef {
				dev.PreviousCredentials = models.PushCredentialHistory(dev.PreviousCredentials, models.CredentialHistoryEntry{
					CredentialRef: credRef,
					Username:      existingCredUser,
					RotatedAt:     now,
				})
				dev.CredentialRef = finalRef
				changed = true
			}
			if _, hasComp := dev.Labels["credential_compromised"]; hasComp {
				delete(dev.Labels, "credential_compromised")
				changed = true
			}
			if changed {
				if _, uerr := k.dir.UpsertDevice(ctx, dev); uerr != nil {
					observability.IncPersistenceError("device_cred_ref_update")
					slog.Warn("update device credential_ref after rotation failed", "device_id", j.DeviceID, "err", uerr)
				}
			}
		}
	}
	if finalRef != credRef {
		k.mu.Lock()
		if live, ok := k.jobs[jobID]; ok {
			live.CredentialRef = finalRef
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()
	}
	if !skipPersistFinal {
		_ = k.secrets.Delete(context.WithoutCancel(ctx), pendingRef)
	}

	prevRef := ""
	if finalRef != credRef {
		prevRef = credRef
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.password_rotated",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("rotated BMC password for account %s", targetUser),
		Data: map[string]any{
			"account_uri":             accountURI,
			"username":                targetUser,
			"credential_ref":          finalRef,
			"previous_credential_ref": prevRef,
			"verified_login":          verifiedLogin,
		},
	})
	return RedfishRotatePasswordResult{
		AccountURI:            accountURI,
		Username:              targetUser,
		CredentialRef:         finalRef,
		PreviousCredentialRef: prevRef,
		VerifiedLogin:         verifiedLogin,
		StatusCode:            resp.StatusCode,
		RotatedAt:             now,
		LatestSeq:             ev.Seq,
	}, nil
}

func resolveAccountURI(ctx context.Context, rc redfish.RawClient, explicitURI, targetUser string) (accountURI, etag string, err error) {
	if uri := strings.TrimSpace(explicitURI); uri != "" {
		if !strings.HasPrefix(uri, "/redfish/") || !strings.Contains(strings.ToLower(uri), "/accountservice") {
			return "", "", fmt.Errorf("%w: account_uri %q must start with /redfish/ and target /AccountService", ErrValidation, uri)
		}
		getResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: uri})
		if err != nil {
			return "", "", fmt.Errorf("%w: get account %s: %w", ErrHardware, uri, err)
		}
		if getResp.StatusCode == http.StatusNotFound {
			return "", "", fmt.Errorf("%w: account %s not found", ErrNotFound, uri)
		}
		return uri, getResp.ETag, nil
	}

	listResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{
		Method: http.MethodGet,
		Path:   "/redfish/v1/AccountService/Accounts",
	})
	if err != nil {
		return "", "", fmt.Errorf("%w: list accounts: %w", ErrHardware, err)
	}
	if listResp.StatusCode < 200 || listResp.StatusCode >= 300 {
		return "", "", fmt.Errorf("%w: list accounts returned HTTP %d", ErrHardware, listResp.StatusCode)
	}
	bodyMap, ok := listResp.BodyJSON.(map[string]any)
	if !ok {
		return "", "", fmt.Errorf("%w: invalid accounts collection response", ErrHardware)
	}
	members, _ := bodyMap["Members"].([]any)
	for _, raw := range members {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		uri, _ := m["@odata.id"].(string)
		if !strings.HasPrefix(uri, "/redfish/") {
			continue
		}
		acctResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: uri})
		if err != nil || acctResp.StatusCode < 200 || acctResp.StatusCode >= 300 {
			continue
		}
		acctMap, ok := acctResp.BodyJSON.(map[string]any)
		if !ok {
			continue
		}
		un, _ := acctMap["UserName"].(string)
		if strings.EqualFold(strings.TrimSpace(un), targetUser) {
			return uri, acctResp.ETag, nil
		}
	}
	return "", "", fmt.Errorf("%w: Redfish account for user %q not found", ErrNotFound, targetUser)
}

func generateBMCPassword(length int) (string, error) {
	if length <= 0 {
		length = 24
	}
	if length < 16 || length > 64 {
		return "", fmt.Errorf("%w: password length must be between 16 and 64", ErrValidation)
	}
	const (
		upper   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		lower   = "abcdefghijklmnopqrstuvwxyz"
		digits  = "0123456789"
		symbols = "!@#%^-_=+"
		all     = upper + lower + digits + symbols
	)
	classes := []string{upper, lower, digits, symbols}
	buf := make([]byte, length)
	for i, cls := range classes {
		ch, err := randChar(cls)
		if err != nil {
			return "", err
		}
		buf[i] = ch
	}
	for i := len(classes); i < length; i++ {
		ch, err := randChar(all)
		if err != nil {
			return "", err
		}
		buf[i] = ch
	}
	for i := len(buf) - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", fmt.Errorf("generate password: %w", err)
		}
		buf[i], buf[j.Int64()] = buf[j.Int64()], buf[i]
	}
	return string(buf), nil
}

func randChar(alphabet string) (byte, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
	if err != nil {
		return 0, fmt.Errorf("generate password: %w", err)
	}
	return alphabet[n.Int64()], nil
}

func isTerminalRedfishTaskState(st string) bool {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case "completed", "completedwithwarnings", "exception", "killed", "cancelled", "canceled", "failed":
		return true
	}
	return false
}

func (k *Kernel) clearFlashLockIfMatch(ctx context.Context, jobID, devID, taskURI string) {
	k.mu.Lock()
	cleared := false
	if j, ok := k.jobs[jobID]; ok && j.FlashLock && (j.FlashTaskURI == "" || j.FlashTaskURI == taskURI) {
		j.FlashLock = false
		j.FlashTaskURI = ""
		_ = k.persistJobLocked(j)
		cleared = true
	}
	k.mu.Unlock()
	if cleared {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: devID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "lease.flash_lock_changed",
			Summary:  "released flash_lock after firmware task reached terminal state",
			Data:     map[string]any{"flash_lock": false, "task_uri": taskURI},
		})
	}
}
