// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import "strings"

// FlagSpec documents one CLI/JSON parameter on a self-describing primitive.
type FlagSpec struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description"`
}

// PrimitiveSpec makes every Shoal primitive discoverable by CLI agents (`shoal primitives`).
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

// Catalog returns the full ordered list of self-describing Shoal agent primitives.
func Catalog() []PrimitiveSpec {
	specs := []PrimitiveSpec{
		{
			Name:       "job.start",
			Group:      "job",
			CLI:        "shoal job start -device <id> -intent <text> [-allow-disruptive] [-allow-destructive] [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/jobs",
			Summary:    "Acquire an exclusive safety lease on a device, fingerprint hardware via Redfish, and return matched in-context guidance.",
			Flags: []FlagSpec{
				{Name: "-device", Type: "string", Required: true, Description: "Device ID or registered hostname"},
				{Name: "-intent", Type: "string", Required: true, Description: "Customer request / provisioning goal"},
				{Name: "-bmc-url", Type: "string", Description: "BMC URL override when device is not yet in directory"},
				{Name: "-allow-disruptive", Type: "bool", Description: "Permit host resets, boot overrides, and BIOS/storage mutations"},
				{Name: "-allow-destructive", Type: "bool", Description: "Permit disk wipes, volume deletes, and OS overwrites"},
			},
			Examples: []string{
				`shoal job start -device shoal-node-1 -intent "Provision Ubuntu 24.04 on smallest disk" -allow-disruptive -allow-destructive -json`,
			},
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
			Capabilities: []string{"allow_disruptive (for host resets / boot / BIOS / storage writes)", "allow_destructive (for volume deletes)", "allow_credential_mutation (for AccountService mutations other than Password)", "flash_lock guard"},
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
			Name:         "redfish.push-firmware",
			Group:        "redfish",
			CLI:          "shoal redfish push-firmware -job <job_id> -blob <blob_id> [-targets <uri1,uri2>] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/redfish/push-firmware",
			Summary:      "Stream a cached firmware blob directly to the BMC UpdateService (MultipartHttpPushUri / HttpPushUri), engage flash_lock, and return the Task URI.",
			Capabilities: []string{"allow_disruptive", "flash_lock guard"},
			Examples: []string{
				`shoal redfish push-firmware -job agjob_123 -blob sha256:abc123 -json`,
				`shoal redfish push-firmware -job agjob_123 -blob sha256:abc123 -targets /redfish/v1/Managers/1 -json`,
			},
		},
		{
			Name:         "redfish.rotate-password",
			Group:        "redfish",
			CLI:          "shoal redfish rotate-password -job <job_id> [-generate | -from-secret <blob_id>] [-length <N>] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/redfish/rotate-password",
			Summary:      "Rotate the leased BMC account password and persist the new credential. Raw AccountService password changes are rejected; use this primitive.",
			Capabilities: []string{"allow_credential_mutation"},
			Flags: []FlagSpec{
				{Name: "-job", Type: "string", Required: true, Description: "Active job that holds the device lease"},
				{Name: "-generate", Type: "bool", Description: "Generate a new password (default)"},
				{Name: "-from-secret", Type: "string", Description: "Blob id from blob put -secret; JSON object with a password field. Username is unchanged"},
				{Name: "-length", Type: "int", Description: "Generated password length (default 20, range 12-64)"},
			},
			Examples: []string{
				`shoal redfish rotate-password -job agjob_123 -json`,
				`shoal redfish rotate-password -job agjob_123 -from-secret <blob_id> -json`,
				`shoal redfish rotate-password -job agjob_123 -generate -length 24 -json`,
			},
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
			CLI:        "shoal blob pull-oci -job <job_id> -image <oci_image_ref> [-json]",
			HTTPMethod: "POST",
			HTTPPath:   "/v1/agent/blobs/pull-oci",
			Summary:    "Pull an OCI container image tarball into CAS for air-gapped in-band hardware actions via shoal-guestd, surfacing org.shoal.action.* labels.",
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
			CLI:          "shoal guest boot-live -job <job_id> [-boot-delivery virtual_media|ipxe] [-guest-transport sol|http] [-net-mode dhcp|static] [-net-ip <cidr>] [-net-gw <ip>] [-net-dns <ip,...>] [-net-iface <if>] [-net-mac <mac>] [-net-vlan <id>] [-overlay <iso_path>=<blob_id|@text>...] [-serial-target <host:port>] [-timeout 5m] [-json]",
			HTTPMethod:   "POST",
			HTTPPath:     "/v1/agent/jobs/{id}/guest/boot-live",
			Summary:      "Boot shoal-live via Virtual Media or BYO-iPXE and block until shoal-guestd is ready over SOL or in-band HTTPS.",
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
	}
	for i := range specs {
		specs[i].ExitCodes = stdExitCodes
	}
	return specs
}

// Describe looks up a primitive spec by name (accepting either dot or space/dash separator).
func Describe(name string) (PrimitiveSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(name))
	norm = strings.ReplaceAll(norm, " ", ".")
	for _, sp := range Catalog() {
		if strings.ToLower(sp.Name) == norm {
			return sp, true
		}
	}
	return PrimitiveSpec{}, false
}
