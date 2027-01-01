// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/discover"
)

func cmdDiscover(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal discover <probe|ingest> [flags]  (probe is an offline BMC helper; ingest talks to shoal serve)")
		return 2
	}
	switch args[0] {
	case "probe":
		return cmdDiscoverProbe(args[1:])
	case "ingest":
		return cmdDiscoverIngest(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown discover subcommand %q\n", args[0])
		return 2
	}
}

func cmdDiscoverProbe(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	log := newLogger(cfg.LogLevel)

	fs := flag.NewFlagSet("discover probe", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	bmcURL := fs.String("bmc-url", "", "Redfish base URL (required)")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password (never logged)")
	systemID := fs.String("system-id", "", "optional Redfish system id")
	bmcIP := fs.String("bmc-ip", "", "optional BMC IP override (defaults to URL host)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*bmcURL) == "" {
		fmt.Fprintln(os.Stderr, "discover probe requires -bmc-url (offline BMC helper; does not use shoal serve)")
		return 2
	}
	ip := strings.TrimSpace(*bmcIP)
	if ip == "" {
		if u, err := url.Parse(*bmcURL); err == nil {
			ip = u.Hostname()
		}
	}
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
	svc, closeStores, err := openDiscoverService(cfg, log)
	if err != nil {
		fmt.Fprintf(os.Stderr, "discover: %v\n", err)
		return 1
	}
	defer closeStores()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, err := svc.Probe(ctx, bmc, *systemID, ip, *bmcUser, *bmcPass)
	if err != nil {
		fmt.Fprintf(os.Stderr, "probe: %v\n", err)
		return 1
	}
	_ = json.NewEncoder(os.Stdout).Encode(got)
	return 0
}

func cmdDiscoverIngest(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	log := newLogger(cfg.LogLevel)

	fs := flag.NewFlagSet("discover ingest", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	kind := fs.String("kind", "", "redfish_json | csv")
	file := fs.String("file", "", "input file path")
	bmcIP := fs.String("bmc-ip", "", "BMC IP (optional operator hint)")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username to stash")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password to stash (never logged)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *kind == "" || *file == "" {
		fmt.Fprintln(os.Stderr, "discover ingest requires -kind and -file")
		return 2
	}

	raw, err := os.ReadFile(*file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read: %v\n", err)
		return 1
	}

	in := models.RawAssetInput{
		Kind:        *kind,
		BMCIP:       *bmcIP,
		BMCUsername: *bmcUser,
		BMCPassword: *bmcPass,
	}
	switch strings.ToLower(*kind) {
	case "redfish_json":
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			fmt.Fprintf(os.Stderr, "json: %v\n", err)
			return 1
		}
		in.RedfishJSON = m
	case "csv":
		row, err := parseCSVRow(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "csv: %v\n", err)
			return 1
		}
		in.CSVRow = row
	default:
		fmt.Fprintf(os.Stderr, "unknown kind %q (want redfish_json or csv)\n", *kind)
		return 2
	}

	svc, closeStores, err := openDiscoverService(cfg, log)
	if err != nil {
		fmt.Fprintf(os.Stderr, "discover: %v\n", err)
		return 1
	}
	defer closeStores()
	got, err := svc.Ingest(context.Background(), in)
	if err != nil {
		if mfErr, ok := errors.AsType[*discover.MissingFieldsError](err); ok {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
				"error":          mfErr.Error(),
				"missing_fields": mfErr.MissingFields,
				"partial":        mfErr.Partial,
				"redacted_input": mfErr.RedactedInput,
			})
			fmt.Fprintf(os.Stderr, "ingest: %v\n", err)
			return 2
		}
		fmt.Fprintf(os.Stderr, "ingest: %v\n", err)
		return 1
	}
	_ = json.NewEncoder(os.Stdout).Encode(got)
	return 0
}

func openDiscoverService(cfg config.Config, log *slog.Logger) (*discover.Service, func(), error) {
	if log == nil {
		log = newLogger(cfg.LogLevel)
	}
	stores, err := openRuntimeStores(cfg, log)
	if err != nil {
		log.Warn("device directory unavailable", "err", err.Error())
		stores = nil
	}
	closeFn := func() {
		if stores != nil {
			_ = stores.Close()
		}
	}
	var dirStore directory.Store
	if stores != nil {
		dirStore = stores.dir
	}
	sec, err := openSecrets(cfg, log)
	if err != nil {
		closeFn()
		return nil, nil, err
	}
	return discover.New(log, sec, dirStore), closeFn, nil
}

func parseCSVRow(raw []byte) (map[string]string, error) {
	r := csv.NewReader(strings.NewReader(string(raw)))
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) < 2 {
		if len(records) == 1 && len(records[0]) > 0 && strings.Contains(records[0][0], "=") {
			out := map[string]string{}
			for _, cell := range records[0] {
				k, v, ok := strings.Cut(cell, "=")
				if ok {
					out[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
			}
			return out, nil
		}
		return nil, fmt.Errorf("need header + one data row")
	}
	headers := records[0]
	row := records[1]
	out := map[string]string{}
	for i, h := range headers {
		if i < len(row) {
			out[strings.TrimSpace(h)] = strings.TrimSpace(row[i])
		}
	}
	return out, nil
}
