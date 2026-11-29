// SPDX-License-Identifier: AGPL-3.0-or-later

package poll_test

import (
	"context"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/observe/poll"
)

func TestPollOnceAppendsEdgeEventsToEventLog(t *testing.T) {
	ctx := context.Background()
	store := telemetry.NewMemory()
	evLog := eventlog.NewMemoryStore(64)
	fake := redfish.NewFake()
	fake.Systems[0].PowerState = "Off"
	fake.SEL = []redfish.SELEntry{
		{ID: "42", Message: "DIMM ECC error", Severity: "Critical", SensorType: "Memory", Created: time.Now().UTC(), ODataID: "/sel/42"},
	}

	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return fake, nil })
	p.EventLog = evLog

	tgt := poll.Target{DeviceID: "dev-edge", BMC: redfish.Config{BaseURL: "http://fake"}}
	if _, err := p.PollOnce(ctx, tgt); err != nil {
		t.Fatal(err)
	}

	// Transition power state Off -> On and poll again.
	fake.Systems[0].PowerState = "On"
	if _, err := p.PollOnce(ctx, tgt); err != nil {
		t.Fatal(err)
	}

	res, _ := evLog.Since(ctx, eventlog.SinceFilter{DeviceID: "dev-edge", Limit: 20})
	evs := res.Events
	var sawSEL, sawPower bool
	for _, ev := range evs {
		if ev.Type == "bmc.sel_entry" && ev.Severity == eventlog.SeverityCritical {
			sawSEL = true
		}
		if ev.Type == "bmc.power_changed" {
			sawPower = true
		}
	}
	if !sawSEL {
		t.Fatalf("expected bmc.sel_entry edge event in eventlog, got %+v", evs)
	}
	if !sawPower {
		t.Fatalf("expected bmc.power_changed edge event in eventlog, got %+v", evs)
	}
}
