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
	defAPI := strings.TrimSpace(os.Getenv("SHOAL_API_URL"))
	if defAPI == "" {
		defAPI = "http://127.0.0.1:8088"
	}
	apiURL := fs.String("api", defAPI, "shoal serve base URL (env: SHOAL_API_URL)")
	token := fs.String("token", os.Getenv("SHOAL_API_TOKEN"), "Bearer token (env: SHOAL_API_TOKEN)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*apiURL) == "" {
		fmt.Fprintf(os.Stderr, "mcp: -api is required\n")
		return 2
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	return runMCPBridge(context.Background(), *apiURL, *token, os.Stdin, os.Stdout, client)
}

func runMCPBridge(ctx context.Context, apiURL, token string, in io.Reader, out io.Writer, client *http.Client) int {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(apiURL), "/") + "/mcp"

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}

		var envelope struct {
			ID json.RawMessage `json:"id,omitempty"`
		}
		_ = json.Unmarshal(line, &envelope)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(line))
		if err != nil {
			writeBridgeError(out, envelope.ID, fmt.Sprintf("build request: %v", err))
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if strings.TrimSpace(token) != "" {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
		}

		resp, err := client.Do(req)
		if err != nil {
			writeBridgeError(out, envelope.ID, fmt.Sprintf("mcp server unreachable: %v", err))
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusAccepted {
			continue
		}
		if readErr != nil {
			writeBridgeError(out, envelope.ID, fmt.Sprintf("read response: %v", readErr))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			msg := strings.TrimSpace(string(body))
			if msg == "" {
				msg = http.StatusText(resp.StatusCode)
			}
			writeBridgeError(out, envelope.ID, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, msg))
			continue
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 {
			continue
		}
		// Ensure single-line NDJSON output.
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, trimmed); err == nil {
			_, _ = out.Write(compacted.Bytes())
		} else {
			_, _ = out.Write(bytes.ReplaceAll(trimmed, []byte("\n"), []byte(" ")))
		}
		_, _ = out.Write([]byte("\n"))
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "mcp: read stdin: %v\n", err)
		return 1
	}
	return 0
}

func writeBridgeError(out io.Writer, id json.RawMessage, msg string) {
	if len(id) == 0 {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    -32000,
			"message": msg,
		},
	})
	_, _ = out.Write(payload)
	_, _ = out.Write([]byte("\n"))
}
