// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"slices"
	"strings"
)

type FlagSpec struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description"`
}

type PrimitiveSpec struct {
	Name         string         `json:"name"`
	Group        string         `json:"group"`
	CLI          string         `json:"cli"`
	HTTPMethod   string         `json:"http_method"`
	HTTPPath     string         `json:"http_path"`
	Summary      string         `json:"summary"`
	Capabilities []string       `json:"capabilities_required,omitempty"`
	Flags        []FlagSpec     `json:"flags,omitempty"`
	Examples     []string       `json:"examples,omitempty"`
	ExitCodes    map[int]string `json:"exit_codes,omitempty"`
}

var stdExitCodes = map[int]string{
	0: "OK",
	2: "Validation / usage / not-found error",
	3: "Blocked by Safety Kernel policy gate (allow_disruptive / allow_destructive / flash_lock)",
	4: "Device lease conflict (409)",
	5: "Wait / task timeout",
	6: "Hardware / BMC transport error",
}

func Catalog() []PrimitiveSpec {
	specs := []PrimitiveSpec{
		{
			Name:       "guide.get",
			Group:      "guide",
			CLI:        "shoal guide [-format markdown|json] [-json] [-offline|-online] [-sections <csv>] [-group <group>] [-device <id>] [-job <id>] [-include-body]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/guide",
			Summary:    "Load a single consolidated AI agent context bundle (overview, workflow, safety invariants, config, primitives, scripts, guidance, devices, active job, and runtime status) with offline fallback.",
			Flags: []FlagSpec{
				{Name: "-format", Type: "string", Description: "Output format: markdown (default) or json"},
				{Name: "-json", Type: "bool", Description: "Emit structured JSON (shorthand for -format json)"},
				{Name: "-offline", Type: "bool", Description: "Render embedded offline guide without contacting shoal serve"},
				{Name: "-online", Type: "bool", Description: "Require live shoal serve response (exit 6 if unreachable)"},
				{Name: "-sections", Type: "string", Description: "Comma-separated section filter (overview,workflow,safety,exit_codes,config,primitives,scripts,guidance,devices,job,runtime)"},
				{Name: "-group", Type: "string", Description: "Filter primitives section to a single command group"},
				{Name: "-device", Type: "string", Description: "Scope devices, scripts, and guidance to a specific device ID"},
				{Name: "-job", Type: "string", Description: "Scope active job, scripts, and guidance to a specific job ID"},
				{Name: "-include-body", Type: "bool", Description: "Include full Markdown body text for matched guidance entries"},
			},
			Examples: []string{
				`shoal guide`,
				`shoal guide -json -sections overview,safety,primitives`,
				`shoal guide -job agjob_123 -include-body`,
			},
		},
		{
			Name:       "primitives.list",
			Group:      "primitives",
			CLI:        "shoal primitives list [-group <group>] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/primitives",
			Summary:    "List the machine-readable catalog of Shoal primitives, CLI commands, HTTP endpoints, and capability gates.",
		},
		{
			Name:       "primitives.describe",
			Group:      "primitives",
			CLI:        "shoal primitives describe <name> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/primitives/{name}",
			Summary:    "Describe a single primitive including flags, examples, capability gates, and exit codes.",
		},
		{
			Name:       "job.start",
			Group:      "job",
			CLI:        "shoal job start -device <id> -intent <text> [-allow-disruptive] [-allow-destructive] [-allow-credential-mutation] [-maintenance-override] [-idempotency-key <key>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs",
			Summary:    "Acquire an exclusive safety lease on a device, fingerprint hardware via Redfish, and return matched in-context guidance.",
			Flags: []FlagSpec{
				{Name: "-device", Type: "string", Required: true, Description: "Device ID or registered hostname"},
				{Name: "-intent", Type: "string", Required: true, Description: "Customer request / provisioning goal"},
				{Name: "-bmc-url", Type: "string", Description: "BMC URL override when device is not yet in directory"},
				{Name: "-allow-disruptive", Type: "bool", Description: "Permit host resets, boot overrides, and BIOS/storage mutations"},
				{Name: "-allow-destructive", Type: "bool", Description: "Permit disk wipes, volume deletes, and OS overwrites"},
				{Name: "-allow-credential-mutation", Type: "bool", Description: "Permit BMC AccountService password updates"},
				{Name: "-maintenance-override", Type: "bool", Description: "Override active-host maintenance_mode gate"},
				{Name: "-idempotency-key", Type: "string", Description: "Optional idempotency key for safe retries"},
			},
			Examples: []string{
				`shoal job start -device shoal-node-1 -intent "Provision Ubuntu 24.04 on smallest disk" -allow-disruptive -allow-destructive -json`,
			},
		},
		{
			Name:       "job.list",
			Group:      "job",
			CLI:        "shoal job list [-device <id>] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/jobs",
			Summary:    "List active and historical agent jobs, optionally filtered by device ID.",
		},
		{
			Name:       "job.trace",
			Group:      "job",
			CLI:        "shoal job trace -job <job_id> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/jobs/{id}/trace",
			Summary:    "Inspect the W3C distributed trace waterfall (trace_id and spans) for a job from the in-memory trace ring.",
		},
		{
			Name:       "job.status",
			Group:      "job",
			CLI:        "shoal job status -job <job_id> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/jobs/{id}",
			Summary:    "Inspect current job lease, safety flags, active VirtualISO mounts, plan ledger, and recorded verification assertions.",
		},
		{
			Name:       "job.complete",
			Group:      "job",
			CLI:        "shoal job complete -job <job_id> -summary <text> [-hold-rescue] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/complete",
			Summary:    "Validate VerificationReceipt (requiring verify.bmc-hygiene after the last media/boot mutation), release the device lease, and mark the job completed.",
		},
		{
			Name:       "job.cancel",
			Group:      "job",
			CLI:        "shoal job cancel -job <job_id> [-reason <text>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/cancel",
			Summary:    "Abort an active job, run mandatory Virtual Media & boot cleanup (unless flash_lock is active), and release the device lease.",
		},
		{
			Name:       "events.since",
			Group:      "events",
			CLI:        "shoal events since [-job <job_id>] [-device <id>] [-after-seq <N>] [-types <csv>] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/events/since",
			Summary:    "Incremental cursor catch-up returning all causal events strictly after after_seq in chronological order.",
			Examples: []string{
				`shoal events since -job agjob_123 -after-seq 5 -json`,
			},
		},
		{
			Name:       "events.wait",
			Group:      "events",
			CLI:        "shoal events wait [-job <job_id>] [-after-seq <N>] -until <csv> [-timeout 5m] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/events/wait",
			Summary:    "Block reactively (zero polling) until a matching event (e.g. media.first_byte_read, redfish.task_completed, sol.marker) occurs or timeout elapses.",
			Examples: []string{
				`shoal events wait -job agjob_123 -after-seq 10 -until media.first_byte_read,sol.marker -timeout 2m -json`,
			},
		},
		{
			Name:       "events.history",
			Group:      "events",
			CLI:        "shoal events history -device <id> [-since 168h] [-types <csv>] [-limit 50] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/events/history",
			Summary:    "Inspect cross-job causal history for a physical server across memory and sealed disk segments.",
		},
		{
			Name:       "plan.set",
			Group:      "plan",
			CLI:        "shoal plan set -job <job_id> -tasks-json <json_array> [-rationale <text>] [-json]",
			HTTPMethod: "PUT",
			HTTPPath:   "/v1/agent/jobs/{id}/plan",
			Summary:    "Initialize or revise the dynamic task checklist on the Job Ledger (appending an audit entry to replan_log on revisions).",
			Examples: []string{
				`shoal plan set -job agjob_123 -rationale "Initial plan" -tasks-json '[{"id":"t1","title":"Inspect Redfish storage"},{"id":"t2","title":"Compose and boot overlay ISO","destructive":true}]' -json`,
			},
		},
		{
			Name:       "plan.checkpoint",
			Group:      "plan",
			CLI:        "shoal plan checkpoint -job <job_id> -task <task_id> -status <in_progress|done|failed|skipped> [-evidence <text>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/plan/checkpoint",
			Summary:    "Update a plan task's status and attach concise evidence to the Job & Event Ledgers.",
		},
		{
			Name:       "plan.pause",
			Group:      "plan",
			CLI:        "shoal plan pause -job <job_id> -prompt <text> [-detected-state <text>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/plan/pause",
			Summary:    "Pause an active job in awaiting_approval state when unexpected hardware or disk state requires operator confirmation.",
		},
		{
			Name:       "redfish.map",
			Group:      "redfish",
			CLI:        "shoal redfish map -job <job_id> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/jobs/{id}/redfish/map",
			Summary:    "Crawl top-level Redfish Systems, Managers, VirtualMedia, Bios, Storage, UpdateService, AllowableValues, and OEM vendor extensions in one call.",
		},
		{
			Name:         "redfish.request",
			Group:        "redfish",
			CLI:          "shoal redfish request -job <job_id> -method <GET|POST|PATCH|DELETE> -path </redfish/v1/...> [-body <json>] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/redfish/request",
			Summary:      "Execute an authenticated Redfish call pinned to the leased BMC with automatic session/ETag handling, secret scrubbing, and safety policy enforcement.",
			Capabilities: []string{"allow_disruptive (for host resets / boot / BIOS / storage writes)", "allow_destructive (for volume deletes)", "flash_lock guard"},
			Examples: []string{
				`shoal redfish request -job agjob_123 -method GET -path /redfish/v1/Systems/1 -json`,
				`shoal redfish request -job agjob_123 -method PATCH -path /redfish/v1/Systems/1/Bios/Settings -body '{"Attributes":{"SriovGlobalEnable":"Enabled"}}' -json`,
			},
		},
		{
			Name:       "redfish.wait-task",
			Group:      "redfish",
			CLI:        "shoal redfish wait-task -job <job_id> -task-uri </redfish/v1/TaskService/Tasks/...> [-bmc-reboot-expected] [-timeout 10m] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/redfish/wait-task",
			Summary:    "Poll a Redfish Task inside the daemon until terminal completion (tolerating BMC self-reboots) and release flash_lock when finished.",
		},
		{
			Name:         "redfish.rotate-password",
			Group:        "redfish",
			CLI:          "shoal redfish rotate-password -job <job_id> [-generate | -from-secret <blob_id>] [-username <user>] [-account-uri </redfish/...>] [-length 24] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/redfish/rotate-password",
			Summary:      "Rotate a BMC AccountService account password and atomically persist the updated credential to the configured secrets backend.",
			Capabilities: []string{"allow_credential_mutation"},
		},
		{
			Name:       "blob.list",
			Group:      "blob",
			CLI:        "shoal blob list [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/blobs",
			Summary:    "List cached content-addressed blobs and their metadata.",
		},
		{
			Name:       "blob.put",
			Group:      "blob",
			CLI:        "shoal blob put -job <job_id> -name <filename> [-data <text> | -file <path> | -stdin] [-secret] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/blobs/put",
			Summary:    "Store a config, kickstart, cloud-init, ignition, or script in content-addressed storage (or ephemeral daemon RAM when -secret is set).",
		},
		{
			Name:       "blob.fetch",
			Group:      "blob",
			CLI:        "shoal blob fetch -job <job_id> -source <local_iso_or_url> [-sha256 <hex>] [-name <filename>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/blobs/fetch",
			Summary:    "Resolve a local SHOAL_ISO_DIR image zero-copy or pull and SHA-256 verify a remote HTTP/presigned artifact into CAS.",
		},
		{
			Name:       "blob.pull-oci",
			Group:      "blob",
			CLI:        "shoal blob pull-oci [-job <job_id>] -image <ref> [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/blobs/pull-oci",
			Summary:    "Pull an OCI container image into the local blob cache for air-gapped guest execution (surfacing org.shoal.action.* labels).",
		},
		{
			Name:       "blob.evict",
			Group:      "blob",
			CLI:        "shoal blob evict -blob <blob_id> [-json]",
			HTTPMethod: "DELETE",
			HTTPPath:   "/v1/agent/blobs/{id}",
			Summary:    "Evict an unpinned blob from the local CAS cache.",
		},
		{
			Name:       "blob.inspect-iso",
			Group:      "blob",
			CLI:        "shoal blob inspect-iso -blob <blob_id> [-read-path <iso_path>] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/blobs/{id}/inspect-iso",
			Summary:    "Parse an ISO9660 + El Torito image's BIOS/UEFI boot entries and directory tree (and optionally read a text config file like boot.cfg or grub.cfg).",
		},
		{
			Name:       "blob.expose",
			Group:      "blob",
			CLI:        "shoal blob expose -job <job_id> -blob <blob_id> [-name <filename>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/blobs/expose",
			Summary:    "Expose a blob on Shoal's HTTP Range server at an unguessable capability URL (/iso/blobs/<token>/<name>) revoked on job exit.",
		},
		{
			Name:       "media.compose-iso",
			Group:      "media",
			CLI:        "shoal media compose-iso -job <job_id> -base <shoal-live|empty|blob_id> [-overlay <iso_path>=<blob_id|@text>...] [-label <vol>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/media/compose-iso",
			Summary:    "Synthesize a zero-copy ISO9660 Level 3 (+ UEFI/BIOS El Torito) VirtualISO in RAM and serve it at /iso/mounts/<id>.iso with first-byte read telemetry.",
			Examples: []string{
				`shoal media compose-iso -job agjob_123 -base local:esx9.iso -overlay KS.CFG=ram:a1b2 -overlay "efi/boot/boot.cfg=@kernelopt=ks=cdrom:/KS.CFG" -json`,
			},
		},
		{
			Name:         "media.insert",
			Group:        "media",
			CLI:          "shoal media insert -job <job_id> -url <bmc_iso_url> [-boot-once] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/media/insert",
			Summary:      "Attach an ISO URL to the leased BMC's Virtual Media CD slot(s) and optionally set one-time CD boot override.",
			Capabilities: []string{"allow_disruptive"},
		},
		{
			Name:       "media.eject",
			Group:      "media",
			CLI:        "shoal media eject -job <job_id> [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/media/eject",
			Summary:    "Eject all mounted Virtual Media on the leased BMC and clear one-time boot overrides.",
		},
		{
			Name:       "console.read",
			Group:      "console",
			CLI:        "shoal console read -job <job_id> [-since-offset <B>] [-tail <lines>] [-serial-target <host:port>] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/jobs/{id}/console/read",
			Summary:    "Read ANSI-sanitized Serial-over-LAN console output from the leased server.",
		},
		{
			Name:       "console.expect",
			Group:      "console",
			CLI:        "shoal console expect -job <job_id> -pattern <regex> [-error-pattern <regex>] [-stall-timeout 3m] [-timeout 15m] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/console/expect",
			Summary:    "Block until a regex matches on the live SOL stream, an error pattern appears, or serial stalls.",
		},
		{
			Name:         "console.send",
			Group:        "console",
			CLI:          "shoal console send -job <job_id> [-text <str> | -key <ENTER|ESC|F2|F11|CTRL_C|...>] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/console/send",
			Summary:      "Send text or special keystrokes over full-duplex SOL.",
			Capabilities: []string{"allow_disruptive"},
		},
		{
			Name:       "console.screenshot",
			Group:      "console",
			CLI:        "shoal console screenshot -job <job_id> [-kind <current|last_crash>] [-ocr] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/console/screenshot",
			Summary:    "Capture a BMC virtual KVM frame into blobstore (and optionally run vision OCR when serial is silent).",
		},
		{
			Name:         "guest.boot-live",
			Group:        "guest",
			CLI:          "shoal guest boot-live -job <job_id> [-overlay <iso_path>=<blob_id|@text>...] [-serial-target <host:port>] [-timeout 5m] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/guest/boot-live",
			Summary:      "Compose a shoal-live VirtualISO, mount it, reboot the server, and block until shoal-guestd emits GUEST_READY over SOL.",
			Capabilities: []string{"allow_disruptive"},
		},
		{
			Name:         "guest.exec",
			Group:        "guest",
			CLI:          "shoal guest exec -job <job_id> [-container <tar_path>] [-firmware-flash] [-timeout 15m] -- <cmd> [args...]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/guest/rpc",
			Summary:      "Execute any command or privileged hardware OCI container inside the booted Live Linux environment over CRC32/SHA-256 SOL JSON-RPC.",
			Capabilities: []string{"allow_disruptive"},
			Examples: []string{
				`shoal guest exec -job agjob_123 -- lsblk -J -b -o NAME,SIZE,TYPE,MODEL,TRAN`,
			},
		},
		{
			Name:         "guest.stream-image",
			Group:        "guest",
			CLI:          "shoal guest stream-image -job <job_id> -src </cdrom/images/...> -dst </dev/...> [-timeout 30m] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/guest/rpc",
			Summary:      "Stream-decompress raw / .gz / .bz2 / .zst OS disk images directly to a block device inside shoal-guestd with fsync and udev settle.",
			Capabilities: []string{"allow_disruptive", "allow_destructive"},
		},
		{
			Name:         "guest.put-file",
			Group:        "guest",
			CLI:          "shoal guest put-file -job <job_id> -path </guest/path> [-data <text> | -file <local> | -stdin] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/guest/rpc",
			Summary:      "Push a config file or script into the running Live Linux environment over chunked SOL without rebuilding or rebooting the ISO.",
			Capabilities: []string{"allow_disruptive"},
		},
		{
			Name:       "guest.get-file",
			Group:      "guest",
			CLI:        "shoal guest get-file -job <job_id> -path </guest/path> [-max-bytes 131072] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/guest/rpc",
			Summary:    "Read a file back from the running Live Linux environment over CRC32/SHA-256 verified SOL chunks.",
		},
		{
			Name:       "verify.bmc-hygiene",
			Group:      "verify",
			CLI:        "shoal verify bmc-hygiene -job <job_id> [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/verify/bmc-hygiene",
			Summary:    "Prove via live Redfish inspection that all Virtual Media is ejected, boot overrides are cleared, and no new Critical SEL faults occurred.",
		},
		{
			Name:       "verify.redfish",
			Group:      "verify",
			CLI:        "shoal verify redfish -job <job_id> -path </redfish/v1/...> -expect <dot.path=value> [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/verify/redfish",
			Summary:    "Evaluate field assertions against a live Redfish resource and record a signed VerificationAssertion on the Job.",
			Examples: []string{
				`shoal verify redfish -job agjob_123 -path /redfish/v1/Systems/1 -expect PowerState=On -json`,
			},
		},
		{
			Name:       "verify.inband",
			Group:      "verify",
			CLI:        "shoal verify inband -job <job_id> [-check <kind:path[:expect]>... | -checks-json <json>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/verify/inband",
			Summary:    "Run deterministic read-only checks inside shoal-guestd over SOL (gpt_or_mbr, json_valid, file_exists, file_sha256, file_contains, partlabel_exists, cmd_zero).",
			Examples: []string{
				`shoal verify inband -job agjob_123 -check gpt_or_mbr:/dev/vda -check json_valid:/mnt/cfg/openstack/latest/meta_data.json -json`,
			},
		},
		{
			Name:       "verify.boot-evidence",
			Group:      "verify",
			CLI:        "shoal verify boot-evidence -job <job_id> [-sol-pattern <regex>] [-kvm-ocr <regex>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/verify/boot-evidence",
			Summary:    "Verify out-of-band target OS boot evidence via SOL console markers/banners and/or BMC KVM screenshot vision OCR (with VerifierProvider seam for future network probes).",
		},
		{
			Name:       "guidance.match",
			Group:      "guidance",
			CLI:        "shoal guidance match -job <job_id> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/jobs/{id}/guidance",
			Summary:    "Retrieve hardware quirks and proven runbooks matching the leased server's Redfish fingerprint and job intent.",
		},
		{
			Name:       "guidance.search",
			Group:      "guidance",
			CLI:        "shoal guidance search [-query <text>] [-tags <csv>] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/guidance",
			Summary:    "Search stored Markdown quirks and runbooks in ~/.shoal/knowledge/ by keyword and tags.",
		},
		{
			Name:       "guidance.get",
			Group:      "guidance",
			CLI:        "shoal guidance get -id <slug> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/guidance/{id}",
			Summary:    "Fetch a single guidance quirk or runbook entry including its full Markdown body.",
		},
		{
			Name:       "guidance.save",
			Group:      "guidance",
			CLI:        "shoal guidance save [-job <job_id>] -id <slug> -kind <quirk|runbook> -tags <csv> [-body <md> | -file <path> | -stdin] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/guidance",
			Summary:    "Save a secret-scrubbed quirk or verified runbook in ~/.shoal/knowledge/ for future agent runs (runbooks require a verified job).",
		},
		{
			Name:       "guidance.feedback",
			Group:      "guidance",
			CLI:        "shoal guidance feedback -id <slug> [-job <job_id>] -outcome <helped|outdated> [-note <text>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/guidance/{id}/feedback",
			Summary:    "Increment verified_count when guidance helped or flag outdated guidance when firmware/hardware behavior changed.",
		},
		{
			Name:       "guidance.delete",
			Group:      "guidance",
			CLI:        "shoal guidance delete -id <slug> [-json]",
			HTTPMethod: "DELETE",
			HTTPPath:   "/v1/agent/guidance/{id}",
			Summary:    "Delete a local guidance quirk or runbook entry (bundle-provided entries are read-only).",
		},
		{
			Name:       "script.schema",
			Group:      "script",
			CLI:        "shoal script schema [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/scripts/schema",
			Summary:    "Return the embedded JSON Schema (script.v1.json) for portable operator scripts.",
		},
		{
			Name:       "script.list",
			Group:      "script",
			CLI:        "shoal script list [-tag <tag> | -match-job <job_id>] [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/scripts",
			Summary:    "List available Layer 0/1/2 operator scripts, optionally filtered by tag or ranked against a job.",
		},
		{
			Name:       "script.show",
			Group:      "script",
			CLI:        "shoal script show -id <id> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/scripts/{id}",
			Summary:    "Inspect a single operator script definition and its companion files.",
		},
		{
			Name:       "script.validate",
			Group:      "script",
			CLI:        "shoal script validate -file <path> [-local] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/scripts/validate",
			Summary:    "Validate a script.json package locally or via shoal serve without persisting it.",
		},
		{
			Name:       "script.save",
			Group:      "script",
			CLI:        "shoal script save -file <path> [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/scripts",
			Summary:    "Persist a validated Layer 2 operator script and companion files/ directory.",
		},
		{
			Name:         "script.run",
			Group:        "script",
			CLI:          "shoal script run -id <id> -device <id> [-param k=v...] [-on-error pause|cleanup_and_fail] [-dry-run] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/scripts/{id}/run",
			Summary:      "Execute a validated operator script on the Primitives Kernel with PlanLedger checkpoints and parameter interpolation.",
			Capabilities: []string{"depends on script.capabilities (allow_disruptive / allow_destructive / allow_credential_mutation)"},
		},
		{
			Name:       "script.delete",
			Group:      "script",
			CLI:        "shoal script delete -id <id> [-json]",
			HTTPMethod: "DELETE",
			HTTPPath:   "/v1/agent/scripts/{id}",
			Summary:    "Delete a local Layer 2 operator script override.",
		},
		{
			Name:       "bundle.list",
			Group:      "bundle",
			CLI:        "shoal bundle list [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/bundles",
			Summary:    "List installed Layer 1 immutable .tar.gz content bundles.",
		},
		{
			Name:       "bundle.schema",
			Group:      "bundle",
			CLI:        "GET /v1/agent/bundles/schema",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/bundles/schema",
			Summary:    "Return the embedded JSON Schema (bundle_manifest.v1.json) for content bundles.",
		},
		{
			Name:       "bundle.export",
			Group:      "bundle",
			CLI:        "shoal bundle export -out <path.tar.gz> [-id <id>] [-version <ver>] [-tags <csv>]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/agent/bundles/export",
			Summary:    "Export local scripts and guidance as an immutable .tar.gz content bundle.",
		},
		{
			Name:       "bundle.import",
			Group:      "bundle",
			CLI:        "shoal bundle import [-file <path.tar.gz> | -url <url>] [-url-token <tok>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/bundles/import",
			Summary:    "Import an immutable .tar.gz content bundle from a local file or remote HTTP(S) URL.",
		},
		{
			Name:       "bundle.sync",
			Group:      "bundle",
			CLI:        "shoal bundle sync -from <peer-url> [-peer-token <tok>] [-tags <csv>] [-id <id>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/bundles/import",
			Summary:    "Pull and import scripts and guidance from a peer shoal serve instance.",
		},
		{
			Name:       "bundle.remove",
			Group:      "bundle",
			CLI:        "shoal bundle remove -ref <id[@ver]> [-json]",
			HTTPMethod: "DELETE",
			HTTPPath:   "/v1/agent/bundles/{ref}",
			Summary:    "Remove an installed Layer 1 content bundle by reference.",
		},
		{
			Name:       "device.list",
			Group:      "device",
			CLI:        "shoal device list [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/devices",
			Summary:    "List known bare-metal devices and their resting lifecycle and maintenance states.",
		},
		{
			Name:       "device.get",
			Group:      "device",
			CLI:        "shoal device get -id <id> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/devices/{id}",
			Summary:    "Fetch a single device identity record by ID, serial, or name.",
		},
		{
			Name:       "device.upsert",
			Group:      "device",
			CLI:        "shoal device upsert -name <name> -serial <serial> [-vendor <v>] [-model <m>] [-bmc-ip <ip>] [-credential-ref <ref>] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/devices",
			Summary:    "Create or update a device identity record in the local directory.",
		},
		{
			Name:       "device.delete",
			Group:      "device",
			CLI:        "shoal device delete -id <id> [-json]",
			HTTPMethod: "DELETE",
			HTTPPath:   "/v1/devices/{id}",
			Summary:    "Remove a device identity record from the local directory.",
		},
		{
			Name:       "device.set-state",
			Group:      "device",
			CLI:        "shoal device set-state -id <id> [-state <state>] [-maintenance <true|false>] [-maintenance-reason <text>] [-json]",
			HTTPMethod: "PATCH",
			HTTPPath:   "/v1/devices/{id}/state",
			Summary:    "Update a device resting lifecycle state (enroll|manageable|available|active|rescue) or maintenance_mode flag.",
		},
		{
			Name:       "device.credentials-get",
			Group:      "device",
			CLI:        "shoal device credentials-get -id <id> [-json]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/devices/{id}/credentials",
			Summary:    "Return non-secret BMC credential metadata (username, has_password, credential_ref, bmc_ip).",
		},
		{
			Name:       "device.credentials-put",
			Group:      "device",
			CLI:        "shoal device credentials-put -id <id> -username <user> [-password <pass>] [-bmc-ip <ip>] [-json]",
			HTTPMethod: "PUT",
			HTTPPath:   "/v1/devices/{id}/credentials",
			Summary:    "Store or update BMC credentials in the configured secrets backend.",
		},
		{
			Name:       "discover.probe",
			Group:      "discover",
			CLI:        "shoal discover probe -bmc-url <url> [-bmc-user <user>] [-bmc-pass <pass>] [-system-id <id>]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/discover/ingest",
			Summary:    "Probe a live Redfish BMC endpoint and normalize asset identity metadata.",
		},
		{
			Name:       "discover.ingest",
			Group:      "discover",
			CLI:        "shoal discover ingest -file <path> [-kind redfish|csv|photo]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/discover/ingest",
			Summary:    "Ingest Redfish JSON, CSV rows, or a photo through the deterministic and optional AI reconciliation pipeline.",
		},
		{
			Name:       "discover.confirm",
			Group:      "discover",
			CLI:        "shoal discover confirm -file <path>",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/discover/confirm",
			Summary:    "Record an operator-confirmed asset normalization into the local few-shot learning store.",
		},
		{
			Name:       "observe.status",
			Group:      "observe",
			CLI:        "shoal observe status -device-id <id> [-events <N>] [-bmc-url <url>]",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/devices/{id}/status",
			Summary:    "Read aggregated device status, active job phase, and optional recent telemetry events.",
		},
		{
			Name:       "observe.events",
			Group:      "observe",
			CLI:        "GET /v1/devices/{id}/events",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/devices/{id}/events",
			Summary:    "List recent normalized SEL and OCR events for a device.",
		},
		{
			Name:       "observe.jobs",
			Group:      "observe",
			CLI:        "GET /v1/devices/{id}/jobs",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/devices/{id}/jobs",
			Summary:    "List Primitives Kernel job history for a device.",
		},
		{
			Name:       "observe.sensors",
			Group:      "observe",
			CLI:        "GET /v1/devices/{id}/sensors",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/devices/{id}/sensors",
			Summary:    "Return the latest thermal and power sensor snapshot or time-series for a device.",
		},
		{
			Name:       "observe.firmware",
			Group:      "observe",
			CLI:        "GET /v1/devices/{id}/firmware",
			HTTPMethod: "GET",
			HTTPPath:   "/v1/devices/{id}/firmware",
			Summary:    "Return the latest Redfish FirmwareInventory snapshot for a device.",
		},
		{
			Name:       "observe.poll",
			Group:      "observe",
			CLI:        "shoal observe poll -device-id <id> -bmc-url <url>",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/devices/{id}/poll",
			Summary:    "Poll a BMC for SEL events, thermal/PSU sensors, firmware inventory, and power state.",
		},
		{
			Name:       "observe.ocr",
			Group:      "observe",
			CLI:        "shoal observe ocr -bmc-url <url>",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs/{id}/console/screenshot",
			Summary:    "Capture a BMC virtual KVM frame and run vision OCR to diagnose silent console stalls.",
		},
		{
			Name:         "observe.power",
			Group:        "observe",
			CLI:          "shoal observe power -device-id <id> -action <On|GracefulShutdown|ForceOff|ForceRestart|PowerCycle>",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/devices/{id}/power",
			Summary:      "Send a Redfish power reset action to a managed device.",
			Capabilities: []string{"allow_disruptive (when invoked through leased job)"},
		},
		{
			Name:       "secrets.rekey",
			Group:      "secrets",
			CLI:        "shoal secrets rekey [-dir <path>] [-new-key <k> | -new-key-file <p> | -generate -update-master-key]",
			HTTPMethod: "CLI",
			HTTPPath:   "local:encrypted_file",
			Summary:    "Re-encrypt all local AES-256-GCM secret files under a new key (and optionally rotate master.key).",
		},
		{
			Name:       "admin.readyz",
			Group:      "admin",
			CLI:        "GET /readyz",
			HTTPMethod: "GET",
			HTTPPath:   "/readyz",
			Summary:    "Check daemon readiness and draining status (returns 503 while draining).",
		},
		{
			Name:       "admin.drain",
			Group:      "admin",
			CLI:        "POST /v1/admin/drain",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/admin/drain",
			Summary:    "Enter graceful drain mode, rejecting new job leases while allowing active jobs and VirtualISO streams to finish.",
		},
		{
			Name:       "mcp.endpoint",
			Group:      "mcp",
			CLI:        "shoal mcp [-api <url>] [-token <tok>] [-timeout 5m]",
			HTTPMethod: "POST",
			HTTPPath:   "/mcp",
			Summary:    "Pure-Go Streamable HTTP MCP endpoint (16 curated tools + 5 on-demand resources) with shoal mcp stdio bridge.",
			Flags: []FlagSpec{
				{Name: "-api", Type: "string", Description: "Shoal daemon base URL (or SHOAL_API_URL)"},
				{Name: "-token", Type: "string", Description: "API Bearer token (or SHOAL_API_TOKEN)"},
				{Name: "-timeout", Type: "duration", Description: "Per-request HTTP timeout (default 5m)"},
			},
			Examples: []string{
				`shoal mcp -api http://localhost:8088`,
			},
		},
	}
	for i := range specs {
		specs[i].ExitCodes = stdExitCodes
	}
	return specs
}

func CatalogGroups() []string {
	seen := make(map[string]struct{})
	var groups []string
	for _, sp := range Catalog() {
		if _, ok := seen[sp.Group]; ok {
			continue
		}
		seen[sp.Group] = struct{}{}
		groups = append(groups, sp.Group)
	}
	slices.Sort(groups)
	return groups
}

func Describe(name string) (PrimitiveSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(name))
	norm = strings.ReplaceAll(norm, " ", ".")
	for _, sp := range Catalog() {
		if strings.EqualFold(sp.Name, norm) {
			return sp, true
		}
	}
	return PrimitiveSpec{}, false
}
