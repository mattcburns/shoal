// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
)

// Fake is an in-memory BMC for unit tests (no network).
type Fake struct {
	mu sync.Mutex

	OpenErr    error
	Systems    []SystemInfo
	Boot       map[string]BootInfo     // systemID -> boot
	Media      map[string]VirtualMedia // URI -> media
	PowerCalls []string
	// InsertedImage tracks last insert per media URI.
	InsertedImage map[string]string

	// FailNextCleanup forces CleanupMediaAndBoot to fail once.
	FailNextCleanup bool

	// SEL and Sensors are returned by ListSEL / ListSensors (Phase 4 Observe).
	SEL      []SELEntry
	Sensors  []SensorSample
	Firmware []FirmwareComponent
	// ListSELErr / ListSensorsErr / ListFirmwareErr force errors when set.
	ListSELErr      error
	ListSensorsErr  error
	ListFirmwareErr error

	// Screenshot is returned by CaptureScreenshot when set.
	Screenshot    *Screenshot
	ScreenshotErr error

	// SOLStream / SOLErr are returned by OpenSOL when set.
	SOLStream SOLStream
	SOLErr    error

	// RejectPowerCycle makes ComputerSystem.Reset of PowerCycle return HTTP 400
	// without changing power state. Kernel fallback then uses Reset.
	RejectPowerCycle bool

	// Account password updates (SetAccountPassword). AccountPass is test-only.
	FailAccount  bool
	AccountID    string
	AccountUser  string
	AccountPass  string
	AccountCalls int

	// Firmware pushes. PushedData is the streamed image.
	PushErr       error
	PushTaskURI   string
	PushedName    string
	PushedData    []byte
	PushedTargets []string
}

// NewFake returns a Fake with one system and one CD virtual media slot.
func NewFake() *Fake {
	return &Fake{
		Systems: []SystemInfo{{
			ID: "1", Name: "System.1", PowerState: "Off", ODataID: "/redfish/v1/Systems/1",
		}},
		Boot: map[string]BootInfo{
			"1": {OverrideEnabled: "Disabled", OverrideTarget: "None"},
		},
		Media: map[string]VirtualMedia{
			"/redfish/v1/Managers/1/VirtualMedia/Cd": {
				URI: "/redfish/v1/Managers/1/VirtualMedia/Cd", Name: "Cd", ID: "Cd", SupportsCD: true,
			},
		},
		InsertedImage: make(map[string]string),
	}
}

// NewFakeDualCD returns a Fake with two CD-capable Virtual Media slots (M3 second_media tests).
func NewFakeDualCD() *Fake {
	f := NewFake()
	f.Media["/redfish/v1/Managers/1/VirtualMedia/Cd2"] = VirtualMedia{
		URI: "/redfish/v1/Managers/1/VirtualMedia/Cd2", Name: "Cd2", ID: "Cd2", SupportsCD: true,
	}
	return f
}

// InsertedImages returns a copy of media URI → image URL (test helper).
func (f *Fake) InsertedImages() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(f.InsertedImage))
	for k, v := range f.InsertedImage {
		out[k] = v
	}
	return out
}

func (f *Fake) Open(_ context.Context) error  { return f.OpenErr }
func (f *Fake) Close(_ context.Context) error { return nil }

func (f *Fake) ServiceRoot(_ context.Context) (ServiceRoot, error) {
	return ServiceRoot{Name: "Fake", RedfishVersion: "1.0"}, nil
}

func (f *Fake) ListSystems(_ context.Context) ([]SystemInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]SystemInfo, len(f.Systems))
	copy(out, f.Systems)
	return out, nil
}

func (f *Fake) GetSystem(_ context.Context, systemID string) (SystemInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.Systems {
		if systemID == "" || s.ID == systemID || s.Name == systemID {
			return s, nil
		}
	}
	return SystemInfo{}, fmt.Errorf("fake: system not found")
}

func (f *Fake) GetBoot(_ context.Context, systemID string) (BootInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if systemID == "" {
		systemID = "1"
	}
	b, ok := f.Boot[systemID]
	if !ok {
		return BootInfo{}, fmt.Errorf("fake: no boot for %s", systemID)
	}
	return b, nil
}

func (f *Fake) SetBootOverrideOnceCD(_ context.Context, systemID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if systemID == "" {
		systemID = "1"
	}
	f.Boot[systemID] = BootInfo{OverrideEnabled: "Once", OverrideTarget: "Cd"}
	return nil
}

func (f *Fake) ClearBootOverride(_ context.Context, systemID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if systemID == "" {
		systemID = "1"
	}
	f.Boot[systemID] = BootInfo{OverrideEnabled: "Disabled", OverrideTarget: "None"}
	return nil
}

func (f *Fake) ListVirtualMedia(_ context.Context, _ string) ([]VirtualMedia, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]VirtualMedia, 0, len(f.Media))
	for _, m := range f.Media {
		out = append(out, m)
	}
	return out, nil
}

func (f *Fake) InsertVirtualMedia(_ context.Context, mediaURI, imageURL string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.Media[mediaURI]
	if !ok {
		return fmt.Errorf("fake: media not found")
	}
	m.Inserted = true
	m.Image = imageURL
	f.Media[mediaURI] = m
	f.InsertedImage[mediaURI] = imageURL
	return nil
}

func (f *Fake) EjectVirtualMedia(_ context.Context, mediaURI string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.Media[mediaURI]
	if !ok {
		return fmt.Errorf("fake: media not found")
	}
	m.Inserted = false
	m.Image = ""
	f.Media[mediaURI] = m
	delete(f.InsertedImage, mediaURI)
	return nil
}

func (f *Fake) Power(_ context.Context, systemID, resetType string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	rt := resetType
	if rt == "On" {
		for _, s := range f.Systems {
			if (systemID == "" || s.ID == systemID) && strings.EqualFold(s.PowerState, "On") {
				rt = "ForceRestart"
				break
			}
		}
	}
	return f.resetLocked(systemID, rt)
}

func (f *Fake) Reset(_ context.Context, systemID, resetType string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.RejectPowerCycle && strings.EqualFold(resetType, "PowerCycle") {
		f.PowerCalls = append(f.PowerCalls, "PowerCycle")
		return fmt.Errorf("%w: %q", ErrResetUnsupported, resetType)
	}
	return f.resetLocked(systemID, resetType)
}

// SetAccountPassword records the new password. FailAccount returns a password-free error.
func (f *Fake) SetAccountPassword(_ context.Context, accountID, username, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.AccountCalls++
	if f.FailAccount {
		return fmt.Errorf("redfish: set account password: HTTP 400")
	}
	f.AccountID = accountID
	f.AccountUser = username
	f.AccountPass = password
	return nil
}

// PushFirmware reads the image to completion and returns a task URI.
func (f *Fake) PushFirmware(_ context.Context, body io.Reader, _ int64, filename string, targets []string) (string, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.PushErr != nil {
		return "", f.PushErr
	}
	f.PushedName = filename
	f.PushedData = data
	f.PushedTargets = append([]string(nil), targets...)
	uri := f.PushTaskURI
	if uri == "" {
		uri = "/redfish/v1/TaskService/Tasks/1"
	}
	return uri, nil
}

func (f *Fake) resetLocked(systemID, resetType string) error {
	f.PowerCalls = append(f.PowerCalls, resetType)
	state := "On"
	switch resetType {
	case "ForceOff", "GracefulShutdown":
		state = "Off"
	}
	for i, s := range f.Systems {
		if systemID == "" || s.ID == systemID {
			s.PowerState = state
			f.Systems[i] = s
		}
	}
	return nil
}

func (f *Fake) CleanupMediaAndBoot(ctx context.Context, systemID string) error {
	f.mu.Lock()
	if f.FailNextCleanup {
		f.FailNextCleanup = false
		f.mu.Unlock()
		return fmt.Errorf("fake: cleanup failed")
	}
	f.mu.Unlock()
	vms, _ := f.ListVirtualMedia(ctx, systemID)
	for _, vm := range vms {
		if vm.Inserted {
			_ = f.EjectVirtualMedia(ctx, vm.URI)
		}
	}
	return f.ClearBootOverride(ctx, systemID)
}

func (f *Fake) ListSEL(_ context.Context, _ string, opts SELOptions) ([]SELEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ListSELErr != nil {
		return nil, f.ListSELErr
	}
	out := make([]SELEntry, 0, len(f.SEL))
	for _, e := range f.SEL {
		if !opts.Since.IsZero() && !e.Created.IsZero() && e.Created.Before(opts.Since) {
			continue
		}
		out = append(out, e)
	}
	max := opts.MaxEntries
	if max <= 0 {
		max = 200
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

func (f *Fake) ListFirmware(_ context.Context) ([]FirmwareComponent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ListFirmwareErr != nil {
		return nil, f.ListFirmwareErr
	}
	out := make([]FirmwareComponent, len(f.Firmware))
	copy(out, f.Firmware)
	return out, nil
}

func (f *Fake) ListSensors(_ context.Context, _ string) ([]SensorSample, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ListSensorsErr != nil {
		return nil, f.ListSensorsErr
	}
	out := make([]SensorSample, len(f.Sensors))
	copy(out, f.Sensors)
	for i := range out {
		if !out[i].HasReading && out[i].Note == "" {
			out[i].HasReading = true
		}
	}
	return out, nil
}

func (f *Fake) CaptureScreenshot(_ context.Context, _ string, kind ScreenshotKind) (Screenshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ScreenshotErr != nil {
		return Screenshot{
			Kind: kind,
			Debug: []CaptureDebugStep{{
				Phase: "fake", OK: false, Message: f.ScreenshotErr.Error(),
			}},
		}, f.ScreenshotErr
	}
	if f.Screenshot != nil {
		s := *f.Screenshot
		if s.Kind == "" {
			s.Kind = kind
		}
		return s, nil
	}
	return Screenshot{
		Kind: kind,
		Debug: []CaptureDebugStep{{
			Phase: "fake", OK: false,
			Message: "fake BMC has no screenshot (set Fake.Screenshot for tests)",
		}},
	}, fmt.Errorf("fake: screenshot not configured")
}

func (f *Fake) OpenSOL(_ context.Context, _ string) (SOLStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SOLErr != nil {
		return SOLStream{}, f.SOLErr
	}
	if f.SOLStream.ReadCloser == nil {
		return SOLStream{}, fmt.Errorf("fake: SOL not configured (set Fake.SOLStream for tests)")
	}
	return f.SOLStream, nil
}

// NewFakeSOLLines returns a SOLStream that yields the given lines (each
// newline-terminated) from an in-memory reader — a test helper for OpenSOL
// consumers that don't need to drive a live io.Pipe.
func NewFakeSOLLines(kind SOLConnectKind, lines ...string) SOLStream {
	return SOLStream{
		ReadCloser: io.NopCloser(strings.NewReader(strings.Join(lines, "\n") + "\n")),
		Kind:       kind,
	}
}

// NewFakeSOLReadWrite constructs a full-duplex SOLStream backed by r and w for tests.
func NewFakeSOLReadWrite(kind SOLConnectKind, r io.ReadCloser, w io.Writer) SOLStream {
	return SOLStream{
		ReadCloser: r,
		Writer:     w,
		Kind:       kind,
	}
}

// MediaInserted reports whether any media is inserted (test helper).
func (f *Fake) MediaInserted() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.Media {
		if m.Inserted {
			return true
		}
	}
	return false
}

// BootCleared reports whether boot override is disabled on system 1.
func (f *Fake) BootCleared() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.Boot["1"]
	return b.OverrideEnabled == "Disabled"
}

var _ BMC = (*Fake)(nil)
