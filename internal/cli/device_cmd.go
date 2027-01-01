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

func cmdDevice(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal device <list|get|upsert|delete|set-state|credentials-get|credentials-put|firmware|bios|storage|network|bmc> [flags]")
		return 2
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("device list", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		var labels stringSliceFlag
		fs.Var(&labels, "label", "repeatable label filter k=v")
		limit := fs.Int("limit", 0, "page size")
		cursor := fs.String("cursor", "", "opaque pagination cursor")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		q := url.Values{}
		for _, l := range labels {
			q.Add("label", l)
		}
		if *limit > 0 {
			q.Set("limit", strconv.Itoa(*limit))
		}
		if strings.TrimSpace(*cursor) != "" {
			q.Set("cursor", strings.TrimSpace(*cursor))
		}
		p := "/v1/devices"
		if enc := q.Encode(); enc != "" {
			p += "?" + enc
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, p, nil)

	case "get":
		fs := flag.NewFlagSet("device get", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "device ID, serial, or name")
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
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/devices/"+url.PathEscape(*id), nil)

	case "upsert":
		fs := flag.NewFlagSet("device upsert", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		name := fs.String("name", "", "device hostname or display name")
		serial := fs.String("serial", "", "device serial number")
		vendor := fs.String("vendor", "", "hardware vendor")
		model := fs.String("model", "", "hardware model")
		bmcIP := fs.String("bmc-ip", "", "BMC IP address or host")
		credRef := fs.String("credential-ref", "", "optional secrets credential_ref handle")
		var labels stringSliceFlag
		fs.Var(&labels, "label", "repeatable device label k=v")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		labelMap, err := parseKVSlice([]string(labels))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		body := map[string]any{
			"name":           *name,
			"serial":         *serial,
			"vendor":         *vendor,
			"model":          *model,
			"bmc_ip":         *bmcIP,
			"credential_ref": *credRef,
		}
		if len(labelMap) > 0 {
			body["labels"] = labelMap
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPost, "/v1/devices", body)

	case "delete":
		fs := flag.NewFlagSet("device delete", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "device ID, serial, or name")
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
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodDelete, "/v1/devices/"+url.PathEscape(*id), nil)

	case "set-state":
		fs := flag.NewFlagSet("device set-state", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "device ID, serial, or name")
		state := fs.String("state", "", "lifecycle state (enroll|manageable|available|active|rescue|failed)")
		maint := fs.String("maintenance", "", "optional maintenance_mode boolean (true|false)")
		reason := fs.String("maintenance-reason", "", "optional maintenance reason")
		var labels, removeLabels stringSliceFlag
		fs.Var(&labels, "label", "repeatable device label k=v to set")
		fs.Var(&removeLabels, "remove-label", "repeatable device label key to remove")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		payload := map[string]any{}
		if strings.TrimSpace(*state) != "" {
			payload["state"] = strings.TrimSpace(*state)
		}
		if strings.TrimSpace(*maint) != "" {
			b, err := strconv.ParseBool(strings.TrimSpace(*maint))
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: invalid -maintenance %q (want true or false)\n", *maint)
				return 2
			}
			payload["maintenance_mode"] = b
		}
		if strings.TrimSpace(*reason) != "" {
			payload["maintenance_reason"] = strings.TrimSpace(*reason)
		}
		if len(labels) > 0 {
			labelMap, err := parseKVSlice([]string(labels))
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				return 2
			}
			payload["labels"] = labelMap
		}
		if len(removeLabels) > 0 {
			payload["remove_labels"] = []string(removeLabels)
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPatch, "/v1/devices/"+url.PathEscape(*id)+"/state", payload)

	case "credentials-get":
		fs := flag.NewFlagSet("device credentials-get", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "device ID, serial, or name")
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
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/devices/"+url.PathEscape(*id)+"/credentials", nil)

	case "credentials-put":
		fs := flag.NewFlagSet("device credentials-put", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "device ID, serial, or name")
		username := fs.String("username", "", "BMC username")
		password := fs.String("password", "", "BMC password")
		bmcIP := fs.String("bmc-ip", "", "optional BMC IP address")
		credRef := fs.String("credential-ref", "", "optional existing credential_ref pointer-swap rollback target")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: -id is required")
			return 2
		}
		payload := map[string]any{
			"username": *username,
			"password": *password,
			"bmc_ip":   *bmcIP,
		}
		if strings.TrimSpace(*credRef) != "" {
			payload["credential_ref"] = strings.TrimSpace(*credRef)
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPut, "/v1/devices/"+url.PathEscape(*id)+"/credentials", payload)

	case "firmware":
		return cmdDeviceInventory("firmware", args[1:])
	case "bios":
		return cmdDeviceInventory("bios", args[1:])
	case "storage":
		return cmdDeviceInventory("storage", args[1:])
	case "network":
		return cmdDeviceInventory("network", args[1:])
	case "bmc":
		return cmdDeviceInventory("bmc", args[1:])

	default:
		fmt.Fprintln(os.Stderr, "usage: shoal device <list|get|upsert|delete|set-state|credentials-get|credentials-put|firmware|bios|storage|network|bmc> [flags]")
		return 2
	}
}

func cmdDeviceInventory(kind string, args []string) int {
	fs := flag.NewFlagSet("device "+kind, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL, tok := addCommonPrimFlags(fs)
	id := fs.String("id", "", "device ID, serial, or name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *id == "" && fs.NArg() > 0 {
		*id = fs.Arg(0)
	}
	if strings.TrimSpace(*id) == "" {
		fmt.Fprintln(os.Stderr, "error: -id is required")
		return 2
	}
	return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/devices/"+url.PathEscape(*id)+"/"+kind, nil)
}
