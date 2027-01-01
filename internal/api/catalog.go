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
		op.Primitive = primitiveNameFor(op)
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
	if op.CLI == "" {
		op.CLI = cliForPrimitive(op.Primitive, op.Method, op.Path)
	}
	return op
}

func primitiveNameFor(op OperationSpec) string {
	if name, ok := lookupPrimitiveName(op.OperationID); ok {
		return name
	}
	return dottedOperationID(op.OperationID)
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

func cliForPrimitive(name, method, path string) string {
	if cli, ok := lookupPrimitiveCLI(name); ok {
		return cli
	}
	if strings.HasPrefix(path, "/v1/guest/") || strings.HasPrefix(path, "/v1/boot/") {
		return ""
	}
	return method + " " + path
}

func lookupPrimitiveName(operationID string) (string, bool) {
	switch operationID {
	case "healthz":
		return "healthz", true
	case "readyz":
		return "admin.readyz", true
	case "metrics":
		return "metrics", true
	case "guideGet":
		return "guide.get", true
	case "openAPIGet":
		return "openapi.get", true
	case "primitivesList":
		return "primitives.list", true
	case "primitivesDescribe":
		return "primitives.describe", true
	case "adminDoctor":
		return "doctor.check", true
	case "adminDrain":
		return "admin.drain", true
	case "adminDBBackup":
		return "admin.db_backup", true
	case "auditQuery":
		return "audit.query", true
	case "authWhoami":
		return "auth.whoami", true
	case "authKeyList":
		return "auth.key.list", true
	case "authKeyCreate":
		return "auth.key.create", true
	case "authKeyGet":
		return "auth.key.get", true
	case "authKeyUpdate":
		return "auth.key.update", true
	case "authKeyDelete":
		return "auth.key.delete", true
	case "authKeyRevoke":
		return "auth.key.revoke", true
	case "authRoleList":
		return "auth.role.list", true
	case "authRoleGet":
		return "auth.role.get", true
	case "authOIDCList":
		return "auth.oidc-mapping.list", true
	case "authOIDCGet":
		return "auth.oidc-mapping.get", true
	case "discoverIngest":
		return "discover.ingest", true
	case "deviceList":
		return "device.list", true
	case "deviceCreate":
		return "device.upsert", true
	case "deviceGet":
		return "device.get", true
	case "deviceDelete":
		return "device.delete", true
	case "devicePatchState":
		return "device.set-state", true
	case "deviceStatus":
		return "observe.status", true
	case "deviceEvents":
		return "observe.events", true
	case "deviceJobs":
		return "observe.jobs", true
	case "deviceSensors":
		return "observe.sensors", true
	case "deviceInventory":
		return "device.inventory", true
	case "deviceInventoryKind":
		return "device.inventory.kind", true
	case "devicePoll":
		return "observe.poll", true
	case "deviceCredentialsGet":
		return "device.credentials-get", true
	case "deviceCredentialsPut":
		return "device.credentials-put", true
	case "eventsSince":
		return "events.since", true
	case "eventsWait":
		return "events.wait", true
	case "eventsHistory":
		return "events.history", true
	case "jobList":
		return "job.list", true
	case "jobStart":
		return "job.start", true
	case "jobGet":
		return "job.status", true
	case "jobTrace":
		return "job.trace", true
	case "jobComplete":
		return "job.complete", true
	case "jobCancel":
		return "job.cancel", true
	case "redfishMap":
		return "redfish.map", true
	case "redfishRequest":
		return "redfish.request", true
	case "redfishPower":
		return "redfish.power", true
	case "redfishBootOverride":
		return "redfish.boot-override", true
	case "redfishWaitTask":
		return "redfish.wait-task", true
	case "redfishRotatePassword":
		return "redfish.rotate-password", true
	case "redfishCertInspect":
		return "redfish.cert.inspect", true
	case "redfishCertCSR":
		return "redfish.cert.csr", true
	case "redfishCertInstall":
		return "redfish.cert.install", true
	case "redfishPushFirmware":
		return "redfish.push-firmware", true
	case "redfishSecureBoot":
		return "redfish.secure-boot", true
	case "redfishSanitize":
		return "redfish.sanitize", true
	case "blobList":
		return "blob.list", true
	case "blobPut":
		return "blob.put", true
	case "blobFetch":
		return "blob.fetch", true
	case "blobInspectISO":
		return "blob.inspect-iso", true
	case "blobEvict":
		return "blob.evict", true
	case "blobExpose":
		return "blob.expose", true
	case "mediaComposeISO":
		return "media.compose-iso", true
	case "mediaInsert":
		return "media.insert", true
	case "mediaEject":
		return "media.eject", true
	case "consoleRead":
		return "console.read", true
	case "consoleExpect":
		return "console.expect", true
	case "consoleSend":
		return "console.send", true
	case "consoleScreenshot":
		return "console.screenshot", true
	case "guestBootLive":
		return "guest.boot-live", true
	case "guestRPC":
		return "guest.rpc", true
	case "guestSanitize":
		return "guest.sanitize", true
	case "verifyBMCHygiene":
		return "verify.bmc-hygiene", true
	case "verifyRedfish":
		return "verify.redfish", true
	case "verifyInband":
		return "verify.inband", true
	case "verifyBootEvidence":
		return "verify.boot-evidence", true
	case "verifyConfidentialCompute":
		return "verify.confidential-compute", true
	case "attestTPM":
		return "attest.tpm", true
	case "ccConfigure":
		return "cc.configure", true
	case "ccProbe":
		return "cc.probe", true
	case "ccAttest":
		return "cc.attest", true
	case "vendorSchema":
		return "vendor.schema", true
	case "vendorList":
		return "vendor.list", true
	case "vendorCreate":
		return "vendor.create", true
	case "vendorValidate":
		return "vendor.validate", true
	case "vendorMatch":
		return "vendor.match", true
	case "vendorGet":
		return "vendor.get", true
	case "vendorPut":
		return "vendor.put", true
	case "vendorDelete":
		return "vendor.delete", true
	case "securitySigningKey":
		return "security.signing-key", true
	case "attestReceiptsList":
		return "attest.receipt.list", true
	case "attestReceiptGet":
		return "attest.receipt.get", true
	case "sanitizationCertsList":
		return "sanitize.cert.list", true
	case "sanitizationCertGet":
		return "sanitize.cert.get", true
	case "bootIPXE":
		return "boot.ipxe", true
	case "bootKernel":
		return "boot.kernel", true
	case "bootInitrd":
		return "boot.initrd", true
	case "guestReady":
		return "guest.ready", true
	case "guestPoll":
		return "guest.poll", true
	case "guestRPCResult":
		return "guest.rpc.result", true
	case "guestBlobGet":
		return "guest.blob.get", true
	case "guestBlobPut":
		return "guest.blob.put", true
	default:
		return "", false
	}
}

func lookupPrimitiveCLI(name string) (string, bool) {
	switch name {
	case "guide.get":
		return "shoal guide [-format markdown|json] [-json] [-offline|-online] [-sections <csv>] [-group <group>] [-device <id>] [-job <id>]", true
	case "openapi.get":
		return "shoal openapi export [-out <path>]", true
	case "primitives.list":
		return "shoal primitives list [-group <group>] [-json]", true
	case "primitives.describe":
		return "shoal primitives describe <name> [-json]", true
	case "doctor.check":
		return "shoal doctor [-local] [-category <csv>] [-probe-bmcs] [-strict] [-json]", true
	case "admin.drain":
		return "POST /v1/admin/drain", true
	case "admin.db_backup":
		return "shoal db backup -out <dir> [-json]", true
	case "audit.query":
		return "shoal audit query [-principal <p>] [-device <d>] [-job <j>] [-action <a>] [-decision allow|deny] [-limit <n>] [-cursor <token>] [-json]", true
	case "auth.whoami":
		return "shoal auth whoami [-json]", true
	case "auth.key.list":
		return "shoal auth key list [-json]", true
	case "auth.key.create":
		return "shoal auth key create -name <name> -roles <csv> [-selector k=v...] [-json]", true
	case "auth.key.get":
		return "shoal auth key get <id> [-json]", true
	case "auth.key.update":
		return "shoal auth key update <id> [-name <n>] [-roles <csv>] [-selector k=v...] [-json]", true
	case "auth.key.delete":
		return "shoal auth key delete <id> [-json]", true
	case "auth.key.revoke":
		return "shoal auth key revoke <id> [-json]", true
	case "auth.role.list":
		return "shoal auth role list [-json]", true
	case "auth.role.get":
		return "shoal auth role get <id> [-json]", true
	case "auth.oidc-mapping.list":
		return "shoal auth oidc-mapping list [-json]", true
	case "auth.oidc-mapping.get":
		return "shoal auth oidc-mapping get <id> [-json]", true
	case "discover.ingest":
		return "shoal discover ingest -file <path> -kind redfish_json|csv", true
	case "device.list":
		return "shoal device list [-label k=v] [-limit <n>] [-cursor <token>] [-json]", true
	case "device.upsert":
		return "shoal device upsert -name <name> -serial <serial> [-vendor <v>] [-model <m>] [-bmc-ip <ip>] [-json]", true
	case "device.get":
		return "shoal device get -id <id> [-json]", true
	case "device.delete":
		return "shoal device delete -id <id> [-json]", true
	case "device.set-state":
		return "shoal device set-state -id <id> [-state <state>] [-maintenance <true|false>] [-json]", true
	case "observe.status":
		return "shoal observe status -device-id <id> [-json]", true
	case "observe.events":
		return "GET /v1/devices/{id}/events", true
	case "observe.jobs":
		return "GET /v1/devices/{id}/jobs", true
	case "observe.sensors":
		return "GET /v1/devices/{id}/sensors", true
	case "device.inventory":
		return "shoal device inventory -id <id> [-json]", true
	case "device.inventory.kind":
		return "shoal device inventory -id <id> -kind <firmware|bios|storage|network|bmc> [-json]", true
	case "observe.poll":
		return "shoal observe poll -device-id <id> [-json]", true
	case "device.credentials-get":
		return "shoal device credentials-get -id <id> [-json]", true
	case "device.credentials-put":
		return "shoal device credentials-put -id <id> -username <user> [-json]", true
	case "events.since":
		return "shoal events since [-job <job_id>] [-device <id>] [-after-seq <N>] [-json]", true
	case "events.wait":
		return "shoal events wait [-job <job_id>] [-after-seq <N>] -until <csv> [-timeout 5m] [-json]", true
	case "events.history":
		return "shoal events history [-device <id>] [-job <job_id>] [-json]", true
	case "job.list":
		return "shoal job list [-device <id>] [-limit <n>] [-cursor <token>] [-json]", true
	case "job.start":
		return "shoal job start -device <id> [-intent <text>] [-allow-disruptive] [-allow-destructive] [-json]", true
	case "job.status":
		return "shoal job status -job <job_id> [-json]", true
	case "job.trace":
		return "shoal job trace -job <job_id> [-json]", true
	case "job.complete":
		return "shoal job complete -job <job_id> -summary <text> [-hold-rescue] [-json]", true
	case "job.cancel":
		return "shoal job cancel -job <job_id> [-reason <text>] [-json]", true
	case "redfish.map":
		return "shoal redfish map -job <job_id> [-json]", true
	case "redfish.request":
		return "shoal redfish request -job <job_id> -method <GET|POST|PATCH|DELETE> -path </redfish/...> [-json]", true
	case "redfish.power":
		return "shoal redfish power <-job <job_id> | -device <id>> -reset <On|ForceOff|...> [-json]", true
	case "redfish.boot-override":
		return "shoal redfish boot-override <-job <job_id> | -device <id>> -target <cd|pxe|hdd|bios-setup|none> [-json]", true
	case "redfish.wait-task":
		return "shoal redfish wait-task -job <job_id> -task-uri </redfish/v1/TaskService/Tasks/...> [-json]", true
	case "redfish.rotate-password":
		return "shoal redfish rotate-password <-job <job_id> | -device <id>> [-generate] [-json]", true
	case "redfish.cert.inspect":
		return "shoal redfish cert inspect <-job <job_id> | -device <id>> [-json]", true
	case "redfish.cert.csr":
		return "shoal redfish cert csr <-job <job_id> | -device <id>> -cn <name> [-json]", true
	case "redfish.cert.install":
		return "shoal redfish cert install <-job <job_id> | -device <id>> [-cert-file <path>] [-json]", true
	case "redfish.push-firmware":
		return "shoal redfish push-firmware -job <job_id> -blob <blob_id> [-json]", true
	case "redfish.secure-boot":
		return "shoal redfish secure-boot -job <id> [-action status|enable|disable|reset-keys|enroll-key|delete-key] [-json]", true
	case "redfish.sanitize":
		return "shoal redfish sanitize -job <id> [-level purge|clear] [-drives <csv>] [-json]", true
	case "blob.list":
		return "shoal blob list [-json]", true
	case "blob.put":
		return "shoal blob put [-job <job_id>] -name <filename> [-data <text> | -file <path>] [-secret] [-json]", true
	case "blob.fetch":
		return "shoal blob fetch -source <local_iso_or_url> [-sha256 <hex>] [-json]", true
	case "blob.inspect-iso":
		return "shoal blob inspect-iso -blob <blob_id> [-read-path <iso_path>] [-json]", true
	case "blob.evict":
		return "shoal blob evict -blob <blob_id> [-json]", true
	case "blob.expose":
		return "shoal blob expose -job <job_id> -blob <blob_id> [-json]", true
	case "media.compose-iso":
		return "shoal media compose-iso -job <job_id> -base <shoal-live|empty|blob_id> [-json]", true
	case "media.insert":
		return "shoal media insert -job <job_id> -url <bmc_iso_url> [-boot-once] [-json]", true
	case "media.eject":
		return "shoal media eject -job <job_id> [-json]", true
	case "console.read":
		return "shoal console read -job <job_id> [-json]", true
	case "console.expect":
		return "shoal console expect -job <job_id> -pattern <regex> [-json]", true
	case "console.send":
		return "shoal console send -job <job_id> [-text <str>] [-json]", true
	case "console.screenshot":
		return "shoal console screenshot <-job <job_id> | -device <id>> [-kind <current|last_crash>] [-json]", true
	case "guest.boot-live":
		return "shoal guest boot-live -job <job_id> [-json]", true
	case "guest.rpc":
		return "shoal guest exec -job <job_id> [-json]", true
	case "guest.sanitize":
		return "shoal guest sanitize -job <id> [-level clear|purge] [-json]", true
	case "verify.bmc-hygiene":
		return "shoal verify bmc-hygiene -job <job_id> [-json]", true
	case "verify.redfish":
		return "shoal verify redfish -job <job_id> -path </redfish/v1/...> [-json]", true
	case "verify.inband":
		return "shoal verify inband -job <job_id> [-json]", true
	case "verify.boot-evidence":
		return "shoal verify boot-evidence -job <job_id> [-json]", true
	case "verify.confidential-compute":
		return "shoal verify confidential-compute -job <id> [-json]", true
	case "attest.tpm":
		return "shoal attest tpm -job <id> [-policy <id>] [-json]", true
	case "cc.configure":
		return "shoal cc configure -job <id> -technology amd-sev-snp|intel-tdx|pcie-tdisp|nvidia-cc [-json]", true
	case "cc.probe":
		return "shoal cc probe -job <id> [-json]", true
	case "cc.attest":
		return "shoal cc attest -job <id> [-json]", true
	case "vendor.schema":
		return "shoal vendor schema [-json]", true
	case "vendor.list":
		return "shoal vendor list [-json]", true
	case "vendor.create":
		return "shoal vendor put -file <path> [-json]", true
	case "vendor.validate":
		return "shoal vendor validate -file <path> [-json]", true
	case "vendor.match":
		return "shoal vendor match -manufacturer <m> [-json]", true
	case "vendor.get":
		return "shoal vendor get <id> [-json]", true
	case "vendor.put":
		return "shoal vendor put -file <path> [-id <id>] [-json]", true
	case "vendor.delete":
		return "shoal vendor delete <id> [-json]", true
	case "security.signing-key":
		return "shoal security signing-key [-json]", true
	case "attest.receipt.list":
		return "shoal attest receipt list [-json]", true
	case "attest.receipt.get":
		return "shoal attest receipt get -id <id> [-json]", true
	case "sanitize.cert.list":
		return "shoal sanitize cert list [-json]", true
	case "sanitize.cert.get":
		return "shoal sanitize cert get -id <id> [-json]", true
	default:
		return "", false
	}
}
