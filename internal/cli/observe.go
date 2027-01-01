// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/observe/poll"
	"github.com/mattcburns/shoal/internal/primitives"
)

func cmdObserve(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal observe <status|poll|screenshot|power> [flags]")
		return 2
	}
	switch args[0] {
	case "status":
		return cmdObserveStatus(args[1:])
	case "poll":
		return cmdObservePoll(args[1:])
	case "screenshot":
		return cmdObserveScreenshot(args[1:])
	case "power":
		return cmdObservePower(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown observe subcommand %q\n", args[0])
		return 2
	}
}

func cmdObserveStatus(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	fs := flag.NewFlagSet("observe status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	deviceID := fs.String("device-id", "", "device id (required)")
	events := fs.Int("events", 0, "include last N telemetry events (from telemetry.db)")
	bmcURL := fs.String("bmc-url", "", "optional Redfish base URL for power state")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password")
	systemID := fs.String("system-id", "", "Redfish system id (required with multi-system BMC + -bmc-url)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *deviceID == "" {
		fmt.Fprintln(os.Stderr, "observe status: -device-id required")
		return 2
	}

	log := newLogger(cfg.LogLevel)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var jobSrc observe.JobSource
	var watchSrc observe.WatchState
	stores, serr := openRuntimeStores(cfg, log)
	if serr != nil {
		fmt.Fprintf(os.Stderr, "stores: %v\n", serr)
		return 1
	}
	defer func() { _ = stores.Close() }()
	if k, kerr := primitives.NewKernel(primitives.KernelOptions{
		Log:      log,
		JobsDir:  jobsDir(cfg),
		JobStore: stores.jobs,
		Events:   stores.events,
	}); kerr == nil {
		jobSrc = k
		watchSrc = k
	}

	telem := stores.telem

	svc := observe.New(log, jobSrc, telem, watchSrc)
	st, err := svc.Status(ctx, *deviceID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "status: %v\n", err)
		return 1
	}

	if *bmcURL != "" {
		bmc, err := redfish.NewBMC(redfish.Config{
			BaseURL:               *bmcURL,
			Username:              *bmcUser,
			Password:              *bmcPass,
			AuthMode:              cfg.RedfishAuthMode,
			InsecureSkipVerify:    cfg.RedfishInsecure,
			TLSPQCMode:            cfg.TLSPQCMode,
			CAFile:                cfg.RedfishCAFile,
			CADir:                 bmcCADir(cfg),
			SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
			SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
			SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
			VRF:                   cfg.BMCVRF,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "bmc: %v\n", err)
			return 1
		}
		if err := bmc.Open(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "bmc open: %v\n", err)
			return 1
		}
		defer func() { _ = bmc.Close(context.Background()) }()
		st, err = svc.StatusWithPower(ctx, *deviceID, bmc, *systemID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "power state: %v\n", err)
			return 1
		}
	}

	out := map[string]any{
		"status":   st,
		"watching": svc.Watching(*deviceID),
	}
	if *events > 0 {
		evs, err := svc.ListEvents(ctx, *deviceID, time.Time{}, *events)
		if err != nil {
			fmt.Fprintf(os.Stderr, "events: %v\n", err)
			return 1
		}
		if evs == nil {
			evs = []models.NormalizedEvent{}
		}
		out["events"] = evs
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	return 0
}

func cmdObservePoll(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	fs := flag.NewFlagSet("observe poll", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	deviceID := fs.String("device-id", "", "device id (required)")
	bmcURL := fs.String("bmc-url", "", "Redfish base URL (required)")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password")
	systemID := fs.String("system-id", "", "optional Redfish system id")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *deviceID == "" || *bmcURL == "" {
		fmt.Fprintln(os.Stderr, "observe poll: -device-id and -bmc-url required")
		return 2
	}

	log := newLogger(cfg.LogLevel)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	stores, serr := openRuntimeStores(cfg, log)
	if serr != nil {
		fmt.Fprintf(os.Stderr, "stores: %v\n", serr)
		return 1
	}
	defer func() { _ = stores.Close() }()
	telem := stores.telem

	p := poll.New(log, telem, redfish.NewBMC)
	defer p.Close(ctx)
	res, err := p.PollOnce(ctx, poll.Target{
		DeviceID: *deviceID,
		SystemID: *systemID,
		BMC: redfish.Config{
			BaseURL:               *bmcURL,
			Username:              *bmcUser,
			Password:              *bmcPass,
			AuthMode:              cfg.RedfishAuthMode,
			InsecureSkipVerify:    cfg.RedfishInsecure,
			TLSPQCMode:            cfg.TLSPQCMode,
			CAFile:                cfg.RedfishCAFile,
			CADir:                 bmcCADir(cfg),
			SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
			SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
			SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
			VRF:                   cfg.BMCVRF,
		},
	})
	out := map[string]any{
		"device_id":        *deviceID,
		"sel_new":          res.SELNew,
		"sensors_written":  res.SensorsWritten,
		"firmware_written": res.FirmwareWritten,
		"power_state":      res.PowerState,
	}
	if err != nil {
		out["error"] = err.Error()
		_ = json.NewEncoder(os.Stdout).Encode(out)
		fmt.Fprintf(os.Stderr, "poll: %v\n", err)
		return 1
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
	return 0
}

func cmdObserveScreenshot(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	fs := flag.NewFlagSet("observe screenshot", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	deviceID := fs.String("device-id", "", "device id (required)")
	bmcURL := fs.String("bmc-url", "", "Redfish base URL (required)")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password")
	systemID := fs.String("system-id", "", "Redfish system id")
	kind := fs.String("kind", "current", "current | last_crash")
	outFile := fs.String("out", "", "optional path to write raw PNG/JPEG image bytes")
	inline := fs.Bool("inline", false, "include image_base64 in JSON output")
	jsonOut := fs.Bool("json", false, "emit structured JSON (default)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	_ = jsonOut
	if *deviceID == "" || *bmcURL == "" {
		fmt.Fprintln(os.Stderr, "observe screenshot: -device-id and -bmc-url required")
		return 2
	}

	log := newLogger(cfg.LogLevel)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	bmc, err := redfish.NewBMC(redfish.Config{
		BaseURL:               *bmcURL,
		Username:              *bmcUser,
		Password:              *bmcPass,
		AuthMode:              cfg.RedfishAuthMode,
		InsecureSkipVerify:    cfg.RedfishInsecure,
		TLSPQCMode:            cfg.TLSPQCMode,
		CAFile:                cfg.RedfishCAFile,
		CADir:                 bmcCADir(cfg),
		SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
		SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
		SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
		VRF:                   cfg.BMCVRF,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bmc: %v\n", err)
		return 1
	}
	if err := bmc.Open(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "bmc open: %v\n", err)
		return 1
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	shotKind := redfish.ScreenshotCurrent
	switch strings.ToLower(strings.TrimSpace(*kind)) {
	case "last_crash", "crash":
		shotKind = redfish.ScreenshotLastCrash
	}

	svc := observe.New(log, nil, nil, nil)
	out, rawBytes, err := svc.CaptureScreenshot(ctx, observe.ScreenshotInput{
		DeviceID: *deviceID,
		BMC:      bmc,
		SystemID: *systemID,
		Kind:     shotKind,
		Inline:   *inline,
	})
	if err != nil {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		fmt.Fprintf(os.Stderr, "screenshot: %v\n", err)
		return 1
	}
	if *outFile != "" {
		if werr := os.WriteFile(*outFile, rawBytes, 0o600); werr != nil {
			fmt.Fprintf(os.Stderr, "write %s: %v\n", *outFile, werr)
			return 1
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	return 0
}

func cmdObservePower(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	fs := flag.NewFlagSet("observe power", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	deviceID := fs.String("device-id", "", "device id (required)")
	bmcURL := fs.String("bmc-url", "", "Redfish base URL (required)")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password (never logged)")
	systemID := fs.String("system-id", "", "optional Redfish system id")
	resetType := fs.String("reset-type", "", "On | ForceOff | ForceRestart | GracefulRestart | GracefulShutdown")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *deviceID == "" || *bmcURL == "" || *resetType == "" {
		fmt.Fprintln(os.Stderr, "observe power: -device-id, -bmc-url, and -reset-type required")
		return 2
	}
	if err := api.ValidateDevicePower(*resetType, *bmcURL); err != nil {
		fmt.Fprintf(os.Stderr, "observe power: %v\n", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := (devicePower{cfg: cfg}).Power(ctx, *deviceID, api.DevicePowerRequest{
		ResetType:   *resetType,
		BMCEndpoint: *bmcURL,
		BMCUsername: *bmcUser,
		BMCPassword: *bmcPass,
		SystemID:    *systemID,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "power: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	return 0
}
