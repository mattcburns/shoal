// SPDX-License-Identifier: AGPL-3.0-or-later

package poll_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/observe/poll"
)

type watchMap map[string]bool

func (w watchMap) HasWatch(id string) bool { return w[id] }

func TestPollOnceWritesSELAndSensors(t *testing.T) {
	store := telemetry.NewMemory()
	fake := redfish.NewFake()
	ts := time.Now().UTC()
	fake.SEL = []redfish.SELEntry{
		{ID: "1", Message: "CPU thermal warning", Severity: "Warning", SensorType: "Temperature", Created: ts, ODataID: "/e/1"},
		{ID: "1", Message: "CPU thermal warning", Severity: "Warning", SensorType: "Temperature", Created: ts, ODataID: "/e/1"},
	}
	fake.Sensors = []redfish.SensorSample{
		{Name: "Inlet", Reading: 23, Units: "Cel", Kind: "temperature"},
	}
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return fake, nil })

	got, err := p.PollOnce(context.Background(), poll.Target{
		DeviceID: "dev-1",
		BMC:      redfish.Config{BaseURL: "http://fake"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.SELNew != 1 {
		t.Fatalf("sel written=%d want 1 (dedup)", got.SELNew)
	}
	if got.SensorsWritten != 1 {
		t.Fatalf("sensors=%d", got.SensorsWritten)
	}
	if got.PowerState != "Off" {
		t.Fatalf("power=%q", got.PowerState)
	}
	got, err = p.PollOnce(context.Background(), poll.Target{
		DeviceID: "dev-1",
		BMC:      redfish.Config{BaseURL: "http://fake"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.SELNew != 0 {
		t.Fatalf("second poll sel=%d", got.SELNew)
	}
	evs, _ := store.ListEvents(context.Background(), "dev-1", time.Time{}, 10)
	if len(evs) != 1 {
		t.Fatalf("events=%d", len(evs))
	}
	if evs[0].Severity != "warning" {
		t.Fatalf("severity=%q", evs[0].Severity)
	}
	if evs[0].Component != "Temperature" {
		t.Fatalf("component=%q", evs[0].Component)
	}
}

func TestPollOnceWritesFirmwareAndPower(t *testing.T) {
	store := telemetry.NewMemory()
	fake := redfish.NewFake()
	fake.Systems[0].PowerState = "On"
	fake.Firmware = []redfish.FirmwareComponent{
		{ID: "Installed-0-BIOS", Name: "BIOS", Version: "1.8.0", Manufacturer: "Dell Inc."},
		{ID: "Installed-1-iDRAC", Name: "iDRAC", Version: "7.30.10.50"},
	}
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return fake, nil })
	got, err := p.PollOnce(context.Background(), poll.Target{
		DeviceID: "6", BMC: redfish.Config{BaseURL: "http://fake"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.FirmwareWritten != 2 || got.PowerState != "On" {
		t.Fatalf("%+v", got)
	}
	fw, err := store.ListFirmware(context.Background(), "6", 20)
	if err != nil || len(fw) != 2 {
		t.Fatalf("firmware %v %+v", err, fw)
	}
	pw, err := store.LatestPower(context.Background(), "6")
	if err != nil || pw.PowerState != "On" {
		t.Fatalf("power %v %+v", err, pw)
	}
}

func TestPollOnceWritesSELWhenSensorsFail(t *testing.T) {
	store := telemetry.NewMemory()
	fake := redfish.NewFake()
	ts := time.Now().UTC()
	fake.SEL = []redfish.SELEntry{
		{ID: "1", Message: "chassis closed", Severity: "OK", Created: ts, ODataID: "/e/1"},
	}
	fake.ListSensorsErr = errors.New("context deadline exceeded")
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return fake, nil })

	got, err := p.PollOnce(context.Background(), poll.Target{
		DeviceID: "dev-1",
		BMC:      redfish.Config{BaseURL: "http://fake"},
	})
	if err == nil {
		t.Fatal("expected sensor error")
	}
	if !strings.Contains(err.Error(), "list sensors") {
		t.Fatalf("err=%v", err)
	}
	if got.SELNew != 1 {
		t.Fatalf("sel written=%d want 1", got.SELNew)
	}
	if got.SensorsWritten != 0 {
		t.Fatalf("sensors=%d", got.SensorsWritten)
	}
	evs, _ := store.ListEvents(context.Background(), "dev-1", time.Time{}, 10)
	if len(evs) != 1 {
		t.Fatalf("events=%d", len(evs))
	}
}

func TestPollOnceSurfacesWriteFailures(t *testing.T) {
	p := poll.New(nil, nil, func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil })
	_, err := p.PollOnce(context.Background(), poll.Target{
		DeviceID: "d", BMC: redfish.Config{BaseURL: "http://x"},
	})
	if err == nil {
		t.Fatal("expected error without store")
	}
}

func TestIntervalElevatedWhenWatching(t *testing.T) {
	p := poll.New(nil, telemetry.NewMemory(), nil)
	p.IdleInterval = time.Minute
	p.WatchInterval = 10 * time.Second
	p.Watching = watchMap{"d1": true}
	if p.IntervalFor("d1") != 10*time.Second {
		t.Fatal(p.IntervalFor("d1"))
	}
	if p.IntervalFor("other") != time.Minute {
		t.Fatal(p.IntervalFor("other"))
	}
}

func TestH5SensorThresholdAlertEdgeDedup(t *testing.T) {
	store := telemetry.NewMemory()
	ev := eventlog.NewMemoryStore(32)
	defer func() { _ = ev.Close() }()
	fake := redfish.NewFake()
	fake.Sensors = []redfish.SensorSample{
		{Name: "CPU1", Reading: 92, HasReading: true, Units: "Cel", Kind: "temperature", Status: "OK"},
		{Name: "PSU1", Kind: "power", Status: "Warning"},
	}
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return fake, nil })
	p.EventLog = ev
	tgt := poll.Target{DeviceID: "dev-h5", BMC: redfish.Config{BaseURL: "http://fake"}}

	if _, err := p.PollOnce(context.Background(), tgt); err != nil {
		t.Fatal(err)
	}
	evs, _ := ev.Since(context.Background(), eventlog.SinceFilter{Limit: 10})
	if len(evs.Events) != 2 {
		t.Fatalf("expected 2 initial threshold alerts, got %d: %+v", len(evs.Events), evs.Events)
	}
	for _, e := range evs.Events {
		if e.Type != "bmc.sensor_threshold" {
			t.Fatalf("unexpected event type %q", e.Type)
		}
	}

	if _, err := p.PollOnce(context.Background(), tgt); err != nil {
		t.Fatal(err)
	}
	evs, _ = ev.Since(context.Background(), eventlog.SinceFilter{Limit: 10})
	if len(evs.Events) != 2 {
		t.Fatalf("expected edge dedup to keep 2 events, got %d", len(evs.Events))
	}

	fake.Sensors = []redfish.SensorSample{
		{Name: "CPU1", Reading: 45, HasReading: true, Units: "Cel", Kind: "temperature", Status: "OK"},
		{Name: "PSU1", Kind: "power", Status: "OK"},
	}
	if _, err := p.PollOnce(context.Background(), tgt); err != nil {
		t.Fatal(err)
	}

	fake.Sensors = []redfish.SensorSample{
		{Name: "CPU1", Reading: 90, HasReading: true, Units: "Cel", Kind: "temperature", Status: "OK"},
		{Name: "PSU1", Kind: "power", Status: "OK"},
	}
	if _, err := p.PollOnce(context.Background(), tgt); err != nil {
		t.Fatal(err)
	}
	evs, _ = ev.Since(context.Background(), eventlog.SinceFilter{Limit: 10})
	if len(evs.Events) != 3 {
		t.Fatalf("expected alert to re-fire after recovery, got %d", len(evs.Events))
	}
}

func TestD2PollOnceWritesInventorySnapshots(t *testing.T) {
	store := telemetry.NewMemory()
	fake := redfish.NewFake()
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return fake, nil })
	res, err := p.PollOnce(context.Background(), poll.Target{
		DeviceID: "inv-dev",
		BMC:      redfish.Config{BaseURL: "http://fake"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.InventoryWritten != 4 {
		t.Fatalf("InventoryWritten=%d, want 4", res.InventoryWritten)
	}
	for _, kind := range []string{"bios", "storage", "network", "bmc"} {
		snap, gerr := store.GetInventory(context.Background(), "inv-dev", kind)
		if gerr != nil || len(snap.Data) == 0 {
			t.Fatalf("expected cached %s inventory, got %+v err=%v", kind, snap, gerr)
		}
	}
}
