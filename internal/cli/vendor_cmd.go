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

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }

func (s *stringSliceFlag) Set(val string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed != "" {
		*s = append(*s, trimmed)
	}
	return nil
}

func cmdVendor(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal vendor <schema|list|get|put|delete|validate|match> [flags]")
		return 2
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "schema":
		flags := flag.NewFlagSet("vendor schema", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(flags)
		if flags.Parse(rest) != nil {
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodGet, "/v1/agent/vendors/schema", nil)

	case "list":
		flags := flag.NewFlagSet("vendor list", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(flags)
		layer := flags.String("layer", "", "optional layer filter (0|1|2|builtin|bundle|local)")
		if flags.Parse(rest) != nil {
			return 2
		}
		p := "/v1/agent/vendors"
		if strings.TrimSpace(*layer) != "" {
			p += "?layer=" + url.QueryEscape(strings.TrimSpace(*layer))
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodGet, p, nil)

	case "get":
		flags := flag.NewFlagSet("vendor get", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(flags)
		id := flags.String("id", "", "vendor profile id")
		if flags.Parse(rest) != nil {
			return 2
		}
		if *id == "" && flags.NArg() > 0 {
			*id = flags.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: vendor profile id is required")
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodGet, "/v1/agent/vendors/"+url.PathEscape(strings.TrimSpace(*id)), nil)

	case "put":
		flags := flag.NewFlagSet("vendor put", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(flags)
		filePath := flags.String("file", "", "path to vendor profile JSON file")
		id := flags.String("id", "", "optional profile id override")
		if flags.Parse(rest) != nil {
			return 2
		}
		if *filePath == "" && flags.NArg() > 0 {
			*filePath = flags.Arg(0)
		}
		prof, err := loadVendorProfileFile(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		targetID := strings.TrimSpace(*id)
		if targetID == "" {
			targetID = prof.ID
		}
		if targetID == "" {
			return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodPost, "/v1/agent/vendors", prof)
		}
		if prof.ID == "" {
			prof.ID = targetID
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodPut, "/v1/agent/vendors/"+url.PathEscape(targetID), prof)

	case "delete":
		flags := flag.NewFlagSet("vendor delete", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(flags)
		id := flags.String("id", "", "vendor profile id to remove from local layer")
		if flags.Parse(rest) != nil {
			return 2
		}
		if *id == "" && flags.NArg() > 0 {
			*id = flags.Arg(0)
		}
		if strings.TrimSpace(*id) == "" {
			fmt.Fprintln(os.Stderr, "error: vendor profile id is required")
			return 2
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodDelete, "/v1/agent/vendors/"+url.PathEscape(strings.TrimSpace(*id)), nil)

	case "validate":
		flags := flag.NewFlagSet("vendor validate", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(flags)
		filePath := flags.String("file", "", "path to vendor profile JSON file")
		localOnly := flags.Bool("local", false, "validate locally without contacting shoal serve")
		if flags.Parse(rest) != nil {
			return 2
		}
		if *filePath == "" && flags.NArg() > 0 {
			*filePath = flags.Arg(0)
		}
		prof, err := loadVendorProfileFile(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		if *localOnly {
			if errs := profiles.Validate(prof); len(errs) > 0 {
				out, _ := json.Marshal(map[string]any{"valid": false, "errors": errs})
				fmt.Fprintln(os.Stderr, string(out))
				return 2
			}
			fmt.Println(`{"valid":true,"errors":[]}`)
			return 0
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodPost, "/v1/agent/vendors/validate", prof)

	case "match":
		flags := flag.NewFlagSet("vendor match", flag.ContinueOnError)
		apiURL, token := addCommonPrimFlags(flags)
		mfg := flags.String("manufacturer", "", "system manufacturer")
		model := flags.String("model", "", "system model")
		var managers, managerModels, managerIDs, oemKeys stringSliceFlag
		flags.Var(&managers, "manager", "repeatable manager name")
		flags.Var(&managerModels, "manager-model", "repeatable manager model")
		flags.Var(&managerIDs, "manager-id", "repeatable manager id")
		flags.Var(&oemKeys, "oem", "repeatable OEM vendor key")
		if flags.Parse(rest) != nil {
			return 2
		}
		fp := profiles.Fingerprint{
			Manufacturer:  *mfg,
			Model:         *model,
			ManagerNames:  []string(managers),
			ManagerModels: []string(managerModels),
			ManagerIDs:    []string(managerIDs),
			OEMKeys:       []string(oemKeys),
		}
		return newPrimClient(*apiURL, *token, 30*time.Second).doJSON(http.MethodPost, "/v1/agent/vendors/match", fp)

	default:
		fmt.Fprintf(os.Stderr, "unknown vendor subcommand %q\n", verb)
		return 2
	}
}

func loadVendorProfileFile(p string) (profiles.Profile, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return profiles.Profile{}, fmt.Errorf("-file path is required")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return profiles.Profile{}, err
	}
	return profiles.ParseStrict(raw)
}
