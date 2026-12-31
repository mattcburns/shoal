// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/security"
)

func cmdSecurity(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal security signing-key | keygen")
		return 2
	}
	switch args[0] {
	case "signing-key":
		fs := flag.NewFlagSet("security signing-key", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodGet, "/v1/security/signing-key", nil)
	case "keygen":
		fs := flag.NewFlagSet("security keygen", flag.ContinueOnError)
		alg := fs.String("alg", "ml-dsa-87", "signing algorithm: ml-dsa-87 (CNSA 2.0 default) or ml-dsa-65")
		outPath := fs.String("out", "", "optional output path for PKCS#8 private key PEM (mode 0600)")
		force := fs.Bool("force", false, "overwrite existing output file")
		asJSON := fs.Bool("json", false, "emit structured JSON output")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		privPEM, pubPEM, info, err := security.GenerateSigningKeyPEM(*alg)
		if err != nil {
			writeCLIError(os.Stderr, "validation_error", err.Error())
			return 2
		}
		target := strings.TrimSpace(*outPath)
		if target != "" {
			if !*force {
				if _, statErr := os.Stat(target); statErr == nil {
					writeCLIError(os.Stderr, "conflict", fmt.Sprintf("output file %q already exists (pass -force to overwrite)", target))
					return 4
				} else if !errors.Is(statErr, os.ErrNotExist) {
					writeCLIError(os.Stderr, "internal_error", fmt.Sprintf("stat %s: %v", target, statErr))
					return 1
				}
			}
			dir := filepath.Dir(target)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				writeCLIError(os.Stderr, "internal_error", fmt.Sprintf("mkdir %s: %v", dir, err))
				return 1
			}
			if err := os.WriteFile(target, privPEM, 0o600); err != nil {
				writeCLIError(os.Stderr, "internal_error", fmt.Sprintf("write %s: %v", target, err))
				return 1
			}
			payload := map[string]any{
				"alg":               info.Alg,
				"key_id":            info.KeyID,
				"path":              target,
				"public_key_pem":    string(pubPEM),
				"public_key_base64": info.PublicKeyBase64,
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(payload)
			return 0
		}
		if *asJSON {
			payload := map[string]any{
				"alg":               info.Alg,
				"key_id":            info.KeyID,
				"private_key_pem":   string(privPEM),
				"public_key_pem":    string(pubPEM),
				"public_key_base64": info.PublicKeyBase64,
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(payload)
			return 0
		}
		_, _ = os.Stdout.Write(privPEM)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown security subcommand %q\n", args[0])
		return 2
	}
}

func cmdAttest(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal attest tpm | policy | receipt")
		return 2
	}
	switch args[0] {
	case "tpm":
		fs := flag.NewFlagSet("attest tpm", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		jobID := fs.String("job", "", "active job ID")
		policyID := fs.String("policy", "", "optional policy ID")
		tbID := fs.String("trust-bundle", "", "optional trust bundle ID")
		pcrBank := fs.String("pcr-bank", "sha256", "sha256 or sha384")
		evidenceFile := fs.String("evidence-file", "", "optional JSON TPM evidence file")
		nonce := fs.String("nonce", "", "optional hex nonce")
		serialTarget := fs.String("serial-target", "", "optional host:port for tcp_sol")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *jobID == "" {
			fmt.Fprintln(os.Stderr, "error: -job is required")
			return 2
		}
		req := map[string]any{
			"policy_id":       *policyID,
			"trust_bundle_id": *tbID,
			"pcr_bank":        *pcrBank,
			"nonce_hex":       *nonce,
			"serial_target":   *serialTarget,
		}
		if *evidenceFile != "" {
			raw, err := os.ReadFile(*evidenceFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "read evidence file: %v\n", err)
				return 2
			}
			var ev any
			if err := json.Unmarshal(raw, &ev); err != nil {
				fmt.Fprintf(os.Stderr, "parse evidence file: %v\n", err)
				return 2
			}
			req["evidence"] = ev
		}
		code, body, err := apiDo(http.MethodPost, *apiURL, *token, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/attest/tpm", req)
		return printAPIResult(code, body, err, *asJSON)

	case "policy":
		return cmdAttestPolicy(args[1:])
	case "receipt":
		return cmdAttestReceipt(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown attest subcommand %q\n", args[0])
		return 2
	}
}

func cmdAttestPolicy(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal attest policy list | get | put | delete")
		return 2
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("attest policy list", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, "/v1/attest/policies", nil)
		return printAPIResult(code, body, err, *asJSON)
	case "get":
		fs := flag.NewFlagSet("attest policy get", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "policy ID")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, "/v1/attest/policies/"+url.PathEscape(*id), nil)
		return printAPIResult(code, body, err, *asJSON)
	case "put":
		fs := flag.NewFlagSet("attest policy put", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "policy ID (optional if present in file)")
		filePath := fs.String("file", "", "policy JSON file path")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		raw, err := os.ReadFile(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read policy file: %v\n", err)
			return 2
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			fmt.Fprintf(os.Stderr, "parse policy JSON: %v\n", err)
			return 2
		}
		if *id == "" {
			*id, _ = doc["id"].(string)
		}
		if *id != "" {
			code, body, err := apiDo(http.MethodPut, *apiURL, *token, "/v1/attest/policies/"+url.PathEscape(*id), doc)
			return printAPIResult(code, body, err, *asJSON)
		}
		code, body, err := apiDo(http.MethodPost, *apiURL, *token, "/v1/attest/policies", doc)
		return printAPIResult(code, body, err, *asJSON)
	case "delete":
		fs := flag.NewFlagSet("attest policy delete", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "policy ID")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		code, body, err := apiDo(http.MethodDelete, *apiURL, *token, "/v1/attest/policies/"+url.PathEscape(*id), nil)
		return printAPIResult(code, body, err, *asJSON)
	default:
		fmt.Fprintf(os.Stderr, "unknown attest policy subcommand %q\n", args[0])
		return 2
	}
}

func cmdAttestReceipt(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal attest receipt list | get")
		return 2
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("attest receipt list", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		deviceID := fs.String("device", "", "filter by device ID")
		jobID := fs.String("job", "", "filter by job ID")
		limit := fs.Int("limit", 0, "page size")
		cursor := fs.String("cursor", "", "opaque pagination cursor")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		q := url.Values{}
		if *deviceID != "" {
			q.Set("device_id", *deviceID)
		}
		if *jobID != "" {
			q.Set("job_id", *jobID)
		}
		if *limit > 0 {
			q.Set("limit", strconv.Itoa(*limit))
		}
		if strings.TrimSpace(*cursor) != "" {
			q.Set("cursor", strings.TrimSpace(*cursor))
		}
		p := "/v1/attest/receipts"
		if enc := q.Encode(); enc != "" {
			p += "?" + enc
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, p, nil)
		return printAPIResult(code, body, err, *asJSON)
	case "get":
		fs := flag.NewFlagSet("attest receipt get", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "receipt ID")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, "/v1/attest/receipts/"+url.PathEscape(*id), nil)
		return printAPIResult(code, body, err, *asJSON)
	default:
		fmt.Fprintf(os.Stderr, "unknown attest receipt subcommand %q\n", args[0])
		return 2
	}
}

func cmdSanitize(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal sanitize run | redfish | cert")
		return 2
	}
	switch args[0] {
	case "run":
		fs := flag.NewFlagSet("sanitize run", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		jobID := fs.String("job", "", "active job ID")
		level := fs.String("level", "clear", "clear or purge")
		method := fs.String("method", "", "optional explicit purge method")
		targets := fs.String("targets", "", "comma-separated device paths")
		psidBlob := fs.String("psid-secret-blob", "", "optional RAM-only secret blob ID for Opal PSID revert")
		incPlat := fs.Bool("include-platform", false, "also clear TPM 2.0 and platform state")
		samples := fs.Int("sample-count", 8, "random-sector readback sample count")
		serialTarget := fs.String("serial-target", "", "optional host:port for tcp_sol")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *jobID == "" {
			fmt.Fprintln(os.Stderr, "error: -job is required")
			return 2
		}
		var targetList []string
		for t := range strings.SplitSeq(*targets, ",") {
			if s := strings.TrimSpace(t); s != "" {
				targetList = append(targetList, s)
			}
		}
		req := map[string]any{
			"level":            *level,
			"method":           *method,
			"targets":          targetList,
			"psid_secret_blob": *psidBlob,
			"include_platform": *incPlat,
			"sample_count":     *samples,
			"serial_target":    *serialTarget,
		}
		code, body, err := apiDo(http.MethodPost, *apiURL, *token, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/guest/sanitize", req)
		return printAPIResult(code, body, err, *asJSON)

	case "redfish":
		fs := flag.NewFlagSet("sanitize redfish", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		jobID := fs.String("job", "", "active job ID")
		level := fs.String("level", "purge", "clear or purge")
		drives := fs.String("drives", "", "comma-separated Redfish Drive URIs")
		incPlat := fs.Bool("include-platform", false, "include platform purge")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *jobID == "" {
			fmt.Fprintln(os.Stderr, "error: -job is required")
			return 2
		}
		var driveList []string
		for d := range strings.SplitSeq(*drives, ",") {
			if s := strings.TrimSpace(d); s != "" {
				driveList = append(driveList, s)
			}
		}
		req := map[string]any{"level": *level, "drive_uris": driveList, "include_platform": *incPlat}
		code, body, err := apiDo(http.MethodPost, *apiURL, *token, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/redfish/sanitize", req)
		return printAPIResult(code, body, err, *asJSON)

	case "cert":
		return cmdSanitizeCert(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown sanitize subcommand %q\n", args[0])
		return 2
	}
}

func cmdSanitizeCert(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal sanitize cert list | get")
		return 2
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("sanitize cert list", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		deviceID := fs.String("device", "", "filter by device ID")
		jobID := fs.String("job", "", "filter by job ID")
		limit := fs.Int("limit", 0, "page size")
		cursor := fs.String("cursor", "", "opaque pagination cursor")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		q := url.Values{}
		if *deviceID != "" {
			q.Set("device_id", *deviceID)
		}
		if *jobID != "" {
			q.Set("job_id", *jobID)
		}
		if *limit > 0 {
			q.Set("limit", strconv.Itoa(*limit))
		}
		if strings.TrimSpace(*cursor) != "" {
			q.Set("cursor", strings.TrimSpace(*cursor))
		}
		p := "/v1/sanitization/certificates"
		if enc := q.Encode(); enc != "" {
			p += "?" + enc
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, p, nil)
		return printAPIResult(code, body, err, *asJSON)
	case "get":
		fs := flag.NewFlagSet("sanitize cert get", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "certificate ID")
		format := fs.String("format", "json", "json or markdown")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		p := "/v1/sanitization/certificates/" + url.PathEscape(*id)
		if strings.EqualFold(*format, "markdown") {
			p += "?format=markdown"
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, p, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 6
		}
		if strings.EqualFold(*format, "markdown") && code >= 200 && code < 300 {
			_, _ = os.Stdout.Write(body)
			return 0
		}
		return printAPIResult(code, body, nil, *asJSON)
	default:
		fmt.Fprintf(os.Stderr, "unknown sanitize cert subcommand %q\n", args[0])
		return 2
	}
}

func cmdTrustBundle(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal trust-bundle schema | list | get | import | put | export | verify | delete")
		return 2
	}
	switch args[0] {
	case "schema":
		fs := flag.NewFlagSet("trust-bundle schema", flag.ContinueOnError)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		_, _ = fmt.Fprintln(os.Stdout, `{"$schema":"shoal://schemas/trust_bundle.v1.json","schema_version":1,"categories":["tpm_cas","amd_sev","intel_tdx","nvidia_cc","tdisp","secure_boot"]}`)
		return 0
	case "list":
		fs := flag.NewFlagSet("trust-bundle list", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, "/v1/agent/trust-bundles", nil)
		return printAPIResult(code, body, err, *asJSON)
	case "get":
		fs := flag.NewFlagSet("trust-bundle get", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "trust bundle ID or ref")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, "/v1/agent/trust-bundles/"+url.PathEscape(*id), nil)
		return printAPIResult(code, body, err, *asJSON)
	case "import":
		fs := flag.NewFlagSet("trust-bundle import", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		filePath := fs.String("file", "", "trust bundle .tar.gz archive path")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		raw, err := os.ReadFile(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read file: %v\n", err)
			return 2
		}
		code, body, err := apiDoBytes(http.MethodPost, *apiURL, *token, "/v1/agent/trust-bundles", "application/gzip", raw)
		return printAPIResult(code, body, err, *asJSON)
	case "put":
		fs := flag.NewFlagSet("trust-bundle put", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "trust bundle ID")
		filePath := fs.String("file", "", "trust bundle JSON input file")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		raw, err := os.ReadFile(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read file: %v\n", err)
			return 2
		}
		code, body, err := apiDoBytes(http.MethodPut, *apiURL, *token, "/v1/agent/trust-bundles/"+url.PathEscape(*id), "application/json", raw)
		return printAPIResult(code, body, err, *asJSON)
	case "export":
		fs := flag.NewFlagSet("trust-bundle export", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "trust bundle ID")
		outPath := fs.String("out", "", "output .tar.gz path")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		code, body, err := apiDo(http.MethodGet, *apiURL, *token, "/v1/agent/trust-bundles/"+url.PathEscape(*id)+"/export", nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 6
		}
		if code < 200 || code >= 300 {
			_, _ = os.Stderr.Write(body)
			return 2
		}
		if *outPath != "" {
			if err := os.WriteFile(*outPath, body, 0o600); err != nil {
				fmt.Fprintf(os.Stderr, "write %s: %v\n", *outPath, err)
				return 1
			}
			return 0
		}
		_, _ = os.Stdout.Write(body)
		return 0
	case "verify":
		fs := flag.NewFlagSet("trust-bundle verify", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "trust bundle ID")
		filePath := fs.String("file", "", "trust bundle .tar.gz archive path")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *filePath != "" {
			raw, err := os.ReadFile(*filePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "read file: %v\n", err)
				return 2
			}
			code, body, err := apiDoBytes(http.MethodPost, *apiURL, *token, "/v1/agent/trust-bundles/verify", "application/gzip", raw)
			return printAPIResult(code, body, err, *asJSON)
		}
		code, body, err := apiDo(http.MethodPost, *apiURL, *token, "/v1/agent/trust-bundles/verify", map[string]string{"id": *id})
		return printAPIResult(code, body, err, *asJSON)
	case "delete":
		fs := flag.NewFlagSet("trust-bundle delete", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		id := fs.String("id", "", "trust bundle ID")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		code, body, err := apiDo(http.MethodDelete, *apiURL, *token, "/v1/agent/trust-bundles/"+url.PathEscape(*id), nil)
		return printAPIResult(code, body, err, *asJSON)
	default:
		fmt.Fprintf(os.Stderr, "unknown trust-bundle subcommand %q\n", args[0])
		return 2
	}
}

func cmdCC(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal cc configure | probe | attest")
		return 2
	}
	switch args[0] {
	case "configure":
		fs := flag.NewFlagSet("cc configure", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		jobID := fs.String("job", "", "active job ID")
		tech := fs.String("technology", "", "amd-sev-snp | intel-tdx | pcie-tdisp | nvidia-cc")
		reboot := fs.Bool("reboot", false, "reboot host after applying BIOS attributes")
		waitConfirm := fs.Bool("wait-for-confirm", false, "poll active /Bios attributes until requested settings match")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		code, body, err := apiDo(http.MethodPost, *apiURL, *token, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/cc/configure", map[string]any{
			"technology":       *tech,
			"reboot":           *reboot,
			"wait_for_confirm": *waitConfirm,
		})
		return printAPIResult(code, body, err, *asJSON)
	case "probe":
		fs := flag.NewFlagSet("cc probe", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		jobID := fs.String("job", "", "active job ID")
		serialTarget := fs.String("serial-target", "", "optional host:port for tcp_sol")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		code, body, err := apiDo(http.MethodPost, *apiURL, *token, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/cc/probe", map[string]any{
			"serial_target": *serialTarget,
		})
		return printAPIResult(code, body, err, *asJSON)
	case "attest":
		fs := flag.NewFlagSet("cc attest", flag.ContinueOnError)
		apiURL, token := addAPIFlags(fs)
		jobID := fs.String("job", "", "active job ID")
		tbID := fs.String("trust-bundle", "", "optional trust bundle ID")
		evFile := fs.String("evidence-file", "", "CC evidence JSON file")
		asJSON := fs.Bool("json", false, "emit raw JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		req := map[string]any{"trust_bundle_id": *tbID}
		if *evFile != "" {
			raw, err := os.ReadFile(*evFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "read evidence file: %v\n", err)
				return 2
			}
			var ev any
			if err := json.Unmarshal(raw, &ev); err != nil {
				fmt.Fprintf(os.Stderr, "parse evidence file: %v\n", err)
				return 2
			}
			req["evidence"] = ev
		}
		code, body, err := apiDo(http.MethodPost, *apiURL, *token, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/cc/attest", req)
		return printAPIResult(code, body, err, *asJSON)
	default:
		fmt.Fprintf(os.Stderr, "unknown cc subcommand %q\n", args[0])
		return 2
	}
}

func addAPIFlags(fs *flag.FlagSet) (apiURL, token *string) {
	apiURL = fs.String("api", defaultAPIURL(), "Shoal daemon base URL (or SHOAL_API_URL)")
	token = fs.String("token", os.Getenv("SHOAL_API_TOKEN"), "API Bearer token (or SHOAL_API_TOKEN)")
	return apiURL, token
}

func apiDo(method, baseURL, token, path string, reqBody any) (status int, respBody []byte, err error) {
	return newPrimClient(baseURL, token, 2*time.Minute).callJSON(method, path, reqBody)
}

func apiDoBytes(method, baseURL, token, path, contentType string, raw []byte) (status int, respBody []byte, err error) {
	u := strings.TrimRight(baseURL, "/") + path
	req, err := http.NewRequestWithContext(context.Background(), method, u, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := newCLIHTTPClient(2 * time.Minute)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

func printAPIResult(code int, body []byte, err error, asJSON bool) int {
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 6
	}
	_ = asJSON
	if len(body) > 0 {
		if code >= 200 && code < 300 {
			_, _ = os.Stdout.Write(body)
			if body[len(body)-1] != '\n' {
				_, _ = os.Stdout.WriteString("\n")
			}
		} else {
			_, _ = os.Stderr.Write(body)
			if body[len(body)-1] != '\n' {
				_, _ = os.Stderr.WriteString("\n")
			}
		}
	}
	if code >= 200 && code < 300 {
		return 0
	}
	if code == http.StatusForbidden {
		return 3
	}
	if code == http.StatusConflict {
		return 4
	}
	return 2
}
