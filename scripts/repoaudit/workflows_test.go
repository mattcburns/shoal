// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditWorkflowFile(t *testing.T) {
	tests := []struct {
		name      string
		yaml      string
		wantCount int
		wantSub   string
	}{
		{
			name: "valid zizmor with security-events write",
			yaml: `name: CI
permissions: {}
jobs:
  hygiene:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      security-events: write
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
      - name: Run zizmor
        uses: zizmorcore/zizmor-action@1b4550e929643b8b26a62303c6bd64814271a4f1
        with:
          online-audits: "false"
`,
			wantCount: 0,
		},
		{
			name: "valid zizmor with advanced-security disabled",
			yaml: `name: CI
permissions: {}
jobs:
  hygiene:
    runs-on: ubuntu-latest
    permissions:
      contents: read
    steps:
      - uses: zizmorcore/zizmor-action@1b4550e929643b8b26a62303c6bd64814271a4f1
        with:
          advanced-security: "false"
`,
			wantCount: 0,
		},
		{
			name: "zizmor missing security-events write",
			yaml: `name: CI
permissions: {}
jobs:
  hygiene:
    runs-on: ubuntu-latest
    permissions:
      contents: read
    steps:
      - name: Run zizmor
        uses: zizmorcore/zizmor-action@1b4550e929643b8b26a62303c6bd64814271a4f1
`,
			wantCount: 1,
			wantSub:   "permissions.security-events: write",
		},
		{
			name: "upload-sarif missing security-events write",
			yaml: `name: Scan
permissions: {}
jobs:
  scan:
    runs-on: ubuntu-latest
    permissions:
      contents: read
    steps:
      - uses: github/codeql-action/upload-sarif@536ab0cf61cdc964bbc218ac93b5274e7c297b2c
        with:
          sarif_file: results.sarif
`,
			wantCount: 1,
			wantSub:   "github/codeql-action/upload-sarif",
		},
		{
			name: "codeql analyze missing security-events write",
			yaml: `name: CodeQL
permissions: {}
jobs:
  analyze:
    runs-on: ubuntu-latest
    permissions:
      contents: read
    steps:
      - uses: github/codeql-action/analyze@536ab0cf61cdc964bbc218ac93b5274e7c297b2c
`,
			wantCount: 1,
			wantSub:   "github/codeql-action/analyze",
		},
		{
			name: "scorecard publish_results missing id-token write",
			yaml: `name: Scorecard
permissions: {}
jobs:
  analysis:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      security-events: write
    steps:
      - uses: ossf/scorecard-action@23f22cd43608bae7a1f1fa2603d7314dee9538a5
        with:
          publish_results: true
`,
			wantCount: 1,
			wantSub:   "permissions.id-token: write",
		},
		{
			name: "scorecard with id-token write passes",
			yaml: `name: Scorecard
permissions: {}
jobs:
  analysis:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      id-token: write
      security-events: write
    steps:
      - uses: ossf/scorecard-action@23f22cd43608bae7a1f1fa2603d7314dee9538a5
        with:
          publish_results: true
`,
			wantCount: 0,
		},
		{
			name: "unpinned action tag fails",
			yaml: `name: CI
permissions: {}
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@v4
`,
			wantCount: 1,
			wantSub:   "full 40-character lowercase hex commit SHA",
		},
		{
			name: "local and docker uses allowed",
			yaml: `name: CI
permissions: {}
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: read
    steps:
      - uses: ./actions/local
      - uses: docker://alpine:3.20
`,
			wantCount: 0,
		},
		{
			name: "top-level write permission fails",
			yaml: `name: CI
permissions:
  contents: write
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
`,
			wantCount: 1,
			wantSub:   "top-level permissions must not grant contents: write",
		},
		{
			name: "top-level write-all fails",
			yaml: `name: CI
permissions: write-all
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
`,
			wantCount: 1,
			wantSub:   "top-level permissions must not grant write-all",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := auditWorkflowFile(".github/workflows/test.yml", []byte(tc.yaml))
			if len(got) != tc.wantCount {
				t.Fatalf("got %d violations %v, want %d", len(got), got, tc.wantCount)
			}
			if tc.wantSub != "" && !strings.Contains(got[0].reason, tc.wantSub) {
				t.Fatalf("violation %q missing substring %q", got[0].reason, tc.wantSub)
			}
		})
	}
}

func TestAuditWorkflowsMissingDir(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer func() { _ = root.Close() }()

	got, err := auditWorkflows(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected no violations, got %v", got)
	}
}

func TestAuditWorkflowsRealRepo(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		t.Fatalf("open repo root: %v", err)
	}
	defer func() { _ = root.Close() }()

	got, err := auditWorkflows(root)
	if err != nil {
		t.Fatalf("auditWorkflows: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected no violations in repo workflows, got %v", got)
	}
}
