// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/doctor"
)

func cmdDoctor(args []string) int {
	return runDoctor(args, os.Stdout, os.Stderr)
}

func runDoctor(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(errOut)
	local := fs.Bool("local", false, "run checks locally against config/data dir without calling shoal serve")
	category := fs.String("category", "", "comma-separated categories (config,storage,security,media,runtime,network)")
	probeBMCs := fs.Bool("probe-bmcs", false, "probe BMC reachability and TLS certificate expiry")
	strict := fs.Bool("strict", false, "exit 2 when warnings are present")
	asJSON := fs.Bool("json", false, "emit structured JSON report")
	server := fs.String("server", defaultAPIURL(), "shoal serve base URL")
	token := fs.String("token", os.Getenv("SHOAL_API_TOKEN"), "API bearer token")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var categories []string
	for p := range strings.SplitSeq(*category, ",") {
		if t := strings.TrimSpace(p); t != "" {
			categories = append(categories, t)
		}
	}

	var rep doctor.Report
	if *local {
		cfg, err := config.Load()
		if err != nil {
			writeCLIError(errOut, "validation_error", err.Error())
			return 1
		}
		rep = doctor.Run(context.Background(), doctor.Options{
			Mode:       "local",
			Version:    Version,
			Config:     cfg,
			Categories: categories,
			ProbeBMCs:  *probeBMCs,
		})
	} else {
		pc := newPrimClient(*server, *token, 30*time.Second)
		q := url.Values{}
		if len(categories) > 0 {
			q.Set("category", strings.Join(categories, ","))
		}
		if *probeBMCs {
			q.Set("probe_bmcs", "true")
		}
		path := "/v1/admin/doctor"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		status, body, err := pc.callJSON(http.MethodGet, path, nil)
		if err != nil {
			writeCLIError(errOut, "daemon_unreachable", fmt.Sprintf("cannot reach shoal serve at %s: %v", pc.baseURL, err))
			return 6
		}
		if status < 200 || status >= 300 {
			_, _ = errOut.Write(body)
			_, _ = fmt.Fprintln(errOut)
			return mapStatusToExitCode(status)
		}
		if err := json.Unmarshal(body, &rep); err != nil {
			writeCLIError(errOut, "internal_error", "invalid doctor response: "+err.Error())
			return 1
		}
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		renderDoctorText(out, rep)
	}

	switch rep.Status {
	case doctor.StatusFail:
		return 1
	case doctor.StatusWarn:
		if *strict {
			return 2
		}
		return 0
	default:
		return 0
	}
}

func renderDoctorText(w io.Writer, rep doctor.Report) {
	_, _ = fmt.Fprintf(w, "Shoal Doctor (%s) — status: %s\n", rep.Mode, strings.ToUpper(string(rep.Status)))
	for _, c := range rep.Checks {
		tag := strings.ToUpper(string(c.Status))
		_, _ = fmt.Fprintf(w, "[%-4s] %-10s %-22s %s\n", tag, c.Category, c.ID, c.Summary)
		if c.Remediation != "" && (c.Status == doctor.StatusWarn || c.Status == doctor.StatusFail) {
			_, _ = fmt.Fprintf(w, "       fix: %s\n", c.Remediation)
		}
	}
	_, _ = fmt.Fprintf(w, "Summary: %d pass, %d warn, %d fail, %d skip\n",
		rep.Counts[string(doctor.StatusPass)],
		rep.Counts[string(doctor.StatusWarn)],
		rep.Counts[string(doctor.StatusFail)],
		rep.Counts[string(doctor.StatusSkip)],
	)
}
