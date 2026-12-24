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
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/core/ai"
	"github.com/mattcburns/shoal/internal/core/ocr"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/observe/poll"
	"github.com/mattcburns/shoal/internal/primitives"
)

func cmdObserve(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal observe <status|poll|ocr|power> [flags]")
		return 2
	}
	switch args[0] {
	case "status":
		return cmdObserveStatus(args[1:])
	case "poll":
		return cmdObservePoll(args[1:])
	case "ocr":
		return cmdObserveOCR(args[1:])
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
	events := fs.Int("events", 0, "include last N telemetry events (from SHOAL_TELEMETRY_DIR)")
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
	if k, kerr := primitives.NewKernel(primitives.KernelOptions{
		Log:     log,
		JobsDir: jobsDir(cfg),
	}); kerr == nil {
		jobSrc = k
		watchSrc = k
	}

	telem, err := openTelemetryStore(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "telemetry: %v\n", err)
		return 1
	}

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
			TLSMode:               cfg.RedfishTLSMode,
			TLSPQCMode:            cfg.BMCTLSPQCMode,
			CAFile:                cfg.RedfishCAFile,
			SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
			SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
			SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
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

	telem, err := openTelemetryStore(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "telemetry: %v\n", err)
		return 1
	}

	p := poll.New(log, telem, redfish.NewBMC)
	res, err := p.PollOnce(ctx, poll.Target{
		DeviceID: *deviceID,
		SystemID: *systemID,
		BMC: redfish.Config{
			BaseURL:               *bmcURL,
			Username:              *bmcUser,
			Password:              *bmcPass,
			AuthMode:              cfg.RedfishAuthMode,
			TLSMode:               cfg.RedfishTLSMode,
			TLSPQCMode:            cfg.BMCTLSPQCMode,
			CAFile:                cfg.RedfishCAFile,
			SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
			SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
			SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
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

func cmdObserveOCR(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	fs := flag.NewFlagSet("observe ocr", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	deviceID := fs.String("device-id", "", "device id (required)")
	file := fs.String("file", "", "screenshot file (png/jpeg); preferred for lab")
	jobID := fs.String("job-id", "", "optional job id for correlation only")
	bmcURL := fs.String("bmc-url", "", "Redfish base URL for vendor screenshot capture (Dell/Supermicro)")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password")
	systemID := fs.String("system-id", "", "Redfish system id")
	kind := fs.String("screenshot-kind", "current", "current|last_crash (vendor-dependent)")
	persist := fs.Bool("persist", true, "write graphics_ocr telemetry event when DSN set")
	noPersist := fs.Bool("no-persist", false, "skip telemetry write even if DSN set")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *deviceID == "" {
		fmt.Fprintln(os.Stderr, "observe ocr: -device-id required")
		return 2
	}
	if *file == "" && *bmcURL == "" {
		fmt.Fprintln(os.Stderr, "observe ocr: provide -file and/or -bmc-url")
		return 2
	}

	log := newLogger(cfg.LogLevel)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	llm, err := ai.NewFromConfig(cfg)
	if err != nil || llm == nil {
		fmt.Fprintf(os.Stderr, "observe ocr: AI required (SHOAL_AI_PROVIDER / vision model): %v\n", err)
		return 1
	}
	ocrSvc, err := ocr.New(llm, log)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ocr: %v\n", err)
		return 1
	}

	doPersist := *persist && !*noPersist
	var telem telemetry.Store
	if doPersist {
		telem, err = openTelemetryStore(cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "telemetry: %v\n", err)
			return 1
		}
	}

	in := observe.OCRInput{
		DeviceID: *deviceID,
		JobID:    *jobID,
		Persist:  doPersist,
	}
	if *file != "" {
		b, err := os.ReadFile(*file)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read file: %v\n", err)
			return 1
		}
		in.Image = b
		lower := strings.ToLower(*file)
		switch {
		case strings.HasSuffix(lower, ".png"):
			in.MediaType = "image/png"
		case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
			in.MediaType = "image/jpeg"
		}
	}
	if *bmcURL != "" && len(in.Image) == 0 {
		bmc, err := redfish.NewBMC(redfish.Config{
			BaseURL:               *bmcURL,
			Username:              *bmcUser,
			Password:              *bmcPass,
			AuthMode:              cfg.RedfishAuthMode,
			TLSMode:               cfg.RedfishTLSMode,
			TLSPQCMode:            cfg.BMCTLSPQCMode,
			CAFile:                cfg.RedfishCAFile,
			SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
			SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
			SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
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
		in.BMC = bmc
		in.SystemID = *systemID
		switch strings.ToLower(*kind) {
		case "last_crash", "crash":
			in.Kind = redfish.ScreenshotLastCrash
		default:
			in.Kind = redfish.ScreenshotCurrent
		}
	}

	svc := observe.New(log, nil, telem, nil)
	out, err := svc.OCRFailureScreen(ctx, ocrSvc, in)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ocr: %v\n", err)
		return 1
	}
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
