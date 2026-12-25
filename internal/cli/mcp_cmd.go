// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func cmdMCP(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiURL := fs.String("api", defaultAPIURL(), "Shoal daemon base URL (or SHOAL_API_URL)")
	token := fs.String("token", os.Getenv("SHOAL_API_TOKEN"), "API Bearer token (or SHOAL_API_TOKEN)")
	timeout := fs.Duration("timeout", 5*time.Minute, "Per-request HTTP timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	return runMCPBridge(context.Background(), os.Stdin, os.Stdout, os.Stderr, *apiURL, *token, *timeout)
}

func runMCPBridge(ctx context.Context, in io.Reader, out, errOut io.Writer, apiURL, token string, timeout time.Duration) int {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	endpoint := strings.TrimRight(strings.TrimSpace(apiURL), "/") + "/mcp"
	client := &http.Client{Timeout: timeout}
	sessionID := ""
	tok := strings.TrimSpace(token)

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 4<<20)

	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(line))
		if err != nil {
			writeMCPBridgeErr(out, errOut, line, err.Error())
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}

		resp, err := client.Do(req)
		if err != nil {
			writeMCPBridgeErr(out, errOut, line, fmt.Sprintf("cannot reach shoal serve at %s: %v", endpoint, err))
			continue
		}
		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionID = sid
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		trimmed := bytes.TrimSpace(body)
		if resp.StatusCode == http.StatusAccepted || len(trimmed) == 0 {
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			var compact bytes.Buffer
			if json.Compact(&compact, trimmed) == nil {
				_, _ = fmt.Fprintln(out, compact.String())
			} else {
				_, _ = fmt.Fprintln(out, string(trimmed))
			}
			continue
		}
		if json.Valid(trimmed) && bytes.Contains(trimmed, []byte(`"jsonrpc"`)) {
			var compact bytes.Buffer
			if json.Compact(&compact, trimmed) == nil {
				_, _ = fmt.Fprintln(out, compact.String())
			} else {
				_, _ = fmt.Fprintln(out, string(trimmed))
			}
			continue
		}
		writeMCPBridgeErr(out, errOut, line, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(trimmed)))
	}
	if err := sc.Err(); err != nil {
		_, _ = fmt.Fprintf(errOut, "mcp bridge read error: %v\n", err)
		return 1
	}
	return 0
}

func writeMCPBridgeErr(out, errOut io.Writer, reqLine []byte, msg string) {
	var envelope struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(reqLine, &envelope) == nil {
		trimmed := bytes.TrimSpace(envelope.ID)
		if len(trimmed) > 0 && string(trimmed) != "null" {
			resp := map[string]any{
				"jsonrpc": "2.0",
				"id":      envelope.ID,
				"error": map[string]any{
					"code":    -32000,
					"message": msg,
				},
			}
			if raw, err := json.Marshal(resp); err == nil {
				_, _ = fmt.Fprintln(out, string(raw))
				return
			}
		}
	}
	_, _ = fmt.Fprintf(errOut, "mcp bridge error: %s\n", msg)
}
