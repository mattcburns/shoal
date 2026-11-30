// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunPowerCycleFallback(t *testing.T) {
	state := "On"
	var calls []string
	err := RunPowerCycleFallback(context.Background(), "1",
		func(_ context.Context, _ string, rt string) error {
			calls = append(calls, rt)
			switch rt {
			case "ForceOff":
				state = "Off"
			case "On":
				state = "On"
			}
			return nil
		},
		func(context.Context, string) (string, error) { return state, nil },
		time.Millisecond,
	)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "ForceOff,On" {
		t.Fatalf("calls %v", calls)
	}
	if state != "On" {
		t.Fatalf("power state %s", state)
	}
}
