// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/prompts"
)

func cmdGuide(args []string) int {
	return runGuide(args, os.Stdout, os.Stderr)
}

func runGuide(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("guide", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL, token, _ := addCommonPrimFlags(fs)
	live := fs.Bool("live", false, "append a concise live snapshot from shoal serve (readyz, devices, active jobs, scripts)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	guide := strings.TrimRight(prompts.AgentGuide(), "\n")
	fmt.Fprintf(out, "%s\n", guide)

	if !*live {
		return 0
	}

	writeLiveGuideSnapshot(out, strings.TrimRight(strings.TrimSpace(*apiURL), "/"), strings.TrimSpace(*token))
	return 0
}

func writeLiveGuideSnapshot(out io.Writer, baseURL, token string) {
	fmt.Fprintf(out, "\n---\n\n## Live Server Snapshot\n\n")
	fmt.Fprintf(out, "- **API URL:** `%s`\n", baseURL)

	hc := &http.Client{Timeout: 5 * time.Second}

	// 1. /readyz
	readyBody, readyCode, err := guideFetchJSON(hc, baseURL+"/readyz", "")
	if err != nil {
		fmt.Fprintf(out, "- **Server Status:** unreachable (%v)\n", err)
		return
	}
	statusStr, _ := readyBody["status"].(string)
	if statusStr == "" {
		statusStr = fmt.Sprintf("HTTP %d", readyCode)
	}
	fmt.Fprintf(out, "- **Server Status:** `%s` (HTTP %d)\n", statusStr, readyCode)

	// 2. /v1/devices
	devBody, devCode, devErr := guideFetchJSON(hc, baseURL+"/v1/devices", token)
	if devCode == http.StatusUnauthorized {
		fmt.Fprintf(out, "- **Auth:** `401 Unauthorized` — set `SHOAL_API_TOKEN` or pass `-token <tok>` to query `/v1/*`.\n")
		return
	}
	if devErr == nil && devCode == http.StatusOK {
		if rawDevs, ok := devBody["devices"].([]any); ok {
			names := make([]string, 0, len(rawDevs))
			for _, item := range rawDevs {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				id, _ := m["id"].(string)
				name, _ := m["name"].(string)
				state, _ := m["lifecycle_state"].(string)
				label := name
				if label == "" {
					label = id
				}
				if label != "" {
					if state != "" {
						names = append(names, fmt.Sprintf("`%s` (%s)", label, state))
					} else {
						names = append(names, fmt.Sprintf("`%s`", label))
					}
				}
			}
			if len(names) == 0 {
				fmt.Fprintf(out, "- **Devices (0):** none registered\n")
			} else {
				fmt.Fprintf(out, "- **Devices (%d):** %s\n", len(names), strings.Join(names, ", "))
			}
		}
	}

	// 3. /v1/agent/jobs (active only)
	if jobBody, jobCode, jobErr := guideFetchJSON(hc, baseURL+"/v1/agent/jobs", token); jobErr == nil && jobCode == http.StatusOK {
		if rawJobs, ok := jobBody["jobs"].([]any); ok {
			active := make([]string, 0)
			for _, item := range rawJobs {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				st, _ := m["state"].(string)
				if st == "active" || st == "awaiting_approval" {
					jid, _ := m["job_id"].(string)
					did, _ := m["device_id"].(string)
					active = append(active, fmt.Sprintf("`%s` (%s on `%s`)", jid, st, did))
				}
			}
			if len(active) == 0 {
				fmt.Fprintf(out, "- **Active Jobs:** none\n")
			} else {
				fmt.Fprintf(out, "- **Active Jobs (%d):** %s\n", len(active), strings.Join(active, ", "))
			}
		}
	}

	// 4. /v1/agent/scripts
	if scBody, scCode, scErr := guideFetchJSON(hc, baseURL+"/v1/agent/scripts", token); scErr == nil && scCode == http.StatusOK {
		if rawScripts, ok := scBody["scripts"].([]any); ok {
			ids := make([]string, 0, len(rawScripts))
			for _, item := range rawScripts {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if id, _ := m["id"].(string); id != "" {
					ids = append(ids, fmt.Sprintf("`%s`", id))
				}
			}
			if len(ids) > 0 {
				fmt.Fprintf(out, "- **Available Scripts (%d):** %s\n", len(ids), strings.Join(ids, ", "))
			}
		}
	}
}

func guideFetchJSON(hc *http.Client, targetURL, token string) (map[string]any, int, error) {
	req, err := http.NewRequest(http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	return parsed, resp.StatusCode, nil
}
