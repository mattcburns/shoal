# Shoal Quickstart

This guide walks through developing, testing, and running Shoal on **Windows (PowerShell)** or **Linux / macOS (bash)** with zero external infrastructure.

## Prerequisites

- **Go 1.24+** (`go version`)
- No Postgres, NetBox, nginx, Docker, or Linux host tools are required to develop, test, or run `shoal` and `shoal-agent`.
- *(Optional)* Docker or GitHub Actions to build the bootable `shoal-live-amd64.iso`.
- *(Optional)* Ollama or an OpenAI-compatible API key for AI reconciliation, OCR, and profile generation.

---

## 1. Verify Your Local Environment

```bash
go vet ./...
go test ./...
```

Every test runs purely in-process using local temp directories and in-memory fakes (no network or root permissions required).

---

## 2. Start Shoal (API + Built-in Web UI + ISO Server)

Create a directory for bootable ISOs and start `shoal serve`:

**PowerShell (Windows):**
```powershell
mkdir isos
$env:SHOAL_DATA_DIR = "$PWD\.shoal-dev"
go run ./cmd/shoal serve -addr :8088 -iso-dir .\isos
```

**bash (Linux / macOS):**
```bash
mkdir -p isos
export SHOAL_DATA_DIR="$PWD/.shoal-dev"
go run ./cmd/shoal serve -addr :8088 -iso-dir ./isos
```

Endpoints now live:
- **Web UI:** `http://localhost:8088/ui/`
- **Health / Readiness:** `http://localhost:8088/healthz`, `http://localhost:8088/readyz`
- **JSON API:** `http://localhost:8088/v1/devices`, `http://localhost:8088/v1/jobs`, etc.
- **Built-in HTTP ISO Server:** `http://localhost:8088/iso/` (returns JSON listing; individual files at `/iso/<filename>.iso` support `HEAD` and `Range` `206 Partial Content` for Redfish Virtual Media)

> **Optional auth:** Set `SHOAL_API_TOKEN=your-secret` to require `Authorization: Bearer your-secret` on `/v1/*` and login on `/ui/*`. `/iso/*` stays unauthenticated so BMCs can mount Virtual Media directly.

---

## 3. Discover a Bare-Metal Node

### Option A: Probe a live BMC over Redfish
```bash
go run ./cmd/shoal discover probe \
  -bmc-url https://192.168.1.100 \
  -bmc-user root \
  -bmc-pass "your-bmc-password"
```
This queries the BMC's Redfish `ComputerSystem`, stashes credentials in the local secrets store (never written to device records or logs), and saves the device in your local directory store (`$SHOAL_DATA_DIR/devices/devices.json`).

> For self-signed BMC certificates in a lab, set `SHOAL_REDFISH_TLS_MODE=insecure` (or `custom_ca` with `SHOAL_REDFISH_CA_FILE`).

### Option B: Ingest a Redfish JSON dump or CSV file
```bash
go run ./cmd/shoal discover ingest \
  -kind redfish_json \
  -file ./testdata/redfish/sushy_system_clean.json \
  -bmc-ip 192.168.1.100
```

You can also add and manage devices directly in the Web UI at `http://localhost:8088/ui/devices`.

---

## 4. Monitor a Node (Observe)

Poll SEL events, thermal/power sensors, firmware inventory, and power state on demand:

```bash
go run ./cmd/shoal observe poll \
  -device-id <device-id> \
  -bmc-url https://192.168.1.100 \
  -bmc-user root \
  -bmc-pass "your-bmc-password"
```

Check aggregated status (and recent events):

```bash
go run ./cmd/shoal observe status -device-id <device-id> -events 10
```

Control host power directly:

```bash
go run ./cmd/shoal observe power \
  -device-id <device-id> \
  -bmc-url https://192.168.1.100 \
  -bmc-user root \
  -bmc-pass "your-bmc-password" \
  -reset-type ForceRestart
```

When `shoal serve` is running, the background poller automatically polls devices with jobs and populates the **Status**, **Events**, **Sensors**, and **Firmware** tabs in `/ui/`.

---

## 5. Test `shoal-agent` Locally (No VM or BMC Needed)

You can exercise the in-guest step runner right on Windows or Linux:

```bash
# Built-in simulate mode — prints live SHOAL|1|... markers to stdout
go run ./cmd/shoal-agent -mode simulate -sol-out -
```

Example output:
```text
SHOAL|1|1|2026-11-24T20:00:00Z|BOOT|0|OK|shoal-agent started
SHOAL|1|2|2026-11-24T20:00:00Z|IMAGE_WRITE|10|OK|simulate start
SHOAL|1|3|2026-11-24T20:00:00Z|IMAGE_WRITE|50|OK|simulate progress
SHOAL|1|4|2026-11-24T20:00:00Z|IMAGE_WRITE|100|OK|simulate complete
SHOAL|1|5|2026-11-24T20:00:00Z|DONE|100|OK|provisioning complete
```

You can also run a custom `plan.json` against a scratch file:
```bash
go run ./cmd/shoal-agent -plan ./plan.json -work-dir ./tmp-work -sol-out -
```

---

## 6. Get the Bootable Live ISO & Provision a Node

### Get `shoal-live-amd64.iso`
1. **GitHub Actions (recommended, works from Windows with zero Docker setup):**
   - Go to **Actions → Live Image & Bootkit → Run workflow**.
   - Download `shoal-live-amd64.iso` (and `SHA256SUMS`) from the workflow artifacts and place it in your `isos/` folder.
2. **Local Docker (if Docker is installed):**
   ```bash
   docker buildx build --file live-image/Dockerfile --target artifacts --output type=local,dest=./isos .
   ```

### Start a Provisioning Job
Make sure your `shoal serve` host IP is reachable from the BMC (e.g. `192.168.1.10`), then run:

```bash
export SHOAL_ISO_DIR=./isos
export SHOAL_ISO_BASE_URL=http://192.168.1.10:8088/iso

go run ./cmd/shoal deploy run \
  -device-id <device-id> \
  -bmc-url https://192.168.1.100 \
  -bmc-user root \
  -bmc-pass "your-bmc-password" \
  -iso-url http://192.168.1.10:8088/iso/shoal-live-amd64.iso \
  -plan ./plan.json \
  -stall-timeout 15m
```

When `-plan` (or `agent_plan` in `POST /v1/jobs`) is provided, Shoal automatically:
1. Pulls any non-`preloaded` OCI container images referenced in `plan.json` via its pure-Go OCI v2 client (cached under `~/.shoal/oci-cache/`, no Docker required on your workstation).
2. Streams `plan.json` and only that job's container `.tar` archives into a per-job ISO9660 seed image (`isos/seeds/<job-id>-plan.iso`).
3. Mounts both `shoal-live-amd64.iso` and the seed ISO via Redfish Virtual Media (`second_media`), where the air-gapped host auto-loads the containers via `podman load` and runs `shoal-agent`.

Shoal will:
1. Attach SOL over `redfish_sol` (WebSocket → SSH → IPMI 2.0 fallback).
2. Insert the Virtual Media ISO via Redfish and set one-time CD boot override (using Dell OEM `VCD-DVD` on iDRAC).
3. Power on / restart the host and stream `SHOAL|1|...` markers until `DONE`.
4. Eject Virtual Media, clear boot override, and transition the device to `provisioned`.

### Deprovision (Wipe Disk & Return to `ready`)
```bash
go run ./cmd/shoal deploy deprovision \
  -device-id <device-id> \
  -bmc-url https://192.168.1.100 \
  -prep-iso-url http://192.168.1.10:8088/iso/shoal-prep.iso \
  -wipe-level discard \
  -approve-destruct
```

---

## 7. Optional: Enable AI Features

All AI features use pure-Go `net/http` clients (no external SDKs):

**Local Ollama:**
```bash
export SHOAL_AI_PROVIDER=ollama
export SHOAL_OLLAMA_URL=http://localhost:11434
export SHOAL_AI_MODEL=llama3.2:3b
export SHOAL_AI_VISION_MODEL=llama3.2-vision:11b
```

**Cloud OpenAI-compatible:**
```bash
export SHOAL_AI_PROVIDER=cloud
export SHOAL_CLOUD_AI_BASE_URL=https://api.openai.com/v1
export SHOAL_CLOUD_AI_API_KEY=sk-...
export SHOAL_AI_MODEL=gpt-4o-mini
export SHOAL_AI_VISION_MODEL=gpt-4o
```

Once configured, you can run:
- `shoal discover ingest -kind photo -file rack-label.jpg` (vision asset ingest)
- `shoal observe ocr -device-id <id> -bmc-url https://...` (Redfish screenshot capture + failure-screen OCR)
- `shoal profile generate -os-family ubuntu -hostname node-1 -save` (AI profile generation)
