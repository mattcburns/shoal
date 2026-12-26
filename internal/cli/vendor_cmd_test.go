// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

func TestCmdVendorCRUDAndValidate(t *testing.T) {
	reg, err := profiles.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{}, nil).WithVendors(reg)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	profPath := filepath.Join(t.TempDir(), "cisco-imc.json")
	profJSON := `{"schema_version":1,"id":"cisco-imc","version":"1.0.0","priority":100,"match":{"manufacturer_any":["cisco"]}}`
	if err := os.WriteFile(profPath, []byte(profJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	if rc := cmdVendor([]string{"validate", "-local", "-file", profPath}); rc != 0 {
		t.Fatalf("validate -local rc=%d", rc)
	}
	if rc := cmdVendor([]string{"validate", "-api", ts.URL, "-file", profPath}); rc != 0 {
		t.Fatalf("validate online rc=%d", rc)
	}
	if rc := cmdVendor([]string{"schema", "-api", ts.URL, "-json"}); rc != 0 {
		t.Fatalf("schema rc=%d", rc)
	}
	if rc := cmdVendor([]string{"list", "-api", ts.URL, "-layer", "0", "-json"}); rc != 0 {
		t.Fatalf("list rc=%d", rc)
	}
	if rc := cmdVendor([]string{"put", "-api", ts.URL, "-file", profPath, "-json"}); rc != 0 {
		t.Fatalf("put rc=%d", rc)
	}
	if rc := cmdVendor([]string{"get", "-api", ts.URL, "-id", "cisco-imc", "-json"}); rc != 0 {
		t.Fatalf("get rc=%d", rc)
	}
	if rc := cmdVendor([]string{"match", "-api", ts.URL, "-manufacturer", "Cisco Systems Inc.", "-oem", "Cisco", "-json"}); rc != 0 {
		t.Fatalf("match rc=%d", rc)
	}
	if rc := cmdVendor([]string{"delete", "-api", ts.URL, "-id", "cisco-imc", "-json"}); rc != 0 {
		t.Fatalf("delete rc=%d", rc)
	}
	if rc := cmdVendor([]string{"delete", "-api", ts.URL, "-id", "dell-idrac"}); rc == 0 {
		t.Fatal("expected non-zero exit deleting builtin profile")
	}
}
