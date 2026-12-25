// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixtureFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAuditParityPassesOnLiveRepo(t *testing.T) {
	osRoot, err := os.OpenRoot("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = osRoot.Close() }()
	vs, err := auditParity(osRoot)
	if err != nil {
		t.Fatalf("auditParity: %v", err)
	}
	if len(vs) != 0 {
		for _, v := range vs {
			t.Errorf("%s", v.String())
		}
		t.Fatalf("expected 0 parity violations, got %d", len(vs))
	}
}

func TestAuditParityCatchesDrift(t *testing.T) {
	dir := t.TempDir()
	writeFixtureFile(t, dir, "internal/api/server.go", `// SPDX-License-Identifier: AGPL-3.0-or-later

package api

func routes(mux muxLike) {
	mux.HandleFunc("GET /v1/widgets", nil)
	mux.HandleFunc("POST /v1/widgets", nil)
	mux.HandleFunc("GET /v1/widgets/{id}", nil)
}
`)
	writeFixtureFile(t, dir, "internal/primitives/spec.go", `// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

type PrimitiveSpec struct {
	Name       string
	CLI        string
	HTTPMethod string
	HTTPPath   string
}

func Catalog() []PrimitiveSpec {
	return []PrimitiveSpec{
		{Name: "widget.list", CLI: "shoal widget list", HTTPMethod: "GET", HTTPPath: "/v1/widgets"},
		{Name: "widget.ghost", CLI: "shoal widget bogus", HTTPMethod: "GET", HTTPPath: "/v1/missing"},
	}
}
`)
	writeFixtureFile(t, dir, "internal/cli/cli.go", `// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

func Run(args []string) int {
	switch args[0] {
	case "widget":
		return cmdWidget(args[1:])
	}
	return 0
}

func printUsage() string {
	return "Commands:\n  widget list\n"
}

func cmdWidget(args []string) int {
	switch args[0] {
	case "list":
		return 0
	case "create":
		return 0
	}
	return 0
}
`)
	writeFixtureFile(t, dir, "internal/common/config/config.go", `// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import "os"

func Load() string {
	return os.Getenv("SHOAL_UNDOCUMENTED_FLAG")
}
`)
	writeFixtureFile(t, dir, "docs/api.md", "# API\n- GET /v1/widgets\n")
	writeFixtureFile(t, dir, "README.md", "# Shoal\n")

	osRoot, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = osRoot.Close() }()

	vs, err := auditParity(osRoot)
	if err != nil {
		t.Fatalf("auditParity: %v", err)
	}

	joined := make([]string, 0, len(vs))
	for _, v := range vs {
		joined = append(joined, v.reason)
	}
	all := strings.Join(joined, "\n")

	for _, want := range []string{
		`API route "POST /v1/widgets" missing from internal/primitives/spec.go Catalog()`,
		`API route path "/v1/widgets/{id}" missing from docs/api.md`,
		`Catalog() entry "widget.ghost" references unregistered API route "GET /v1/missing"`,
		`CLI subcommand "widget" "create" missing from printUsage()`,
		`CLI command "widget create" missing from Catalog()`,
		`Catalog() entry "widget.ghost" references unknown CLI verb "bogus" for command "widget"`,
		`SHOAL_* env var "SHOAL_UNDOCUMENTED_FLAG" is not documented in README.md`,
		`resource collection "/v1/widgets" missing CRUD verb(s): DELETE`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("expected violation containing %q, got:\n%s", want, all)
		}
	}
}
