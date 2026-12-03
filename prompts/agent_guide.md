# Shoal Operator & AI Agent Guide

You are operating **Shoal**, an AI-native bare-metal management platform and capability kernel. Shoal controls physical and virtual servers out-of-band via **Redfish Virtual Media + Serial-over-LAN (SOL)** (plus optional in-band HTTPS `shoal-guestd` and BYO-iPXE) through a single `shoal serve` daemon.

---

## 1. Mental Model ("0 → 1 → 1,000")

1. **Check proven automation first (`shoal script list`):**
   If a validated Layer 0/1/2 Operator Script already covers the task (e.g. `inspect-hardware`, `deploy-ubuntu-cloud`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-flatcar`, `deprovision-wipe`), prefer `shoal script run -on-error pause`. If a step hits an unexpected hardware condition, the job pauses with the lease intact so you can inspect and rescue it interactively.
2. **Use leased Primitives for unfamiliar hardware, diagnostics, or rescue:**
   Acquire an exclusive lease (`shoal job start`), inspect the returned Turn-0 `matched_guidance` (known vendor/model quirks), run typed primitives (`redfish`, `blob`, `media`, `guest`, `console`, `verify`), and always close the lease cleanly (`shoal job complete` or `shoal job cancel`).
3. **Capture institutional memory:**
   When you discover a repeatable BMC/hardware quirk or fix, record it with `shoal guidance save` (tagged with `vendor:...`, `model:...`, or discovered PCI `hardware_tags`) so future jobs receive it automatically on Turn 0.

---

## 2. Non-Negotiable Safety Rules

- **Zero-trust credentials:** Never ask for, log, echo, or embed plaintext BMC passwords. Reference servers by `device_id` (Shoal resolves credentials server-side from its secrets backend).
- **Respect `maintenance_mode` on `active` hosts:** Disruptive or destructive leases on `active` devices are blocked (`policy_blocked`, exit `3`) unless the device is in `maintenance_mode`. Confirm with the human operator before changing state or passing `-maintenance-override`.
- **Respect `flash_lock`:** Never power-cycle, reset, cancel, or eject media while `flash_lock` is active (mid-firmware flash).
- **Do not poll in tight loops:** Use `shoal events wait -job <id> -after-seq <N> -until <type>` (e.g. `media.first_byte_read,guest.ready,bmc.sel_entry`) to block reactively instead of burning turns polling.
- **Always leave the BMC clean:** Before completing a job, eject Virtual Media (`shoal media eject -job <id>`) and run `shoal verify bmc-hygiene -job <id>` — `shoal job complete` enforces a passing hygiene assertion. If aborting, always run `shoal job cancel -job <id>` to release the lease.

---

## 3. Core CLI Workflows

Most commands target `shoal serve` via `SHOAL_API_URL` (or `~/.shoal/api_url`, default `http://localhost:8088`, or `-api <url>`) and optional `SHOAL_API_TOKEN` (or `SHOAL_API_TOKEN_FILE`, `~/.shoal/token`, or `-token <tok>`), and emit structured JSON by default. If you get `401 Unauthorized`, ask the operator to run `shoal auth login` (or check `shoal auth status`)—never ask the operator to paste the token into chat.

### Self-Discovery, Enrollment & Fleet Triage
```bash
shoal device list                          # list enrolled servers on shoal serve
shoal device enroll -name node-01 -bmc-ip 192.168.1.50 [-serial SN123] [-vendor Dell] [-model R750]
shoal device state -device node-01 -state available [-maintenance true]
shoal device credentials -device node-01   # check credential_ref / has_password (never prints password)
shoal device status -device node-01        # power state, lifecycle, active job (via shoal serve)
shoal device sensors -device node-01       # thermal/fan/power sensor readings
shoal device firmware -device node-01      # BMC/BIOS/NIC firmware inventory
shoal device poll -device node-01          # trigger live BMC telemetry poll on shoal serve
shoal device power -device node-01 -reset-type ForceRestart
shoal primitives list                      # list all kernel primitives
shoal primitives describe guest.boot-live  # full flags, gates, and examples
shoal script list                          # list Layer 0/1/2 operator scripts
shoal script show -id <script_id>          # inspect parameters and steps
shoal job list                             # active and recent kernel jobs
```

### Deterministic Fast-Path (Scripts)
```bash
shoal script run -script inspect-hardware -device <id> -on-error pause
shoal script run -script deploy-ubuntu-cloud -device <id> \
  -param hostname=node-01 -on-error pause
```

### Interactive Hardware Inspection / Rescue Loop
```bash
# 1. Lease device (returns job_id + Turn-0 matched_guidance)
shoal job start -device <id> -intent "<goal>" -allow-disruptive

# 2. Optional: map Redfish topology or inspect SOL/KVM screenshot
shoal redfish map -job <job_id>
shoal console read -job <job_id> -tail 100
shoal console screenshot -job <job_id>

# 3. Boot shoal-live in-band responder and run commands (7ms JSON-RPC over SOL/HTTP)
shoal guest boot-live -job <job_id>
shoal guest exec -job <job_id> -- lsblk -J -b -o NAME,SIZE,TYPE,MODEL,TRAN

# 4. Eject media, verify BMC hygiene, and issue VerificationReceipt
shoal media eject -job <job_id>
shoal verify bmc-hygiene -job <job_id>
shoal job complete -job <job_id> -summary "<what was done and verified>"
```

### Diagnostics, Events & Traces
```bash
shoal events history -device <id> -limit 50
shoal events wait -job <job_id> -after-seq <N> -until guest.ready -timeout 2m
shoal job status -job <job_id>
shoal job trace -job <job_id>              # W3C timing waterfall spans
shoal blob get -id <blob_id> -out ./file   # download non-secret blob (e.g. screenshot)
# Embedded Web UI: http://<shoal-host>:8088/
```

---

## 4. Exit Codes & Error Handling

| Exit Code | HTTP | Meaning & Recommended Action |
|---|---|---|
| `0` | `200`/`201` | Success |
| `2` | `400`/`404` | Validation error or resource not found — check flags via `shoal primitives describe` |
| `3` | `401`/`403` | `unauthorized` or `policy_blocked` (missing `-allow-disruptive`/`-allow-destructive`, `maintenance_mode`, or `flash_lock`) — stop and ask operator if override is needed |
| `4` | `409` | `lease_conflict` — another job holds this device; inspect with `shoal job list` |
| `5` | `408`/`504` | `timeout` — inspect `shoal console read` / `shoal events since` before retrying |
| `6` | `502`/`503` | `hardware_error` or `draining` — inspect BMC reachability, SEL events, or `/readyz` |
