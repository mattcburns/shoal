// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestAuditErrorHandlingFile(t *testing.T) {
	src := `package api

import "strings"

func bad(err error) bool {
	return strings.Contains(err.Error(), "cursor")
}

func badWrite(w int) {
	writeJSON(w, 400, map[string]any{"error": "nope"})
}

func goodWrite(w int) {
	writeJSON(w, 400, map[string]any{"code": "validation_error", "error": "nope"})
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "internal/api/sample.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	vs := auditErrorHandlingFile(fset, "internal/api/sample.go", file)
	if len(vs) != 2 {
		t.Fatalf("got %d violations %v, want 2", len(vs), vs)
	}
	if !strings.Contains(vs[0].reason, "strings.Contains") {
		t.Fatalf("unexpected first violation: %v", vs[0])
	}
	if !strings.Contains(vs[1].reason, `"code"`) {
		t.Fatalf("unexpected second violation: %v", vs[1])
	}
}
