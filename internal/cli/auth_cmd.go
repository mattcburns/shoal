// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/auth"
)

func cmdAuth(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal auth <whoami|key|role|oidc-mapping> [subcommand] [flags]")
		return 2
	}
	switch args[0] {
	case "whoami":
		fs := flag.NewFlagSet("auth whoami", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		apiURL, tok := addCommonPrimFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/auth/whoami", nil)

	case "key":
		return cmdAuthKey(args[1:])

	case "role":
		return cmdAuthRole(args[1:])

	case "oidc-mapping":
		return cmdAuthOIDCMapping(args[1:])

	default:
		fmt.Fprintln(os.Stderr, "usage: shoal auth <whoami|key|role|oidc-mapping> [subcommand] [flags]")
		return 2
	}
}

func cmdAuthKey(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal auth key <list|get|create|update|revoke|delete> [flags]")
		return 2
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("auth key list", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/auth/keys", nil)

	case "get":
		fs := flag.NewFlagSet("auth key get", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "api key id")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: key id is required")
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/auth/keys/"+url.PathEscape(strings.TrimSpace(*id)), nil)

	case "create":
		fs := flag.NewFlagSet("auth key create", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		name := fs.String("name", "", "human-readable key name")
		rolesCSV := fs.String("roles", "", "comma-separated role IDs")
		capsCSV := fs.String("max-caps", "", "optional comma-separated capability ceilings")
		expires := fs.String("expires", "", "optional expiry duration (e.g. 24h, 720h)")
		var selectors stringSliceFlag
		fs.Var(&selectors, "selector", "repeatable device label selector k=v (use *=* for fleet-wide)")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		roles := splitCSVFlag(*rolesCSV)
		if strings.TrimSpace(*name) == "" || len(roles) == 0 {
			fmt.Fprintln(os.Stderr, "error: -name and -roles are required")
			return 2
		}
		selMap, err := parseKVSlice([]string(selectors))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		in := auth.CreateKeyInput{
			Name:  strings.TrimSpace(*name),
			Roles: roles,
			Scopes: []auth.Scope{{
				DeviceSelector:  selMap,
				MaxCapabilities: splitCSVFlag(*capsCSV),
			}},
		}
		if dStr := strings.TrimSpace(*expires); dStr != "" {
			d, err := time.ParseDuration(dStr)
			if err != nil || d <= 0 {
				fmt.Fprintf(os.Stderr, "error: invalid -expires %q\n", dStr)
				return 2
			}
			exp := time.Now().UTC().Add(d)
			in.ExpiresAt = &exp
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPost, "/v1/auth/keys", in)

	case "update":
		fs := flag.NewFlagSet("auth key update", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "api key id")
		name := fs.String("name", "", "optional updated name")
		rolesCSV := fs.String("roles", "", "optional updated comma-separated roles")
		capsCSV := fs.String("max-caps", "", "optional updated comma-separated capability ceilings")
		disabledStr := fs.String("disabled", "", "optional disabled flag (true|false)")
		expires := fs.String("expires", "", "optional expiry duration (e.g. 24h) or 'none'")
		var selectors stringSliceFlag
		fs.Var(&selectors, "selector", "repeatable device label selector k=v")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: key id is required")
			return 2
		}
		var in auth.UpdateKeyInput
		if strings.TrimSpace(*name) != "" {
			n := strings.TrimSpace(*name)
			in.Name = &n
		}
		if strings.TrimSpace(*rolesCSV) != "" {
			in.Roles = splitCSVFlag(*rolesCSV)
		}
		if len(selectors) > 0 || strings.TrimSpace(*capsCSV) != "" {
			selMap, err := parseKVSlice([]string(selectors))
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				return 2
			}
			in.Scopes = []auth.Scope{{
				DeviceSelector:  selMap,
				MaxCapabilities: splitCSVFlag(*capsCSV),
			}}
		}
		if ds := strings.TrimSpace(*disabledStr); ds != "" {
			b := strings.EqualFold(ds, "true")
			in.Disabled = &b
		}
		if es := strings.TrimSpace(*expires); es != "" {
			if strings.EqualFold(es, "none") {
				in.ClearExpiry = true
			} else {
				d, err := time.ParseDuration(es)
				if err != nil || d <= 0 {
					fmt.Fprintf(os.Stderr, "error: invalid -expires %q\n", es)
					return 2
				}
				exp := time.Now().UTC().Add(d)
				in.ExpiresAt = &exp
			}
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPut, "/v1/auth/keys/"+url.PathEscape(strings.TrimSpace(*id)), in)

	case "revoke":
		fs := flag.NewFlagSet("auth key revoke", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "api key id")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: key id is required")
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPost, "/v1/auth/keys/"+url.PathEscape(strings.TrimSpace(*id))+"/revoke", nil)

	case "delete":
		fs := flag.NewFlagSet("auth key delete", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "api key id")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: key id is required")
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodDelete, "/v1/auth/keys/"+url.PathEscape(strings.TrimSpace(*id)), nil)

	default:
		fmt.Fprintln(os.Stderr, "usage: shoal auth key <list|get|create|update|revoke|delete> [flags]")
		return 2
	}
}

func cmdAuthRole(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal auth role <list|get|put|delete> [flags]")
		return 2
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("auth role list", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/auth/roles", nil)

	case "get":
		fs := flag.NewFlagSet("auth role get", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "role id")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: role id is required")
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/auth/roles/"+url.PathEscape(strings.TrimSpace(*id)), nil)

	case "put":
		fs := flag.NewFlagSet("auth role put", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		filePath := fs.String("file", "", "path to role JSON file")
		id := fs.String("id", "", "optional role id override")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		raw, err := os.ReadFile(strings.TrimSpace(*filePath))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		var role auth.Role
		if err := json.Unmarshal(raw, &role); err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid role json: %v\n", err)
			return 2
		}
		targetID := strings.TrimSpace(*id)
		if targetID == "" {
			targetID = role.ID
		}
		if targetID == "" {
			return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPost, "/v1/auth/roles", role)
		}
		role.ID = targetID
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPut, "/v1/auth/roles/"+url.PathEscape(targetID), role)

	case "delete":
		fs := flag.NewFlagSet("auth role delete", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "role id")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: role id is required")
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodDelete, "/v1/auth/roles/"+url.PathEscape(strings.TrimSpace(*id)), nil)

	default:
		fmt.Fprintln(os.Stderr, "usage: shoal auth role <list|get|put|delete> [flags]")
		return 2
	}
}

func cmdAuthOIDCMapping(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal auth oidc-mapping <list|get|put|delete> [flags]")
		return 2
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("auth oidc-mapping list", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/auth/oidc-mappings", nil)

	case "get":
		fs := flag.NewFlagSet("auth oidc-mapping get", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "oidc mapping id")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: oidc mapping id is required")
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodGet, "/v1/auth/oidc-mappings/"+url.PathEscape(strings.TrimSpace(*id)), nil)

	case "put":
		fs := flag.NewFlagSet("auth oidc-mapping put", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		filePath := fs.String("file", "", "path to oidc mapping JSON file")
		id := fs.String("id", "", "optional mapping id override")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		raw, err := os.ReadFile(strings.TrimSpace(*filePath))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		var m auth.OIDCMapping
		if err := json.Unmarshal(raw, &m); err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid oidc mapping json: %v\n", err)
			return 2
		}
		targetID := strings.TrimSpace(*id)
		if targetID == "" {
			targetID = m.ID
		}
		if targetID == "" {
			return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPost, "/v1/auth/oidc-mappings", m)
		}
		m.ID = targetID
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodPut, "/v1/auth/oidc-mappings/"+url.PathEscape(targetID), m)

	case "delete":
		fs := flag.NewFlagSet("auth oidc-mapping delete", flag.ContinueOnError)
		apiURL, tok := addCommonPrimFlags(fs)
		id := fs.String("id", "", "oidc mapping id")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *id == "" && fs.NArg() > 0 {
			*id = fs.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: oidc mapping id is required")
			return 2
		}
		return newPrimClient(*apiURL, *tok, 15*time.Second).doJSON(http.MethodDelete, "/v1/auth/oidc-mappings/"+url.PathEscape(strings.TrimSpace(*id)), nil)

	default:
		fmt.Fprintln(os.Stderr, "usage: shoal auth oidc-mapping <list|get|put|delete> [flags]")
		return 2
	}
}

func splitCSVFlag(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parseKVSlice(items []string) (map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make(map[string]string)
	for _, raw := range items {
		k, v, ok := strings.Cut(raw, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("expected key=value, got %q", raw)
		}
		out[k] = v
	}
	return out, nil
}
