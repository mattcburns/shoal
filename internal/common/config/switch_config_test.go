// SPDX-License-Identifier: AGPL-3.0-or-later

package config_test

import (
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/config"
)

func TestSwitchProfileDefaultsAndOverrides(t *testing.T) {
	t.Setenv("SHOAL_STORAGE_PROFILE", "switch")
	t.Setenv("SHOAL_TELEMETRY_STORE", "")
	t.Setenv("SHOAL_MAX_CONCURRENT_POLLS", "")
	t.Setenv("SHOAL_TRACE_RING_SIZE", "")
	t.Setenv("SHOAL_PASSTHROUGH_BUFFER_MB", "")
	t.Setenv("SHOAL_HTTP_VRF", "vrf-ctrl")
	t.Setenv("SHOAL_ISO_HTTP_ADDR", ":8089")
	t.Setenv("SHOAL_ISO_HTTP_VRF", "mgmt")
	t.Setenv("SHOAL_BMC_VRF", "mgmt")
	t.Setenv("SHOAL_ARTIFACT_VRF", "vrf-art")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.StorageProfile != "switch" {
		t.Fatalf("StorageProfile=%q, want switch", cfg.StorageProfile)
	}
	if cfg.TelemetryStore != "sqlite" {
		t.Fatalf("TelemetryStore=%q, want sqlite", cfg.TelemetryStore)
	}
	if cfg.MaxConcurrentPolls != 8 {
		t.Fatalf("MaxConcurrentPolls=%d, want 8", cfg.MaxConcurrentPolls)
	}
	if cfg.TraceRingSize != 50 {
		t.Fatalf("TraceRingSize=%d, want 50", cfg.TraceRingSize)
	}
	if cfg.PassthroughBufferMB != 4 {
		t.Fatalf("PassthroughBufferMB=%d, want 4", cfg.PassthroughBufferMB)
	}

	t.Setenv("SHOAL_TELEMETRY_STORE", "memory")
	t.Setenv("SHOAL_MAX_CONCURRENT_POLLS", "16")
	t.Setenv("SHOAL_TRACE_RING_SIZE", "120")
	t.Setenv("SHOAL_PASSTHROUGH_BUFFER_MB", "8")
	cfg, err = config.Load()
	if err != nil {
		t.Fatalf("Load overrides: %v", err)
	}
	if cfg.TelemetryStore != "memory" || cfg.MaxConcurrentPolls != 16 || cfg.TraceRingSize != 120 || cfg.PassthroughBufferMB != 8 {
		t.Fatalf("unexpected overrides: telem=%s polls=%d trace=%d buf=%d", cfg.TelemetryStore, cfg.MaxConcurrentPolls, cfg.TraceRingSize, cfg.PassthroughBufferMB)
	}
}

func TestSwitchProfileValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "bad profile",
			env:  map[string]string{"SHOAL_STORAGE_PROFILE": "flash"},
			want: "SHOAL_STORAGE_PROFILE",
		},
		{
			name: "bad telemetry store",
			env:  map[string]string{"SHOAL_TELEMETRY_STORE": "file"},
			want: "SHOAL_TELEMETRY_STORE",
		},
		{
			name: "buffer too large",
			env:  map[string]string{"SHOAL_PASSTHROUGH_BUFFER_MB": "128"},
			want: "SHOAL_PASSTHROUGH_BUFFER_MB",
		},
		{
			name: "buffer zero",
			env:  map[string]string{"SHOAL_PASSTHROUGH_BUFFER_MB": "0"},
			want: "SHOAL_PASSTHROUGH_BUFFER_MB",
		},
		{
			name: "bad polls",
			env:  map[string]string{"SHOAL_MAX_CONCURRENT_POLLS": "0"},
			want: "SHOAL_MAX_CONCURRENT_POLLS",
		},
		{
			name: "iso vrf without addr",
			env:  map[string]string{"SHOAL_ISO_HTTP_VRF": "mgmt", "SHOAL_ISO_HTTP_ADDR": ""},
			want: "SHOAL_ISO_HTTP_ADDR",
		},
		{
			name: "bad vrf name",
			env:  map[string]string{"SHOAL_BMC_VRF": "invalid/vrf"},
			want: "SHOAL_BMC_VRF",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SHOAL_STORAGE_PROFILE", "")
			t.Setenv("SHOAL_TELEMETRY_STORE", "")
			t.Setenv("SHOAL_PASSTHROUGH_BUFFER_MB", "")
			t.Setenv("SHOAL_MAX_CONCURRENT_POLLS", "")
			t.Setenv("SHOAL_ISO_HTTP_VRF", "")
			t.Setenv("SHOAL_ISO_HTTP_ADDR", "")
			t.Setenv("SHOAL_BMC_VRF", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := config.Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
