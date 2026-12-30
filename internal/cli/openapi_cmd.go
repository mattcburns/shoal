// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattcburns/shoal/internal/api"
)

func cmdOpenAPI(args []string) int {
	if len(args) == 0 {
		writeCLIError(os.Stderr, "validation_error", "usage: shoal openapi <export|validate> [flags]")
		return 2
	}
	switch args[0] {
	case "export":
		return cmdOpenAPIExport(args[1:], os.Stdout, os.Stderr)
	case "validate":
		return cmdOpenAPIValidate(args[1:], os.Stdout, os.Stderr)
	default:
		writeCLIError(os.Stderr, "validation_error", "unknown openapi subcommand "+args[0]+" (want export or validate)")
		return 2
	}
}

func cmdOpenAPIExport(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("openapi export", flag.ContinueOnError)
	fs.SetOutput(errOut)
	outPath := fs.String("out", "", "write OpenAPI 3.1 JSON to file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	raw, err := api.BuildOpenAPISpec()
	if err != nil {
		writeCLIError(errOut, "internal_error", err.Error())
		return 1
	}
	target := strings.TrimSpace(*outPath)
	if target == "" {
		_, _ = out.Write(raw)
		return 0
	}
	dir := filepath.Dir(target)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			writeCLIError(errOut, "io_error", err.Error())
			return 1
		}
	}
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		writeCLIError(errOut, "io_error", err.Error())
		return 1
	}
	_, _ = fmt.Fprintf(out, `{"status":"ok","path":%q,"bytes":%d}`+"\n", target, len(raw))
	return 0
}

func cmdOpenAPIValidate(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("openapi validate", flag.ContinueOnError)
	fs.SetOutput(errOut)
	inPath := fs.String("file", "", "optional OpenAPI JSON file to validate instead of built-in spec")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var (
		raw []byte
		err error
	)
	if target := strings.TrimSpace(*inPath); target != "" {
		root, rerr := os.OpenRoot(filepath.Dir(target))
		if rerr != nil {
			writeCLIError(errOut, "io_error", rerr.Error())
			return 1
		}
		raw, err = root.ReadFile(filepath.Base(target))
		_ = root.Close()
		if err != nil {
			writeCLIError(errOut, "io_error", err.Error())
			return 1
		}
	} else {
		raw, err = api.BuildOpenAPISpec()
		if err != nil {
			writeCLIError(errOut, "internal_error", err.Error())
			return 1
		}
	}
	if err := api.ValidateOpenAPI(raw); err != nil {
		writeCLIError(errOut, "validation_error", err.Error())
		return 1
	}
	_, _ = fmt.Fprintln(out, `{"status":"ok","openapi":"3.1.0"}`)
	return 0
}
