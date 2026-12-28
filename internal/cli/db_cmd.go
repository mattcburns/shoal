// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func cmdDB(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal db <backup> [flags]")
		return 2
	}
	switch args[0] {
	case "backup":
		return cmdDBBackup(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown db subcommand %q (want backup)\n", args[0])
		return 2
	}
}

func cmdDBBackup(args []string) int {
	fs := flag.NewFlagSet("db backup", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL, tok := addCommonPrimFlags(fs)
	dest := fs.String("out", "", "destination directory for VACUUM INTO backups inside SHOAL_BACKUP_DIR (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*dest) == "" {
		fmt.Fprintln(os.Stderr, "db backup: -out is required")
		return 2
	}
	return newPrimClient(*apiURL, *tok, 2*time.Minute).doJSON(http.MethodPost, "/v1/admin/db/backup", map[string]any{
		"dest_dir": strings.TrimSpace(*dest),
	})
}
