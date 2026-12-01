// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/observe/poll"
)

func TestDevicePollSetsTargetAndWritesSensors(t *testing.T) {
	store := telemetry.NewMemory()
	fake := redfish.NewFake()
	fake.Sensors = []redfish.SensorSample{
		{Name: "Inlet", Reading: 21, Units: "Cel", Kind: "temperature", HasReading: true},
	}
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return fake, nil })
	d := devicePoll{p: p, cfg: config.Config{}}
	out, err := d.Poll(context.Background(), "6", api.DevicePollRequest{BMCEndpoint: "https://bmc"})
	if err != nil {
		t.Fatal(err)
	}
	if out.SensorsWritten != 1 {
		t.Fatalf("%+v", out)
	}
	got := p.Targets()
	if len(got) != 1 || got[0].DeviceID != "6" {
		t.Fatalf("targets %d", len(got))
	}
	if got[0].BMC.Password != "" || got[0].BMC.Username != "" {
		t.Fatal("stored poll target contains a credential")
	}
}
