// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// cmdMCP forwards newline-delimited JSON-RPC on stdin to POST /mcp.
func cmdMCP(args []string) int {
	return runMCP(args, os.Stdin, os.Stdout, os.Stderr)
}

func runMCP(args []string, in io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(errOut)
	apiURL := fs.String("api", "http://127.0.0.1:8088", "shoal serve base URL")
	token := fs.String("token", os.Getenv("SHOAL_API_TOKEN"), "bearer token for POST /mcp")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	endpoint := strings.TrimRight(strings.TrimSpace(*apiURL), "/") + "/mcp"
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	var session string
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if !json.Valid(line) {
			fmt.Fprintf(out, "{\"jsonrpc\":\"2.0\",\"id\":null,\"error\":{\"code\":-32700,\"message\":\"parse error\"}}\n")
			continue
		}
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(line))
		if err != nil {
			fmt.Fprintf(errOut, "mcp: %v\n", err)
			return 1
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if tok := strings.TrimSpace(*token); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		if ver := mcpFrameVersion(line); ver != "" {
			req.Header.Set("MCP-Protocol-Version", ver)
		}
		if method := mcpFrameString(line, "method"); method != "" {
			req.Header.Set("Mcp-Method", method)
		}
		if name := mcpFrameToolName(line); name != "" {
			req.Header.Set("Mcp-Name", name)
		}
		resp, err := client.Do(req)
		if err != nil {
			fmt.Fprintf(errOut, "mcp: %v\n", err)
			return 1
		}
		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if readErr != nil {
			fmt.Fprintf(errOut, "mcp: %v\n", readErr)
			return 1
		}
		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			session = sid
		}
		if resp.StatusCode == http.StatusAccepted || len(bytes.TrimSpace(respBody)) == 0 {
			continue
		}
		fmt.Fprintf(out, "%s\n", bytes.TrimSpace(respBody))
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(errOut, "mcp: %v\n", err)
		return 1
	}
	return 0
}

func mcpFrameVersion(line []byte) string {
	var envelope struct {
		Params struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Meta            map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &envelope) != nil {
		return ""
	}
	if v := strings.TrimSpace(envelope.Params.ProtocolVersion); v != "" {
		return v
	}
	if envelope.Params.Meta == nil {
		return ""
	}
	v, _ := envelope.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string)
	return strings.TrimSpace(v)
}

func mcpFrameString(line []byte, key string) string {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func mcpFrameToolName(line []byte) string {
	var envelope struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &envelope) != nil || envelope.Method != "tools/call" {
		return ""
	}
	return strings.TrimSpace(envelope.Params.Name)
}
