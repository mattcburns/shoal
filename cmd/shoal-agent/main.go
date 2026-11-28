// Command shoal-agent is the in-guest bare-metal step runner for Shoal live images.
// It runs built-in disk/image steps or OCI vendor containers and emits SHOAL|1|...
// status markers over Serial-over-LAN.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("shoal-agent", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	planPath := fs.String("plan", "", "path to plan.json (overrides -mode/-target/-payload)")
	mode := fs.String("mode", "", "built-in mode when -plan is omitted: simulate | prep | write")
	target := fs.String("target", "", "target block device or file path")
	payload := fs.String("payload", "", "payload image path for write mode (raw or .gz)")
	wipeLevel := fs.String("wipe-level", "discard", "wipe level for prep mode: discard | zero")
	solOut := fs.String("sol-out", "-", "SOL marker output path ('-' = stdout)")
	solIn := fs.String("sol-in", "-", "SOL RPC input path for -mode=guestd ('-' = stdin)")
	readOnly := fs.Bool("ro-disks", false, "enforce read-only disk guard in guestd mode")
	workDir := fs.String("work-dir", "/tmp/shoal-work", "shared scratch/vars directory")
	heartbeat := fs.Duration("heartbeat", 15*time.Second, "heartbeat marker interval")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	// Allow Linux kernel cmdline overrides (shoal.plan=, shoal.mode=, shoal.target=, shoal.wipe_level=).
	cmdline := readProcCmdline()
	if *planPath == "" {
		*planPath = cmdline["shoal.plan"]
	}
	if *mode == "" {
		*mode = cmdline["shoal.mode"]
	}
	if *target == "" {
		*target = cmdline["shoal.target"]
	}
	if v := cmdline["shoal.wipe_level"]; v != "" && *wipeLevel == "discard" {
		*wipeLevel = v
	}
	if cmdline["shoal.ro"] == "1" || strings.EqualFold(cmdline["shoal.ro"], "true") {
		*readOnly = true
	}

	var out io.Writer = os.Stdout
	if *solOut != "" && *solOut != "-" {
		f, err := os.OpenFile(*solOut, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "shoal-agent: open sol-out: %v\n", err)
			return 1
		}
		defer f.Close()
		out = io.MultiWriter(os.Stdout, f)
	}

	if strings.EqualFold(strings.TrimSpace(*mode), "guestd") {
		var in io.Reader = os.Stdin
		if *solIn != "" && *solIn != "-" {
			inf, err := os.OpenFile(*solIn, os.O_RDONLY, 0)
			if err != nil {
				fmt.Fprintf(os.Stderr, "shoal-agent: open sol-in: %v\n", err)
				return 1
			}
			defer inf.Close()
			in = inf
		}
		gd := &agent.GuestDaemon{
			In:                in,
			Emitter:           agent.NewEmitter(out),
			Runner:            &agent.PodmanRunner{},
			WorkDir:           *workDir,
			ReadOnlyDisks:     *readOnly,
			LinePace:          5 * time.Millisecond,
			HeartbeatInterval: *heartbeat,
		}
		if err := gd.Serve(context.Background()); err != nil {
			fmt.Fprintf(os.Stderr, "shoal-agent guestd: %v\n", err)
			return 1
		}
		return 0
	}

	plan, err := loadOrBuildPlan(*planPath, *mode, *target, *payload, *wipeLevel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shoal-agent: %v\n", err)
		return 2
	}

	exec := &agent.Executor{
		Emitter:           agent.NewEmitter(out),
		Runner:            &agent.PodmanRunner{Stdout: os.Stdout, Stderr: os.Stderr},
		WorkDir:           *workDir,
		HeartbeatInterval: *heartbeat,
	}
	if err := exec.Run(context.Background(), plan); err != nil {
		fmt.Fprintf(os.Stderr, "shoal-agent: failed: %v\n", err)
		return 1
	}
	return 0
}

func loadOrBuildPlan(planPath, mode, target, payload, wipeLevel string) (agent.Plan, error) {
	if strings.TrimSpace(planPath) != "" {
		b, err := os.ReadFile(planPath)
		if err != nil {
			return agent.Plan{}, fmt.Errorf("read plan: %w", err)
		}
		var p agent.Plan
		if err := json.Unmarshal(b, &p); err != nil {
			return agent.Plan{}, fmt.Errorf("decode plan: %w", err)
		}
		return p, nil
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "simulate":
		return agent.Plan{
			Kind: "install",
			Steps: []agent.Step{
				{Name: "simulate", Phase: "IMAGE_WRITE", Builtin: "simulate"},
			},
		}, nil
	case "prep":
		return agent.Plan{
			Kind: "prep",
			Steps: []agent.Step{
				{Name: "wipe", Phase: "WIPE", Builtin: "wipe", Target: target, WipeLevel: wipeLevel},
			},
		}, nil
	case "write":
		return agent.Plan{
			Kind: "install",
			Steps: []agent.Step{
				{Name: "write", Phase: "IMAGE_WRITE", Builtin: "image_write", Source: payload, Target: target},
			},
		}, nil
	default:
		return agent.Plan{}, fmt.Errorf("unknown mode %q (want simulate|prep|write or -plan)", mode)
	}
}

func readProcCmdline() map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return out
	}
	for _, tok := range strings.Fields(string(b)) {
		if k, v, ok := strings.Cut(tok, "="); ok && strings.HasPrefix(k, "shoal.") {
			out[k] = v
		}
	}
	return out
}
