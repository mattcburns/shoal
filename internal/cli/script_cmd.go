// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/primitives/script"
)

type kvParamFlag map[string]any

func (k kvParamFlag) String() string { return "" }

func (k kvParamFlag) Set(val string) error {
	idx := strings.IndexByte(val, '=')
	if idx <= 0 {
		return fmt.Errorf("expected key=value, got %q", val)
	}
	k[strings.TrimSpace(val[:idx])] = val[idx+1:]
	return nil
}

func cmdScript(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal script <schema|list|show|validate|save|run|delete> [flags]")
		return 2
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "schema":
		fs := flag.NewFlagSet("script schema", flag.ContinueOnError)
		apiURL, token, _ := addCommonPrimFlags(fs)
		if fs.Parse(rest) != nil {
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodGet, "/v1/agent/scripts/schema", nil)

	case "list":
		fs := flag.NewFlagSet("script list", flag.ContinueOnError)
		apiURL, token, _ := addCommonPrimFlags(fs)
		tag := fs.String("tag", "", "optional tag filter")
		matchJob := fs.String("match-job", "", "rank scripts matching an active/completed job's fingerprint tags & intent")
		if fs.Parse(rest) != nil {
			return 2
		}
		p := "/v1/agent/scripts"
		if strings.TrimSpace(*matchJob) != "" {
			p += "?match_job=" + url.QueryEscape(*matchJob)
		} else if strings.TrimSpace(*tag) != "" {
			p += "?tag=" + url.QueryEscape(*tag)
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodGet, p, nil)

	case "show":
		fs := flag.NewFlagSet("script show", flag.ContinueOnError)
		apiURL, token, _ := addCommonPrimFlags(fs)
		id := fs.String("id", "", "script id")
		if fs.Parse(rest) != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if *id == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodGet, "/v1/agent/scripts/"+url.PathEscape(*id), nil)

	case "validate":
		fs := flag.NewFlagSet("script validate", flag.ContinueOnError)
		apiURL, token, _ := addCommonPrimFlags(fs)
		filePath := fs.String("file", "", "path to script.json or script directory containing script.json + files/")
		localOnly := fs.Bool("local", false, "validate locally without contacting shoal serve")
		if fs.Parse(rest) != nil {
			return 2
		}
		if *filePath == "" && fs.NArg() > 0 {
			*filePath = fs.Arg(0)
		}
		pkg, err := loadScriptPackageFromPath(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		if *localOnly {
			if errs := script.Validate(pkg); len(errs) > 0 {
				for _, e := range errs {
					fmt.Fprintf(os.Stderr, "validation error: %s\n", e)
				}
				return 2
			}
			fmt.Println(`{"valid":true,"errors":[]}`)
			return 0
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodPost, "/v1/agent/scripts/validate", pkg)

	case "save":
		fs := flag.NewFlagSet("script save", flag.ContinueOnError)
		apiURL, token, _ := addCommonPrimFlags(fs)
		filePath := fs.String("file", "", "path to script.json or script directory containing script.json + files/")
		if fs.Parse(rest) != nil {
			return 2
		}
		if *filePath == "" && fs.NArg() > 0 {
			*filePath = fs.Arg(0)
		}
		pkg, err := loadScriptPackageFromPath(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodPost, "/v1/agent/scripts", pkg)

	case "delete":
		fs := flag.NewFlagSet("script delete", flag.ContinueOnError)
		apiURL, token, _ := addCommonPrimFlags(fs)
		id := fs.String("id", "", "script id to remove from local layer")
		if fs.Parse(rest) != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if *id == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodDelete, "/v1/agent/scripts/"+url.PathEscape(*id), nil)

	case "run":
		fs := flag.NewFlagSet("script run", flag.ContinueOnError)
		apiURL, token, _ := addCommonPrimFlags(fs)
		id := fs.String("id", "", "script id")
		dev := fs.String("device", "", "target device ID")
		bmc := fs.String("bmc", "", "optional BMC endpoint URL")
		sysID := fs.String("system", "", "optional Redfish System ID or Name")
		serial := fs.String("serial", "", "optional SOL TCP target")
		onErr := fs.String("on-error", "", "cleanup_and_fail | pause (overrides script default)")
		maintOverride := fs.Bool("maintenance-override", false, "bypass active-host maintenance_mode gate")
		idemKey := fs.String("idempotency-key", "", "optional Idempotency-Key")
		dryRun := fs.Bool("dry-run", false, "validate script and params without acquiring a lease")
		params := make(kvParamFlag)
		fs.Var(params, "param", "repeatable script parameter key=value")
		if fs.Parse(rest) != nil {
			return 2
		}
		if *id == "" || *dev == "" {
			fmt.Fprintln(os.Stderr, "error: -id and -device are required")
			return 2
		}
		body := script.RunRequest{
			DeviceID:            *dev,
			BMCEndpoint:         *bmc,
			SystemID:            *sysID,
			SerialTarget:        *serial,
			Params:              map[string]any(params),
			OnError:             *onErr,
			MaintenanceOverride: *maintOverride,
			IdempotencyKey:      *idemKey,
			DryRun:              *dryRun,
		}
		return newPrimClient(*apiURL, *token, 30*time.Minute).doJSON(http.MethodPost, "/v1/agent/scripts/"+url.PathEscape(*id)+"/run", body)

	default:
		fmt.Fprintf(os.Stderr, "unknown script subcommand %q\n", verb)
		return 2
	}
}

func loadScriptPackageFromPath(p string) (script.Package, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return script.Package{}, fmt.Errorf("-file path is required")
	}
	info, err := os.Stat(p)
	if err != nil {
		return script.Package{}, err
	}
	var root, jsonPath string
	if info.IsDir() {
		root = p
		jsonPath = filepath.Join(p, "script.json")
	} else {
		root = filepath.Dir(p)
		jsonPath = p
	}
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return script.Package{}, err
	}
	sc, err := script.ParseStrict(raw)
	if err != nil {
		return script.Package{}, err
	}
	files := make(map[string]string)
	filesDir := filepath.Join(root, "files")
	if _, ferr := os.Stat(filesDir); ferr == nil {
		_ = filepath.WalkDir(filesDir, func(fp string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(root, fp)
			if rerr != nil {
				return nil
			}
			b, rerr := os.ReadFile(fp)
			if rerr != nil {
				return nil
			}
			files[filepath.ToSlash(rel)] = string(b)
			return nil
		})
	}
	return script.Package{
		Script: sc,
		Files:  files,
	}, nil
}
