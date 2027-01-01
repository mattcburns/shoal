// SPDX-License-Identifier: AGPL-3.0-or-later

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
	cfgPath := fs.String("config", "", "optional path to guestd.json config file")
	transport := fs.String("transport", "", "guest transport mode: sol | https | dual")
	apiURL := fs.String("api-url", "", "Shoal HTTPS base URL for dual/https transport")
	bootstrapToken := fs.String("bootstrap-token", "", "single-use bootstrap token (gtok_...)")
	caSHA256 := fs.String("ca-sha256", "", "pinned Shoal TLS certificate/CA SHA-256 fingerprint")
	readOnly := fs.Bool("ro-disks", false, "enforce read-only disk guard")
	workDir := fs.String("work-dir", "/tmp/shoal-work", "shared scratch/vars directory")
	heartbeat := fs.Duration("heartbeat", 15*time.Second, "heartbeat marker interval")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	_, fileCfg, err := agent.FindGuestConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shoal-agent: load config: %v\n", err)
		return 2
	}

	effectiveRO := fileCfg.ReadOnlyDisks || *readOnly
	effectiveTransport := fileCfg.Transport
	effectiveAPIURL := fileCfg.APIURL
	effectiveToken := fileCfg.BootstrapToken
	effectivePin := fileCfg.CASHA256
	netCfg := fileCfg.Network

	cmdline := readProcCmdline()
	if cmdline["shoal.ro"] == "1" || strings.EqualFold(cmdline["shoal.ro"], "true") {
		effectiveRO = true
	}
	if v := strings.TrimSpace(cmdline["shoal.url"]); v != "" {
		effectiveAPIURL = v
	}
	if v := strings.TrimSpace(cmdline["shoal.token"]); v != "" {
		effectiveToken = v
	}
	if v := strings.TrimSpace(cmdline["shoal.ca_sha256"]); v != "" {
		effectivePin = v
	}
	if v := strings.TrimSpace(cmdline["shoal.transport"]); v != "" {
		effectiveTransport = v
	}
	if effectiveTransport == "" && effectiveAPIURL != "" && effectiveToken != "" {
		effectiveTransport = string(agent.TransportHTTPS)
	}

	if v := strings.TrimSpace(*transport); v != "" {
		effectiveTransport = v
	}
	if v := strings.TrimSpace(*apiURL); v != "" {
		effectiveAPIURL = v
	}
	if v := strings.TrimSpace(*bootstrapToken); v != "" {
		effectiveToken = v
	}
	if v := strings.TrimSpace(*caSHA256); v != "" {
		effectivePin = v
	}

	parsedTransport, err := agent.ParseTransportMode(effectiveTransport)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shoal-agent: %v\n", err)
		return 2
	}

	if m := strings.TrimSpace(*mode); m != "" && !strings.EqualFold(m, "guestd") {
		fmt.Fprintf(os.Stderr, "shoal-agent: unknown mode %q (only guestd is supported)\n", m)
		return 2
	}

	ctx := context.Background()
	if parsedTransport == agent.TransportDual || parsedTransport == agent.TransportHTTPS {
		if netCfg == nil && cmdline["shoal.url"] != "" {
			netCfg = &agent.GuestNetworkConfig{Mode: "dhcp"}
		}
		if netCfg != nil {
			if nerr := agent.ConfigureGuestNetwork(ctx, netCfg); nerr != nil {
				fmt.Fprintf(os.Stderr, "shoal-agent: configure network: %v\n", nerr)
				return 1
			}
		}
	}

	var out io.Writer
	var in io.Reader
	if parsedTransport != agent.TransportHTTPS {
		out = os.Stdout
		if *solOut != "" && *solOut != "-" {
			f, err := os.OpenFile(*solOut, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				fmt.Fprintf(os.Stderr, "shoal-agent: open sol-out: %v\n", err)
				return 1
			}
			defer func() { _ = f.Close() }()
			out = io.MultiWriter(os.Stdout, f)
		}

		in = os.Stdin
		if *solIn != "" && *solIn != "-" {
			inf, err := os.OpenFile(*solIn, os.O_RDONLY, 0)
			if err != nil {
				fmt.Fprintf(os.Stderr, "shoal-agent: open sol-in: %v\n", err)
				return 1
			}
			defer func() { _ = inf.Close() }()
			in = inf
		}
	}

	var emitter *agent.Emitter
	if out != nil {
		emitter = agent.NewEmitter(out)
	}

	gd := &agent.GuestDaemon{
		In:                in,
		Emitter:           emitter,
		Runner:            &agent.PodmanRunner{},
		WorkDir:           *workDir,
		ReadOnlyDisks:     effectiveRO,
		LinePace:          5 * time.Millisecond,
		HeartbeatInterval: *heartbeat,
		TransportMode:     parsedTransport,
		APIURL:            effectiveAPIURL,
		BootstrapToken:    effectiveToken,
		CASHA256:          effectivePin,
	}
	if err := gd.Serve(ctx); err != nil {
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
	for tok := range strings.FieldsSeq(string(b)) {
		if k, v, ok := strings.Cut(tok, "="); ok && strings.HasPrefix(k, "shoal.") {
			out[k] = v
		}
	}
	return out
}
