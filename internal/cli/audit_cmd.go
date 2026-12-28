// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func cmdAudit(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal audit <query> [flags]")
		return 2
	}
	switch args[0] {
	case "query":
		fs := flag.NewFlagSet("audit query", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		principal := fs.String("principal", "", "filter by principal_id")
		device := fs.String("device", "", "filter by device_id")
		job := fs.String("job", "", "filter by job_id")
		action := fs.String("action", "", "filter by action substring")
		decision := fs.String("decision", "", "filter by decision (allow|deny)")
		since := fs.String("since", "", "filter records since RFC3339 timestamp or duration (e.g. 1h)")
		until := fs.String("until", "", "filter records until RFC3339 timestamp or duration")
		limit := fs.Int("limit", 0, "page size")
		cursor := fs.String("cursor", "", "opaque pagination cursor")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		q := url.Values{}
		if v := strings.TrimSpace(*principal); v != "" {
			q.Set("principal", v)
		}
		if v := strings.TrimSpace(*device); v != "" {
			q.Set("device", v)
		}
		if v := strings.TrimSpace(*job); v != "" {
			q.Set("job", v)
		}
		if v := strings.TrimSpace(*action); v != "" {
			q.Set("action", v)
		}
		if v := strings.TrimSpace(*decision); v != "" {
			q.Set("decision", v)
		}
		if v := strings.TrimSpace(*since); v != "" {
			q.Set("since", v)
		}
		if v := strings.TrimSpace(*until); v != "" {
			q.Set("until", v)
		}
		if *limit > 0 {
			q.Set("limit", strconv.Itoa(*limit))
		}
		if strings.TrimSpace(*cursor) != "" {
			q.Set("cursor", strings.TrimSpace(*cursor))
		}
		p := "/v1/audit"
		if enc := q.Encode(); enc != "" {
			p += "?" + enc
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, p, nil)

	default:
		fmt.Fprintln(os.Stderr, "usage: shoal audit <query> [flags]")
		return 2
	}
}
