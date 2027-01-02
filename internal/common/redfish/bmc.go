// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"fmt"
	"io"
)

type BMC interface {
	Open(ctx context.Context) error
	Close(ctx context.Context) error
	ServiceRoot(ctx context.Context) (ServiceRoot, error)
	ListSystems(ctx context.Context) ([]SystemInfo, error)
	GetSystem(ctx context.Context, systemID string) (SystemInfo, error)
	GetBoot(ctx context.Context, systemID string) (BootInfo, error)
	SetBootOverrideOnceCD(ctx context.Context, systemID string) error
	SetBootOverrideOncePXE(ctx context.Context, systemID string) error
	ClearBootOverride(ctx context.Context, systemID string) error
	ListVirtualMedia(ctx context.Context, systemID string) ([]VirtualMedia, error)
	InsertVirtualMedia(ctx context.Context, mediaURI, imageURL string) error
	EjectVirtualMedia(ctx context.Context, mediaURI string) error
	Power(ctx context.Context, systemID, resetType string) error
	Reset(ctx context.Context, systemID, resetType string) error
	CleanupMediaAndBoot(ctx context.Context, systemID string) error
	ListSEL(ctx context.Context, systemID string, opts SELOptions) ([]SELEntry, error)
	ListSensors(ctx context.Context, systemID string) ([]SensorSample, error)
	ListFirmware(ctx context.Context) ([]FirmwareComponent, error)
	CaptureScreenshot(ctx context.Context, systemID string, kind ScreenshotKind) (Screenshot, error)
	OpenSOL(ctx context.Context, systemID string) (SOLStream, error)
}

type Factory func(cfg Config) (BMC, error)

type BIOSSetupBootClient interface {
	SetBootOverrideOnceBIOSSetup(ctx context.Context, systemID string) error
}

type SOLConnectKind string

const (
	SOLConnectWebSocket SOLConnectKind = "websocket"
	SOLConnectSSH       SOLConnectKind = "ssh"
	SOLConnectIPMI      SOLConnectKind = "ipmi"
)

type SOLStream struct {
	io.ReadCloser
	Writer io.Writer
	Vendor VendorID
	Kind   SOLConnectKind
	Debug  []CaptureDebugStep
}

func (s SOLStream) Write(p []byte) (int, error) {
	if s.Writer != nil {
		return s.Writer.Write(p)
	}
	if w, ok := s.ReadCloser.(io.Writer); ok {
		return w.Write(p)
	}
	return 0, fmt.Errorf("redfish: SOL stream (%s) does not support outbound writes", s.Kind)
}

type SOLUnsupportedError struct {
	Vendor       VendorID
	ConnectTypes []string
	Debug        []CaptureDebugStep
}

func (e *SOLUnsupportedError) Error() string {
	return fmt.Sprintf("redfish: SOL unsupported for vendor %q (connect types: %v)\n%s",
		e.Vendor, e.ConnectTypes, formatDebug(e.Debug))
}
