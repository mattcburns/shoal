// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func cmdBundle(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal bundle <list|export|import|sync|remove> [flags]")
		return 2
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "list":
		fs := flag.NewFlagSet("bundle list", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(fs)
		if fs.Parse(rest) != nil {
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodGet, "/v1/agent/bundles", nil)

	case "export":
		fs := flag.NewFlagSet("bundle export", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(fs)
		id := fs.String("id", "", "optional bundle id (default local-sync)")
		ver := fs.String("version", "", "optional SemVer version")
		desc := fs.String("description", "", "optional bundle description")
		tags := fs.String("tags", "", "optional comma-separated tag filter")
		outFile := fs.String("out", "", "output .tar.gz file path")
		if fs.Parse(rest) != nil {
			return 2
		}
		if strings.TrimSpace(*outFile) == "" {
			fmt.Fprintln(os.Stderr, "error: -out <path.tar.gz> is required")
			return 2
		}
		q := url.Values{}
		if *id != "" {
			q.Set("id", *id)
		}
		if *ver != "" {
			q.Set("version", *ver)
		}
		if *desc != "" {
			q.Set("description", *desc)
		}
		if *tags != "" {
			q.Set("tags", *tags)
		}
		ep := strings.TrimRight(*apiURL, "/") + "/v1/agent/bundles/export"
		if enc := q.Encode(); enc != "" {
			ep += "?" + enc
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ep, http.NoBody)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		if strings.TrimSpace(*token) != "" {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(*token))
		}
		resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 6
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 6
		}
		if resp.StatusCode >= 400 {
			fmt.Fprintln(os.Stderr, string(data))
			return 2
		}
		if err := os.WriteFile(*outFile, data, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "error: write %s: %v\n", *outFile, err)
			return 1
		}
		fmt.Printf(`{"exported":%q,"bytes":%d}`+"\n", *outFile, len(data))
		return 0

	case "import":
		fs := flag.NewFlagSet("bundle import", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(fs)
		filePath := fs.String("file", "", "local .tar.gz bundle file path")
		remoteURL := fs.String("url", "", "remote HTTP(S) .tar.gz bundle URL")
		remoteToken := fs.String("url-token", "", "optional Bearer token for remote URL")
		if fs.Parse(rest) != nil {
			return 2
		}
		if strings.TrimSpace(*remoteURL) != "" {
			return newPrimClient(*apiURL, *token, 60*time.Second).doJSON(http.MethodPost, "/v1/agent/bundles/import", map[string]any{
				"url":   *remoteURL,
				"token": *remoteToken,
			})
		}
		if strings.TrimSpace(*filePath) == "" && fs.NArg() > 0 {
			*filePath = fs.Arg(0)
		}
		if strings.TrimSpace(*filePath) == "" {
			fmt.Fprintln(os.Stderr, "error: either -file or -url is required")
			return 2
		}
		raw, err := os.ReadFile(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		ep := strings.TrimRight(*apiURL, "/") + "/v1/agent/bundles/import"
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ep, bytes.NewReader(raw))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		req.Header.Set("Content-Type", "application/gzip")
		if strings.TrimSpace(*token) != "" {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(*token))
		}
		resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 6
		}
		defer func() { _ = resp.Body.Close() }()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 400 {
			fmt.Fprintln(os.Stderr, string(out))
			return 2
		}
		fmt.Println(string(bytes.TrimSpace(out)))
		return 0

	case "sync":
		fs := flag.NewFlagSet("bundle sync", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(fs)
		from := fs.String("from", "", "peer shoal serve base URL (e.g. https://lab-shoal:8088)")
		peerToken := fs.String("peer-token", "", "optional Bearer token for peer shoal serve")
		tags := fs.String("tags", "", "optional comma-separated tag filter")
		id := fs.String("id", "", "optional bundle id")
		if fs.Parse(rest) != nil {
			return 2
		}
		if strings.TrimSpace(*from) == "" {
			fmt.Fprintln(os.Stderr, "error: -from <peer-url> is required")
			return 2
		}
		q := url.Values{}
		if *tags != "" {
			q.Set("tags", *tags)
		}
		if *id != "" {
			q.Set("id", *id)
		}
		exportURL := strings.TrimRight(strings.TrimSpace(*from), "/") + "/v1/agent/bundles/export"
		if enc := q.Encode(); enc != "" {
			exportURL += "?" + enc
		}
		return newPrimClient(*apiURL, *token, 60*time.Second).doJSON(http.MethodPost, "/v1/agent/bundles/import", map[string]any{
			"url":   exportURL,
			"token": *peerToken,
		})

	case "remove":
		fs := flag.NewFlagSet("bundle remove", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(fs)
		ref := fs.String("ref", "", "bundle ref (<id>@<version> or <id>)")
		if fs.Parse(rest) != nil {
			return 2
		}
		if *ref == "" && fs.NArg() > 0 {
			*ref = fs.Arg(0)
		}
		if *ref == "" {
			fmt.Fprintln(os.Stderr, "error: bundle ref is required")
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodDelete, "/v1/agent/bundles/"+url.PathEscape(*ref), nil)

	default:
		fmt.Fprintf(os.Stderr, "unknown bundle subcommand %q\n", verb)
		return 2
	}
}
