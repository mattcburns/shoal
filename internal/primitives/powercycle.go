// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
)

// applyPowerCycleFallback runs only after the BMC rejects ResetType PowerCycle.
// flash_lock is enforced before the original request, so this never starts while a flash is in progress.
func (k *Kernel) applyPowerCycleFallback(ctx context.Context, bmc redfish.BMC, job AgentJob, method, subPath string, body []byte, resp *redfish.RawHTTPResponse) error {
	if resp == nil || !isPowerCycleReset(method, subPath, body) || !powerCycleHTTPRejected(resp) {
		return nil
	}
	sysID := systemIDFromResetPath(subPath)
	if sysID == "" {
		sysID = job.SystemID
	}
	err := redfish.RunPowerCycleFallback(ctx, sysID, bmc.Reset, func(ctx context.Context, id string) (string, error) {
		info, gerr := bmc.GetSystem(ctx, id)
		if gerr != nil {
			return "", gerr
		}
		return info.PowerState, nil
	}, k.powerCycleDrain)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrHardware, err)
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: job.DeviceID,
		JobID:    job.ID,
		Source:   "redfish",
		Type:     "redfish.power_cycle_fallback",
		Summary:  "BMC rejected PowerCycle; issued ForceOff, drained, then On",
		Data:     map[string]any{"system_id": sysID},
	})
	resp.StatusCode = http.StatusNoContent
	resp.BodyText = ""
	resp.BodyJSON = map[string]any{"fallback": "ForceOff,drain,On"}
	return nil
}

func isPowerCycleReset(method, subPath string, body []byte) bool {
	if !strings.EqualFold(method, http.MethodPost) {
		return false
	}
	if !strings.Contains(strings.ToLower(subPath), "computersystem.reset") {
		return false
	}
	var v struct {
		ResetType string `json:"ResetType"`
	}
	if json.Unmarshal(body, &v) != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(v.ResetType), "PowerCycle")
}

func powerCycleHTTPRejected(resp *redfish.RawHTTPResponse) bool {
	switch resp.StatusCode {
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	case http.StatusBadRequest, http.StatusConflict:
		blob := strings.ToLower(resp.BodyText)
		if raw, err := json.Marshal(resp.BodyJSON); err == nil {
			blob += strings.ToLower(string(raw))
		}
		return strings.Contains(blob, "not supported") ||
			strings.Contains(blob, "allowable") ||
			strings.Contains(blob, "actionparameter") ||
			strings.Contains(blob, "resettype")
	default:
		return false
	}
}

func systemIDFromResetPath(p string) string {
	const marker = "/systems/"
	lp := strings.ToLower(p)
	i := strings.Index(lp, marker)
	if i < 0 {
		return ""
	}
	rest := p[i+len(marker):]
	if j := strings.Index(rest, "/"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}
