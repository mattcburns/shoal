// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
)

func TestCmdAuthAuditAndDeviceLabels(t *testing.T) {
	dir := directory.NewMemory()
	authStore, err := auth.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auditStore := audit.NewMemoryStore(64)
	t.Cleanup(func() { _ = auditStore.Close() })
	authenticator := auth.NewAuthenticator(auth.Config{
		StaticAPIToken: "cli-admin",
		AuthRequired:   true,
		Store:          authStore,
	})
	srv := api.New(config.Config{APIToken: "cli-admin", AuthRequired: true}, nil).
		WithDirectory(dir).
		WithAuth(authStore, authenticator).
		WithAudit(auditStore)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	if rc := cmdAuth([]string{"whoami", "-api", ts.URL, "-token", "cli-admin"}); rc != 0 {
		t.Fatalf("auth whoami rc=%d", rc)
	}
	if rc := cmdAuth([]string{"key", "create", "-api", ts.URL, "-token", "cli-admin", "-name", "k1", "-roles", "viewer", "-selector", "env=lab"}); rc != 0 {
		t.Fatalf("auth key create rc=%d", rc)
	}
	if rc := cmdAuth([]string{"key", "list", "-api", ts.URL, "-token", "cli-admin"}); rc != 0 {
		t.Fatalf("auth key list rc=%d", rc)
	}
	if rc := cmdAuth([]string{"role", "list", "-api", ts.URL, "-token", "cli-admin"}); rc != 0 {
		t.Fatalf("auth role list rc=%d", rc)
	}

	roleFile := filepath.Join(t.TempDir(), "custom-role.json")
	if err := os.WriteFile(roleFile, []byte(`{"id":"lab-reader","permissions":["device:read"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := cmdAuth([]string{"role", "put", "-api", ts.URL, "-token", "cli-admin", "-file", roleFile}); rc != 0 {
		t.Fatalf("auth role put rc=%d", rc)
	}
	if rc := cmdAuth([]string{"role", "delete", "-api", ts.URL, "-token", "cli-admin", "lab-reader"}); rc != 0 {
		t.Fatalf("auth role delete rc=%d", rc)
	}

	mapFile := filepath.Join(t.TempDir(), "oidc-map.json")
	if err := os.WriteFile(mapFile, []byte(`{"id":"gh-ci","claim":"repository","match_value":"org/repo","roles":["viewer"],"scopes":[{"device_selector":{"env":"lab"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := cmdAuth([]string{"oidc-mapping", "put", "-api", ts.URL, "-token", "cli-admin", "-file", mapFile}); rc != 0 {
		t.Fatalf("auth oidc-mapping put rc=%d", rc)
	}
	if rc := cmdAuth([]string{"oidc-mapping", "list", "-api", ts.URL, "-token", "cli-admin"}); rc != 0 {
		t.Fatalf("auth oidc-mapping list rc=%d", rc)
	}
	if rc := cmdAuth([]string{"oidc-mapping", "delete", "-api", ts.URL, "-token", "cli-admin", "gh-ci"}); rc != 0 {
		t.Fatalf("auth oidc-mapping delete rc=%d", rc)
	}

	if rc := cmdDevice([]string{"upsert", "-api", ts.URL, "-token", "cli-admin", "-name", "node-lbl", "-serial", "SN-LBL", "-label", "rack=r1", "-label", "env=lab"}); rc != 0 {
		t.Fatalf("device upsert with labels rc=%d", rc)
	}
	if rc := cmdDevice([]string{"list", "-api", ts.URL, "-token", "cli-admin", "-label", "rack=r1"}); rc != 0 {
		t.Fatalf("device list with label filter rc=%d", rc)
	}
	if rc := cmdDevice([]string{"set-state", "-api", ts.URL, "-token", "cli-admin", "-id", "SN-LBL", "-label", "tier=gold", "-remove-label", "env"}); rc != 0 {
		t.Fatalf("device set-state labels rc=%d", rc)
	}
	if rc := cmdAudit([]string{"query", "-api", ts.URL, "-token", "cli-admin", "-limit", "10"}); rc != 0 {
		t.Fatalf("audit query rc=%d", rc)
	}
}
