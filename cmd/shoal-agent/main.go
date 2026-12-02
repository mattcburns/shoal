// SPDX-License-Identifier: AGPL-3.0-or-later

// Command shoal-agent runs the interactive shoal-guestd responder (Serial-over-LAN
// or in-band HTTPS) and initramfs rootfs fetcher inside Shoal's Linux live image.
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

var defaultConfigSearchPaths = []string{
	"/mnt/cdrom/shoal/guestd.json",
	"/mnt/cdrom/SHOAL/GUESTD.JSON",
	"/mnt/seed/shoal/guestd.json",
}

type runtimeHooks struct {
	readCmdline  func() map[string]string
	configPaths  []string
	configureNet func(ctx context.Context, cfg agent.GuestNetConfig) error
	stdin        io.Reader
	stdout       io.Writer
	stderr       io.Writer
}

func defaultHooks() runtimeHooks {
	return runtimeHooks{
		readCmdline: readProcCmdline,
		configPaths: defaultConfigSearchPaths,
		configureNet: func(ctx context.Context, cfg agent.GuestNetConfig) error {
			return agent.ConfigureNetwork(ctx, cfg, "/sys/class/net", nil)
		},
		stdin:  os.Stdin,
		stdout: os.Stdout,
		stderr: os.Stderr,
	}
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	return runWithHooks(context.Background(), args, defaultHooks())
}

func runWithHooks(ctx context.Context, args []string, hooks runtimeHooks) int {
	if hooks.stderr == nil {
		hooks.stderr = os.Stderr
	}
	if hooks.stdout == nil {
		hooks.stdout = os.Stdout
	}
	if hooks.stdin == nil {
		hooks.stdin = os.Stdin
	}
	if hooks.readCmdline == nil {
		hooks.readCmdline = readProcCmdline
	}
	if hooks.configureNet == nil {
		hooks.configureNet = func(ctx context.Context, cfg agent.GuestNetConfig) error {
			return agent.ConfigureNetwork(ctx, cfg, "/sys/class/net", nil)
		}
	}

	fs := flag.NewFlagSet("shoal-agent", flag.ContinueOnError)
	fs.SetOutput(hooks.stderr)
	mode := fs.String("mode", "guestd", "agent execution mode (guestd | fetch-rootfs)")
	configPath := fs.String("config", "", "path to guestd.json (auto-searched on /mnt/cdrom and /mnt/seed if omitted)")
	outPath := fs.String("out", "/mnt/rootfs.squashfs", "destination file path for -mode fetch-rootfs")
	solOut := fs.String("sol-out", "-", "SOL marker output path ('-' = stdout)")
	solIn := fs.String("sol-in", "-", "SOL RPC input path ('-' = stdin)")
	readOnly := fs.Bool("ro-disks", false, "enforce read-only disk guard")
	workDir := fs.String("work-dir", "/tmp/shoal-work", "shared scratch/vars directory")
	heartbeat := fs.Duration("heartbeat", 15*time.Second, "heartbeat marker interval")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cmdline := hooks.readCmdline()
	bootCfg, err := resolveBootConfig(*configPath, hooks.configPaths, cmdline, *readOnly)
	if err != nil {
		fmt.Fprintf(hooks.stderr, "shoal-agent: config: %v\n", err)
		return 1
	}

	switch strings.ToLower(strings.TrimSpace(*mode)) {
	case "fetch-rootfs":
		rootfsURL := strings.TrimSpace(cmdline["shoal.rootfs"])
		if rootfsURL == "" {
			fmt.Fprintf(hooks.stderr, "shoal-agent: fetch-rootfs requires shoal.rootfs=<url> on kernel cmdline\n")
			return 2
		}
		netCfg := agent.GuestNetConfig{Mode: "dhcp"}
		if bootCfg.Net != nil {
			netCfg = *bootCfg.Net
		}
		if err := hooks.configureNet(ctx, netCfg); err != nil {
			fmt.Fprintf(hooks.stderr, "shoal-agent: configure network: %v\n", err)
			return 1
		}
		if err := agent.FetchFilePinned(ctx, rootfsURL, bootCfg.CASHA256, *outPath); err != nil {
			fmt.Fprintf(hooks.stderr, "shoal-agent: fetch-rootfs: %v\n", err)
			return 1
		}
		return 0

	case "", "guestd":
	default:
		fmt.Fprintf(hooks.stderr, "shoal-agent: unknown mode %q (supported: guestd, fetch-rootfs)\n", *mode)
		return 2
	}

	useHTTP := strings.EqualFold(strings.TrimSpace(bootCfg.Transport), "http") || strings.TrimSpace(bootCfg.URL) != ""
	if useHTTP {
		netCfg := agent.GuestNetConfig{Mode: "dhcp"}
		if bootCfg.Net != nil {
			netCfg = *bootCfg.Net
		}
		if err := hooks.configureNet(ctx, netCfg); err != nil {
			fmt.Fprintf(hooks.stderr, "shoal-agent: configure network: %v\n", err)
			return 1
		}
		gd := &agent.GuestDaemon{
			Runner:        &agent.PodmanRunner{},
			WorkDir:       *workDir,
			ReadOnlyDisks: bootCfg.ReadOnlyDisks,
		}
		if err := gd.ServeHTTP(ctx, agent.HTTPTransportConfig{
			URL:      bootCfg.URL,
			Token:    bootCfg.Token,
			CASHA256: bootCfg.CASHA256,
		}); err != nil {
			fmt.Fprintf(hooks.stderr, "shoal-agent guestd http: %v\n", err)
			return 1
		}
		return 0
	}

	var out io.Writer = hooks.stdout
	if *solOut != "" && *solOut != "-" {
		f, err := os.OpenFile(*solOut, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fmt.Fprintf(hooks.stderr, "shoal-agent: open sol-out: %v\n", err)
			return 1
		}
		defer f.Close()
		out = io.MultiWriter(hooks.stdout, f)
	}

	var in io.Reader = hooks.stdin
	if *solIn != "" && *solIn != "-" {
		inf, err := os.OpenFile(*solIn, os.O_RDONLY, 0)
		if err != nil {
			fmt.Fprintf(hooks.stderr, "shoal-agent: open sol-in: %v\n", err)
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
		ReadOnlyDisks:     bootCfg.ReadOnlyDisks,
		LinePace:          5 * time.Millisecond,
		HeartbeatInterval: *heartbeat,
	}
	if err := gd.Serve(ctx); err != nil {
		fmt.Fprintf(hooks.stderr, "shoal-agent guestd: %v\n", err)
		return 1
	}
	return 0
}

func resolveBootConfig(explicitPath string, searchPaths []string, cmdline map[string]string, flagRO bool) (agent.GuestBootConfig, error) {
	var cfg agent.GuestBootConfig

	cfgFile := strings.TrimSpace(explicitPath)
	if cfgFile == "" {
		for _, cand := range searchPaths {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				cfgFile = cand
				break
			}
		}
	}
	if cfgFile != "" {
		b, err := os.ReadFile(cfgFile)
		if err != nil {
			return agent.GuestBootConfig{}, fmt.Errorf("read %s: %w", cfgFile, err)
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return agent.GuestBootConfig{}, fmt.Errorf("parse %s: %w", cfgFile, err)
		}
	}

	if v := strings.TrimSpace(cmdline["shoal.url"]); v != "" {
		cfg.URL = v
		if strings.TrimSpace(cfg.Transport) == "" {
			cfg.Transport = "http"
		}
	}
	if v := strings.TrimSpace(cmdline["shoal.token"]); v != "" {
		cfg.Token = v
	}
	if v := strings.TrimSpace(cmdline["shoal.ca_sha256"]); v != "" {
		cfg.CASHA256 = v
	}
	if cmdline["shoal.ro"] == "1" || strings.EqualFold(cmdline["shoal.ro"], "true") {
		cfg.ReadOnlyDisks = true
	}
	if flagRO {
		cfg.ReadOnlyDisks = true
	}

	cmdNet, err := agent.ParseCmdlineNet(cmdline)
	if err != nil {
		return agent.GuestBootConfig{}, err
	}
	if cmdNet != nil {
		cfg.Net = cmdNet
	}
	if err := agent.ValidateGuestNetConfig(cfg.Net); err != nil {
		return agent.GuestBootConfig{}, err
	}
	return cfg, nil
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
