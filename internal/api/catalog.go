// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strings"
	"unicode"

	"github.com/mattcburns/shoal/internal/primitives"
)

func init() {
	primitives.SetCatalogProvider(PrimitiveCatalog)
}

func PrimitiveCatalog() []primitives.PrimitiveSpec {
	ops := openAPIOperations()
	out := make([]primitives.PrimitiveSpec, 0, len(ops))
	seen := make(map[string]struct{}, len(ops))
	for _, op := range ops {
		op = normalizeOperation(op)
		if op.Primitive == "" {
			continue
		}
		if _, dup := seen[op.Primitive]; dup {
			continue
		}
		seen[op.Primitive] = struct{}{}
		caps := []string{}
		if op.Capability != "" {
			caps = append(caps, op.Capability)
		}
		cli := op.CLI
		if cli == "" && !strings.HasPrefix(op.Path, "/v1/guest/") && !strings.HasPrefix(op.Path, "/v1/boot/") {
			cli = op.Method + " " + op.Path
		}
		flags := make([]primitives.FlagSpec, 0, len(op.QueryParams))
		for _, qp := range op.QueryParams {
			flags = append(flags, primitives.FlagSpec{Name: qp.Name, Type: qp.SchemaType, Description: qp.Description})
		}
		out = append(out, primitives.PrimitiveSpec{
			Name:         op.Primitive,
			Group:        op.Group,
			CLI:          cli,
			HTTPMethod:   op.Method,
			HTTPPath:     op.Path,
			Summary:      op.Summary,
			Capabilities: caps,
			Flags:        flags,
			ExitCodes:    primitives.StdExitCodes(),
		})
	}
	for _, extra := range cliOnlyPrimitives() {
		if _, dup := seen[extra.Name]; dup {
			continue
		}
		seen[extra.Name] = struct{}{}
		extra.ExitCodes = primitives.StdExitCodes()
		out = append(out, extra)
	}
	return out
}

func cliOnlyPrimitives() []primitives.PrimitiveSpec {
	return []primitives.PrimitiveSpec{
		{Name: "guest.exec", Group: "guest", CLI: "shoal guest exec -job <job_id> [-- <command>...] [-json]", HTTPMethod: "POST", HTTPPath: "/v1/jobs/{id}/guest/rpc", Summary: "Execute a command inside shoal-guestd."},
		{Name: "guest.stream-image", Group: "guest", CLI: "shoal guest stream-image -job <job_id> -src <path> -dst <device> [-json]", HTTPMethod: "POST", HTTPPath: "/v1/jobs/{id}/guest/rpc", Summary: "Stream a disk image onto a guest block device."},
		{Name: "guest.put-file", Group: "guest", CLI: "shoal guest put-file -job <job_id> -path <guest_path> [-json]", HTTPMethod: "POST", HTTPPath: "/v1/jobs/{id}/guest/rpc", Summary: "Write a file inside the guest."},
		{Name: "guest.get-file", Group: "guest", CLI: "shoal guest get-file -job <job_id> -path <guest_path> [-json]", HTTPMethod: "POST", HTTPPath: "/v1/jobs/{id}/guest/rpc", Summary: "Read a file from the guest."},
		{Name: "discover.probe", Group: "discover", CLI: "shoal discover probe -bmc-url <url> [-bmc-user <user>] [-bmc-pass <pass>] [-json]", HTTPMethod: "CLI", HTTPPath: "offline", Summary: "Offline Redfish BMC probe that does not use shoal serve."},
		{Name: "secrets.rekey", Group: "secrets", CLI: "shoal secrets rekey [-new-key <hex> | -new-key-file <path> | -generate] [-json]", HTTPMethod: "CLI", HTTPPath: "local", Summary: "Re-encrypt the local encrypted_file secrets store."},
		{Name: "security.keygen", Group: "security", CLI: "shoal security keygen [-out <path>] [-alg ml-dsa-87|ml-dsa-65]", HTTPMethod: "CLI", HTTPPath: "local", Summary: "Generate an ML-DSA receipt signing key."},
		{Name: "openapi.validate", Group: "openapi", CLI: "shoal openapi validate [-file <path>]", HTTPMethod: "CLI", HTTPPath: "local", Summary: "Validate an OpenAPI 3.1 document."},
		{Name: "mcp.endpoint", Group: "mcp", CLI: "shoal mcp [-api <url>] [-token <tok>] [-timeout 5m]", HTTPMethod: "POST", HTTPPath: "/mcp", Summary: "Streamable HTTP MCP endpoint and stdio bridge."},
	}
}

func normalizeOperation(op OperationSpec) OperationSpec {
	if op.Primitive == "" {
		op.Primitive = dottedOperationID(op.OperationID)
	}
	if op.Group == "" {
		if i := strings.IndexByte(op.Primitive, '.'); i > 0 {
			op.Group = op.Primitive[:i]
		} else if len(op.Tags) > 0 {
			op.Group = op.Tags[0]
		} else {
			op.Group = "meta"
		}
	}
	if op.CLI == "" && !strings.HasPrefix(op.Path, "/v1/guest/") && !strings.HasPrefix(op.Path, "/v1/boot/") {
		op.CLI = op.Method + " " + op.Path
	}
	return op
}

func dottedOperationID(id string) string {
	var b strings.Builder
	for i, r := range id {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte('.')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}
