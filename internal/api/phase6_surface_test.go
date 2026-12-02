// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestCreateDeviceWithIdentityAndGuestNet(t *testing.T) {
	dirStore := directory.NewMemory()
	srv := New(config.Config{}, slog.Default()).WithDirectory(dirStore)

	// Valid device with SMBIOS UUID, MACs, and static GuestNet.
	body := `{
		"name": "rack1-u10",
		"serial": "SN-NET-1",
		"bmc_ip": "192.0.2.90",
		"smbios_uuid": "11111111-AAAA-BBBB-CCCC-222222222222",
		"macs": ["AA-BB-CC-DD-EE-FF"],
		"guest_net": {
			"mode": "static",
			"address": "10.20.30.40/24",
			"gateway": "10.20.30.1",
			"vlan": 100
		}
	}`
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/devices", strings.NewReader(body)))
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST /v1/devices: want 201, got %d (%s)", rr.Code, rr.Body.String())
	}
	var created models.DeviceIdentity
	if err := json.NewDecoder(rr.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.SMBIOSUUID != "11111111-aaaa-bbbb-cccc-222222222222" || len(created.MACs) != 1 || created.MACs[0] != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("expected normalized identity fields, got %+v", created)
	}
	if created.GuestNet == nil || created.GuestNet.Address != "10.20.30.40/24" || created.GuestNet.VLAN != 100 {
		t.Fatalf("unexpected guest_net: %+v", created.GuestNet)
	}

	// Invalid GuestNet CIDR -> 400.
	badBody := `{
		"name": "rack1-u11",
		"serial": "SN-NET-2",
		"guest_net": { "mode": "static", "address": "not-a-cidr" }
	}`
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/devices", strings.NewReader(badBody)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid guest_net: want 400, got %d", rr.Code)
	}
}

func TestRESTAndMCPGuestBootLiveValidationAndToolCount(t *testing.T) {
	ctx := context.Background()
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:      t.TempDir(),
		Events:       eventlog.NewMemoryStore(64),
		GuestBaseURL: "https://10.0.0.5:8080",
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:        "dev-p6",
		BMCEndpoint:     "https://192.0.2.91",
		BMCUsername:     "admin",
		BMCPassword:     "pass",
		Intent:          "inspect",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(config.Config{}, slog.Default()).WithPrimitives(k)

	// 1. REST POST /v1/agent/jobs/{id}/guest/boot-live rejects invalid CIDR with 400.
	rr := httptest.NewRecorder()
	reqBody := `{"boot_delivery":"virtual_media","guest_transport":"http","net":{"mode":"static","address":"invalid"}}`
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/agent/jobs/"+started.Job.ID+"/guest/boot-live", strings.NewReader(reqBody)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("REST invalid net CIDR: want 400, got %d (%s)", rr.Code, rr.Body.String())
	}

	// 2. MCP tools/list still exposes exactly 16 curated tools, and guest_boot_live schema has boot_delivery/guest_transport/net.
	if len(srv.mcpTools) != 16 {
		t.Fatalf("expected exactly 16 curated MCP tools, got %d", len(srv.mcpTools))
	}
	tool, ok := srv.mcpToolsByName["guest_boot_live"]
	if !ok {
		t.Fatalf("guest_boot_live tool missing")
	}
	props, _ := tool.InputSchema["properties"].(map[string]any)
	for _, field := range []string{"boot_delivery", "guest_transport", "net"} {
		if _, exists := props[field]; !exists {
			t.Fatalf("MCP guest_boot_live schema missing property %q", field)
		}
	}

	// 3. MCP tools/call guest_boot_live with invalid CIDR returns isError + invalid_argument.
	rpcCall, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "guest_boot_live",
			"arguments": map[string]any{
				"job_id":          started.Job.ID,
				"boot_delivery":   "virtual_media",
				"guest_transport": "http",
				"net": map[string]any{
					"mode":    "static",
					"address": "bad-cidr",
				},
			},
		},
	})
	rr = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(rpcCall))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("MCP tools/call HTTP status: want 200, got %d (%s)", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"isError":true`) || !strings.Contains(rr.Body.String(), "net.address") {
		t.Fatalf("expected MCP error with net.address detail, got: %s", rr.Body.String())
	}
}
