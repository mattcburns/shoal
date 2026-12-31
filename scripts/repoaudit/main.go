// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const spdxHeader = "// SPDX-License-Identifier: AGPL-3.0-or-later"

var allowedModules = map[string]bool{
	"github.com/dustin/go-humanize":    true,
	"github.com/google/uuid":           true,
	"github.com/mattn/go-isatty":       true,
	"github.com/ncruces/go-strftime":   true,
	"github.com/remyoudompheng/bigfft": true,
	"golang.org/x/crypto":              true,
	"golang.org/x/sys":                 true,
	"modernc.org/libc":                 true,
	"modernc.org/mathutil":             true,
	"modernc.org/memory":               true,
	"modernc.org/sqlite":               true,
}

var allowedDirectivePrefixes = []string{
	"//go:build ",
	"//go:embed ",
	"//go:generate ",
	"//go:noinline",
	"//go:nosplit",
	"//go:linkname ",
}

var illegalWindowsChars = `:*?"<>|`

type violation struct {
	file   string
	line   int
	col    int
	reason string
}

func (v violation) String() string {
	return fmt.Sprintf("%s:%d:%d: %s", filepath.ToSlash(v.file), v.line, v.col, v.reason)
}

func main() {
	root := flag.String("root", ".", "repository root to audit")
	flag.Parse()

	violations, err := auditRepo(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "repoaudit: %v\n", err)
		os.Exit(1)
	}
	if len(violations) > 0 {
		for _, v := range violations {
			fmt.Fprintln(os.Stderr, v.String())
		}
		fmt.Fprintf(os.Stderr, "repoaudit: %d violation(s) found\n", len(violations))
		os.Exit(1)
	}
}

func auditRepo(root string) ([]violation, error) {
	var violations []violation

	osRoot, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = osRoot.Close() }()

	err = fs.WalkDir(osRoot.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}

		if strings.ContainsAny(d.Name(), illegalWindowsChars) {
			violations = append(violations, violation{
				file:   rel,
				line:   1,
				col:    1,
				reason: fmt.Sprintf("filename contains Windows-illegal character (%q)", d.Name()),
			})
		}

		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			src, readErr := osRoot.ReadFile(rel)
			if readErr != nil {
				return readErr
			}
			violations = append(violations, auditGoSource(rel, src)...)
			violations = append(violations, auditGoSecurity(rel, src)...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	modBytes, err := osRoot.ReadFile("go.mod")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	} else {
		violations = append(violations, auditGoMod(modBytes)...)
	}

	parityViolations, err := auditParity(osRoot)
	if err != nil {
		return nil, err
	}
	violations = append(violations, parityViolations...)

	workflowViolations, err := auditWorkflows(osRoot)
	if err != nil {
		return nil, err
	}
	violations = append(violations, workflowViolations...)

	return violations, nil
}

func isAllowedDirective(text string) bool {
	for _, prefix := range allowedDirectivePrefixes {
		if strings.HasSuffix(prefix, " ") {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		} else if text == prefix {
			return true
		}
	}
	return false
}

func auditGoSource(rel string, src []byte) []violation {
	fset := token.NewFileSet()
	file := fset.AddFile(rel, fset.Base(), len(src))

	var s scanner.Scanner
	var scanErrs []violation
	s.Init(file, src, func(pos token.Position, msg string) {
		scanErrs = append(scanErrs, violation{
			file:   rel,
			line:   pos.Line,
			col:    pos.Column,
			reason: "scan error: " + msg,
		})
	}, scanner.ScanComments)

	var violations []violation
	packageOffset := -1
	spdxCount := 0

	type commentRec struct {
		offset int
		line   int
		col    int
		text   string
	}
	var comments []commentRec

	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		p := fset.Position(pos)
		if tok == token.PACKAGE && packageOffset == -1 {
			packageOffset = p.Offset
		}
		if tok == token.COMMENT {
			comments = append(comments, commentRec{
				offset: p.Offset,
				line:   p.Line,
				col:    p.Column,
				text:   lit,
			})
		}
	}

	violations = append(violations, scanErrs...)

	for _, c := range comments {
		switch {
		case c.text == spdxHeader:
			spdxCount++
			if packageOffset != -1 && c.offset > packageOffset {
				violations = append(violations, violation{
					file:   rel,
					line:   c.line,
					col:    c.col,
					reason: "SPDX header must appear before package declaration",
				})
			} else if spdxCount > 1 {
				violations = append(violations, violation{
					file:   rel,
					line:   c.line,
					col:    c.col,
					reason: "duplicate SPDX header",
				})
			}
		case isAllowedDirective(c.text):
		default:
			violations = append(violations, violation{
				file:   rel,
				line:   c.line,
				col:    c.col,
				reason: fmt.Sprintf("disallowed comment %q", truncate(c.text, 60)),
			})
		}
	}

	if spdxCount == 0 {
		violations = append(violations, violation{
			file:   rel,
			line:   1,
			col:    1,
			reason: "missing required SPDX header: " + spdxHeader,
		})
	}

	return violations
}

func auditGoMod(data []byte) []violation {
	const rel = "go.mod"
	var violations []violation
	inRequireBlock := false
	lineNum := 0

	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		lineNum++
		line := sc.Text()
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if inRequireBlock {
			if line == ")" {
				inRequireBlock = false
				continue
			}
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				mod := fields[0]
				if !allowedModules[mod] {
					violations = append(violations, violation{
						file:   rel,
						line:   lineNum,
						col:    1,
						reason: fmt.Sprintf("disallowed module dependency %q", mod),
					})
				}
			}
			continue
		}

		if after, ok := strings.CutPrefix(line, "require"); ok {
			rest := strings.TrimSpace(after)
			if rest == "(" {
				inRequireBlock = true
				continue
			}
			fields := strings.Fields(rest)
			if len(fields) >= 2 {
				mod := fields[0]
				if !allowedModules[mod] {
					violations = append(violations, violation{
						file:   rel,
						line:   lineNum,
						col:    1,
						reason: fmt.Sprintf("disallowed module dependency %q", mod),
					})
				}
			}
		}
	}

	return violations
}

func auditGoSecurity(rel string, src []byte) []violation {
	slashRel := filepath.ToSlash(rel)
	if strings.HasSuffix(slashRel, "_test.go") {
		return nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		return nil
	}
	inAPI := strings.HasPrefix(slashRel, "internal/api/")
	inTLSUtil := strings.HasPrefix(slashRel, "internal/common/tlsutil/")
	sha1Allowlist := map[string]bool{
		"internal/common/redfish/ws.go":                 true,
		"internal/common/redfish/internal/ipmi/rakp.go": true,
		"internal/common/redfish/internal/ipmi/fake.go": true,
	}
	ed25519Allowlist := map[string]bool{
		"internal/common/auth/oidc.go": true,
	}
	bannedCryptoImports := map[string]bool{
		"crypto/md5":                    true,
		"crypto/rc4":                    true,
		"crypto/des":                    true,
		"crypto/dsa":                    true,
		"golang.org/x/crypto/bn256":     true,
		"golang.org/x/crypto/ed25519":   true,
		"golang.org/x/crypto/md4":       true,
		"golang.org/x/crypto/ripemd160": true,
		"golang.org/x/crypto/blowfish":  true,
		"golang.org/x/crypto/cast5":     true,
		"golang.org/x/crypto/tea":       true,
		"golang.org/x/crypto/xtea":      true,
		"golang.org/x/crypto/salsa20":   true,
		"golang.org/x/crypto/otr":       true,
	}
	httpAliases := map[string]bool{}
	osAliases := map[string]bool{}
	tlsAliases := map[string]bool{}
	var violations []violation
	for _, imp := range file.Imports {
		pkgPath := strings.Trim(imp.Path.Value, `"`)
		name := ""
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if bannedCryptoImports[pkgPath] || (pkgPath == "crypto/sha1" && !sha1Allowlist[slashRel]) || (pkgPath == "crypto/ed25519" && !ed25519Allowlist[slashRel]) {
			pos := fset.Position(imp.Pos())
			violations = append(violations, violation{
				file:   rel,
				line:   pos.Line,
				col:    pos.Column,
				reason: fmt.Sprintf("disallowed legacy crypto import %q", pkgPath),
			})
		}
		switch pkgPath {
		case "net/http":
			if name == "" {
				httpAliases["http"] = true
			} else if name != "_" && name != "." {
				httpAliases[name] = true
			}
		case "os":
			if name == "" {
				osAliases["os"] = true
			} else if name != "_" && name != "." {
				osAliases[name] = true
			}
		case "crypto/tls":
			if name == "" {
				tlsAliases["tls"] = true
			} else if name != "_" && name != "." {
				tlsAliases[name] = true
			}
		}
	}

	bannedHTTP := map[string]bool{
		"DefaultClient": true,
		"Get":           true,
		"Post":          true,
		"PostForm":      true,
		"Head":          true,
	}
	bannedOS := map[string]bool{
		"Open":      true,
		"Create":    true,
		"ReadFile":  true,
		"WriteFile": true,
	}
	bannedTLSVersions := map[string]bool{
		"VersionSSL30": true,
		"VersionTLS10": true,
		"VersionTLS11": true,
	}

	ast.Inspect(file, func(n ast.Node) bool {
		if cl, ok := n.(*ast.CompositeLit); ok && !inTLSUtil {
			if sel, ok := cl.Type.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && tlsAliases[ident.Name] && sel.Sel.Name == "Config" {
					pos := fset.Position(cl.Pos())
					violations = append(violations, violation{
						file:   rel,
						line:   pos.Line,
						col:    pos.Column,
						reason: "disallowed tls.Config literal outside internal/common/tlsutil (use tlsutil.ClientConfig or tlsutil.ServerConfig)",
					})
				}
			}
		}
		if kv, ok := n.(*ast.KeyValueExpr); ok && !inTLSUtil {
			if keyIdent, ok := kv.Key.(*ast.Ident); ok && keyIdent.Name == "CurvePreferences" {
				pos := fset.Position(kv.Pos())
				violations = append(violations, violation{
					file:   rel,
					line:   pos.Line,
					col:    pos.Column,
					reason: "disallowed CurvePreferences override outside internal/common/tlsutil (preserves Go default ML-KEM hybrid KEX)",
				})
			}
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		pos := fset.Position(sel.Pos())
		if httpAliases[ident.Name] && bannedHTTP[sel.Sel.Name] {
			violations = append(violations, violation{
				file:   rel,
				line:   pos.Line,
				col:    pos.Column,
				reason: fmt.Sprintf("disallowed %s.%s in production code (use explicit *http.Client with Timeout)", ident.Name, sel.Sel.Name),
			})
		}
		if inAPI && osAliases[ident.Name] && bannedOS[sel.Sel.Name] {
			violations = append(violations, violation{
				file:   rel,
				line:   pos.Line,
				col:    pos.Column,
				reason: fmt.Sprintf("disallowed %s.%s in internal/api (use os.OpenRoot or a store)", ident.Name, sel.Sel.Name),
			})
		}
		if tlsAliases[ident.Name] && bannedTLSVersions[sel.Sel.Name] {
			violations = append(violations, violation{
				file:   rel,
				line:   pos.Line,
				col:    pos.Column,
				reason: fmt.Sprintf("disallowed legacy TLS version %s.%s (minimum is TLS 1.2)", ident.Name, sel.Sel.Name),
			})
		}
		return true
	})
	return violations
}

func truncate(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", `\n`)
	if len(s) > maxLen {
		return s[:maxLen] + "..."
	}
	return s
}
