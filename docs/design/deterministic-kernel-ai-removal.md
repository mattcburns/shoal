# Design: Deterministic Kernel & Local AI Layer Removal

**Status:** Implemented (Phase 1)  
**Related:** [vendor-behavior-as-data.md](./vendor-behavior-as-data.md), [mcp-interface.md](./mcp-interface.md), [../primitives-kernel.md](../primitives-kernel.md), [../api.md](../api.md)  
**Scope:** Cleanly removing Shoal's embedded local AI, OCR, reconciliation, and few-shot learning layer so Shoal becomes a 100% deterministic bare-metal capability kernel. Vision analysis, unstructured asset extraction, and reasoning move exclusively to the calling operator or AI agent over CLI, REST, and MCP.

---

## 1. Motivation & Design Principle

Shoal now exposes self-describing primitives across three thin surfaces (REST `/v1/*`, CLI `shoal`, and Streamable HTTP MCP `/mcp`). Maintaining an internal LLM/VLM client (`internal/core/ai`, Ollama / OpenAI-compatible clients, prompt templates, few-shot JSONL stores, and OCR wrappers) adds configuration surface, non-deterministic failure modes, and duplicated reasoning logic that caller agents already perform better.

Removing the local AI layer delivers:
1. **100% deterministic kernel behavior:** Every CLI, REST, and MCP call returns reproducible structured data or explicit typed errors—no hidden model calls, temperature drift, or prompt-parsing failures.
2. **Smaller, simpler binary & config surface:** Drops four packages, five prompt/schema assets, and seven `SHOAL_*` configuration variables with zero impact on core provisioning, observation, or verification flows.
3. **First-class multimodal handoff:** Remote and local agents inspect raw KVM/POST screenshots directly (including native MCP `image` content blocks) instead of relying on lossy server-side OCR summaries.

---

## 2. Clean Cutover: Removal Inventory

Per Shoal's clean-cutover invariant, the local AI layer is deleted outright with no compatibility shims:

### 2.1 Go Packages Deleted
- `internal/core/ai/` (including `decode/`, Ollama client, OpenAI-compatible client, fake client, prompt loader, and tests)
- `internal/core/ocr/` and tests
- `internal/core/fewshot/` and tests
- `internal/core/reconcile/` and tests

### 2.2 Embedded Prompts, Few-Shot Seeds & AI Schemas Deleted
- `prompts/failure_screen_ocr.v1.md`
- `prompts/reconcile_asset.v1.md`
- `prompts/fewshot/failure_screen_ocr.v1.jsonl`
- `prompts/fewshot/reconcile_asset.v1.jsonl`
- `prompts/schemas/failure_screen_ocr.v1.json`
- `prompts/schemas/normalization_result.v1.json`

*(Retained in `prompts/`: `embed.go`, `script.v1.json`, `bundle_manifest.v1.json`, and future declarative schemas such as `vendor_profile.v1.json` and `trust_bundle.v1.json`.)*

### 2.3 Configuration Variables Removed
Remove from `internal/common/config/config.go`, `packaging/systemd/shoal.env.example`, and `README.md`:
- `SHOAL_AI_PROVIDER`
- `SHOAL_AI_MODEL`
- `SHOAL_AI_VISION_MODEL`
- `SHOAL_OLLAMA_URL`
- `SHOAL_CLOUD_AI_BASE_URL`
- `SHOAL_CLOUD_AI_API_KEY`
- `SHOAL_FEWSHOT_DIR`

### 2.4 Verifiers, Flags & Callers Cleaned Up
- **Verifiers (`internal/primitives/verifiers.go`):** Remove `kvmOCRVerifier` (`SchemeOOBKVM`). Screenshot capture remains an atomic primitive; interpretation moves to the caller agent.
- **Console screenshot (`internal/primitives/console_guest.go`):** Remove the `-ocr` flag and `OCR *ocr.Result` field from `ConsoleScreenshotResult`.
- **Observe (`internal/observe/ocr.go`, `internal/cli/observe.go`):** Replace `OCRFailureScreen` / `shoal observe ocr` with deterministic `CaptureScreenshot` / `shoal observe screenshot`.
- **Discover (`internal/discover/service.go`, `internal/discover/confirm.go`, `internal/discover/validate.go`, `internal/cli/discover.go`, `internal/api/server.go`):** Remove `Reconciler` and `FewShot` dependencies, remove `photo` ingest kind, remove the AI fallback branch on deterministic ingest, and cleanly remove `discover confirm` (`POST /v1/discover/confirm` and `shoal discover confirm`) since it only wrote to the removed few-shot store.
- **Poll (`internal/observe/poll/poller.go`):** Remove unused `internal/core/reconcile` import.
- **CLI root (`internal/cli/cli.go`):** Remove AI/OCR/fewshot/reconcile wiring and update `printUsage`.
- **Tests (`internal/primitives/multirun_test.go`, `internal/discover/service_test.go`, etc.):** Delete AI/OCR mocks and test deterministic behavior directly.

---

## 3. Upgraded Deterministic Replacement Surfaces

### 3.1 KVM / POST Screenshot Capture for Agent Vision
Shoal captures raw PNG/JPEG screenshots deterministically over Redfish (migrated from hardcoded Dell/Supermicro branches to declarative Vendor Profiles in [Phase 2](./vendor-behavior-as-data.md)) and hands the image directly to the caller:

- **Blob storage:** Stores captured bytes in `blobstore` so artifacts remain auditable, deduplicated, and retrievable without inflating routine JSON responses.
- **Structured response (`ConsoleScreenshotResult`):**
  ```json
  {
    "blob": { "id": "blob_...", "sha256": "...", "size": 48219, "media_type": "image/png" },
    "media_type": "image/png",
    "vendor": "dell-idrac",
    "kind": "current",
    "source": "dell_export_server_screenshot",
    "latest_seq": 142
  }
  ```
- **Optional inline bytes:** Query parameter `?inline=true` (API) / `-inline` (CLI) includes `image_base64` for immediate consumption without a second fetch.
- **CLI surface:**
  - `shoal observe screenshot -device-id <id> -bmc-url <url> [-kind current|last_crash] [-out <path>] [-inline] [-json]`
  - `shoal console screenshot -job <id> [-kind current|last_crash] [-inline] [-json]` (no `-ocr` flag)
- **MCP multimodal upgrade (`console_screenshot`):**
  - Exposes `console_screenshot` in `internal/api/mcp_tools.go` returning **both** a JSON metadata text block and a native MCP `image` content block:
    ```json
    {
      "content": [
        { "type": "text", "text": "{\"blob_id\":\"blob_...\",\"vendor\":\"dell-idrac\",\"media_type\":\"image/png\",\"latest_seq\":142}" },
        { "type": "image", "data": "<base64>", "mimeType": "image/png" }
      ]
    }
    ```
  - Remote multimodal agents can inspect BIOS errors, kernel panics, or Windows BSODs directly with zero server-side VLM configuration.

### 3.2 Deterministic Asset Discovery
`internal/discover` stays clean and strictly deterministic:
- **`shoal discover probe`** — Probes live Redfish BMC endpoints and normalizes `SystemInfo` directly.
- **`shoal discover ingest`** — Supports deterministic `redfish_json` and `csv` adapters only. The `photo` ingest kind is removed.
- **Structured validation errors:** When required asset fields (`serial`, `bmc_ip`) are missing or fail `gate.Accept`, Shoal returns HTTP `422` with a structured `missing_fields` error, `partial` asset, and redacted raw payload so the calling agent can extract or normalize them and resubmit via `POST /v1/discover/ingest` or `POST /v1/devices`.
- **`discover confirm` removed:** `POST /v1/discover/confirm` and `shoal discover confirm` existed solely to write to the removed few-shot store and are removed outright; confirmed assets are persisted directly via `POST /v1/devices`.

---

## 4. Full-Surface Parity & Verification Checklist

| Surface | Required Update |
|---|---|
| **HTTP API (`internal/api/`)** | Replace OCR options on screenshot endpoints; add `?inline=true`; return structured missing-fields error on `POST /v1/discover/ingest`; remove `photo` kind |
| **CLI (`internal/cli/`)** | Replace `shoal observe ocr` with `shoal observe screenshot`; remove `-ocr` from `console screenshot`; remove AI flags; update `printUsage` |
| **Guide & Catalog (`guide.go`, `spec.go`)** | Remove AI/OCR config vars and `-ocr` flags; update `console.screenshot` and add `observe.screenshot` descriptions; explain agent-side vision workflow |
| **MCP (`internal/api/mcp_tools.go`)** | Add/expose `console_screenshot` returning structured JSON + native MCP `image` content block |
| **Docs & Audits** | Update `README.md` (remove `SHOAL_AI_*` / `SHOAL_OLLAMA_*` / `SHOAL_CLOUD_AI_*` / `SHOAL_FEWSHOT_DIR`), `docs/api.md`, `docs/primitives-kernel.md`, `AGENTS.md` |

### Verification Gates
1. `grep -rn "internal/core/ai\|internal/core/ocr\|internal/core/fewshot\|internal/core/reconcile" cmd/ internal/ scripts/` returns zero matches.
2. `go run ./scripts/repoaudit` passes with zero parity, CRUD, or comment violations.
3. `golangci-lint run ./...`, `go vet ./...`, `go test -shuffle=on -count=1 ./...`, and `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...` all succeed.
