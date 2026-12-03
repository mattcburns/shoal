// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// defaultShoalConfigDir returns the client config/token directory:
// SHOAL_DATA_DIR if set, otherwise ~/.shoal.
func defaultShoalConfigDir() string {
	if d := strings.TrimSpace(os.Getenv("SHOAL_DATA_DIR")); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".shoal")
}

// resolveDefaultAPIToken resolves the default Bearer token and its source label
// (never returning the token value as the source):
//  1. SHOAL_API_TOKEN env var
//  2. SHOAL_API_TOKEN_FILE env var
//  3. <SHOAL_DATA_DIR|~/.shoal>/token file
func resolveDefaultAPIToken() (token, source string) {
	if tok := strings.TrimSpace(os.Getenv("SHOAL_API_TOKEN")); tok != "" {
		return tok, "env:SHOAL_API_TOKEN"
	}
	if p := strings.TrimSpace(os.Getenv("SHOAL_API_TOKEN_FILE")); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			if tok := strings.TrimSpace(string(b)); tok != "" {
				return tok, "file:" + p
			}
		}
	}
	if dir := defaultShoalConfigDir(); dir != "" {
		p := filepath.Join(dir, "token")
		if b, err := os.ReadFile(p); err == nil {
			if tok := strings.TrimSpace(string(b)); tok != "" {
				return tok, "file:" + p
			}
		}
	}
	return "", "none"
}

// resolveDefaultAPIURL resolves the default shoal serve base URL:
//  1. SHOAL_API_URL env var
//  2. <SHOAL_DATA_DIR|~/.shoal>/api_url file
//  3. SHOAL_HTTP_ADDR env var
//  4. http://localhost:8088
func resolveDefaultAPIURL() string {
	if u := strings.TrimSpace(os.Getenv("SHOAL_API_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	if dir := defaultShoalConfigDir(); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, "api_url")); err == nil {
			if u := strings.TrimSpace(string(b)); u != "" {
				return strings.TrimRight(u, "/")
			}
		}
	}
	addr := strings.TrimSpace(os.Getenv("SHOAL_HTTP_ADDR"))
	if addr == "" {
		return "http://localhost:8088"
	}
	if strings.HasPrefix(addr, ":") {
		return "http://localhost" + addr
	}
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimRight(addr, "/")
	}
	return "http://" + strings.TrimRight(addr, "/")
}

func cmdAuth(args []string) int {
	return runAuth(args, os.Stdin, os.Stdout, os.Stderr)
}

func runAuth(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintf(errOut, "usage: shoal auth <login|status|logout> [flags]\n")
		return 2
	}
	switch args[0] {
	case "login":
		return runAuthLogin(args[1:], in, out, errOut)
	case "status":
		return runAuthStatus(args[1:], out, errOut)
	case "logout":
		return runAuthLogout(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown auth subcommand %q (expected: login, status, logout)\n", args[0])
		return 2
	}
}

func runAuthLogin(args []string, in io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("auth login", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL := fs.String("api", "", "optional shoal serve base URL to save in ~/.shoal/api_url")
	tokenFlag := fs.String("token", "", "API Bearer token (prefer stdin or -token-file to avoid shell history)")
	tokenFile := fs.String("token-file", "", "read API Bearer token from file")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	dir := defaultShoalConfigDir()
	if dir == "" {
		fmt.Fprintf(errOut, "auth login: could not determine home directory (set SHOAL_DATA_DIR)\n")
		return 2
	}

	tok := strings.TrimSpace(*tokenFlag)
	if tok == "" && strings.TrimSpace(*tokenFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(*tokenFile))
		if err != nil {
			fmt.Fprintf(errOut, "auth login: read token file: %v\n", err)
			return 2
		}
		tok = strings.TrimSpace(string(b))
	}
	if tok == "" {
		fmt.Fprintf(errOut, "Paste SHOAL_API_TOKEN (single line, then Enter): ")
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && len(line) == 0 {
			fmt.Fprintf(errOut, "auth login: no token provided\n")
			return 2
		}
		tok = strings.TrimSpace(line)
	}
	if tok == "" {
		fmt.Fprintf(errOut, "auth login: token cannot be empty\n")
		return 2
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(errOut, "auth login: create %s: %v\n", dir, err)
		return 1
	}

	tokPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokPath, []byte(tok+"\n"), 0o600); err != nil {
		fmt.Fprintf(errOut, "auth login: write %s: %v\n", tokPath, err)
		return 1
	}
	_ = os.Chmod(tokPath, 0o600)

	savedURL := ""
	if u := strings.TrimRight(strings.TrimSpace(*apiURL), "/"); u != "" {
		urlPath := filepath.Join(dir, "api_url")
		if err := os.WriteFile(urlPath, []byte(u+"\n"), 0o600); err != nil {
			fmt.Fprintf(errOut, "auth login: write %s: %v\n", urlPath, err)
			return 1
		}
		savedURL = u
	}

	res := map[string]any{
		"saved":      true,
		"token_path": tokPath,
	}
	if savedURL != "" {
		res["api_url"] = savedURL
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Fprintln(out, string(b))
	return 0
}

func runAuthStatus(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("auth status", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL := fs.String("api", resolveDefaultAPIURL(), "shoal serve base URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	tok, src := resolveDefaultAPIToken()
	base := strings.TrimRight(strings.TrimSpace(*apiURL), "/")
	hc := &http.Client{Timeout: 5 * time.Second}

	authState := "unreachable"
	_, code, err := guideFetchJSON(hc, base+"/v1/devices", tok)
	if err == nil {
		switch code {
		case http.StatusUnauthorized:
			authState = "unauthorized"
		case http.StatusOK, http.StatusServiceUnavailable:
			authState = "authenticated"
		default:
			authState = fmt.Sprintf("http_%d", code)
		}
	}

	res := map[string]any{
		"api_url":      base,
		"token_source": src,
		"token_set":    tok != "",
		"status":       authState,
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Fprintln(out, string(b))
	if authState == "unauthorized" {
		return 3
	}
	return 0
}

func runAuthLogout(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("auth logout", flag.ContinueOnError)
	fs.SetOutput(errOut)
	all := fs.Bool("all", false, "also remove saved ~/.shoal/api_url")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	dir := defaultShoalConfigDir()
	if dir == "" {
		fmt.Fprintf(errOut, "auth logout: could not determine home directory\n")
		return 2
	}

	removed := []string{}
	tokPath := filepath.Join(dir, "token")
	if err := os.Remove(tokPath); err == nil {
		removed = append(removed, tokPath)
	}
	if *all {
		urlPath := filepath.Join(dir, "api_url")
		if err := os.Remove(urlPath); err == nil {
			removed = append(removed, urlPath)
		}
	}
	b, _ := json.MarshalIndent(map[string]any{"removed": removed}, "", "  ")
	fmt.Fprintln(out, string(b))
	return 0
}
