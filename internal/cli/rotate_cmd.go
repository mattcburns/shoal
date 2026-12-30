// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/primitives"
)

type authKeyRevokerAdapter struct {
	store *auth.Store
}

func (a authKeyRevokerAdapter) RevokeKeysBefore(ctx context.Context, cutoff time.Time) ([]string, error) {
	if a.store == nil {
		return nil, nil
	}
	var revoked []string
	for _, k := range a.store.ListKeys() {
		if k.Disabled || !k.CreatedAt.Before(cutoff) {
			continue
		}
		if _, err := a.store.RevokeKey(ctx, k.KeyID); err != nil {
			return revoked, err
		}
		revoked = append(revoked, k.KeyID)
	}
	return revoked, nil
}

type selectorFlag map[string]string

func (s *selectorFlag) String() string {
	var parts []string
	for k, v := range *s {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, ",")
}

func (s *selectorFlag) Set(val string) error {
	k, v, ok := strings.Cut(val, "=")
	if !ok || strings.TrimSpace(k) == "" {
		return fmt.Errorf("selector must be key=value, got %q", val)
	}
	if *s == nil {
		*s = make(map[string]string)
	}
	(*s)[strings.TrimSpace(k)] = strings.TrimSpace(v)
	return nil
}

func emitRotateResult(baseURL string, status int, raw []byte, err error) int {
	if err != nil {
		writeCLIError(os.Stderr, "daemon_unreachable", fmt.Sprintf("cannot reach shoal serve at %s: %v", baseURL, err))
		return 6
	}
	if status < 200 || status >= 300 {
		if len(bytes.TrimSpace(raw)) > 0 {
			_, _ = os.Stderr.Write(raw)
			if raw[len(raw)-1] != '\n' {
				_, _ = fmt.Fprintln(os.Stderr)
			}
		} else {
			writeCLIError(os.Stderr, "error", fmt.Sprintf("HTTP %d", status))
		}
		return mapStatusToExitCode(status)
	}
	_, _ = os.Stdout.Write(raw)
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		_, _ = fmt.Fprintln(os.Stdout)
	}
	return 0
}

func cmdRotate(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal rotate <passwords|certs|list|get|items|pause|resume|cancel|retry|delete> [flags]")
		return 2
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "passwords":
		return cmdRotateCreate(rest, primitives.RotationKindPassword)
	case "certs":
		return cmdRotateCreate(rest, primitives.RotationKindCert)
	case "list":
		return cmdRotateList(rest)
	case "get":
		return cmdRotateGet(rest)
	case "items":
		return cmdRotateItems(rest)
	case "pause":
		return cmdRotateAction(rest, "pause", http.MethodPost)
	case "resume":
		return cmdRotateAction(rest, "resume", http.MethodPost)
	case "cancel":
		return cmdRotateAction(rest, "cancel", http.MethodPost)
	case "retry":
		return cmdRotateRetry(rest)
	case "delete":
		return cmdRotateAction(rest, "delete", http.MethodDelete)
	default:
		fmt.Fprintf(os.Stderr, "unknown rotate subcommand %q\n", sub)
		return 2
	}
}

func cmdRotateCreate(args []string, kind string) int {
	fs := flag.NewFlagSet("rotate "+kind, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL := fs.String("api-url", defaultAPIURL(), "Shoal API base URL")
	token := fs.String("api-token", os.Getenv("SHOAL_API_TOKEN"), "Shoal API bearer token")
	var selector selectorFlag
	fs.Var(&selector, "selector", "Device label selector key=value (repeatable)")
	devicesCSV := fs.String("devices", "", "Comma-separated device IDs")
	mode := fs.String("mode", primitives.RotationModeCanary, "canary | emergency")
	splitSet := false
	splitShared := fs.Bool("split-shared-refs", false, "Split shared credential_ref entries into per-device unique refs")
	refTemplate := fs.String("ref-template", "", "Template for split credential refs ({device_id}, {old_ref}, {run_id})")
	maxConc := fs.Int("max-concurrency", 0, "Max concurrent BMC rotations (1-32)")
	canaryCount := fs.Int("canary-count", 0, "Canary batch size for canary mode")
	maxFailures := fs.Int("max-failures", -1, "Max failures before halting (-1 uses mode default)")
	verifyLogin := fs.Bool("verify-login", true, "Verify fresh BMC login after password rotation")
	fromBlob := fs.String("from-secret-blob", "", "Secret blob ID containing password")
	pwLen := fs.Int("length", 0, "Generated password length")
	user := fs.String("username", "", "Target BMC account username")
	reason := fs.String("reason", "", "Audit reason for this rotation run")
	idemKey := fs.String("idempotency-key", "", "Idempotency key")
	dryRun := fs.Bool("dry-run", false, "Preview shared-ref split plan without mutating BMCs")
	revokeBefore := fs.String("revoke-api-keys-before", "", "RFC3339 cutoff to revoke Shoal API keys (emergency mode, requires auth:manage)")
	emitRekey := fs.Bool("emit-rekey-reminder", false, "Emit secrets rekey reminder event and checklist")
	auditSince := fs.String("export-audit-since", "", "RFC3339 timestamp for audit query link")
	_ = fs.Bool("json", true, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "split-shared-refs" {
			splitSet = true
		}
	})

	req := primitives.CreateRotationRequest{
		Kind:              kind,
		Mode:              *mode,
		Selector:          map[string]string(selector),
		RefTemplate:       *refTemplate,
		MaxConcurrency:    *maxConc,
		CanaryCount:       *canaryCount,
		VerifyLogin:       verifyLogin,
		FromSecretBlob:    *fromBlob,
		PasswordLength:    *pwLen,
		Username:          *user,
		Reason:            *reason,
		IdempotencyKey:    *idemKey,
		DryRun:            *dryRun,
		EmitRekeyReminder: *emitRekey,
	}
	if strings.TrimSpace(*devicesCSV) != "" {
		for part := range strings.SplitSeq(*devicesCSV, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				req.DeviceIDs = append(req.DeviceIDs, trimmed)
			}
		}
	}
	if splitSet {
		req.SplitSharedRefs = splitShared
	}
	if *maxFailures >= 0 {
		req.MaxFailures = maxFailures
	}
	if strings.TrimSpace(*revokeBefore) != "" {
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(*revokeBefore))
		if err != nil {
			writeCLIError(os.Stderr, "validation_error", "invalid -revoke-api-keys-before timestamp: "+err.Error())
			return 2
		}
		req.RevokeAPIKeysBefore = &ts
	}
	if strings.TrimSpace(*auditSince) != "" {
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(*auditSince))
		if err != nil {
			writeCLIError(os.Stderr, "validation_error", "invalid -export-audit-since timestamp: "+err.Error())
			return 2
		}
		req.ExportAuditSince = &ts
	}

	c := newPrimClient(*apiURL, *token, 60*time.Second)
	status, raw, err := c.callJSON(http.MethodPost, "/v1/security/rotations", req)
	return emitRotateResult(c.baseURL, status, raw, err)
}

func cmdRotateList(args []string) int {
	fs := flag.NewFlagSet("rotate list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL := fs.String("api-url", defaultAPIURL(), "Shoal API base URL")
	token := fs.String("api-token", os.Getenv("SHOAL_API_TOKEN"), "Shoal API bearer token")
	state := fs.String("state", "", "Optional run state filter")
	kind := fs.String("kind", "", "Optional kind filter")
	mode := fs.String("mode", "", "Optional mode filter")
	limit := fs.Int("limit", 0, "Optional page size")
	cursor := fs.String("cursor", "", "Optional pagination cursor")
	_ = fs.Bool("json", true, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	q := url.Values{}
	if *state != "" {
		q.Set("state", *state)
	}
	if *kind != "" {
		q.Set("kind", *kind)
	}
	if *mode != "" {
		q.Set("mode", *mode)
	}
	if *limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", *limit))
	}
	if *cursor != "" {
		q.Set("cursor", *cursor)
	}
	path := "/v1/security/rotations"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	c := newPrimClient(*apiURL, *token, 30*time.Second)
	status, raw, err := c.callJSON(http.MethodGet, path, nil)
	return emitRotateResult(c.baseURL, status, raw, err)
}

func cmdRotateGet(args []string) int {
	fs := flag.NewFlagSet("rotate get", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL := fs.String("api-url", defaultAPIURL(), "Shoal API base URL")
	token := fs.String("api-token", os.Getenv("SHOAL_API_TOKEN"), "Shoal API bearer token")
	id := fs.String("id", "", "Rotation run ID")
	_ = fs.Bool("json", true, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	runID := strings.TrimSpace(*id)
	if runID == "" && fs.NArg() > 0 {
		runID = strings.TrimSpace(fs.Arg(0))
	}
	if runID == "" {
		writeCLIError(os.Stderr, "validation_error", "rotation run id is required")
		return 2
	}
	c := newPrimClient(*apiURL, *token, 30*time.Second)
	status, raw, err := c.callJSON(http.MethodGet, "/v1/security/rotations/"+url.PathEscape(runID), nil)
	return emitRotateResult(c.baseURL, status, raw, err)
}

func cmdRotateItems(args []string) int {
	fs := flag.NewFlagSet("rotate items", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL := fs.String("api-url", defaultAPIURL(), "Shoal API base URL")
	token := fs.String("api-token", os.Getenv("SHOAL_API_TOKEN"), "Shoal API bearer token")
	id := fs.String("id", "", "Rotation run ID")
	state := fs.String("state", "", "Optional item state filter")
	limit := fs.Int("limit", 0, "Optional page size")
	cursor := fs.String("cursor", "", "Optional pagination cursor")
	_ = fs.Bool("json", true, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	runID := strings.TrimSpace(*id)
	if runID == "" && fs.NArg() > 0 {
		runID = strings.TrimSpace(fs.Arg(0))
	}
	if runID == "" {
		writeCLIError(os.Stderr, "validation_error", "rotation run id is required")
		return 2
	}
	q := url.Values{}
	if *state != "" {
		q.Set("state", *state)
	}
	if *limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", *limit))
	}
	if *cursor != "" {
		q.Set("cursor", *cursor)
	}
	path := "/v1/security/rotations/" + url.PathEscape(runID) + "/items"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	c := newPrimClient(*apiURL, *token, 30*time.Second)
	status, raw, err := c.callJSON(http.MethodGet, path, nil)
	return emitRotateResult(c.baseURL, status, raw, err)
}

func cmdRotateAction(args []string, verb, method string) int {
	fs := flag.NewFlagSet("rotate "+verb, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL := fs.String("api-url", defaultAPIURL(), "Shoal API base URL")
	token := fs.String("api-token", os.Getenv("SHOAL_API_TOKEN"), "Shoal API bearer token")
	id := fs.String("id", "", "Rotation run ID")
	_ = fs.Bool("json", true, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	runID := strings.TrimSpace(*id)
	if runID == "" && fs.NArg() > 0 {
		runID = strings.TrimSpace(fs.Arg(0))
	}
	if runID == "" {
		writeCLIError(os.Stderr, "validation_error", "rotation run id is required")
		return 2
	}
	path := "/v1/security/rotations/" + url.PathEscape(runID)
	if verb != "delete" {
		path += "/" + verb
	}
	c := newPrimClient(*apiURL, *token, 30*time.Second)
	status, raw, err := c.callJSON(method, path, nil)
	return emitRotateResult(c.baseURL, status, raw, err)
}

func cmdRotateRetry(args []string) int {
	fs := flag.NewFlagSet("rotate retry", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL := fs.String("api-url", defaultAPIURL(), "Shoal API base URL")
	token := fs.String("api-token", os.Getenv("SHOAL_API_TOKEN"), "Shoal API bearer token")
	id := fs.String("id", "", "Rotation run ID")
	devicesCSV := fs.String("devices", "", "Optional comma-separated device IDs to retry")
	_ = fs.Bool("json", true, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	runID := strings.TrimSpace(*id)
	if runID == "" && fs.NArg() > 0 {
		runID = strings.TrimSpace(fs.Arg(0))
	}
	if runID == "" {
		writeCLIError(os.Stderr, "validation_error", "rotation run id is required")
		return 2
	}
	var payload struct {
		DeviceIDs []string `json:"device_ids,omitempty"`
	}
	if strings.TrimSpace(*devicesCSV) != "" {
		for part := range strings.SplitSeq(*devicesCSV, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				payload.DeviceIDs = append(payload.DeviceIDs, trimmed)
			}
		}
	}
	c := newPrimClient(*apiURL, *token, 30*time.Second)
	status, raw, err := c.callJSON(http.MethodPost, "/v1/security/rotations/"+url.PathEscape(runID)+"/retry", payload)
	return emitRotateResult(c.baseURL, status, raw, err)
}
