// SPDX-License-Identifier: AGPL-3.0-or-later

// Package federation is the wire protocol shared by shoal hub and shoal relay.
// The relay tails the site over loopback HTTP. It does not open state.db.
package federation

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

const (
	// Subprotocol is the WebSocket subprotocol for the tunnel.
	Subprotocol = "shoal.tunnel.v1"
	// MaxFrame is the largest control frame either side accepts.
	MaxFrame = 8 << 20
	// MaxHTTPBody matches the MCP request cap. The hub buffers a proxied
	// request so it can route on device_id or job_id, then forwards it.
	MaxHTTPBody = 8 << 20
	// DefaultCertTTL is the hub-issued client certificate lifetime.
	DefaultCertTTL = 24 * time.Hour
	// TenantDefault is the only tenant Phase 1 stores.
	TenantDefault = "default"

	FrameRegister    = "register"
	FrameRegisterAck = "register_ack"
	FrameHeartbeat   = "heartbeat"
	FrameEvents      = "events"
	FrameAck         = "ack"
	FrameBundle      = "bundle"
)

// Event is one site causal event as JSON. It matches the site event log
// without importing that package, so the relay does not depend on state.db.
type Event struct {
	Seq      uint64         `json:"seq"`
	TS       time.Time      `json:"ts"`
	DeviceID string         `json:"device_id,omitempty"`
	JobID    string         `json:"job_id,omitempty"`
	Source   string         `json:"source"`
	Type     string         `json:"type"`
	Severity string         `json:"severity"`
	Summary  string         `json:"summary"`
	Data     map[string]any `json:"data,omitempty"`
	SiteID   string         `json:"site_id,omitempty"`
	TenantID string         `json:"tenant_id,omitempty"`
}

// Device is the inventory row the relay copies from GET /v1/devices.
// credential_ref is an opaque handle. Passwords are never on this struct.
type Device struct {
	ID              string   `json:"id"`
	Name            string   `json:"name,omitempty"`
	Serial          string   `json:"serial,omitempty"`
	Vendor          string   `json:"vendor,omitempty"`
	Model           string   `json:"model,omitempty"`
	LifecycleState  string   `json:"lifecycle_state,omitempty"`
	MaintenanceMode bool     `json:"maintenance_mode,omitempty"`
	CleanupPending  bool     `json:"cleanup_pending,omitempty"`
	CredentialRef   string   `json:"credential_ref,omitempty"`
	BMCIP           string   `json:"bmc_ip,omitempty"`
	SiteID          string   `json:"site_id,omitempty"`
	TenantID        string   `json:"tenant_id,omitempty"`
	RegionID        string   `json:"region_id,omitempty"`
	HardwareTags    []string `json:"hardware_tags,omitempty"`
}

// Frame is one JSON line on the tunnel control stream.
type Frame struct {
	Type         string   `json:"type"`
	SiteID       string   `json:"site_id,omitempty"`
	RegionID     string   `json:"region_id,omitempty"`
	TenantID     string   `json:"tenant_id,omitempty"`
	ShoalVersion string   `json:"shoal_version,omitempty"`
	LatestSeq    uint64   `json:"latest_seq,omitempty"`
	Draining     bool     `json:"draining,omitempty"`
	ActiveJobs   int      `json:"active_jobs,omitempty"`
	AckedSeq     uint64   `json:"acked_seq,omitempty"`
	Events       []Event  `json:"events,omitempty"`
	Devices      []Device `json:"devices,omitempty"`
	ID           string   `json:"id,omitempty"`
	Version      string   `json:"version,omitempty"`
	URL          string   `json:"url,omitempty"`
	SHA256       string   `json:"sha256,omitempty"`
	Signature    string   `json:"signature,omitempty"`
}

// HeartbeatFrame always encodes draining, including false.
func HeartbeatFrame(draining bool, activeJobs int, latestSeq uint64) map[string]any {
	return map[string]any{
		"type":        FrameHeartbeat,
		"draining":    draining,
		"active_jobs": activeJobs,
		"latest_seq":  latestSeq,
	}
}

// AckFrame always encodes acked_seq, including zero.
func AckFrame(kind string, seq uint64) map[string]any {
	return map[string]any{
		"type":      kind,
		"acked_seq": seq,
	}
}

// WriteFrame writes one JSON object and a newline.
func WriteFrame(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// ReadFrame reads one JSON line. The line must be at most MaxFrame bytes.
func ReadFrame(r *bufio.Reader) (Frame, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			buf = append(buf, frag...)
		}
		if len(buf) > MaxFrame {
			return Frame{}, fmt.Errorf("federation: frame too large")
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return Frame{}, err
		}
		break
	}
	buf = bytes.TrimSpace(buf)
	if len(buf) == 0 {
		return Frame{}, fmt.Errorf("federation: empty frame")
	}
	var f Frame
	if err := json.Unmarshal(buf, &f); err != nil {
		return Frame{}, fmt.Errorf("federation: frame: %w", err)
	}
	if f.Type == "" {
		return Frame{}, fmt.Errorf("federation: frame type is required")
	}
	return f, nil
}
