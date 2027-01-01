// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"
)

func cmdObserve(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal observe <status|poll> [flags]")
		return 2
	}
	switch args[0] {
	case "status":
		return cmdObserveStatus(args[1:])
	case "poll":
		return cmdObservePoll(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown observe subcommand %q\n", args[0])
		return 2
	}
}

func cmdObserveStatus(args []string) int {
	fs := flag.NewFlagSet("observe status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL, tok := addCommonPrimFlags(fs)
	deviceID := fs.String("device-id", "", "device id (required)")
	events := fs.Int("events", 0, "include last N telemetry events")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *deviceID == "" {
		fmt.Fprintln(os.Stderr, "observe status: -device-id required")
		return 2
	}
	q := url.Values{}
	if *events > 0 {
		q.Set("events", fmt.Sprintf("%d", *events))
	}
	path := "/v1/devices/" + url.PathEscape(*deviceID) + "/status"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	c := newPrimClient(*apiURL, *tok, 30*time.Second)
	return c.doJSON(http.MethodGet, path, nil)
}

func cmdObservePoll(args []string) int {
	fs := flag.NewFlagSet("observe poll", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL, tok := addCommonPrimFlags(fs)
	deviceID := fs.String("device-id", "", "device id (required)")
	bmcURL := fs.String("bmc-url", "", "optional Redfish base URL override")
	systemID := fs.String("system-id", "", "optional Redfish system id")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *deviceID == "" {
		fmt.Fprintln(os.Stderr, "observe poll: -device-id required")
		return 2
	}
	body := map[string]any{}
	if *bmcURL != "" {
		body["bmc_endpoint"] = *bmcURL
	}
	if *systemID != "" {
		body["system_id"] = *systemID
	}
	c := newPrimClient(*apiURL, *tok, 2*time.Minute)
	return c.doJSON(http.MethodPost, "/v1/devices/"+url.PathEscape(*deviceID)+"/poll", body)
}
