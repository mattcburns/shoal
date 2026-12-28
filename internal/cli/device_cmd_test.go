// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

func TestCLIDeviceAndGuidanceCRUD(t *testing.T) {
	dir := directory.NewMemory()
	evStore := eventlog.NewMemoryStore(32)
	defer func() { _ = evStore.Close() }()
	guid, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guid.Save(guidance.Entry{
		ID:   "cli-del-quirk",
		Kind: guidance.KindQuirk,
		Tags: []string{"vendor:dell"},
		Body: "to be deleted",
	}); err != nil {
		t.Fatal(err)
	}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:  t.TempDir(),
		Events:   evStore,
		Guidance: guid,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{}, nil).WithDirectory(dir).WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	code, out, errOut := runCLI(t, "device", "upsert", "-api", ts.URL, "-name", "r750-cli", "-serial", "SN-CLI-1", "-vendor", "Dell")
	if code != 0 {
		t.Fatalf("device upsert failed code=%d err=%s", code, errOut)
	}
	var dev models.DeviceIdentity
	if err := json.Unmarshal([]byte(out), &dev); err != nil || dev.ID == "" {
		t.Fatalf("decode upsert: err=%v out=%s", err, out)
	}
	if code, out, errOut = runCLI(t, "device", "list", "-api", ts.URL); code != 0 || !strings.Contains(out, dev.ID) {
		t.Fatalf("device list failed code=%d err=%s out=%s", code, errOut, out)
	}
	if code, out, errOut = runCLI(t, "device", "list", "-api", ts.URL, "-limit", "1"); code != 0 || !strings.Contains(out, `"devices"`) {
		t.Fatalf("device list -limit failed code=%d err=%s out=%s", code, errOut, out)
	}
	if code, out, errOut = runCLI(t, "device", "get", "-api", ts.URL, "-id", dev.ID); code != 0 || !strings.Contains(out, "r750-cli") {
		t.Fatalf("device get failed code=%d err=%s out=%s", code, errOut, out)
	}
	if code, out, errOut = runCLI(t, "device", "set-state", "-api", ts.URL, "-id", dev.ID, "-state", "available", "-maintenance", "true", "-maintenance-reason", "testing"); code != 0 || !strings.Contains(out, `"maintenance_mode": true`) {
		t.Fatalf("device set-state failed code=%d err=%s out=%s", code, errOut, out)
	}
	if code, _, errOut = runCLI(t, "device", "delete", "-api", ts.URL, "-id", dev.ID); code != 0 {
		t.Fatalf("device delete failed code=%d err=%s", code, errOut)
	}
	if code, _, _ = runCLI(t, "device", "get", "-api", ts.URL, "-id", dev.ID); code != 2 {
		t.Fatalf("expected exit 2 for deleted device, got %d", code)
	}
	if code, _, errOut = runCLI(t, "guidance", "delete", "-api", ts.URL, "-id", "cli-del-quirk"); code != 0 {
		t.Fatalf("guidance delete failed code=%d err=%s", code, errOut)
	}
	if code, _, _ = runCLI(t, "guidance", "delete", "-api", ts.URL, "-id", "cli-del-quirk"); code != 2 {
		t.Fatalf("expected exit 2 for deleted guidance, got %d", code)
	}
}
