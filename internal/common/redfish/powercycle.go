// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PowerCycleDrainDefault is the capacitor wait between ForceOff and On when a
// BMC rejects ResetType PowerCycle.
const PowerCycleDrainDefault = 10 * time.Second

// ErrResetUnsupported means the BMC rejected this reset type.
var ErrResetUnsupported = errors.New("redfish: reset type not supported")

// IsResetUnsupported reports whether err is a BMC rejection of a reset type
// (client-side AllowableValues, or HTTP 400, 405, or 501).
func IsResetUnsupported(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrResetUnsupported) {
		return true
	}
	var he *rfHTTPError
	if errors.As(err, &he) {
		switch he.StatusCode {
		case 400, 405, 501:
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not supported") || strings.Contains(msg, "actionparameter")
}

// RunPowerCycleFallback issues ForceOff, waits until PowerState is Off, waits
// drain, then issues On. drain <= 0 uses PowerCycleDrainDefault.
func RunPowerCycleFallback(ctx context.Context, systemID string, reset func(context.Context, string, string) error, powerState func(context.Context, string) (string, error), drain time.Duration) error {
	if drain <= 0 {
		drain = PowerCycleDrainDefault
	}
	if err := reset(ctx, systemID, "ForceOff"); err != nil {
		return fmt.Errorf("redfish: PowerCycle rejected; ForceOff: %w", err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		state, err := powerState(ctx, systemID)
		if err == nil && strings.EqualFold(strings.TrimSpace(state), "Off") {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("redfish: PowerCycle fallback: power state did not reach Off")
		}
		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("redfish: PowerCycle fallback: %w", ctx.Err())
		case <-timer.C:
		}
	}
	timer := time.NewTimer(drain)
	select {
	case <-ctx.Done():
		timer.Stop()
		return fmt.Errorf("redfish: PowerCycle fallback: %w", ctx.Err())
	case <-timer.C:
	}
	if err := reset(ctx, systemID, "On"); err != nil {
		return fmt.Errorf("redfish: PowerCycle fallback On: %w", err)
	}
	return nil
}
