# Shoal Quickstart

This guide walks through developing, testing, and running **Shoal** — the AI-native bare-metal management platform — on **Windows (PowerShell)** or **Linux / macOS (bash)** with zero external infrastructure.

Shoal supports two complementary ways to manage physical servers:
1. **Deterministic Operator Scripts (`shoal script run`):** Zero-LLM execution of built-in or custom playbooks (`deploy-ubuntu-cloud`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-flatcar`, `inspect-hardware`, `deprovision-wipe`) with optional `-on-error pause` handoff to an AI agent.
2. **Interactive Agentic Primitives (`shoal job` / `redfish` / `guest` / `verify` / `guidance`):** Self-describing primitives that let an AI agent (Claude Code, Gemini CLI, Codex) or operator onboard unfamiliar hardware, inspect live disks/RAID over SOL in milliseconds, and save discovered quirks into the Guidance Store.

## Prerequisites

- **Go 1.24+** (`go version`)
- No Postgres, NetBox, nginx, Docker, or Linux host tools are required to develop, test, or run `shoal` and `shoal-agent`.
- *(Optional)* Docker Buildx or GitHub Actions to build the bootable `shoal-live-image-amd64.tar.gz` bundle.
- *(Optional)* Ollama or an OpenAI-compatible API key for AI asset reconciliation and KVM failure-screen OCR.

---

## 1. Verify Your Local Environment

```bash
go vet ./...
go test ./...
```

Every test runs purely in-process using local temp directories and in-memory fakes (no network or root permissions required).

---

## 2. Start `shoal serve` (API + VirtualISO Server)

Create a directory for OS images/ISOs and start `shoal serve`:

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
- **Health / Readiness / Metrics:** `http://localhost:8088/healthz`, `http://localhost:8088/readyz`, `http://localhost:8088/metrics`
- **Primitives & JSON API:** `http://localhost:8088/v1/primitives`, `http://localhost:8088/v1/agent/jobs`, `http://localhost:8088/v1/devices`, etc.
- **Built-in HTTP ISO & VirtualISO Server:** `http://localhost:8088/iso/` (returns JSON listing; individual files and composed VirtualISOs support `HEAD` and `Range` `206 Partial Content` for Redfish Virtual Media)

> **Optional auth:** Set `SHOAL_API_TOKEN=your-secret` to require `Authorization: Bearer your-secret` on `/v1/*`. `/iso/*` stays unauthenticated so BMCs can mount Virtual Media directly.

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

When `shoal serve` is running, the background poller automatically polls registered devices and devices with active job leases (elevating poll frequency during active jobs).

---

## 5. Build or Download the Live Image & Provision a Node

### Get `shoal-live-image-amd64.tar.gz`
1. **GitHub Actions (works from Windows/macOS with zero Docker setup):**
   - Go to **Actions → Live Image → Run workflow** (`containers` flavor).
   - Download and extract `shoal-live-image-amd64.tar.gz` into `./live-image`.
2. **Local Docker Buildx:**
   ```bash
   docker buildx build --file live-image/Dockerfile --target artifacts --output type=local,dest=./dist .
   mkdir -p ./live-image && tar -xzf ./dist/shoal-live-image-amd64.tar.gz -C ./live-image
   ```

### Start `shoal serve` with Zero-Copy `VirtualISO` Support
Make sure your `shoal serve` host IP is reachable from the BMC (e.g. `192.168.1.10`; see [BMC Compatibility & Networking](bmc-compatibility.md)), then run:

```bash
export SHOAL_LIVE_IMAGE_DIR=./live-image
export SHOAL_ISO_DIR=./isos
export SHOAL_ISO_BASE_URL=http://192.168.1.10:8088/iso
go run ./cmd/shoal serve -addr :8088 -iso-dir ./isos
```

### Provision a Node: Deterministic Script OR Interactive AI Agent

#### Fast Path: Run a Built-In Operator Script (`shoal script run`)
Shoal ships with embedded Layer 0 seed scripts (`deploy-ubuntu-cloud`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-flatcar`, `inspect-hardware`, `deprovision-wipe`) that execute deterministically inside `shoal serve` with zero LLM calls:

```bash
# List available scripts (or filter by hardware tags with -match-job <job_id>)
shoal script list

# Inspect a script's parameters and steps
shoal script show -id deploy-ubuntu-cloud

# Run end-to-end Ubuntu 24.04 provisioning (use -on-error pause so an AI agent can attach if a step fails)
shoal script run \
  -script deploy-ubuntu-cloud \
  -device node-1 \
  -param hostname=edge-01 \
  -param image_src=ubuntu-24.04-cloudimg-amd64.raw.gz \
  -on-error pause
```

#### Interactive Path: Onboard & Provision with Self-Describing Agentic Primitives
Any CLI-capable AI agent (such as Claude Code, Gemini CLI, or Codex) or operator can drive full bare-metal onboarding and OS provisioning step-by-step over Redfish Virtual Media + SOL (see **[docs/primitives-kernel.md](primitives-kernel.md)**):

```bash
# 1. Inspect available primitives & schemas offline or against shoal serve
shoal primitives list
shoal primitives describe guest.boot-live

# 2. Acquire an exclusive device lease & retrieve Turn-0 matched guidance
shoal job start \
  -device node-1 \
  -bmc-url https://192.168.1.100 \
  -bmc-user root \
  -bmc-pass "your-bmc-password" \
  -intent "Provision Ubuntu 24.04 on boot disk with hostname edge-01" \
  -allow-disruptive \
  -allow-destructive

# 3. Stage OS artifact zero-copy & boot into interactive shoal-guestd over SOL
shoal blob fetch -job <job_id> -source ubuntu-24.04-cloudimg-amd64.raw.gz
shoal guest boot-live -job <job_id> -overlay images/ubuntu.raw.gz=<blob_id>

# 4. Inspect disks live, stream OS image, verify in-band, eject & verify OOB hygiene
shoal guest exec -job <job_id> -- lsblk -J -b -o NAME,SIZE,TYPE,MODEL,TRAN
shoal guest stream-image -job <job_id> -src /cdrom/images/ubuntu.raw.gz -dst /dev/nvme0n1
shoal verify inband -job <job_id> -check gpt_or_mbr:/dev/nvme0n1
shoal media eject -job <job_id>
shoal verify bmc-hygiene -job <job_id>
shoal job complete -job <job_id> -summary "Provisioned edge-01"

# 5. Inspect the job's end-to-end W3C timing trace waterfall
curl -s http://localhost:8088/v1/agent/jobs/<job_id>/trace
```

### Testing Without Physical Hardware (`lab/`)
If you have an Ubuntu 24.04 KVM server, see **[lab/README.md](../lab/README.md)** to converge a 5-node UEFI/Secure Boot/NVMe/SCSI KVM + `sushy-tools` + local OCI/S3/OTel bare-metal testbed via Ansible (`-serial-target 127.0.0.1:4401`), including **Windows PowerShell SSH port-forwarding** and native `shoal.exe` examples.

---

## 6. Optional: Enable AI Asset Reconciliation & Failure-Screen OCR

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
- `shoal observe ocr -device-id <id> -bmc-url https://...` or `shoal console screenshot -job <job_id> -ocr` (Redfish screenshot capture + failure-screen OCR)
