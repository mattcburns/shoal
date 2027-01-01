// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
	"github.com/mattcburns/shoal/internal/primitives"
)

type repeatFlag []string

func (r *repeatFlag) String() string { return strings.Join(*r, ",") }
func (r *repeatFlag) Set(v string) error {
	*r = append(*r, v)
	return nil
}

type primClient struct {
	baseURL string
	token   string
	http    *http.Client
	out     io.Writer
	errOut  io.Writer
}

func defaultAPIURL() string {
	if defURL := strings.TrimSpace(os.Getenv("SHOAL_API_URL")); defURL != "" {
		return defURL
	}
	addr := strings.TrimSpace(os.Getenv("SHOAL_HTTP_ADDR"))
	switch {
	case addr == "":
		return "http://localhost:8088"
	case strings.HasPrefix(addr, ":"):
		return "http://localhost" + addr
	case strings.HasPrefix(addr, "http://"), strings.HasPrefix(addr, "https://"):
		return addr
	default:
		return "http://" + addr
	}
}

func addCommonPrimFlags(fs *flag.FlagSet) (apiURL, token *string) {
	apiURL = fs.String("api", defaultAPIURL(), "Shoal daemon base URL (or SHOAL_API_URL)")
	token = fs.String("token", os.Getenv("SHOAL_API_TOKEN"), "API Bearer token (or SHOAL_API_TOKEN)")
	_ = fs.Bool("json", true, "emit structured JSON output")
	return apiURL, token
}

func newCLIHTTPClient(timeout time.Duration) *http.Client {
	client := &http.Client{Timeout: timeout}
	if baseTr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := baseTr.Clone()
		mode, err := tlsutil.ParsePQCMode(os.Getenv("SHOAL_TLS_PQC_MODE"))
		if err != nil {
			mode = tlsutil.PQCModeHybrid
		}
		if tlsCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface: "cli",
			Mode:    mode,
		}); err == nil {
			tr.TLSClientConfig = tlsCfg
			client.Transport = tr
		}
	}
	return client
}

func newPrimClient(baseURL, token string, timeout time.Duration) *primClient {
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	return &primClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		http:    newCLIHTTPClient(timeout),
		out:     os.Stdout,
		errOut:  os.Stderr,
	}
}

func (c *primClient) callJSON(method, path string, reqBody any) (status int, respBody []byte, err error) {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, c.baseURL+path, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, respBytes, nil
}

func writeCLIError(w io.Writer, code, msg string) {
	if code == "" {
		code = "error"
	}
	b, err := json.Marshal(map[string]string{
		"code":  code,
		"error": msg,
	})
	if err != nil {
		_, _ = fmt.Fprintln(w, `{"code":"internal_error","error":"failed to encode error"}`)
		return
	}
	_, _ = fmt.Fprintf(w, "%s\n", b)
}

type ephemeralLeaseFlags struct {
	jobID               *string
	device              *string
	systemID            *string
	bmcURL              *string
	bmcUser             *string
	bmcPass             *string
	maintenanceOverride *bool
}

func addLeaseFlags(fs *flag.FlagSet) ephemeralLeaseFlags {
	return ephemeralLeaseFlags{
		jobID:               fs.String("job", "", "existing job ID (or use -device for an ephemeral lease)"),
		device:              fs.String("device", "", "device ID for an ephemeral one-shot lease when -job is omitted"),
		systemID:            fs.String("system-id", "", "optional Redfish system ID for ephemeral lease"),
		bmcURL:              fs.String("bmc-url", "", "optional BMC URL override for ephemeral lease"),
		bmcUser:             fs.String("bmc-user", "", "optional BMC username override for ephemeral lease"),
		bmcPass:             fs.String("bmc-pass", "", "optional BMC password override for ephemeral lease"),
		maintenanceOverride: fs.Bool("maintenance-override", false, "override maintenance_mode gate for ephemeral disruptive lease"),
	}
}

type leaseCaps struct {
	allowDisruptive         bool
	allowDestructive        bool
	allowCredentialMutation bool
}

func withJobLease(c *primClient, lf ephemeralLeaseFlags, caps leaseCaps, summary string, fn func(jobID string) int) int {
	if id := strings.TrimSpace(*lf.jobID); id != "" {
		return fn(id)
	}
	dev := strings.TrimSpace(*lf.device)
	if dev == "" {
		writeCLIError(c.errOut, "validation_error", "either -job or -device is required")
		return 2
	}
	startBody := map[string]any{
		"device_id":                 dev,
		"allow_disruptive":          caps.allowDisruptive,
		"allow_destructive":         caps.allowDestructive,
		"allow_credential_mutation": caps.allowCredentialMutation,
		"maintenance_override":      *lf.maintenanceOverride,
	}
	if s := strings.TrimSpace(*lf.systemID); s != "" {
		startBody["system_id"] = s
	}
	if s := strings.TrimSpace(*lf.bmcURL); s != "" {
		startBody["bmc_endpoint"] = s
	}
	if s := strings.TrimSpace(*lf.bmcUser); s != "" {
		startBody["bmc_username"] = s
	}
	if *lf.bmcPass != "" {
		startBody["bmc_password"] = *lf.bmcPass
	}
	status, raw, err := c.callJSON(http.MethodPost, "/v1/agent/jobs", startBody)
	if err != nil {
		writeCLIError(c.errOut, "daemon_unreachable", fmt.Sprintf("cannot reach shoal serve at %s: %v", c.baseURL, err))
		return 6
	}
	if status < 200 || status >= 300 {
		_, _ = c.errOut.Write(bytes.TrimSpace(raw))
		_, _ = fmt.Fprintln(c.errOut)
		return mapStatusToExitCode(status)
	}
	var started struct {
		Job struct {
			ID string `json:"job_id"`
		} `json:"job"`
	}
	if err := json.Unmarshal(raw, &started); err != nil || started.Job.ID == "" {
		writeCLIError(c.errOut, "internal_error", "failed to decode started ephemeral job")
		return 1
	}
	jobID := started.Job.ID
	rc := fn(jobID)
	esc := url.PathEscape(jobID)
	if rc == 0 {
		cs, _, cerr := c.callJSON(http.MethodPost, "/v1/agent/jobs/"+esc+"/complete", map[string]any{
			"summary": summary,
		})
		if cerr == nil && cs >= 200 && cs < 300 {
			return 0
		}
	}
	_, _, _ = c.callJSON(http.MethodPost, "/v1/agent/jobs/"+esc+"/cancel", map[string]any{
		"reason": "ephemeral lease cleanup",
	})
	return rc
}

func (c *primClient) doJSON(method, path string, reqBody any) int {
	status, respBytes, err := c.callJSON(method, path, reqBody)
	if err != nil {
		writeCLIError(c.errOut, "daemon_unreachable", fmt.Sprintf("cannot reach shoal serve at %s: %v", c.baseURL, err))
		return 6
	}
	if status >= 200 && status < 300 {
		var pretty bytes.Buffer
		if json.Indent(&pretty, bytes.TrimSpace(respBytes), "", "  ") == nil {
			_, _ = fmt.Fprintln(c.out, pretty.String())
		} else {
			_, _ = c.out.Write(respBytes)
		}
		return 0
	}
	_, _ = c.errOut.Write(bytes.TrimSpace(respBytes))
	_, _ = fmt.Fprintln(c.errOut)
	return mapStatusToExitCode(status)
}

func mapStatusToExitCode(status int) int {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound:
		return 2
	case http.StatusForbidden, http.StatusUnauthorized:
		return 3
	case http.StatusConflict:
		return 4
	case http.StatusGatewayTimeout, http.StatusRequestTimeout:
		return 5
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return 6
	case http.StatusTooManyRequests:
		return 7
	default:
		return 1
	}
}

func cmdPrimitives(args []string) int {
	sub := "list"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "list":
		fs := flag.NewFlagSet("primitives list", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		group := fs.String("group", "", "filter by primitive group (job, events, plan, redfish, blob, media, verify, guidance)")
		_ = fs.Bool("json", true, "emit JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		all := primitives.Catalog()
		if *group != "" {
			var filtered []primitives.PrimitiveSpec
			for _, sp := range all {
				if strings.EqualFold(sp.Group, *group) {
					filtered = append(filtered, sp)
				}
			}
			all = filtered
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"primitives": all})
		return 0

	case "describe":
		fs := flag.NewFlagSet("primitives describe", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		nameFlag := fs.String("name", "", "primitive name (e.g. media.compose-iso)")
		_ = fs.Bool("json", true, "emit JSON")
		var posName string
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			posName = rest[0]
			rest = rest[1:]
		}
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		target := *nameFlag
		if target == "" {
			target = posName
		}
		if target == "" && fs.NArg() > 0 {
			target = fs.Arg(0)
		}
		sp, ok := primitives.Describe(target)
		if !ok {
			writeCLIError(os.Stderr, "not_found", "unknown primitive "+target)
			return 2
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(sp)
		return 0

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal primitives <list|describe> [flags]\n")
		return 2
	}
}

func cmdAgentJob(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal job <start|status|list|trace|complete|cancel> [flags]\n")
		return 2
	}
	switch args[0] {
	case "start":
		fs := flag.NewFlagSet("job start", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		device := fs.String("device", "", "device ID, serial, or hostname")
		intent := fs.String("intent", "", "customer request / goal")
		bmcURL := fs.String("bmc-url", "", "optional BMC URL override")
		bmcUser := fs.String("bmc-user", "", "optional BMC username override")
		bmcPass := fs.String("bmc-pass", "", "optional BMC password override")
		sysID := fs.String("system-id", "", "optional Redfish ComputerSystem ID")
		serialTarget := fs.String("serial-target", "", "optional host:port for tcp_sol")
		disrupt := fs.Bool("allow-disruptive", false, "allow host resets, boot overrides, and BIOS/storage changes")
		destruct := fs.Bool("allow-destructive", false, "allow disk wipes and volume deletes")
		credMut := fs.Bool("allow-credential-mutation", false, "allow BMC AccountService password updates")
		allowSan := fs.Bool("allow-sanitize", false, "allow NIST SP 800-88 sanitization and platform purge")
		reqAtt := fs.Bool("require-attestation", false, "block secret blobs and stream_image until attestation passes")
		maintOverride := fs.Bool("maintenance-override", false, "override active-host maintenance_mode gate")
		idemKey := fs.String("idempotency-key", "", "optional idempotency key for safe retries")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs", primitives.StartJobInput{
			DeviceID:                *device,
			BMCEndpoint:             *bmcURL,
			BMCUsername:             *bmcUser,
			BMCPassword:             *bmcPass,
			SystemID:                *sysID,
			SerialTarget:            *serialTarget,
			Intent:                  *intent,
			AllowDisruptive:         *disrupt,
			AllowDestructive:        *destruct,
			AllowCredentialMutation: *credMut,
			AllowSanitize:           *allowSan,
			RequireAttestation:      *reqAtt,
			MaintenanceOverride:     *maintOverride,
			IdempotencyKey:          *idemKey,
		})

	case "status":
		fs := flag.NewFlagSet("job status", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodGet, "/v1/agent/jobs/"+url.PathEscape(*jobID), nil)

	case "list":
		fs := flag.NewFlagSet("job list", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		dev := fs.String("device", "", "optional device ID filter")
		limit := fs.Int("limit", 0, "page size")
		cursor := fs.String("cursor", "", "opaque pagination cursor")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		q := url.Values{}
		if *dev != "" {
			q.Set("device_id", *dev)
		}
		if *limit > 0 {
			q.Set("limit", strconv.Itoa(*limit))
		}
		if strings.TrimSpace(*cursor) != "" {
			q.Set("cursor", strings.TrimSpace(*cursor))
		}
		path := "/v1/agent/jobs"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodGet, path, nil)

	case "trace":
		fs := flag.NewFlagSet("job trace", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *jobID == "" && fs.NArg() > 0 {
			*jobID = fs.Arg(0)
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodGet, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/trace", nil)

	case "complete":
		fs := flag.NewFlagSet("job complete", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		summary := fs.String("summary", "completed", "completion summary")
		holdRescue := fs.Bool("hold-rescue", false, "keep VirtualISO mounted in rescue mode")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/complete", map[string]any{
			"summary":     *summary,
			"hold_rescue": *holdRescue,
		})

	case "cancel":
		fs := flag.NewFlagSet("job cancel", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		reason := fs.String("reason", "canceled via CLI", "cancellation reason")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 45*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/cancel", map[string]any{
			"reason": *reason,
		})

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal job <start|status|list|trace|complete|cancel> [flags]\n")
		return 2
	}
}

func cmdEvents(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal events <since|wait|history> [flags]\n")
		return 2
	}
	switch args[0] {
	case "since":
		fs := flag.NewFlagSet("events since", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "filter by job ID")
		devID := fs.String("device", "", "filter by device ID")
		afterSeq := fs.Uint64("after-seq", 0, "return events with seq > after-seq")
		types := fs.String("types", "", "comma-separated event type patterns")
		limit := fs.Int("limit", 200, "max events")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		v := url.Values{}
		if *jobID != "" {
			v.Set("job_id", *jobID)
		}
		if *devID != "" {
			v.Set("device_id", *devID)
		}
		v.Set("after_seq", fmt.Sprintf("%d", *afterSeq))
		if *types != "" {
			v.Set("types", *types)
		}
		v.Set("limit", fmt.Sprintf("%d", *limit))
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodGet, "/v1/events/since?"+v.Encode(), nil)

	case "wait":
		fs := flag.NewFlagSet("events wait", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "filter by job ID")
		devID := fs.String("device", "", "filter by device ID")
		afterSeq := fs.Uint64("after-seq", 0, "return events after sequence")
		until := fs.String("until", "", "comma-separated trigger patterns (e.g. media.first_byte_read,sol.marker)")
		types := fs.String("types", "", "optional filter on intermediate events")
		timeout := fs.Duration("timeout", 2*time.Minute, "max wait duration")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		v := url.Values{}
		if *jobID != "" {
			v.Set("job_id", *jobID)
		}
		if *devID != "" {
			v.Set("device_id", *devID)
		}
		v.Set("after_seq", fmt.Sprintf("%d", *afterSeq))
		if *until != "" {
			v.Set("until", *until)
		}
		if *types != "" {
			v.Set("types", *types)
		}
		v.Set("timeout", timeout.String())
		c := newPrimClient(*apiURL, *tok, *timeout+10*time.Second)
		return c.doJSON(http.MethodGet, "/v1/events/wait?"+v.Encode(), nil)

	case "history":
		fs := flag.NewFlagSet("events history", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		devID := fs.String("device", "", "device ID")
		jobID := fs.String("job", "", "optional job ID")
		since := fs.String("since", "", "duration (e.g. 24h) or RFC3339 timestamp")
		types := fs.String("types", "", "comma-separated event type patterns")
		limit := fs.Int("limit", 100, "max events")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		v := url.Values{}
		if *devID != "" {
			v.Set("device_id", *devID)
		}
		if *jobID != "" {
			v.Set("job_id", *jobID)
		}
		if *since != "" {
			v.Set("since", *since)
		}
		if *types != "" {
			v.Set("types", *types)
		}
		v.Set("limit", fmt.Sprintf("%d", *limit))
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return c.doJSON(http.MethodGet, "/v1/events/history?"+v.Encode(), nil)

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal events <since|wait|history> [flags]\n")
		return 2
	}
}

func cmdPlan(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal plan <set|checkpoint|pause> [flags]\n")
		return 2
	}
	switch args[0] {
	case "set":
		fs := flag.NewFlagSet("plan set", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		tasksJSON := fs.String("tasks-json", "", "JSON array of plan tasks")
		rationale := fs.String("rationale", "", "reason for initial plan or replan")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		var tasks []primitives.PlanTask
		if err := json.Unmarshal([]byte(*tasksJSON), &tasks); err != nil {
			fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", "invalid -tasks-json: "+err.Error())
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodPut, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/plan", map[string]any{
			"tasks":     tasks,
			"rationale": *rationale,
		})

	case "checkpoint":
		fs := flag.NewFlagSet("plan checkpoint", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		taskID := fs.String("task", "", "task ID")
		status := fs.String("status", "", "pending | in_progress | done | failed | skipped")
		evidence := fs.String("evidence", "", "concise observation / proof")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/plan/checkpoint", map[string]any{
			"task_id":  *taskID,
			"status":   *status,
			"evidence": *evidence,
		})

	case "pause", "pause-for-approval":
		fs := flag.NewFlagSet("plan pause", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		prompt := fs.String("prompt", "", "question for human operator")
		detected := fs.String("detected-state", "", "summary of unexpected hardware/disk state")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/plan/pause", map[string]any{
			"prompt":         *prompt,
			"detected_state": *detected,
		})

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal plan <set|checkpoint|pause> [flags]\n")
		return 2
	}
}

func cmdRedfish(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal redfish <map|request|power|boot-override|wait-task|push-firmware|rotate-password|cert|secure-boot|sanitize> [flags]\n")
		return 2
	}
	switch args[0] {
	case "map":
		fs := flag.NewFlagSet("redfish map", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		lf := addLeaseFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return withJobLease(c, lf, leaseCaps{}, "ephemeral redfish.map", func(jobID string) int {
			return c.doJSON(http.MethodGet, "/v1/agent/jobs/"+url.PathEscape(jobID)+"/redfish/map", nil)
		})

	case "power":
		fs := flag.NewFlagSet("redfish power", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		lf := addLeaseFlags(fs)
		resetType := fs.String("reset", "", "On | ForceOff | GracefulShutdown | GracefulRestart | ForceRestart | Nmi | ForceOn | PushPowerButton | PowerCycle")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 45*time.Second)
		return withJobLease(c, lf, leaseCaps{allowDisruptive: true}, "ephemeral redfish.power", func(jobID string) int {
			return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(jobID)+"/redfish/power", map[string]any{
				"reset_type": *resetType,
			})
		})

	case "boot-override":
		fs := flag.NewFlagSet("redfish boot-override", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		lf := addLeaseFlags(fs)
		target := fs.String("target", "", "cd | pxe | hdd | bios-setup | none")
		enabled := fs.String("enabled", "", "Once | Continuous | Disabled (optional)")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 45*time.Second)
		return withJobLease(c, lf, leaseCaps{allowDisruptive: true}, "ephemeral redfish.boot-override", func(jobID string) int {
			return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(jobID)+"/redfish/boot-override", map[string]any{
				"target":  *target,
				"enabled": *enabled,
			})
		})

	case "request":
		fs := flag.NewFlagSet("redfish request", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		method := fs.String("method", "GET", "HTTP method (GET, POST, PATCH, DELETE)")
		rfPath := fs.String("path", "", "Redfish URI path starting with /redfish/")
		bodyStr := fs.String("body", "", "optional JSON request body")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		rem := fs.Args()
		if *rfPath == "" && len(rem) >= 2 {
			*method = rem[0]
			*rfPath = rem[1]
		} else if *rfPath == "" && len(rem) == 1 {
			*rfPath = rem[0]
		}
		payload := map[string]any{
			"method": *method,
			"path":   *rfPath,
		}
		if strings.TrimSpace(*bodyStr) != "" {
			var raw json.RawMessage
			if err := json.Unmarshal([]byte(*bodyStr), &raw); err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", "invalid JSON -body: "+err.Error())
				return 2
			}
			payload["body"] = raw
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/redfish/request", payload)

	case "wait-task":
		fs := flag.NewFlagSet("redfish wait-task", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		taskURI := fs.String("task-uri", "", "Redfish Task URI (/redfish/v1/TaskService/Tasks/...)")
		bmcReboot := fs.Bool("bmc-reboot-expected", false, "tolerate transient BMC HTTP drops during BMC self-reset")
		timeout := fs.Duration("timeout", 10*time.Minute, "max wait duration")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *taskURI == "" && fs.NArg() > 0 {
			*taskURI = fs.Arg(0)
		}
		c := newPrimClient(*apiURL, *tok, *timeout+15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/redfish/wait-task", map[string]any{
			"task_uri":            *taskURI,
			"bmc_reboot_expected": *bmcReboot,
			"timeout":             timeout.String(),
		})

	case "rotate-password":
		fs := flag.NewFlagSet("redfish rotate-password", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		lf := addLeaseFlags(fs)
		generate := fs.Bool("generate", false, "generate a random BMC password")
		fromSecret := fs.String("from-secret", "", "ephemeral secret blob ID containing the new password")
		fromCredRef := fs.String("from-credential-ref", "", "existing credential_ref to roll back onto the BMC")
		username := fs.String("username", "", "optional BMC account username override")
		accountURI := fs.String("account-uri", "", "optional explicit Redfish Account URI")
		length := fs.Int("length", 24, "generated password length (16-64)")
		verifyLogin := fs.Bool("verify-login", true, "verify Redfish login with the rotated password before committing")
		newCredRef := fs.String("new-credential-ref", "", "optional new credential_ref (splits shared refs)")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		return withJobLease(c, lf, leaseCaps{allowCredentialMutation: true}, "ephemeral redfish.rotate-password", func(jobID string) int {
			return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(jobID)+"/redfish/rotate-password", map[string]any{
				"generate":            *generate,
				"from_secret_blob":    *fromSecret,
				"from_credential_ref": *fromCredRef,
				"username":            *username,
				"account_uri":         *accountURI,
				"length":              *length,
				"verify_login":        *verifyLogin,
				"new_credential_ref":  *newCredRef,
			})
		})

	case "cert":
		return cmdRedfishCert(args[1:])

	case "push-firmware":
		fs := flag.NewFlagSet("redfish push-firmware", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		blobID := fs.String("blob", "", "cached blob ID of firmware package")
		pushURI := fs.String("push-uri", "", "optional explicit Redfish HttpPushUri or MultipartHttpPushUri")
		var targets repeatFlag
		fs.Var(&targets, "target", "repeatable Redfish target URI (e.g. /redfish/v1/Managers/1)")
		applyTime := fs.String("apply-time", "", "optional @Redfish.OperationApplyTime (Immediate | OnReset)")
		forceRaw := fs.Bool("raw", false, "force raw application/octet-stream HttpPushUri upload instead of multipart")
		timeout := fs.Duration("timeout", 15*time.Minute, "upload timeout")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, *timeout+15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/redfish/push-firmware", map[string]any{
			"blob_id":    *blobID,
			"push_uri":   *pushURI,
			"targets":    []string(targets),
			"apply_time": *applyTime,
			"force_raw":  *forceRaw,
			"timeout":    timeout.String(),
		})

	case "secure-boot":
		fs := flag.NewFlagSet("redfish secure-boot", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		action := fs.String("action", "status", "status | enable | disable | reset-keys | enroll-key | delete-key")
		rkType := fs.String("reset-keys-type", "", "ResetKeysType for reset-keys")
		db := fs.String("database", "", "PK | KEK | db | dbx")
		certFile := fs.String("cert-file", "", "PEM certificate file for enroll-key")
		certID := fs.String("cert-id", "", "certificate ID for delete-key")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		var certPEM string
		if *certFile != "" {
			raw, err := os.ReadFile(*certFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
				return 2
			}
			certPEM = string(raw)
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/redfish/secure-boot", primitives.RedfishSecureBootRequest{
			Action:        *action,
			ResetKeysType: *rkType,
			Database:      *db,
			CertPEM:       certPEM,
			CertID:        *certID,
		})

	case "sanitize":
		return cmdSanitize(append([]string{"redfish"}, args[1:]...))

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal redfish <map|request|power|boot-override|wait-task|push-firmware|rotate-password|cert|secure-boot|sanitize> [flags]\n")
		return 2
	}
}

func cmdRedfishCert(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal redfish cert <inspect|csr|install> [flags]\n")
		return 2
	}
	switch args[0] {
	case "inspect":
		fs := flag.NewFlagSet("redfish cert inspect", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		lf := addLeaseFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return withJobLease(c, lf, leaseCaps{}, "ephemeral redfish.cert.inspect", func(jobID string) int {
			return c.doJSON(http.MethodGet, "/v1/agent/jobs/"+url.PathEscape(jobID)+"/redfish/cert", nil)
		})

	case "csr":
		fs := flag.NewFlagSet("redfish cert csr", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		lf := addLeaseFlags(fs)
		cn := fs.String("cn", "", "certificate CommonName")
		sans := fs.String("sans", "", "comma-separated Subject Alternative Names")
		org := fs.String("org", "", "Organization")
		country := fs.String("country", "", "two-letter Country code")
		colURI := fs.String("collection-uri", "", "optional explicit certificate collection URI")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		var altNames []string
		for s := range strings.SplitSeq(*sans, ",") {
			if t := strings.TrimSpace(s); t != "" {
				altNames = append(altNames, t)
			}
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		return withJobLease(c, lf, leaseCaps{allowCredentialMutation: true}, "ephemeral redfish.cert.csr", func(jobID string) int {
			return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(jobID)+"/redfish/cert/csr", map[string]any{
				"common_name":       *cn,
				"alternative_names": altNames,
				"organization":      *org,
				"country":           *country,
				"collection_uri":    *colURI,
			})
		})

	case "install":
		fs := flag.NewFlagSet("redfish cert install", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		lf := addLeaseFlags(fs)
		certFile := fs.String("cert-file", "", "path to signed certificate PEM file")
		certBlob := fs.String("cert-blob", "", "blob ID containing signed certificate PEM")
		chainFile := fs.String("chain-file", "", "optional path to CA chain PEM file")
		privKeyBlob := fs.String("private-key-secret-blob", "", "optional RAM secret blob ID containing private key PEM")
		certURI := fs.String("certificate-uri", "", "optional explicit Redfish Certificate URI")
		colURI := fs.String("collection-uri", "", "optional explicit Redfish CertificateCollection URI")
		certType := fs.String("cert-type", "", "certificate type (default PEM)")
		waitReady := fs.String("wait-ready-timeout", "30s", "wait duration for TLS verification")
		verifyTLS := fs.Bool("verify-tls", true, "verify live TLS fingerprint after install")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		certPEM := ""
		if strings.TrimSpace(*certFile) != "" {
			raw, err := os.ReadFile(*certFile)
			if err != nil {
				writeCLIError(os.Stderr, "validation_error", "read cert file: "+err.Error())
				return 2
			}
			certPEM = string(raw)
		}
		chainPEM := ""
		if strings.TrimSpace(*chainFile) != "" {
			raw, err := os.ReadFile(*chainFile)
			if err != nil {
				writeCLIError(os.Stderr, "validation_error", "read chain file: "+err.Error())
				return 2
			}
			chainPEM = string(raw)
		}
		c := newPrimClient(*apiURL, *tok, 90*time.Second)
		return withJobLease(c, lf, leaseCaps{allowCredentialMutation: true}, "ephemeral redfish.cert.install", func(jobID string) int {
			return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(jobID)+"/redfish/cert/install", map[string]any{
				"cert_pem":                certPEM,
				"cert_blob_id":            *certBlob,
				"chain_pem":               chainPEM,
				"private_key_secret_blob": *privKeyBlob,
				"certificate_uri":         *certURI,
				"collection_uri":          *colURI,
				"certificate_type":        *certType,
				"wait_ready_timeout":      *waitReady,
				"verify_tls":              *verifyTLS,
			})
		})

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal redfish cert <inspect|csr|install> [flags]\n")
		return 2
	}
}

func cmdBlob(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal blob <list|put|fetch|pull-oci|inspect-iso|expose> [flags]\n")
		return 2
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("blob list", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodGet, "/v1/agent/blobs", nil)

	case "put":
		fs := flag.NewFlagSet("blob put", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		name := fs.String("name", "", "filename")
		dataStr := fs.String("data", "", "inline text payload")
		filePath := fs.String("file", "", "read payload from local file")
		useStdin := fs.Bool("stdin", false, "read payload from stdin")
		secret := fs.Bool("secret", false, "store strictly in daemon RAM (purged on job exit)")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		var raw []byte
		switch {
		case *filePath != "":
			b, err := os.ReadFile(*filePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
				return 2
			}
			raw = b
		case *useStdin:
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
				return 2
			}
			raw = b
		default:
			raw = []byte(*dataStr)
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/blobs/put", map[string]any{
			"job_id":         *jobID,
			"filename":       *name,
			"content_base64": base64.StdEncoding.EncodeToString(raw),
			"secret":         *secret,
		})

	case "fetch":
		fs := flag.NewFlagSet("blob fetch", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "optional job ID")
		source := fs.String("source", "", "local SHOAL_ISO_DIR filename or http(s):// URL")
		sha := fs.String("sha256", "", "optional expected SHA-256 hex digest")
		name := fs.String("name", "", "optional filename override")
		passthrough := fs.Bool("passthrough", false, "stream HTTP(S) source on demand via Range pass-through with zero flash caching")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *source == "" && fs.NArg() > 0 {
			*source = fs.Arg(0)
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Minute)
		return c.doJSON(http.MethodPost, "/v1/agent/blobs/fetch", map[string]any{
			"job_id":      *jobID,
			"source":      *source,
			"sha256":      *sha,
			"filename":    *name,
			"passthrough": *passthrough,
		})

	case "pull-oci":
		fs := flag.NewFlagSet("blob pull-oci", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "optional job ID")
		img := fs.String("image", "", "OCI image reference")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *img == "" && fs.NArg() > 0 {
			*img = fs.Arg(0)
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Minute)
		return c.doJSON(http.MethodPost, "/v1/agent/blobs/pull-oci", map[string]any{
			"job_id":    *jobID,
			"image_ref": *img,
		})

	case "inspect-iso":
		fs := flag.NewFlagSet("blob inspect-iso", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		blobID := fs.String("blob", "", "blob ID")
		readPath := fs.String("read-path", "", "optional path inside ISO to read as text (e.g. efi/boot/boot.cfg)")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *blobID == "" && fs.NArg() > 0 {
			*blobID = fs.Arg(0)
		}
		q := ""
		if *readPath != "" {
			q = "?read_path=" + url.QueryEscape(*readPath)
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return c.doJSON(http.MethodGet, "/v1/agent/blobs/"+url.PathEscape(*blobID)+"/inspect-iso"+q, nil)

	case "expose":
		fs := flag.NewFlagSet("blob expose", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		blobID := fs.String("blob", "", "blob ID")
		name := fs.String("name", "", "optional filename in URL")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/blobs/expose", map[string]any{
			"job_id":   *jobID,
			"blob_id":  *blobID,
			"filename": *name,
		})

	case "evict":
		fs := flag.NewFlagSet("blob evict", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		blobID := fs.String("blob", "", "blob ID to evict from CAS cache")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *blobID == "" && fs.NArg() > 0 {
			*blobID = fs.Arg(0)
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodDelete, "/v1/agent/blobs/"+url.PathEscape(*blobID), nil)

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal blob <list|put|fetch|pull-oci|inspect-iso|expose|evict> [flags]\n")
		return 2
	}
}

func cmdMedia(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal media <compose-iso|insert|eject> [flags]\n")
		return 2
	}
	switch args[0] {
	case "compose-iso":
		fs := flag.NewFlagSet("media compose-iso", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		base := fs.String("base", "empty", "shoal-live | empty | <blob_id>")
		label := fs.String("label", "", "optional ISO9660 Volume ID")
		var overlays repeatFlag
		fs.Var(&overlays, "overlay", "repeatable <iso_path>=<blob_id|@inline_text>")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		var specs []primitives.OverlaySpec
		for _, raw := range overlays {
			eq := strings.IndexByte(raw, '=')
			if eq <= 0 {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n",
					"invalid -overlay (expected iso_path=blob_id or iso_path=@text): "+raw)
				return 2
			}
			isoPath := raw[:eq]
			val := raw[eq+1:]
			if strings.HasPrefix(val, "@") {
				specs = append(specs, primitives.OverlaySpec{ISOPath: isoPath, InlineText: val[1:]})
			} else {
				specs = append(specs, primitives.OverlaySpec{ISOPath: isoPath, BlobID: val})
			}
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/media/compose-iso", primitives.ComposeISORequest{
			Base:        *base,
			Overlays:    specs,
			VolumeLabel: *label,
		})

	case "insert":
		fs := flag.NewFlagSet("media insert", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		mediaURL := fs.String("url", "", "BMC-reachable ISO URL")
		bootOnce := fs.Bool("boot-once", true, "also set one-time CD boot override")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *mediaURL == "" && fs.NArg() > 0 {
			*mediaURL = fs.Arg(0)
		}
		c := newPrimClient(*apiURL, *tok, 45*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/media/insert", map[string]any{
			"url":       *mediaURL,
			"boot_once": *bootOnce,
		})

	case "eject":
		fs := flag.NewFlagSet("media eject", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 45*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/media/eject", map[string]any{})

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal media <compose-iso|insert|eject> [flags]\n")
		return 2
	}
}

func cmdConsole(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal console <read|expect|send|screenshot> [flags]\n")
		return 2
	}
	switch args[0] {
	case "read":
		fs := flag.NewFlagSet("console read", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		sinceOff := fs.Int("since-offset", 0, "byte offset from prior NextOffset")
		tailLines := fs.Int("tail", 0, "tail last N lines (when since-offset is 0)")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		v := url.Values{}
		v.Set("since_offset", fmt.Sprintf("%d", *sinceOff))
		if *tailLines > 0 {
			v.Set("tail", fmt.Sprintf("%d", *tailLines))
		}
		if *serialTarget != "" {
			v.Set("serial_target", *serialTarget)
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return c.doJSON(http.MethodGet, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/console/read?"+v.Encode(), nil)

	case "expect":
		fs := flag.NewFlagSet("console expect", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		var patterns repeatFlag
		var errPatterns repeatFlag
		fs.Var(&patterns, "pattern", "repeatable regex to match on SOL")
		fs.Var(&errPatterns, "error-pattern", "repeatable error regex (e.g. Kernel panic)")
		stall := fs.Duration("stall-timeout", 0, "optional serial stall timeout")
		timeout := fs.Duration("timeout", 5*time.Minute, "overall wait timeout")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		stallStr := ""
		if *stall > 0 {
			stallStr = stall.String()
		}
		c := newPrimClient(*apiURL, *tok, *timeout+10*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/console/expect", map[string]any{
			"patterns":       []string(patterns),
			"error_patterns": []string(errPatterns),
			"stall_timeout":  stallStr,
			"timeout":        timeout.String(),
			"serial_target":  *serialTarget,
		})

	case "send":
		fs := flag.NewFlagSet("console send", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		text := fs.String("text", "", "raw text to write over SOL")
		key := fs.String("key", "", "named key (ENTER, ESC, TAB, F1..F12, UP, DOWN, CTRL_C, CTRL_ALT_DEL)")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/console/send", map[string]any{
			"text":          *text,
			"key":           *key,
			"serial_target": *serialTarget,
		})

	case "screenshot":
		fs := flag.NewFlagSet("console screenshot", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		lf := addLeaseFlags(fs)
		kind := fs.String("kind", "current", "current | last_crash")
		inline := fs.Bool("inline", false, "include image_base64 in JSON output")
		outFile := fs.String("out", "", "optional path to write raw PNG/JPEG image bytes")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		wantInline := *inline || *outFile != ""
		return withJobLease(c, lf, leaseCaps{}, "ephemeral console.screenshot", func(jobID string) int {
			code, body, err := c.callJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(jobID)+"/console/screenshot", map[string]any{
				"kind":   *kind,
				"inline": wantInline,
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"daemon_unreachable"}`+"\n",
					fmt.Sprintf("cannot reach shoal serve at %s: %v", c.baseURL, err))
				return 6
			}
			if code >= 200 && code < 300 && *outFile != "" {
				var parsed struct {
					ImageBase64 string `json:"image_base64"`
				}
				if jerr := json.Unmarshal(body, &parsed); jerr == nil && parsed.ImageBase64 != "" {
					imgBytes, derr := base64.StdEncoding.DecodeString(parsed.ImageBase64)
					if derr != nil {
						fmt.Fprintf(os.Stderr, "decode screenshot: %v\n", derr)
						return 1
					}
					if werr := os.WriteFile(*outFile, imgBytes, 0o600); werr != nil {
						fmt.Fprintf(os.Stderr, "write %s: %v\n", *outFile, werr)
						return 1
					}
					if !*inline {
						var m map[string]any
						if json.Unmarshal(body, &m) == nil {
							delete(m, "image_base64")
							if stripped, merr := json.MarshalIndent(m, "", "  "); merr == nil {
								stripped = append(stripped, '\n')
								body = stripped
							}
						}
					}
				}
			}
			if code >= 200 && code < 300 {
				var pretty bytes.Buffer
				if json.Indent(&pretty, bytes.TrimSpace(body), "", "  ") == nil {
					_, _ = fmt.Fprintln(c.out, pretty.String())
				} else {
					_, _ = c.out.Write(body)
				}
				return 0
			}
			_, _ = c.errOut.Write(bytes.TrimSpace(body))
			_, _ = fmt.Fprintln(c.errOut)
			return mapStatusToExitCode(code)
		})

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal console <read|expect|send|screenshot> [flags]\n")
		return 2
	}
}

func cmdGuest(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal guest <boot-live|exec|stream-image|put-file|get-file> [flags]\n")
		return 2
	}
	switch args[0] {
	case "boot-live":
		fs := flag.NewFlagSet("guest boot-live", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		base := fs.String("base", "", "optional base ISO: shoal-live (default) or pass-through/local blob ID")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		transport := fs.String("transport", "", "guest transport: sol | dual | https")
		bootDelivery := fs.String("boot-delivery", "", "boot delivery: virtual-media | ipxe")
		netMode := fs.String("net-mode", "", "guest transit NIC mode for dual/https: dhcp | static")
		netIface := fs.String("net-iface", "", "optional guest transit NIC interface")
		netAddr := fs.String("net-addr", "", "static IP/CIDR for -net-mode static")
		netGW := fs.String("net-gw", "", "optional default gateway for -net-mode static")
		netVLAN := fs.Int("net-vlan", 0, "optional 802.1Q VLAN ID")
		timeout := fs.Duration("timeout", 5*time.Minute, "boot wait timeout")
		var overlays repeatFlag
		fs.Var(&overlays, "overlay", "repeatable <iso_path>=<blob_id|@inline_text>")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		specs, err := parseOverlayFlags(overlays)
		if err != nil {
			fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
			return 2
		}
		var netCfg *agent.GuestNetworkConfig
		if *netMode != "" || *netIface != "" || *netAddr != "" || *netGW != "" || *netVLAN > 0 {
			netCfg = &agent.GuestNetworkConfig{
				Mode:      *netMode,
				Interface: *netIface,
				Address:   *netAddr,
				Gateway:   *netGW,
				VLAN:      *netVLAN,
			}
		}
		c := newPrimClient(*apiURL, *tok, *timeout+15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/guest/boot-live", primitives.GuestBootLiveRequest{
			Base:         *base,
			Overlays:     specs,
			SerialTarget: *serialTarget,
			Transport:    *transport,
			BootDelivery: *bootDelivery,
			Network:      netCfg,
			TimeoutStr:   timeout.String(),
		})

	case "exec":
		fs := flag.NewFlagSet("guest exec", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		container := fs.String("container", "", "optional OCI .tar path inside guest (e.g. /cdrom/oci/tool.tar)")
		fwFlash := fs.Bool("firmware-flash", false, "engage anti-bricking flash_lock while command runs")
		timeout := fs.Duration("timeout", 15*time.Minute, "command timeout")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		var envs repeatFlag
		fs.Var(&envs, "env", "repeatable KEY=VALUE environment variable")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		cmdArgs := fs.Args()
		if len(cmdArgs) > 0 && cmdArgs[0] == "--" {
			cmdArgs = cmdArgs[1:]
		}
		if len(cmdArgs) == 0 {
			fmt.Fprintf(os.Stderr, `{"error":"guest exec requires a command after flags (e.g. -- lsblk -J)","code":"validation_error"}`+"\n")
			return 2
		}
		envMap := map[string]string{}
		for _, e := range envs {
			if k, v, ok := strings.Cut(e, "="); ok {
				envMap[k] = v
			}
		}
		c := newPrimClient(*apiURL, *tok, *timeout+15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/guest/rpc", map[string]any{
			"firmware_flash": *fwFlash,
			"serial_target":  *serialTarget,
			"timeout":        timeout.String(),
			"request": agent.GuestRPCRequest{
				Method:       "exec",
				Command:      cmdArgs[0],
				Args:         cmdArgs[1:],
				Env:          envMap,
				ContainerTar: *container,
				Timeout:      timeout.String(),
			},
		})

	case "stream-image":
		fs := flag.NewFlagSet("guest stream-image", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		src := fs.String("src", "", "source image path in guest (e.g. /cdrom/images/os.raw.gz)")
		dst := fs.String("dst", "", "target block device in guest (e.g. /dev/nvme0n1)")
		timeout := fs.Duration("timeout", 30*time.Minute, "streaming timeout")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, *timeout+15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/guest/rpc", map[string]any{
			"serial_target": *serialTarget,
			"timeout":       timeout.String(),
			"request": agent.GuestRPCRequest{
				Method:  "stream_image",
				Source:  *src,
				Target:  *dst,
				Timeout: timeout.String(),
			},
		})

	case "put-file":
		fs := flag.NewFlagSet("guest put-file", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		dstPath := fs.String("path", "", "destination path in guest")
		dataStr := fs.String("data", "", "inline text payload")
		filePath := fs.String("file", "", "local file to upload")
		useStdin := fs.Bool("stdin", false, "read payload from stdin")
		mode := fs.Uint("mode", 0o644, "file mode (octal)")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		var raw []byte
		switch {
		case *filePath != "":
			b, err := os.ReadFile(*filePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
				return 2
			}
			raw = b
		case *useStdin:
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
				return 2
			}
			raw = b
		default:
			raw = []byte(*dataStr)
		}
		c := newPrimClient(*apiURL, *tok, 2*time.Minute)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/guest/rpc", map[string]any{
			"serial_target": *serialTarget,
			"request": agent.GuestRPCRequest{
				Method:        "put_file",
				Path:          *dstPath,
				ContentBase64: base64.StdEncoding.EncodeToString(raw),
				Mode:          uint32(*mode & 0xffffffff),
			},
		})

	case "get-file":
		fs := flag.NewFlagSet("guest get-file", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		srcPath := fs.String("path", "", "file path in guest")
		maxBytes := fs.Int64("max-bytes", 128<<10, "maximum bytes to read")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 2*time.Minute)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/guest/rpc", map[string]any{
			"serial_target": *serialTarget,
			"request": agent.GuestRPCRequest{
				Method:   "get_file",
				Path:     *srcPath,
				MaxBytes: *maxBytes,
			},
		})

	case "sanitize":
		return cmdSanitize(append([]string{"run"}, args[1:]...))

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal guest <boot-live|exec|stream-image|put-file|get-file|sanitize> [flags]\n")
		return 2
	}
}

func parseOverlayFlags(overlays []string) ([]primitives.OverlaySpec, error) {
	var specs []primitives.OverlaySpec
	for _, raw := range overlays {
		eq := strings.IndexByte(raw, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("invalid -overlay (expected iso_path=blob_id or iso_path=@text): %s", raw)
		}
		isoPath := raw[:eq]
		val := raw[eq+1:]
		if strings.HasPrefix(val, "@") {
			specs = append(specs, primitives.OverlaySpec{ISOPath: isoPath, InlineText: val[1:]})
		} else {
			specs = append(specs, primitives.OverlaySpec{ISOPath: isoPath, BlobID: val})
		}
	}
	return specs, nil
}

func cmdVerify(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal verify <bmc-hygiene|redfish|inband|boot-evidence> [flags]\n")
		return 2
	}
	switch args[0] {
	case "bmc-hygiene":
		fs := flag.NewFlagSet("verify bmc-hygiene", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/verify/bmc-hygiene", map[string]any{})

	case "redfish":
		fs := flag.NewFlagSet("verify redfish", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		rfPath := fs.String("path", "", "Redfish URI path")
		var expects repeatFlag
		fs.Var(&expects, "expect", "repeatable dot.path=expectedValue assertion")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		expMap := map[string]string{}
		for _, raw := range expects {
			eq := strings.IndexByte(raw, '=')
			if eq <= 0 {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", "invalid -expect (want key=value): "+raw)
				return 2
			}
			expMap[strings.TrimSpace(raw[:eq])] = raw[eq+1:]
		}
		c := newPrimClient(*apiURL, *tok, 30*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/verify/redfish", map[string]any{
			"path":         *rfPath,
			"expectations": expMap,
		})

	case "inband":
		fs := flag.NewFlagSet("verify inband", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		checksJSON := fs.String("checks-json", "", "JSON array of InbandCheckSpec objects")
		serialTarget := fs.String("serial-target", "", "optional host:port override for tcp_sol")
		var checkFlags repeatFlag
		fs.Var(&checkFlags, "check", "repeatable shorthand <kind>:<path>[:<expect>]")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		var specs []agent.InbandCheckSpec
		if strings.TrimSpace(*checksJSON) != "" {
			if err := json.Unmarshal([]byte(*checksJSON), &specs); err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", "invalid -checks-json: "+err.Error())
				return 2
			}
		}
		for _, raw := range checkFlags {
			sp, err := parseInbandCheckFlag(raw)
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
				return 2
			}
			specs = append(specs, sp)
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/verify/inband", map[string]any{
			"checks":        specs,
			"serial_target": *serialTarget,
		})

	case "boot-evidence":
		fs := flag.NewFlagSet("verify boot-evidence", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		scheme := fs.String("scheme", "", "verifier scheme (oob.sol default)")
		solPat := fs.String("sol-pattern", "", "regex matched against SOL markers/console events")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		effScheme := strings.TrimSpace(*scheme)
		if effScheme == "" {
			effScheme = primitives.SchemeOOBSOL
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/verify/boot-evidence", map[string]any{
			"scheme":      effScheme,
			"sol_pattern": *solPat,
			"params":      map[string]any{},
		})

	case "confidential-compute":
		fs := flag.NewFlagSet("verify confidential-compute", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		policyID := fs.String("policy", "", "optional attestation policy ID")
		tbID := fs.String("trust-bundle", "", "optional trust bundle ID")
		reqSB := fs.Bool("require-secure-boot", false, "require verified Secure Boot")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 60*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/verify/confidential-compute", map[string]any{
			"policy_id":           *policyID,
			"trust_bundle_id":     *tbID,
			"require_secure_boot": *reqSB,
		})

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal verify <bmc-hygiene|redfish|inband|boot-evidence|confidential-compute> [flags]\n")
		return 2
	}
}

func parseInbandCheckFlag(raw string) (agent.InbandCheckSpec, error) {
	kind, rest, ok := strings.Cut(raw, ":")
	kind = strings.TrimSpace(kind)
	rest = strings.TrimSpace(rest)
	if !ok || kind == "" || rest == "" {
		return agent.InbandCheckSpec{}, fmt.Errorf("invalid -check %q (want kind:path or kind:path:expect)", raw)
	}
	spec := agent.InbandCheckSpec{
		Kind: kind,
		Path: rest,
	}
	switch strings.ToLower(kind) {
	case "secure_boot_state":
		spec.Expect = rest
		spec.Path = ""
	case "file_contains", "file_sha256":
		searchFrom := 0
		if len(rest) >= 3 && rest[1] == ':' && (rest[2] == '\\' || rest[2] == '/') {
			searchFrom = 3
		}
		if idx := strings.IndexByte(rest[searchFrom:], ':'); idx >= 0 {
			splitAt := searchFrom + idx
			spec.Path = strings.TrimSpace(rest[:splitAt])
			spec.Expect = rest[splitAt+1:]
		}
	}
	if strings.EqualFold(spec.Kind, "cmd_zero") {
		fields := strings.Fields(spec.Path)
		if len(fields) > 0 {
			spec.Command = fields[0]
			spec.Args = fields[1:]
		}
	}
	return spec, nil
}

func cmdGuidance(args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "usage: shoal guidance <match|search|get|save|feedback|delete> [flags]\n")
		return 2
	}
	switch args[0] {
	case "match":
		fs := flag.NewFlagSet("guidance match", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodGet, "/v1/agent/jobs/"+url.PathEscape(*jobID)+"/guidance", nil)

	case "search":
		fs := flag.NewFlagSet("guidance search", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		query := fs.String("query", "", "search keywords")
		tags := fs.String("tags", "", "comma-separated tags")
		incOutdated := fs.Bool("include-outdated", false, "include outdated entries")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *query == "" && fs.NArg() > 0 {
			*query = strings.Join(fs.Args(), " ")
		}
		v := url.Values{}
		if *query != "" {
			v.Set("q", *query)
		}
		if *tags != "" {
			v.Set("tags", *tags)
		}
		if *incOutdated {
			v.Set("include_outdated", "true")
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodGet, "/v1/agent/guidance?"+v.Encode(), nil)

	case "get":
		fs := flag.NewFlagSet("guidance get", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "guidance entry ID")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodGet, "/v1/agent/guidance/"+url.PathEscape(*id), nil)

	case "save":
		fs := flag.NewFlagSet("guidance save", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		jobID := fs.String("job", "", "job ID (required when -kind=runbook)")
		id := fs.String("id", "", "slug ID (e.g. dell-r750-vcd-boot)")
		kind := fs.String("kind", "quirk", "quirk | runbook")
		title := fs.String("title", "", "optional title override")
		tags := fs.String("tags", "", "comma-separated tags (e.g. vendor:dell,bmc:idrac9)")
		bodyStr := fs.String("body", "", "inline Markdown body")
		filePath := fs.String("file", "", "read Markdown body from file")
		useStdin := fs.Bool("stdin", false, "read Markdown body from stdin")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		md := *bodyStr
		if *filePath != "" {
			b, err := os.ReadFile(*filePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
				return 2
			}
			md = string(b)
		} else if *useStdin {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Fprintf(os.Stderr, `{"error":%q,"code":"validation_error"}`+"\n", err.Error())
				return 2
			}
			md = string(b)
		}
		var tagList []string
		for t := range strings.SplitSeq(*tags, ",") {
			if st := strings.TrimSpace(t); st != "" {
				tagList = append(tagList, st)
			}
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/guidance", map[string]any{
			"job_id": *jobID,
			"id":     *id,
			"kind":   *kind,
			"title":  *title,
			"tags":   tagList,
			"body":   md,
		})

	case "feedback":
		fs := flag.NewFlagSet("guidance feedback", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "guidance entry ID")
		jobID := fs.String("job", "", "optional job ID")
		outcome := fs.String("outcome", "helped", "helped | outdated")
		note := fs.String("note", "", "optional note when outdated")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodPost, "/v1/agent/guidance/"+url.PathEscape(*id)+"/feedback", map[string]any{
			"job_id":  *jobID,
			"outcome": *outcome,
			"note":    *note,
		})

	case "delete":
		fs := flag.NewFlagSet("guidance delete", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "guidance entry ID")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		c := newPrimClient(*apiURL, *tok, 15*time.Second)
		return c.doJSON(http.MethodDelete, "/v1/agent/guidance/"+url.PathEscape(*id), nil)

	default:
		fmt.Fprintf(os.Stderr, "usage: shoal guidance <match|search|get|save|feedback|delete> [flags]\n")
		return 2
	}
}
