// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditGoSource(t *testing.T) {
	t.Run("valid spdx only", func(t *testing.T) {
		src := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nvar X = 1\n"
		if vs := auditGoSource("foo.go", []byte(src)); len(vs) != 0 {
			t.Fatalf("expected 0 violations, got %v", vs)
		}
	})

	t.Run("valid build tag and embed", func(t *testing.T) {
		src := "//go:build !windows\n\n// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar data string\n"
		if vs := auditGoSource("foo.go", []byte(src)); len(vs) != 0 {
			t.Fatalf("expected 0 violations, got %v", vs)
		}
	})

	t.Run("valid strings resembling comments", func(t *testing.T) {
		src := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nvar u = \"https://example.com\"\nvar r = `/* not a comment */`\n"
		if vs := auditGoSource("foo.go", []byte(src)); len(vs) != 0 {
			t.Fatalf("expected 0 violations, got %v", vs)
		}
	})

	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "inline comment",
			src:  "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nvar x = 1 // nope\n",
			want: "disallowed comment",
		},
		{
			name: "doc comment",
			src:  "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\n// Doc\nvar X = 1\n",
			want: "disallowed comment",
		},
		{
			name: "block comment",
			src:  "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\n/* block */\nvar X = 1\n",
			want: "disallowed comment",
		},
		{
			name: "nolint directive",
			src:  "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nvar x = 1 //nolint:errcheck\n",
			want: "disallowed comment",
		},
		{
			name: "legacy plus build",
			src:  "// +build linux\n// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n",
			want: "disallowed comment",
		},
		{
			name: "missing spdx",
			src:  "package foo\n\nvar X = 1\n",
			want: "missing required SPDX header",
		},
		{
			name: "duplicate spdx",
			src:  "// SPDX-License-Identifier: AGPL-3.0-or-later\n// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n",
			want: "duplicate SPDX header",
		},
		{
			name: "spdx after package",
			src:  "package foo\n\n// SPDX-License-Identifier: AGPL-3.0-or-later\n\nvar X = 1\n",
			want: "SPDX header must appear before package declaration",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vs := auditGoSource("foo.go", []byte(tc.src))
			if len(vs) == 0 {
				t.Fatalf("expected violation containing %q, got none", tc.want)
			}
			found := false
			for _, v := range vs {
				if strings.Contains(v.reason, tc.want) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected violation containing %q, got %v", tc.want, vs)
			}
		})
	}
}

func TestAuditGoMod(t *testing.T) {
	valid := "module example.com/test\n\ngo 1.24\n\nrequire golang.org/x/crypto v0.31.0\n\nrequire golang.org/x/sys v0.28.0 // indirect\n"
	if vs := auditGoMod([]byte(valid)); len(vs) != 0 {
		t.Fatalf("expected 0 violations, got %v", vs)
	}

	sqliteOK := "module example.com/test\n\ngo 1.26\n\nrequire (\n\tgolang.org/x/crypto v0.62.0\n\tmodernc.org/sqlite v1.64.0\n)\n\nrequire (\n\tgithub.com/dustin/go-humanize v1.1.0 // indirect\n\tgithub.com/google/uuid v1.6.0 // indirect\n\tgithub.com/mattn/go-isatty v0.0.24 // indirect\n\tgithub.com/ncruces/go-strftime v1.1.0 // indirect\n\tgithub.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect\n\tgolang.org/x/sys v0.51.0 // indirect\n\tmodernc.org/libc v1.80.1 // indirect\n\tmodernc.org/mathutil v1.7.1 // indirect\n\tmodernc.org/memory v1.12.1 // indirect\n)\n"
	if vs := auditGoMod([]byte(sqliteOK)); len(vs) != 0 {
		t.Fatalf("expected sqlite allowlist to pass, got %v", vs)
	}

	invalidSingle := "module example.com/test\n\ngo 1.24\n\nrequire github.com/pkg/errors v0.9.1\n"
	vs := auditGoMod([]byte(invalidSingle))
	if len(vs) != 1 || !strings.Contains(vs[0].reason, "github.com/pkg/errors") {
		t.Fatalf("expected violation for github.com/pkg/errors, got %v", vs)
	}

	invalidBlock := "module example.com/test\n\ngo 1.24\n\nrequire (\n\tgolang.org/x/crypto v0.31.0\n\tgithub.com/stretchr/testify v1.9.0\n)\n"
	vs = auditGoMod([]byte(invalidBlock))
	if len(vs) != 1 || !strings.Contains(vs[0].reason, "github.com/stretchr/testify") {
		t.Fatalf("expected violation for github.com/stretchr/testify, got %v", vs)
	}
}

func TestAuditRepoPassesOnSelf(t *testing.T) {
	dir := t.TempDir()
	goodGo := filepath.Join(dir, "main.go")
	if err := os.WriteFile(goodGo, []byte("// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goMod := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(goMod, []byte("module example.com/test\n\ngo 1.24\n\nrequire golang.org/x/crypto v0.31.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	vs, err := auditRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("expected 0 violations, got %v", vs)
	}
}

func TestAuditGoSecurity(t *testing.T) {
	badHTTP := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport \"net/http\"\n\nvar c = http.DefaultClient\n"
	if vs := auditGoSecurity("internal/foo/bar.go", []byte(badHTTP)); len(vs) != 1 || !strings.Contains(vs[0].reason, "DefaultClient") {
		t.Fatalf("expected DefaultClient violation, got %v", vs)
	}

	okHTTPTest := badHTTP
	if vs := auditGoSecurity("internal/foo/bar_test.go", []byte(okHTTPTest)); len(vs) != 0 {
		t.Fatalf("expected test file to be allowed, got %v", vs)
	}

	badHTTPGet := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport \"net/http\"\n\nfunc f() { _, _ = http.Get(\"https://example.com\") }\n"
	if vs := auditGoSecurity("internal/foo/bar.go", []byte(badHTTPGet)); len(vs) != 1 || !strings.Contains(vs[0].reason, "http.Get") {
		t.Fatalf("expected http.Get violation, got %v", vs)
	}

	badAPIOS := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage api\n\nimport \"os\"\n\nfunc f() { _, _ = os.Open(\"x\") }\n"
	if vs := auditGoSecurity("internal/api/iso.go", []byte(badAPIOS)); len(vs) != 1 || !strings.Contains(vs[0].reason, "os.Open") {
		t.Fatalf("expected os.Open violation in internal/api, got %v", vs)
	}

	okAPIOSRoot := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage api\n\nimport \"os\"\n\nfunc f() { _, _ = os.OpenRoot(\".\") }\n"
	if vs := auditGoSecurity("internal/api/iso.go", []byte(okAPIOSRoot)); len(vs) != 0 {
		t.Fatalf("expected os.OpenRoot to be allowed, got %v", vs)
	}

	badMD5 := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport _ \"crypto/md5\"\n"
	if vs := auditGoSecurity("internal/foo/hash.go", []byte(badMD5)); len(vs) != 1 || !strings.Contains(vs[0].reason, "crypto/md5") {
		t.Fatalf("expected crypto/md5 violation, got %v", vs)
	}

	badSHA1 := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport _ \"crypto/sha1\"\n"
	if vs := auditGoSecurity("internal/foo/hash.go", []byte(badSHA1)); len(vs) != 1 || !strings.Contains(vs[0].reason, "crypto/sha1") {
		t.Fatalf("expected crypto/sha1 violation, got %v", vs)
	}
	if vs := auditGoSecurity("internal/common/redfish/ws.go", []byte(badSHA1)); len(vs) != 0 {
		t.Fatalf("expected allowlisted crypto/sha1 in ws.go, got %v", vs)
	}

	badBN256 := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport _ \"golang.org/x/crypto/bn256\"\n"
	if vs := auditGoSecurity("internal/foo/pair.go", []byte(badBN256)); len(vs) != 1 || !strings.Contains(vs[0].reason, "bn256") {
		t.Fatalf("expected bn256 violation, got %v", vs)
	}

	badEd25519 := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport _ \"crypto/ed25519\"\n"
	if vs := auditGoSecurity("internal/common/security/signer.go", []byte(badEd25519)); len(vs) != 1 || !strings.Contains(vs[0].reason, "crypto/ed25519") {
		t.Fatalf("expected crypto/ed25519 violation outside oidc.go, got %v", vs)
	}
	if vs := auditGoSecurity("internal/common/auth/oidc.go", []byte(badEd25519)); len(vs) != 0 {
		t.Fatalf("expected allowlisted crypto/ed25519 in oidc.go, got %v", vs)
	}

	hasReason := func(vs []violation, substr string) bool {
		for _, v := range vs {
			if strings.Contains(v.reason, substr) {
				return true
			}
		}
		return false
	}

	badTLS := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport \"crypto/tls\"\n\nvar _ = tls.Config{MinVersion: tls.VersionTLS10}\n"
	if vs := auditGoSecurity("internal/foo/tls.go", []byte(badTLS)); !hasReason(vs, "VersionTLS10") || !hasReason(vs, "tls.Config literal") {
		t.Fatalf("expected VersionTLS10 and tls.Config literal violations, got %v", vs)
	}

	badCurve := "// SPDX-License-Identifier: AGPL-3.0-or-later\n\npackage foo\n\nimport \"crypto/tls\"\n\nvar _ = tls.Config{CurvePreferences: []tls.CurveID{tls.CurveP256}}\n"
	if vs := auditGoSecurity("internal/foo/tls.go", []byte(badCurve)); !hasReason(vs, "CurvePreferences") || !hasReason(vs, "tls.Config literal") {
		t.Fatalf("expected CurvePreferences and tls.Config literal violations outside tlsutil, got %v", vs)
	}
	if vs := auditGoSecurity("internal/common/tlsutil/tlsutil.go", []byte(badCurve)); len(vs) != 0 {
		t.Fatalf("expected CurvePreferences and tls.Config allowed inside tlsutil, got %v", vs)
	}
}
