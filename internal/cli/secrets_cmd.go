// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

func cmdSecrets(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal secrets <rekey> [flags]")
		return 2
	}
	switch args[0] {
	case "rekey":
		return cmdSecretsRekey(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown secrets subcommand %q (want rekey)\n", args[0])
		return 2
	}
}

func cmdSecretsRekey(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	fs := flag.NewFlagSet("secrets rekey", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", cfg.SecretsDir, "secrets directory (default SHOAL_SECRETS_DIR)")
	oldKey := fs.String("old-key", cfg.SecretsKey, "current encryption key (hex or base64)")
	oldKeyFile := fs.String("old-key-file", cfg.SecretsKeyFile, "path to current encryption key file")
	newKey := fs.String("new-key", "", "new encryption key (hex or base64)")
	newKeyFile := fs.String("new-key-file", "", "path to new encryption key file")
	updateMaster := fs.Bool("update-master-key", false, "write the new key to master.key in -dir")
	generate := fs.Bool("generate", false, "generate a fresh random 32-byte key (requires -update-master-key)")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	targetDir := strings.TrimSpace(*dir)
	if targetDir == "" {
		targetDir = defaultDataSubdir("secrets")
	}

	nextKey := strings.TrimSpace(*newKey)
	if kf := strings.TrimSpace(*newKeyFile); kf != "" {
		if nextKey != "" {
			fmt.Fprintln(os.Stderr, "secrets rekey: specify only one of -new-key, -new-key-file, or -generate")
			return 2
		}
		b, rerr := os.ReadFile(kf)
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "secrets rekey: read new key file: %v\n", rerr)
			return 1
		}
		nextKey = strings.TrimSpace(string(b))
	}
	if *generate {
		if nextKey != "" {
			fmt.Fprintln(os.Stderr, "secrets rekey: specify only one of -new-key, -new-key-file, or -generate")
			return 2
		}
		if !*updateMaster {
			fmt.Fprintln(os.Stderr, "secrets rekey: -generate requires -update-master-key")
			return 2
		}
		buf := make([]byte, 32)
		if _, rerr := rand.Read(buf); rerr != nil {
			fmt.Fprintf(os.Stderr, "secrets rekey: generate key: %v\n", rerr)
			return 1
		}
		nextKey = hex.EncodeToString(buf)
	}
	if nextKey == "" {
		fmt.Fprintln(os.Stderr, "secrets rekey: specify -new-key, -new-key-file, or -generate")
		return 2
	}

	ef, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
		Dir:     targetDir,
		Key:     *oldKey,
		KeyFile: *oldKeyFile,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "secrets rekey: open store: %v\n", err)
		return 1
	}
	count, err := ef.Rekey(nextKey, *updateMaster)
	if err != nil {
		fmt.Fprintf(os.Stderr, "secrets rekey: %v\n", err)
		return 1
	}
	if *asJSON {
		raw, merr := json.MarshalIndent(map[string]any{
			"rekeyed":            count,
			"dir":                targetDir,
			"master_key_updated": *updateMaster,
		}, "", "  ")
		if merr != nil {
			fmt.Fprintf(os.Stderr, "secrets rekey: encode json: %v\n", merr)
			return 1
		}
		_, _ = fmt.Fprintln(os.Stdout, string(raw))
		return 0
	}
	_, _ = fmt.Fprintf(os.Stdout, "rekeyed %d secret(s) in %s\n", count, targetDir)
	return 0
}
