// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"slices"
	"strings"
)

func checkOpenAPIParity(osRoot *os.Root, routes []apiRoute) ([]violation, error) {
	raw, err := osRoot.ReadFile("docs/openapi.json")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var doc struct {
		OpenAPI string                    `json:"openapi"`
		Paths   map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return []violation{{
			file:   "docs/openapi.json",
			line:   1,
			col:    1,
			reason: fmt.Sprintf("invalid JSON in docs/openapi.json: %v", err),
		}}, nil
	}
	if doc.OpenAPI != "3.1.0" {
		return []violation{{
			file:   "docs/openapi.json",
			line:   1,
			col:    1,
			reason: fmt.Sprintf("expected openapi 3.1.0, got %q", doc.OpenAPI),
		}}, nil
	}

	specOps := make(map[string]bool)
	for p, methods := range doc.Paths {
		for m := range methods {
			specOps[strings.ToUpper(m)+" "+p] = true
		}
	}

	codeOps := make(map[string]apiRoute)
	for _, r := range routes {
		if r.path == "/mcp" || strings.HasPrefix(r.path, "/iso/") || strings.HasPrefix(r.path, "/debug/pprof/") {
			continue
		}
		codeOps[r.key()] = r
	}
	extraHealth := []string{"GET /healthz", "GET /metrics"}
	var vs []violation
	for _, key := range extraHealth {
		if !specOps[key] {
			vs = append(vs, violation{
				file:   "docs/openapi.json",
				line:   1,
				col:    1,
				reason: fmt.Sprintf("missing route %q from docs/openapi.json", key),
			})
		}
	}

	keys := make([]string, 0, len(codeOps))
	for k := range codeOps {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if !specOps[key] {
			r := codeOps[key]
			vs = append(vs, violation{
				file:   r.file,
				line:   r.line,
				col:    1,
				reason: fmt.Sprintf("route %q is missing from docs/openapi.json", key),
			})
		}
	}

	specKeys := make([]string, 0, len(specOps))
	for k := range specOps {
		specKeys = append(specKeys, k)
	}
	slices.Sort(specKeys)
	for _, key := range specKeys {
		if slices.Contains(extraHealth, key) {
			continue
		}
		if _, ok := codeOps[key]; !ok {
			vs = append(vs, violation{
				file:   "docs/openapi.json",
				line:   1,
				col:    1,
				reason: fmt.Sprintf("docs/openapi.json contains stale route %q not registered in internal/api", key),
			})
		}
	}
	return vs, nil
}

func checkErrorHandlingHygiene(osRoot *os.Root) ([]violation, error) {
	var vs []violation
	fset := token.NewFileSet()
	err := fs.WalkDir(osRoot.FS(), "internal", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		src, readErr := osRoot.ReadFile(rel)
		if readErr != nil {
			return readErr
		}
		file, parseErr := parser.ParseFile(fset, rel, src, 0)
		if parseErr != nil {
			return parseErr
		}
		vs = append(vs, auditErrorHandlingFile(fset, rel, file)...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return vs, nil
}

func auditErrorHandlingFile(fset *token.FileSet, rel string, file *ast.File) []violation {
	var vs []violation
	inAPI := strings.HasPrefix(rel, "internal/api/")
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "strings" && sel.Sel.Name == "Contains" && len(call.Args) >= 1 {
				if isErrErrorCall(call.Args[0]) {
					pos := fset.Position(call.Pos())
					vs = append(vs, violation{
						file:   rel,
						line:   pos.Line,
						col:    pos.Column,
						reason: "disallowed strings.Contains(err.Error(), ...) in production code (use exported sentinel errors and errors.Is/errors.As)",
					})
				}
			}
		}
		if inAPI {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "writeJSON" && len(call.Args) >= 3 {
				if lit, ok := call.Args[2].(*ast.CompositeLit); ok {
					if hasMapStringKey(lit, "error") && !hasMapStringKey(lit, "code") {
						pos := fset.Position(call.Pos())
						vs = append(vs, violation{
							file:   rel,
							line:   pos.Line,
							col:    pos.Column,
							reason: "writeJSON error response must include \"code\" (use writeError / writeErrorEnvelope / writeAPIError)",
						})
					}
				}
			}
		}
		return true
	})
	return vs
}

func isErrErrorCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Error" {
		return false
	}
	return true
}

func hasMapStringKey(lit *ast.CompositeLit, want string) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if s, ok := stringLitValue(kv.Key); ok && s == want {
			return true
		}
	}
	return false
}
