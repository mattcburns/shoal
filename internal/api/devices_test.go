// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/primitives"
)

var errBackendDetail = errors.New("dial tcp 10.9.8.7:8001: connection refused")

type erroringTelemetry struct {
	telemetry.Store
	events   error
	sensors  error
	firmware error
}

func (e erroringTelemetry) ListEvents(ctx context.Context, deviceID string, since time.Time, limit int) ([]models.NormalizedEvent, error) {
	if e.events != nil {
		return nil, e.events
	}
	return e.Store.ListEvents(ctx, deviceID, since, limit)
}

func (e erroringTelemetry) ListSensors(ctx context.Context, deviceID string, since time.Time, limit int) ([]telemetry.SensorReading, error) {
	if e.sensors != nil {
		return nil, e.sensors
	}
	return e.Store.ListSensors(ctx, deviceID, since, limit)
}

func (e erroringTelemetry) ListFirmware(ctx context.Context, deviceID string, limit int) ([]telemetry.FirmwareComponent, error) {
	if e.firmware != nil {
		return nil, e.firmware
	}
	return e.Store.ListFirmware(ctx, deviceID, limit)
}

func newTestKernel(t *testing.T) *primitives.Kernel {
	t.Helper()
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(256),
		Secrets: secrets.NewMemory(),
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestDeviceStatusAndEvents(t *testing.T) {
	k := newTestKernel(t)
	store := telemetry.NewMemory()
	ctx := context.Background()
	now := time.Now().UTC()

	started, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:    "n1",
		BMCEndpoint: "http://fake-bmc",
		Intent:      "Provision node",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.WriteEvent(ctx, models.NormalizedEvent{
		DeviceID: "n1", Message: "hello", Severity: "info", Timestamp: now,
	})
	obs := observe.New(nil, k, store, k)
	s := api.New(config.Config{}, nil).WithObserve(obs).WithPrimitives(k)

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n1/status", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	var st models.DeviceStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.ActiveJobID != started.Job.ID {
		t.Fatalf("%+v", st)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n1/events?limit=5", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("events %d %s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["events"] == nil {
		t.Fatal("events must be [] not null")
	}
}

func TestDeviceEventsLimitClamped(t *testing.T) {
	store := telemetry.NewMemory()
	ctx := context.Background()
	const maxListLimit = 200
	for i := range maxListLimit + 10 {
		_ = store.WriteEvent(ctx, models.NormalizedEvent{
			DeviceID: "n1", Message: "hello", Severity: "info",
			Timestamp: time.Now().UTC().Add(time.Duration(i) * time.Millisecond),
		})
	}
	obs := observe.New(nil, nil, store, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n1/events?limit=99999", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		Events []models.NormalizedEvent `json:"events"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Events) != maxListLimit {
		t.Fatalf("want clamped to %d events, got %d", maxListLimit, len(body.Events))
	}
}

func TestDeviceEventsWithoutTelemetry(t *testing.T) {
	obs := observe.New(nil, nil, nil, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/x/events", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rr.Code)
	}
}

func TestDeviceJobs(t *testing.T) {
	k := newTestKernel(t)
	ctx := context.Background()

	res1, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:    "n2",
		BMCEndpoint: "http://fake-bmc",
		Intent:      "first run",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.CancelJob(ctx, res1.Job.ID, "abort"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)

	res2, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:    "n2",
		BMCEndpoint: "http://fake-bmc",
		Intent:      "second run",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:    "other",
		BMCEndpoint: "http://fake-bmc",
		Intent:      "other node",
	})

	s := api.New(config.Config{}, nil).WithPrimitives(k)

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n2/jobs", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		DeviceID string                `json:"device_id"`
		Jobs     []primitives.AgentJob `json:"jobs"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Jobs) != 2 || body.Jobs[0].ID != res2.Job.ID {
		t.Fatalf("want newest-first [%s %s], got %+v", res2.Job.ID, res1.Job.ID, body.Jobs)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n2/jobs?state=canceled", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	body.Jobs = nil
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Jobs) != 1 || body.Jobs[0].ID != res1.Job.ID {
		t.Fatalf("state filter: %+v", body.Jobs)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/unknown/jobs", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	var empty map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &empty); err != nil {
		t.Fatal(err)
	}
	if empty["jobs"] == nil {
		t.Fatal("jobs must be [] not null")
	}
}

func TestDeviceJobsWithoutKernel(t *testing.T) {
	s := api.New(config.Config{}, nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/x/jobs", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rr.Code)
	}
}

func TestDeviceSensors(t *testing.T) {
	store := telemetry.NewMemory()
	ctx := context.Background()
	ts := time.Now().UTC()
	_ = store.WriteSensor(ctx, telemetry.SensorReading{
		DeviceID: "n3", TS: ts, Sensor: "Inlet Temp", Value: new(24.5), Unit: "Cel",
	})
	obs := observe.New(nil, nil, store, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n3/sensors", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	readings, ok := body["sensors"].([]any)
	if !ok || len(readings) != 1 {
		t.Fatalf("sensors: %+v", body["sensors"])
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/unknown/sensors", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	body = nil
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["sensors"] == nil {
		t.Fatal("sensors must be [] not null")
	}
}

func TestDeviceSensorsWithoutTelemetry(t *testing.T) {
	obs := observe.New(nil, nil, nil, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/x/sensors", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rr.Code)
	}
}

func TestDeviceFirmwareAndPolledPower(t *testing.T) {
	store := telemetry.NewMemory()
	ctx := context.Background()
	ts := time.Now().UTC()
	_ = store.WriteFirmware(ctx, telemetry.FirmwareComponent{
		DeviceID: "n4", TS: ts, ID: "Installed-0-BIOS", Name: "BIOS", Version: "1.8.0",
	})
	_ = store.WritePower(ctx, telemetry.PowerReading{DeviceID: "n4", TS: ts, PowerState: "Off"})
	obs := observe.New(nil, nil, store, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n4/inventory/firmware", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	comps, ok := body["firmware"].([]any)
	if !ok || len(comps) != 1 {
		t.Fatalf("firmware: %+v", body["firmware"])
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n4/status", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	var st models.DeviceStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.PowerState != "Off" {
		t.Fatalf("power %+v", st)
	}
}

func assertUpstreamError(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "10.9.8.7") {
		t.Fatalf("response leaked raw internal error detail: %s", rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["error"]; !ok {
		t.Fatalf("missing error field: %s", rr.Body.String())
	}
}

func TestDeviceStatusUpstreamError(t *testing.T) {
	store := erroringTelemetry{Store: telemetry.NewMemory(), events: errBackendDetail}
	obs := observe.New(nil, nil, store, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n5/status", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	assertUpstreamError(t, rr)
}

func TestDeviceEventsUpstreamError(t *testing.T) {
	store := erroringTelemetry{Store: telemetry.NewMemory(), events: errBackendDetail}
	obs := observe.New(nil, nil, store, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n5/events", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	assertUpstreamError(t, rr)
}

func TestDeviceSensorsUpstreamError(t *testing.T) {
	store := erroringTelemetry{Store: telemetry.NewMemory(), sensors: errBackendDetail}
	obs := observe.New(nil, nil, store, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n5/sensors", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	assertUpstreamError(t, rr)
}

func TestDeviceFirmwareUpstreamError(t *testing.T) {
	store := erroringTelemetry{Store: telemetry.NewMemory(), firmware: errBackendDetail}
	obs := observe.New(nil, nil, store, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices/n5/inventory/firmware", http.NoBody)
	s.Handler().ServeHTTP(rr, req)
	assertUpstreamError(t, rr)
}

func TestD2CachedInventoryEndpoints(t *testing.T) {
	store := telemetry.NewMemory()
	ctx := t.Context()
	for _, tc := range []struct {
		kind string
		data map[string]any
	}{
		{"bios", map[string]any{"attributes": map[string]any{"BootMode": "Uefi"}}},
		{"storage", map[string]any{"controllers": []any{map[string]any{"id": "0"}}}},
		{"network", map[string]any{"interfaces": []any{map[string]any{"mac_address": "aa:bb:cc:dd:ee:ff"}}}},
		{"bmc", map[string]any{"firmware_version": "7.10.00"}},
	} {
		if err := store.WriteInventory(ctx, telemetry.InventorySnapshot{
			DeviceID: "inv-1",
			Kind:     tc.kind,
			Data:     tc.data,
		}); err != nil {
			t.Fatal(err)
		}
	}
	obs := observe.New(nil, nil, store, nil)
	s := api.New(config.Config{}, nil).WithObserve(obs)
	h := s.Handler()
	for _, kind := range []string{"bios", "storage", "network", "bmc"} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/devices/inv-1/inventory/"+kind, http.NoBody)
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s code=%d body=%s", kind, rr.Code, rr.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["kind"] != kind || out["device_id"] != "inv-1" || out[kind] == nil {
			t.Fatalf("unexpected %s payload: %+v", kind, out)
		}
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/devices/inv-1/inventory", http.NoBody)
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET inventory index code=%d body=%s", rr.Code, rr.Body.String())
	}
	var index map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &index); err != nil {
		t.Fatal(err)
	}
	bad := httptest.NewRecorder()
	h.ServeHTTP(bad, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/devices/inv-1/inventory/nope", http.NoBody))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid inventory kind code=%d body=%s", bad.Code, bad.Body.String())
	}

	if index["device_id"] != "inv-1" {
		t.Fatalf("inventory index device_id: %+v", index)
	}
	kinds, ok := index["kinds"].([]any)
	if !ok || len(kinds) == 0 {
		t.Fatalf("inventory index kinds: %+v", index["kinds"])
	}
}
