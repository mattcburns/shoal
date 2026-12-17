// SPDX-License-Identifier: AGPL-3.0-or-later

// Command shoal-agent runs the interactive shoal-guestd Serial-over-LAN (SOL)
// JSON-RPC responder inside Shoal's air-gapped Linux live image.
package main

import (
	"context"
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
	mode := fs.String("mode", "guestd", "agent execution mode (guestd)")
	solOut := fs.String("sol-out", "-", "SOL marker output path ('-' = stdout)")
	solIn := fs.String("sol-in", "-", "SOL RPC input path ('-' = stdin)")
	readOnly := fs.Bool("ro-disks", false, "enforce read-only disk guard")
	workDir := fs.String("work-dir", "/tmp/shoal-work", "shared scratch/vars directory")
	heartbeat := fs.Duration("heartbeat", 15*time.Second, "heartbeat marker interval")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cmdline := readProcCmdline()
	if cmdline["shoal.ro"] == "1" || strings.EqualFold(cmdline["shoal.ro"], "true") {
		*readOnly = true
	}

	if m := strings.TrimSpace(*mode); m != "" && !strings.EqualFold(m, "guestd") {
		fmt.Fprintf(os.Stderr, "shoal-agent: unknown mode %q (only guestd is supported)\n", m)
		return 2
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
