// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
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

	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func cmdGuide(args []string) int {
	fs := flag.NewFlagSet("guide", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL := fs.String("api", defaultAPIURL(), "Shoal daemon base URL (or SHOAL_API_URL)")
	token := fs.String("token", os.Getenv("SHOAL_API_TOKEN"), "API Bearer token (or SHOAL_API_TOKEN)")
	formatFlag := fs.String("format", "markdown", "output format: markdown or json")
	asJSON := fs.Bool("json", false, "emit structured JSON (shorthand for -format json)")
	offline := fs.Bool("offline", false, "render embedded offline guide without contacting shoal serve")
	online := fs.Bool("online", false, "require live shoal serve response (exit 6 if unreachable)")
	sectionsCSV := fs.String("sections", "", "comma-separated guide sections to include")
	group := fs.String("group", "", "filter primitives section to a single group")
	device := fs.String("device", "", "scope devices, scripts, and guidance to a device ID")
	job := fs.String("job", "", "scope active job, scripts, and guidance to a job ID")
	includeBody := fs.Bool("include-body", false, "include full Markdown body text for matched guidance")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	format := strings.ToLower(strings.TrimSpace(*formatFlag))
	if *asJSON {
		format = "json"
	}
	switch format {
	case "md", "markdown":
		format = "markdown"
	case "json":
	default:
		writeGuideErr(format, "validation_error", fmt.Sprintf("invalid -format %q (want markdown or json)", *formatFlag))
		return 2
	}

	if *offline && *online {
		writeGuideErr(format, "validation_error", "cannot specify both -offline and -online")
		return 2
	}
	if *offline && (strings.TrimSpace(*device) != "" || strings.TrimSpace(*job) != "") {
		writeGuideErr(format, "validation_error", "-device and -job require an online shoal serve connection")
		return 2
	}

	sections := splitCSVArg(*sectionsCSV)
	if *offline {
		return renderOfflineGuide(sections, *group, format)
	}

	q := url.Values{}
	q.Set("format", format)
	if len(sections) > 0 {
		q.Set("sections", strings.Join(sections, ","))
	}
	if g := strings.TrimSpace(*group); g != "" {
		q.Set("group", g)
	}
	if d := strings.TrimSpace(*device); d != "" {
		q.Set("device", d)
	}
	if j := strings.TrimSpace(*job); j != "" {
		q.Set("job", j)
	}
	if *includeBody {
		q.Set("include_body", "true")
	}

	endpoint := strings.TrimRight(strings.TrimSpace(*apiURL), "/") + "/v1/guide?" + q.Encode()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		writeGuideErr(format, "validation_error", err.Error())
		return 2
	}
	if format == "markdown" {
		req.Header.Set("Accept", "text/markdown")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if tok := strings.TrimSpace(*token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		if *online || strings.TrimSpace(*device) != "" || strings.TrimSpace(*job) != "" {
			writeGuideErr(format, "daemon_unreachable", fmt.Sprintf("cannot reach shoal serve at %s: %v", *apiURL, err))
			return 6
		}
		return renderOfflineGuide(sections, *group, format)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if format == "json" {
			var pretty bytes.Buffer
			if json.Indent(&pretty, bytes.TrimSpace(body), "", "  ") == nil {
				_, _ = fmt.Fprintln(os.Stdout, pretty.String())
				return 0
			}
		}
		_, _ = os.Stdout.Write(body)
		return 0
	}

	_, _ = os.Stderr.Write(bytes.TrimSpace(body))
	_, _ = fmt.Fprintln(os.Stderr)
	return mapStatusToExitCode(resp.StatusCode)
}

func renderOfflineGuide(sections []string, group, format string) int {
	var scripts []primitives.GuideScriptSummary
	if st, err := script.NewStore(""); err == nil {
		list := st.List("")
		scripts = make([]primitives.GuideScriptSummary, 0, len(list))
		for _, sc := range list {
			scripts = append(scripts, primitives.GuideScriptSummary{
				ID:                      sc.ID,
				Version:                 sc.Version,
				Title:                   sc.Title,
				Description:             sc.Description,
				Layer:                   sc.Layer,
				Tags:                    sc.Tags,
				StepCount:               sc.StepCount,
				AllowDisruptive:         sc.Capabilities.AllowDisruptive,
				AllowDestructive:        sc.Capabilities.AllowDestructive,
				AllowCredentialMutation: sc.Capabilities.AllowCredentialMutation,
			})
		}
	}
	doc, err := primitives.BuildGuide(primitives.GuideBuildInput{
		ShoalVersion: Version,
		Mode:         "offline",
		Sections:     sections,
		Group:        group,
		Scripts:      scripts,
	})
	if err != nil {
		writeGuideErr(format, "validation_error", err.Error())
		return 2
	}
	if format == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(doc)
		return 0
	}
	_, _ = os.Stdout.WriteString(primitives.RenderGuideMarkdown(doc))
	return 0
}

func splitCSVArg(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func writeGuideErr(format, code, msg string) {
	if format == "json" {
		_, _ = fmt.Fprintf(os.Stderr, `{"error":%q,"code":%q}`+"\n", msg, code)
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "error: %s\n", msg)
}
