// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

type apiRoute struct {
	method string
	path   string
	file   string
	line   int
}

func (r apiRoute) key() string {
	return r.method + " " + r.path
}

type specEntry struct {
	name       string
	cli        string
	httpMethod string
	httpPath   string
	line       int
}

type envUse struct {
	name string
	file string
	line int
}

var nonCRUDCollections = map[string]bool{
	"/v1/agent/jobs":   true,
	"/v1/events":       true,
	"/v1/discover":     true,
	"/v1/admin":        true,
	"/v1/audit":        true,
	"/v1/guest":        true,
	"/v1/boot":         true,
	"/v1/security":     true,
	"/v1/attest":       true,
	"/v1/sanitization": true,
	"/v1/primitives":   true,
	"/v1/guide":        true,
	"/v1/openapi.json": true,
	"/v1/mcp":          true,
}

var envHelperNames = map[string]bool{
	"Getenv":      true,
	"envOr":       true,
	"envBool":     true,
	"envInt":      true,
	"envInt64":    true,
	"envDuration": true,
	"envCSV":      true,
	"sub":         true,
}

func auditParity(osRoot *os.Root) ([]violation, error) {
	if _, err := fs.Stat(osRoot.FS(), "internal/api/server.go"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if _, err := fs.Stat(osRoot.FS(), "internal/primitives/spec.go"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	routes, err := parseAPIRoutes(osRoot)
	if err != nil {
		return nil, err
	}
	specs, err := parseCatalogSpecs(osRoot)
	if err != nil {
		return nil, err
	}
	cmds, usageText, cmdVerbs, err := parseCLISurface(osRoot)
	if err != nil {
		return nil, err
	}
	envUses, err := parseEnvVars(osRoot)
	if err != nil {
		return nil, err
	}

	docsAPIRaw, err := osRoot.ReadFile("docs/api.md")
	if err != nil {
		return nil, err
	}
	docsAPI := string(docsAPIRaw)

	readmeRaw, err := osRoot.ReadFile("README.md")
	if err != nil {
		return nil, err
	}
	readme := string(readmeRaw)

	var vs []violation
	vs = append(vs, checkAPISpecAndDocs(routes, specs, docsAPI)...)
	vs = append(vs, checkCLISurfaceAndSpec(cmds, usageText, cmdVerbs, specs)...)
	vs = append(vs, checkEnvVarsInReadme(envUses, readme)...)
	vs = append(vs, checkResourceCRUD(routes)...)
	vs = append(vs, checkMCPParity(osRoot, cmds, docsAPI)...)
	oaVs, err := checkOpenAPIParity(osRoot, routes)
	if err != nil {
		return nil, err
	}
	vs = append(vs, oaVs...)
	errVs, err := checkErrorHandlingHygiene(osRoot)
	if err != nil {
		return nil, err
	}
	vs = append(vs, errVs...)
	return vs, nil
}

func parseAPIRoutes(osRoot *os.Root) ([]apiRoute, error) {
	entries, err := fs.ReadDir(osRoot.FS(), "internal/api")
	if err != nil {
		return nil, err
	}
	var routes []apiRoute
	fset := token.NewFileSet()
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		rel := "internal/api/" + ent.Name()
		src, readErr := osRoot.ReadFile(rel)
		if readErr != nil {
			return nil, readErr
		}
		file, parseErr := parser.ParseFile(fset, rel, src, 0)
		if parseErr != nil {
			return nil, parseErr
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "HandleFunc" {
				return true
			}
			pattern, ok := stringLitValue(call.Args[0])
			if !ok {
				return true
			}
			parts := strings.Fields(pattern)
			if len(parts) != 2 {
				return true
			}
			method, routePath := strings.ToUpper(parts[0]), parts[1]
			if isIgnoredAPIRoute(method, routePath) {
				return true
			}
			pos := fset.Position(call.Pos())
			routes = append(routes, apiRoute{
				method: method,
				path:   routePath,
				file:   rel,
				line:   pos.Line,
			})
			return true
		})
	}
	return routes, nil
}

func isIgnoredAPIRoute(method, routePath string) bool {
	if method == "GET" && (routePath == "/healthz" || routePath == "/metrics") {
		return true
	}
	return strings.HasPrefix(routePath, "/debug/pprof/")
}

func parseCatalogSpecs(osRoot *os.Root) ([]specEntry, error) {
	const rel = "internal/primitives/spec.go"
	src, err := osRoot.ReadFile(rel)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		return nil, err
	}
	var specs []specEntry
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		isSpecType := false
		if ident, ok := lit.Type.(*ast.Ident); ok && ident.Name == "PrimitiveSpec" {
			isSpecType = true
		}
		if !isSpecType && len(lit.Elts) > 0 {
			if _, ok := lit.Elts[0].(*ast.KeyValueExpr); ok {
				if hasField(lit, "HTTPMethod") && hasField(lit, "HTTPPath") && hasField(lit, "Name") {
					isSpecType = true
				}
			}
		}
		if !isSpecType {
			return true
		}
		sp := specEntry{line: fset.Position(lit.Pos()).Line}
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			val, ok := stringLitValue(kv.Value)
			if !ok {
				continue
			}
			switch key.Name {
			case "Name":
				sp.name = val
			case "CLI":
				sp.cli = val
			case "HTTPMethod":
				sp.httpMethod = strings.ToUpper(val)
			case "HTTPPath":
				sp.httpPath = val
			}
		}
		if sp.name != "" {
			specs = append(specs, sp)
		}
		return true
	})
	return specs, nil
}

func hasField(lit *ast.CompositeLit, field string) bool {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == field {
				return true
			}
		}
	}
	return false
}

func parseCLISurface(osRoot *os.Root) (cmds map[string]string, usageText string, cmdVerbs map[string][]string, err error) {
	cmds = make(map[string]string)
	cmdVerbs = make(map[string][]string)

	entries, err := fs.ReadDir(osRoot.FS(), "internal/cli")
	if err != nil {
		return nil, "", nil, err
	}
	funcDecls := make(map[string]*ast.FuncDecl)
	fset := token.NewFileSet()
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		rel := "internal/cli/" + ent.Name()
		src, readErr := osRoot.ReadFile(rel)
		if readErr != nil {
			return nil, "", nil, readErr
		}
		file, parseErr := parser.ParseFile(fset, rel, src, 0)
		if parseErr != nil {
			return nil, "", nil, parseErr
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil {
				continue
			}
			funcDecls[fd.Name.Name] = fd
		}
	}

	if runFD, ok := funcDecls["Run"]; ok && runFD.Body != nil {
		ast.Inspect(runFD.Body, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok {
				return true
			}
			for _, stmt := range sw.Body.List {
				cc, ok := stmt.(*ast.CaseClause)
				if !ok || len(cc.List) == 0 {
					continue
				}
				cmd, ok := stringLitValue(cc.List[0])
				if !ok || cmd == "help" || strings.HasPrefix(cmd, "-") {
					continue
				}
				handler := ""
				ast.Inspect(cc, func(cn ast.Node) bool {
					if handler != "" {
						return false
					}
					call, ok := cn.(*ast.CallExpr)
					if !ok {
						return true
					}
					if id, ok := call.Fun.(*ast.Ident); ok && strings.HasPrefix(id.Name, "cmd") {
						handler = id.Name
						return false
					}
					return true
				})
				cmds[cmd] = handler
			}
			return false
		})
	}

	if usageFD, ok := funcDecls["printUsage"]; ok && usageFD.Body != nil {
		ast.Inspect(usageFD.Body, func(n ast.Node) bool {
			if usageText != "" {
				return false
			}
			if s, ok := stringLitValue(n); ok && strings.Contains(s, "Commands:") {
				usageText = s
				return false
			}
			return true
		})
	}

	singleVerbCmds := map[string]bool{
		"version": true,
		"serve":   true,
		"guide":   true,
		"mcp":     true,
	}
	for cmd, handler := range cmds {
		if singleVerbCmds[cmd] || handler == "" {
			continue
		}
		fd, ok := funcDecls[handler]
		if !ok || fd.Body == nil {
			continue
		}
		verbs := extractSubcommandVerbs(fd.Body)
		if len(verbs) > 0 {
			cmdVerbs[cmd] = verbs
		}
	}
	return cmds, usageText, cmdVerbs, nil
}

func extractSubcommandVerbs(body *ast.BlockStmt) []string {
	var verbs []string
	ast.Inspect(body, func(n ast.Node) bool {
		if len(verbs) > 0 {
			return false
		}
		sw, ok := n.(*ast.SwitchStmt)
		if !ok || sw.Body == nil {
			return true
		}
		var found []string
		allStr := true
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok || len(cc.List) == 0 {
				continue
			}
			v, ok := stringLitValue(cc.List[0])
			if !ok {
				allStr = false
				break
			}
			found = append(found, v)
		}
		if allStr && len(found) > 0 {
			verbs = found
			return false
		}
		return true
	})
	return verbs
}

func parseEnvVars(osRoot *os.Root) ([]envUse, error) {
	dirs := []string{"internal/common/config", "internal/cli", "internal/observe/sol"}
	fset := token.NewFileSet()
	var uses []envUse
	seen := make(map[string]bool)
	for _, dir := range dirs {
		entries, err := fs.ReadDir(osRoot.FS(), dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
				continue
			}
			rel := dir + "/" + ent.Name()
			src, readErr := osRoot.ReadFile(rel)
			if readErr != nil {
				return nil, readErr
			}
			file, parseErr := parser.ParseFile(fset, rel, src, 0)
			if parseErr != nil {
				return nil, parseErr
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) < 1 {
					return true
				}
				fnName := ""
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					fnName = fun.Name
				case *ast.SelectorExpr:
					fnName = fun.Sel.Name
				}
				if !envHelperNames[fnName] {
					return true
				}
				envName, ok := stringLitValue(call.Args[0])
				if !ok || !strings.HasPrefix(envName, "SHOAL_") || seen[envName] {
					return true
				}
				seen[envName] = true
				uses = append(uses, envUse{
					name: envName,
					file: rel,
					line: fset.Position(call.Pos()).Line,
				})
				return true
			})
		}
	}
	return uses, nil
}

func checkAPISpecAndDocs(routes []apiRoute, specs []specEntry, docsAPI string) []violation {
	routeSet := make(map[string]bool, len(routes))
	for _, r := range routes {
		routeSet[r.key()] = true
	}
	specSet := make(map[string]bool, len(specs))
	for _, sp := range specs {
		if sp.httpMethod != "" && sp.httpMethod != "CLI" && sp.httpPath != "" {
			specSet[sp.httpMethod+" "+sp.httpPath] = true
		}
	}
	var vs []violation
	for _, r := range routes {
		if !specSet[r.key()] {
			vs = append(vs, violation{
				file:   r.file,
				line:   r.line,
				col:    1,
				reason: fmt.Sprintf("API route %q missing from internal/primitives/spec.go Catalog()", r.key()),
			})
		}
		if !strings.Contains(docsAPI, r.path) {
			vs = append(vs, violation{
				file:   r.file,
				line:   r.line,
				col:    1,
				reason: fmt.Sprintf("API route path %q missing from docs/api.md", r.path),
			})
		}
	}
	for _, sp := range specs {
		if sp.httpMethod == "" || sp.httpMethod == "CLI" || sp.httpPath == "" {
			continue
		}
		k := sp.httpMethod + " " + sp.httpPath
		if !routeSet[k] {
			vs = append(vs, violation{
				file:   "internal/primitives/spec.go",
				line:   sp.line,
				col:    1,
				reason: fmt.Sprintf("Catalog() entry %q references unregistered API route %q", sp.name, k),
			})
		}
	}
	return vs
}

func checkCLISurfaceAndSpec(cmds map[string]string, usageText string, cmdVerbs map[string][]string, specs []specEntry) []violation {
	var vs []violation
	specCLIs := make([]string, 0, len(specs))
	for _, sp := range specs {
		specCLIs = append(specCLIs, sp.cli)
	}

	cmdNames := make([]string, 0, len(cmds))
	for cmd := range cmds {
		cmdNames = append(cmdNames, cmd)
	}
	slices.Sort(cmdNames)

	for _, cmd := range cmdNames {
		if !strings.Contains(usageText, cmd) {
			vs = append(vs, violation{
				file:   "internal/cli/cli.go",
				line:   1,
				col:    1,
				reason: fmt.Sprintf("CLI command %q missing from printUsage()", cmd),
			})
		}
		for _, verb := range cmdVerbs[cmd] {
			if !strings.Contains(usageText, verb) {
				vs = append(vs, violation{
					file:   "internal/cli/cli.go",
					line:   1,
					col:    1,
					reason: fmt.Sprintf("CLI subcommand %q %q missing from printUsage()", cmd, verb),
				})
			}
			prefix := "shoal " + cmd + " " + verb
			found := false
			for _, cliStr := range specCLIs {
				if cliStr == prefix || strings.HasPrefix(cliStr, prefix+" ") {
					found = true
					break
				}
			}
			if !found {
				vs = append(vs, violation{
					file:   "internal/primitives/spec.go",
					line:   1,
					col:    1,
					reason: fmt.Sprintf("CLI command %q missing from Catalog() (no entry starting with %q)", cmd+" "+verb, prefix),
				})
			}
		}
	}

	for _, sp := range specs {
		fields := strings.Fields(sp.cli)
		if len(fields) < 2 || fields[0] != "shoal" {
			continue
		}
		cmd := fields[1]
		if _, ok := cmds[cmd]; !ok {
			vs = append(vs, violation{
				file:   "internal/primitives/spec.go",
				line:   sp.line,
				col:    1,
				reason: fmt.Sprintf("Catalog() entry %q references unknown CLI command %q", sp.name, cmd),
			})
			continue
		}
		verbs, hasVerbs := cmdVerbs[cmd]
		if !hasVerbs || len(fields) < 3 {
			continue
		}
		verb := fields[2]
		if !strings.HasPrefix(verb, "-") && !slices.Contains(verbs, verb) {
			vs = append(vs, violation{
				file:   "internal/primitives/spec.go",
				line:   sp.line,
				col:    1,
				reason: fmt.Sprintf("Catalog() entry %q references unknown CLI verb %q for command %q", sp.name, verb, cmd),
			})
		}
	}
	return vs
}

func checkEnvVarsInReadme(uses []envUse, readme string) []violation {
	var vs []violation
	for _, u := range uses {
		if !strings.Contains(readme, u.name) {
			vs = append(vs, violation{
				file:   u.file,
				line:   u.line,
				col:    1,
				reason: fmt.Sprintf("SHOAL_* env var %q is not documented in README.md", u.name),
			})
		}
	}
	return vs
}

func checkResourceCRUD(routes []apiRoute) []violation {
	type verbs struct {
		hasGet    bool
		hasWrite  bool
		hasDelete bool
	}
	cols := make(map[string]*verbs)
	for _, r := range routes {
		col := routeCollection(r.path)
		if col == "" || nonCRUDCollections[col] {
			continue
		}
		v := cols[col]
		if v == nil {
			v = &verbs{}
			cols[col] = v
		}
		switch r.method {
		case "GET":
			v.hasGet = true
		case "POST", "PUT", "PATCH":
			v.hasWrite = true
		case "DELETE":
			v.hasDelete = true
		}
	}
	colNames := make([]string, 0, len(cols))
	for k := range cols {
		colNames = append(colNames, k)
	}
	slices.Sort(colNames)

	var vs []violation
	for _, col := range colNames {
		v := cols[col]
		var missing []string
		if !v.hasGet {
			missing = append(missing, "GET")
		}
		if !v.hasWrite {
			missing = append(missing, "POST/PUT/PATCH")
		}
		if !v.hasDelete {
			missing = append(missing, "DELETE")
		}
		if len(missing) > 0 {
			vs = append(vs, violation{
				file:   "internal/api",
				line:   1,
				col:    1,
				reason: fmt.Sprintf("resource collection %q missing CRUD verb(s): %s (implement full CRUD or add to nonCRUDCollections)", col, strings.Join(missing, ", ")),
			})
		}
	}
	return vs
}

func routeCollection(routePath string) string {
	if !strings.HasPrefix(routePath, "/v1/") {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(routePath, "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	if parts[1] == "agent" && len(parts) >= 3 {
		return "/v1/agent/" + parts[2]
	}
	return "/v1/" + parts[1]
}

func checkMCPParity(osRoot *os.Root, cmds map[string]string, docsAPI string) []violation {
	if _, err := fs.Stat(osRoot.FS(), "internal/api/mcp.go"); err != nil {
		return nil
	}
	var vs []violation
	if _, ok := cmds["mcp"]; !ok {
		vs = append(vs, violation{
			file:   "internal/cli/cli.go",
			line:   1,
			col:    1,
			reason: "internal/api/mcp.go exists but \"mcp\" command is missing from cli.Run()",
		})
	}
	mcpDoc := docsAPI
	if extra, err := osRoot.ReadFile("docs/mcp.md"); err == nil {
		mcpDoc += "\n" + string(extra)
	}
	if !strings.Contains(mcpDoc, "/mcp") {
		vs = append(vs, violation{
			file:   "docs/api.md",
			line:   1,
			col:    1,
			reason: "internal/api/mcp.go exists but /mcp is missing from docs/api.md (or docs/mcp.md)",
		})
	}
	return vs
}

func stringLitValue(expr ast.Node) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}
