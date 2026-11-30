// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/mattcburns/shoal/internal/common/state"
)

func cmdAdmin(args []string) int {
	if len(args) < 1 || args[0] != "backup" {
		fmt.Fprintln(os.Stderr, "usage: shoal admin backup -out <path> [-db <state.db>]")
		return 2
	}
	return cmdAdminBackup(args[1:])
}

func cmdAdminBackup(args []string) int {
	fs := flag.NewFlagSet("admin backup", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	out := fs.String("out", "", "snapshot destination path")
	dbPath := fs.String("db", "", "offline state.db path; shoal serve must be stopped")
	apiURL, token, _ := addCommonPrimFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "admin backup: -out is required")
		return 2
	}
	if *dbPath != "" {
		db, err := state.Open(*dbPath, state.Options{Timeout: time.Second})
		if err != nil {
			fmt.Fprintf(os.Stderr, "backup: %v\n", err)
			return 1
		}
		defer func() { _ = db.Close() }()
		if err := db.Backup(*out); err != nil {
			fmt.Fprintf(os.Stderr, "backup: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stdout, "wrote %s\n", *out)
		return 0
	}

	c := newPrimClient(*apiURL, *token, 2*time.Minute)
	req, err := http.NewRequest(http.MethodGet, c.baseURL+"/v1/admin/backup", nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		return 1
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\nshoal serve holds state.db. Retry against the API, or stop serve and pass -db.\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		fmt.Fprintf(os.Stderr, "backup: HTTP %d %s\n", resp.StatusCode, body)
		return 1
	}
	f, err := os.OpenFile(*out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		return 1
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(*out)
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		return 1
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		return 1
	}
	if err := f.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stdout, "wrote %s\n", *out)
	return 0
}
