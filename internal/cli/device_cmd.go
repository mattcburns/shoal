// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func cmdDevice(args []string) int {
	return runDevice(args, os.Stdout, os.Stderr)
}

func runDevice(args []string, out, errOut io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(errOut, "usage: shoal device <list|enroll|state|credentials|status|sensors|firmware|events|jobs|poll|power> [flags]")
		return 2
	}
	switch args[0] {
	case "list":
		return runDeviceList(args[1:], out, errOut)
	case "enroll", "create", "add":
		return runDeviceEnroll(args[1:], out, errOut)
	case "state":
		return runDeviceState(args[1:], out, errOut)
	case "credentials", "creds":
		return runDeviceCredentials(args[1:], out, errOut)
	case "status":
		return runDeviceGetSubresource("status", args[1:], out, errOut)
	case "sensors":
		return runDeviceGetSubresource("sensors", args[1:], out, errOut)
	case "firmware":
		return runDeviceGetSubresource("firmware", args[1:], out, errOut)
	case "events":
		return runDeviceGetSubresource("events", args[1:], out, errOut)
	case "jobs":
		return runDeviceGetSubresource("jobs", args[1:], out, errOut)
	case "poll":
		return runDevicePoll(args[1:], out, errOut)
	case "power":
		return runDevicePower(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown device subcommand %q (expected: list, enroll, state, credentials, status, sensors, firmware, events, jobs, poll, power)\n", args[0])
		return 2
	}
}

func newDevicePrimClient(apiURL, token string, out, errOut io.Writer) *primClient {
	c := newPrimClient(apiURL, token, 30*time.Second)
	c.out = out
	c.errOut = errOut
	return c
}

func runDeviceList(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("device list", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL, token, _ := addCommonPrimFlags(fs)
	limit := fs.Int("limit", 0, "optional max devices to return")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path := "/v1/devices"
	if *limit > 0 {
		path = fmt.Sprintf("/v1/devices?limit=%d", *limit)
	}
	return newDevicePrimClient(*apiURL, *token, out, errOut).doJSON(http.MethodGet, path, nil)
}

func runDeviceEnroll(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("device enroll", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL, token, _ := addCommonPrimFlags(fs)
	name := fs.String("name", "", "human-friendly node name (e.g. prod-node-01)")
	serial := fs.String("serial", "", "chassis/system serial number (optional if -name is set)")
	vendor := fs.String("vendor", "", "hardware vendor (e.g. Dell, HPE, Supermicro)")
	model := fs.String("model", "", "hardware model")
	bmcIP := fs.String("bmc-ip", "", "BMC IP address or host:port")
	credRef := fs.String("credential-ref", "", "optional opaque credential_ref handle")
	smbiosUUID := fs.String("smbios-uuid", "", "optional SMBIOS UUID (for BYO-iPXE matching)")
	var macs repeatFlag
	fs.Var(&macs, "mac", "optional NIC MAC address (repeatable)")
	bmcUser := fs.String("bmc-user", "", "optional BMC username to store on server via PUT /v1/devices/{id}/credentials")
	bmcPass := fs.String("bmc-pass", "", "optional BMC password (prefer -bmc-pass-file to avoid shell history)")
	bmcPassFile := fs.String("bmc-pass-file", "", "optional file containing BMC password")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if strings.TrimSpace(*name) == "" && strings.TrimSpace(*serial) == "" {
		fmt.Fprintln(errOut, "device enroll requires at least -name or -serial")
		return 2
	}

	pass := *bmcPass
	if pass == "" && strings.TrimSpace(*bmcPassFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(*bmcPassFile))
		if err != nil {
			fmt.Fprintf(errOut, "device enroll: read -bmc-pass-file: %v\n", err)
			return 2
		}
		pass = strings.TrimSpace(string(b))
	}

	reqBody := map[string]any{
		"name":           strings.TrimSpace(*name),
		"serial":         strings.TrimSpace(*serial),
		"vendor":         strings.TrimSpace(*vendor),
		"model":          strings.TrimSpace(*model),
		"bmc_ip":         strings.TrimSpace(*bmcIP),
		"credential_ref": strings.TrimSpace(*credRef),
		"smbios_uuid":    strings.TrimSpace(*smbiosUUID),
	}
	if len(macs) > 0 {
		reqBody["macs"] = []string(macs)
	}

	// Capture response so we can optionally follow up with PUT /v1/devices/{id}/credentials.
	var createBuf bytes.Buffer
	client := newDevicePrimClient(*apiURL, *token, &createBuf, errOut)
	if code := client.doJSON(http.MethodPost, "/v1/devices", reqBody); code != 0 {
		_, _ = out.Write(createBuf.Bytes())
		return code
	}

	if strings.TrimSpace(*bmcUser) == "" {
		_, _ = out.Write(createBuf.Bytes())
		return 0
	}

	var created map[string]any
	if err := json.Unmarshal(createBuf.Bytes(), &created); err != nil {
		_, _ = out.Write(createBuf.Bytes())
		return 0
	}
	devID, _ := created["id"].(string)
	if devID == "" {
		devID = strings.TrimSpace(*name)
	}

	var credBuf bytes.Buffer
	credClient := newDevicePrimClient(*apiURL, *token, &credBuf, errOut)
	credBody := map[string]any{
		"username": strings.TrimSpace(*bmcUser),
		"password": pass,
		"bmc_ip":   strings.TrimSpace(*bmcIP),
	}
	if code := credClient.doJSON(http.MethodPut, "/v1/devices/"+url.PathEscape(devID)+"/credentials", credBody); code != 0 {
		fmt.Fprintf(errOut, "device %q enrolled, but storing BMC credentials failed\n", devID)
		return code
	}

	var credView map[string]any
	_ = json.Unmarshal(credBuf.Bytes(), &credView)
	combined, _ := json.MarshalIndent(map[string]any{
		"device":      created,
		"credentials": credView,
	}, "", "  ")
	fmt.Fprintln(out, string(combined))
	return 0
}

func runDeviceState(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("device state", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL, token, _ := addCommonPrimFlags(fs)
	devID := fs.String("device", "", "device ID or name (required)")
	state := fs.String("state", "", "resting lifecycle state (enroll|manageable|available|active|rescue)")
	maint := fs.String("maintenance", "", "set maintenance_mode (true|false)")
	reason := fs.String("reason", "", "optional maintenance_reason")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*devID) == "" {
		fmt.Fprintln(errOut, "device state requires -device")
		return 2
	}
	body := map[string]any{}
	if s := strings.TrimSpace(*state); s != "" {
		body["state"] = s
	}
	if m := strings.ToLower(strings.TrimSpace(*maint)); m != "" {
		switch m {
		case "true":
			body["maintenance_mode"] = true
		case "false":
			body["maintenance_mode"] = false
		default:
			fmt.Fprintf(errOut, "device state: -maintenance must be true or false (got %q)\n", *maint)
			return 2
		}
	}
	if r := strings.TrimSpace(*reason); r != "" {
		body["maintenance_reason"] = r
	}
	if len(body) == 0 {
		fmt.Fprintln(errOut, "device state requires -state and/or -maintenance")
		return 2
	}
	return newDevicePrimClient(*apiURL, *token, out, errOut).doJSON(
		http.MethodPatch,
		"/v1/devices/"+url.PathEscape(strings.TrimSpace(*devID))+"/state",
		body,
	)
}

func runDeviceCredentials(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("device credentials", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL, token, _ := addCommonPrimFlags(fs)
	devID := fs.String("device", "", "device ID or name (required)")
	user := fs.String("user", "", "BMC username to set (omit for read-only status)")
	pass := fs.String("pass", "", "BMC password to set (prefer -pass-file)")
	passFile := fs.String("pass-file", "", "file containing BMC password")
	bmcIP := fs.String("bmc-ip", "", "optional BMC IP")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*devID) == "" {
		fmt.Fprintln(errOut, "device credentials requires -device")
		return 2
	}
	path := "/v1/devices/" + url.PathEscape(strings.TrimSpace(*devID)) + "/credentials"
	if strings.TrimSpace(*user) == "" && *pass == "" && strings.TrimSpace(*passFile) == "" {
		return newDevicePrimClient(*apiURL, *token, out, errOut).doJSON(http.MethodGet, path, nil)
	}
	pw := *pass
	if pw == "" && strings.TrimSpace(*passFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(*passFile))
		if err != nil {
			fmt.Fprintf(errOut, "device credentials: read -pass-file: %v\n", err)
			return 2
		}
		pw = strings.TrimSpace(string(b))
	}
	body := map[string]any{
		"username": strings.TrimSpace(*user),
		"password": pw,
		"bmc_ip":   strings.TrimSpace(*bmcIP),
	}
	return newDevicePrimClient(*apiURL, *token, out, errOut).doJSON(http.MethodPut, path, body)
}

func runDeviceGetSubresource(sub string, args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("device "+sub, flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL, token, _ := addCommonPrimFlags(fs)
	devID := fs.String("device", "", "device ID or name (required)")
	limit := fs.Int("limit", 0, "optional max entries to return")
	since := fs.String("since", "", "optional RFC3339 lower bound (for events/sensors)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*devID) == "" {
		fmt.Fprintf(errOut, "device %s requires -device\n", sub)
		return 2
	}
	q := url.Values{}
	if *limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", *limit))
	}
	if s := strings.TrimSpace(*since); s != "" {
		q.Set("since", s)
	}
	path := "/v1/devices/" + url.PathEscape(strings.TrimSpace(*devID)) + "/" + sub
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return newDevicePrimClient(*apiURL, *token, out, errOut).doJSON(http.MethodGet, path, nil)
}

func runDevicePoll(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("device poll", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL, token, _ := addCommonPrimFlags(fs)
	devID := fs.String("device", "", "device ID or name (required)")
	bmcEndpoint := fs.String("bmc-endpoint", "", "optional BMC endpoint override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*devID) == "" {
		fmt.Fprintln(errOut, "device poll requires -device")
		return 2
	}
	body := map[string]any{}
	if ep := strings.TrimSpace(*bmcEndpoint); ep != "" {
		body["bmc_endpoint"] = ep
	}
	return newDevicePrimClient(*apiURL, *token, out, errOut).doJSON(
		http.MethodPost,
		"/v1/devices/"+url.PathEscape(strings.TrimSpace(*devID))+"/poll",
		body,
	)
}

func runDevicePower(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("device power", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL, token, _ := addCommonPrimFlags(fs)
	devID := fs.String("device", "", "device ID or name (required)")
	resetType := fs.String("reset-type", "", "On | ForceOff | ForceRestart | GracefulRestart | GracefulShutdown (required)")
	bmcEndpoint := fs.String("bmc-endpoint", "", "optional BMC endpoint override")
	systemID := fs.String("system-id", "", "optional Redfish system ID")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*devID) == "" || strings.TrimSpace(*resetType) == "" {
		fmt.Fprintln(errOut, "device power requires -device and -reset-type")
		return 2
	}
	body := map[string]any{
		"reset_type": strings.TrimSpace(*resetType),
	}
	if ep := strings.TrimSpace(*bmcEndpoint); ep != "" {
		body["bmc_endpoint"] = ep
	}
	if sid := strings.TrimSpace(*systemID); sid != "" {
		body["system_id"] = sid
	}
	return newDevicePrimClient(*apiURL, *token, out, errOut).doJSON(
		http.MethodPost,
		"/v1/devices/"+url.PathEscape(strings.TrimSpace(*devID))+"/power",
		body,
	)
}

func downloadBlob(apiURL, token, blobID, outFile string, out, errOut io.Writer) int {
	base := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	req, err := http.NewRequest(http.MethodGet, base+"/v1/agent/blobs/"+url.PathEscape(blobID), nil)
	if err != nil {
		fmt.Fprintf(errOut, "blob get: %v\n", err)
		return 2
	}
	if tok := strings.TrimSpace(token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	hc := &http.Client{Timeout: 5 * time.Minute}
	resp, err := hc.Do(req)
	if err != nil {
		fmt.Fprintf(errOut, "blob get: %v\n", err)
		return 6
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		fmt.Fprintf(errOut, "blob get HTTP %d: %s\n", resp.StatusCode, strings.TrimSpace(string(body)))
		return mapStatusToExitCode(resp.StatusCode)
	}
	if outFile == "" {
		if _, err := io.Copy(out, resp.Body); err != nil {
			fmt.Fprintf(errOut, "blob get write stdout: %v\n", err)
			return 1
		}
		return 0
	}
	f, err := os.Create(outFile)
	if err != nil {
		fmt.Fprintf(errOut, "blob get create %s: %v\n", outFile, err)
		return 1
	}
	n, cpErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if cpErr != nil {
		fmt.Fprintf(errOut, "blob get write %s: %v\n", outFile, cpErr)
		return 1
	}
	if closeErr != nil {
		fmt.Fprintf(errOut, "blob get close %s: %v\n", outFile, closeErr)
		return 1
	}
	b, _ := json.MarshalIndent(map[string]any{"blob_id": blobID, "path": outFile, "bytes": n}, "", "  ")
	fmt.Fprintln(out, string(b))
	return 0
}
