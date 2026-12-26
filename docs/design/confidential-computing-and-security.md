# Design: Confidential Computing, Secure Boot, TPM 2.0 Attestation & NIST SP 800-88 Sanitization

**Status:** Planned (Phase 5 — After Phase 4)  
**Related:** [vendor-behavior-as-data.md](./vendor-behavior-as-data.md), [access-control-rbac-audit.md](./access-control-rbac-audit.md), [inband-http-transport.md](./inband-http-transport.md), [os-provisioning-recipes.md](./os-provisioning-recipes.md), [../live-image.md](../live-image.md)  
**Scope:** End-to-end platform security and confidential computing in Shoal using zero new `go.mod` dependencies:
1. Native Secure Boot for both `shoal-live` (with `dm-verity`) and installed server OSes.
2. Pure-Go TPM 2.0 attestation and TCG event-log replay.
3. NIST SP 800-88 (Rev. 1 & Rev. 2) Clear/Purge sanitization with durable Certificates of Sanitization.
4. AMD SEV-SNP, Intel TDX, PCIe TDISP, NVIDIA CC, and offline HW Trust Bundles.

---

## 1. Unified Architecture: Evidence → Verification → Receipt → Policy Gate

Every security capability in this design shares one consistent pattern backed by Shoal's Primitives Kernel, RBAC (`security-officer` / `admin`), and dedicated audit log:

```text
  Collect Evidence (OOB Redfish / shoal-guestd)
         │  (large quotes & event logs flow over HTTPS in dual/https mode)
         ▼
  Verify Against Offline HW Trust Bundle + Policy (pure Go)
         │
         ▼
  Emit Receipt / Certificate (JSON + optional Markdown export)
         │  (optional Ed25519 signature; explicit warning if unsigned)
         ▼
  Persist + Audit + Gate Subsequent Steps (e.g., secret release / OS stream)
```

### 1.1 Optional Ed25519 Receipt Signing (With Explicit Unsigned Warning)
Cryptographic signing of **Attestation Receipts** and **NIST SP 800-88 Sanitization Certificates** is optional and implemented in pure Go stdlib (`crypto/ed25519`):
- Configured via `SHOAL_RECEIPT_SIGNING_KEY_FILE` (PEM/raw Ed25519 private key) with public key published at `GET /v1/security/signing-key`.
- When **enabled**, every receipt/certificate includes a detached `signature: { alg: "Ed25519", key_id, sig_base64, payload_sha256 }` envelope verifiable completely offline.
- When **disabled** (`SHOAL_RECEIPT_SIGNING_KEY_FILE` unset):
  1. Shoal emits a clear **startup warning log** (`"receipt signing disabled; set SHOAL_RECEIPT_SIGNING_KEY_FILE to cryptographically sign attestation receipts and sanitization certificates"`).
  2. Every emitted Attestation Receipt, Sanitization Certificate, and corresponding `audit`/`eventlog` entry **MUST** carry an explicit warning:
     ```json
     "warnings": [
       "receipt_signing_disabled: configure SHOAL_RECEIPT_SIGNING_KEY_FILE to cryptographically sign this receipt"
     ]
     ```

---

## 2. Native Secure Boot (Live Image & Server Installation)

### 2.1 Secure Boot–Capable `shoal-live` (`live-image/`)
- **Stock Microsoft-signed UEFI chain (default):** Replace unsigned `grub-mkstandalone` in `live-image/Dockerfile` and `live-image/build.sh` with Debian's Microsoft-signed `shimx64.efi` (`shim-signed`), `mmx64.efi`, signed `grubx64.efi` (`grub-efi-amd64-signed`), and signed `vmlinuz` (`linux-image-amd64`). Boots out of the box on stock Dell, HPE, Supermicro, and OVMF Secure Boot servers with Microsoft 3rd-Party UEFI CA enabled.
- **ARM64 parity:** Mirror with `shim-signed` (`shimaa64.efi`), `grub-efi-arm64-signed`, and `linux-image-arm64`.
- **`dm-verity` rootfs integrity:** Generate a `veritysetup` Merkle tree over `filesystem.squashfs`, embed the expected root hash inside the initramfs (or signed UKI command line), and mount the squashfs exclusively through `dm-verity` in `/init` so even unencrypted HTTP Virtual Media cannot tamper with the live environment.
- **Optional customer-PK Unified Kernel Image (UKI):** When `SHOAL_LIVE_SIGN_KEY` and `SHOAL_LIVE_SIGN_CERT` are provided at build time, emit a single signed `shoal-live.efi` (`ukify` / `sbsign`) for strict environments that disable Microsoft CAs completely.

### 2.2 Server Installation & Redfish Secure Boot Primitives
- **`redfish.secure-boot`:** Composable primitive supporting `status`, `enable`, `disable`, `reset-keys`, `enroll-key`, and `delete-key` across `{system}/SecureBoot` and `SecureBootDatabases/{PK,KEK,db,dbx}` (paths and OEM quirks resolved from the active [Vendor Profile](./vendor-behavior-as-data.md)).
- **`verify.inband` check kind `secure_boot_state`:** Inspects `/sys/firmware/efi/efivars/SecureBoot-*` and `SetupMode-*` inside `shoal-live` or the target OS.
- **Layer 0 OS seed updates:** Update `deploy-ubuntu-cloud`, `deploy-flatcar`, `deploy-esx`, and `deploy-windows-cloudbase` with a `secure_boot` boolean parameter (ensuring signed kernels/shims are preserved/installed and asserting Secure Boot state via `verify.redfish` / `verify.inband`).

---

## 3. Pure-Go TPM 2.0 Attestation

### 3.1 In-Guest Collection (`internal/agent/tpm/`, `//go:build linux`)
Zero new `go.mod` dependencies: implements minimal binary TPM 2.0 command/response framing directly against `/dev/tpmrm0` (works in both `slim` and `containers` live-image flavors):
- `TPM2_ReadPublic` — Read Endorsement Key (EK) and Attestation Key (AK) public areas.
- `TPM2_NV_Read` — Read EK certificate & intermediate CA NV indices (`0x01C00002` RSA, `0x01C0000A` ECC).
- `TPM2_CreatePrimary` / `TPM2_Create` — Derive/create restricted signing AK.
- `TPM2_Quote` — Sign selected SHA-256 / SHA-384 PCR banks with a **fresh server-issued 32-byte nonce**.
- Read `/sys/kernel/security/tpm0/binary_bios_measurements` (TCG PC Client binary event log).
- Exposed via `shoal-guestd` RPC method `tpm_attest` (automatically uses HTTPS in `dual`/`https` mode when event logs exceed SOL thresholds).

### 3.2 Pure-Go Verifier (`internal/primitives/attest/`)
1. Validates EK certificate chain against `tpm_cas/` inside the active **HW Trust Bundle** (Section 5.1).
2. Validates `TPMS_ATTEST` magic (`0xff544347`), freshness nonce match, AK quote signature, and PCR selection digest.
3. Replays the TCG binary event log to verify continuity across PCR 0–7 (firmware, Secure Boot policy/keys in PCR 7, bootloader/UKI in PCR 4, kernel cmdline in PCR 9).
4. Evaluates declarative **Attestation Policies** (`$SHOAL_DATA_DIR/attest-policies/<id>.json`): `expected_pcrs`, `require_secure_boot`, `min_firmware_version`, `allowed_ek_vendors`.
5. **Optional external verifier adapter:** `SHOAL_ATTEST_VERIFIER_URL` or `SHOAL_ATTEST_VERIFIER_CMD` allows delegating or cross-checking evidence against Keylime, Confidential Containers Trustee (KBS/AS), or Intel Trust Authority.

### 3.3 Gating & Receipts
- `attest.tpm` persists an `AttestationReceipt` on the job and device, logs to `audit`, and supports `require_attestation: true` gates in Operator Scripts **before** releasing install secrets (`blob.put -secret`) or streaming tenant OS images.

---

## 4. Sanitization to NIST SP 800-88 (Rev. 1 & Rev. 2)

Gated by **both** `allow_destructive` and RBAC capability `allow_sanitize` (`security-officer` / `admin`).

### 4.1 Composable Primitives (`guest.sanitize`, `redfish.sanitize`)
- **Level `clear`:** Full-device zero/pattern overwrite (`blkdiscard` + streaming zero writer / NVMe Write Zeroes) plus GPT/MBR and filesystem signature zap.
- **Level `purge`:** Hardware cryptographic or block erase selected automatically per media class (with explicit override flag):
  - **NVMe:** `nvme sanitize --sanact=crypto-erase` (fallback `block-erase` or `nvme format --ses=2|1`), polling `nvme sanitize-log` until 100% completion.
  - **SATA / SAS:** `hdparm --security-erase-enhanced` / `sg_sanitize --crypto|--block`. Detects frozen drives and returns an actionable error/thaw hint.
  - **Opal SED:** Cryptographic erase or PSID revert using a PSID supplied strictly via in-RAM `-secret` blob.
  - **OOB Redfish (`redfish.sanitize`):** Invokes `Drive.SecureErase` / storage controller purge actions resolved via the active Vendor Profile.
- **Platform state purge (`-include-platform`):** `TPM2_Clear` (or Redfish `ClearTPM`), UEFI NVRAM / custom Secure Boot variable reset, and `verify.bmc-hygiene`.
- **Mandatory Verification Phase (NIST SP 800-88 §4.7):**
  1. Verify hardware completion status (`SSTAT` / Redfish task completion).
  2. Perform representative random-sector readback sampling (configurable sample count & size) confirming prior data is zeroed/unreadable.

### 4.2 Durable Certificate of Sanitization
Stored atomically under `$SHOAL_DATA_DIR/sanitization/<cert_id>.json` (exportable as JSON or printable Markdown), containing NIST SP 800-88 Appendix G fields:
- Device manufacturer, model, serial, asset ID, and labels
- Per-media inventory (path, model, serial, WWN/EUI-64, capacity, bus type)
- Level (`Clear` | `Purge`), exact method/tool, start/end UTC timestamps
- Verification method, hardware completion log summary, and random-sample results
- Platform purge items (`tpm_cleared`, `uefi_reset`, `bmc_hygiene_verified`)
- Executing principal (`auth.Principal` from Phase 3 RBAC) and `job_id`
- Optional Ed25519 signature (or explicit `receipt_signing_disabled` warning per Section 1.1)

Layer 0 Operator Script `deprovision-sanitize-nist800-88` composes `guest.boot-live` → `guest.sanitize` → `redfish.sanitize` (fallback/supplementary) → platform purge → `verify.bmc-hygiene` → certificate emission.

---

## 5. Confidential Computing & Offline HW Trust Bundle

### 5.1 Offline HW Trust Bundle (`trust_bundle.v1.json` + `.tar.gz`)
Extends Shoal's existing Layer 0/1/2 immutable `.tar.gz` bundle overlay (`internal/primitives/bundle`) for **100% air-gapped offline verification**:

```text
trust-bundle-<id>@<ver>.tar.gz
├── manifest.json          # $schema: shoal://schemas/trust_bundle.v1.json
├── tpm_cas/               # TPM vendor EK root & intermediate PEMs
├── amd_sev/               # Milan/Genoa/Turin ARK/ASK PEMs, VCEK cache, min TCB JSON
├── intel_tdx/             # Intel SGX/TDX Root CA, PCK CRLs, TCB Info, QE Identity JSON
├── nvidia_cc/             # GPU/NVSwitch SPDM root certs, OCSP/RIM bundles, golden vBIOS/driver
├── tdisp/                 # PCIe IDE / CMA-SPDM device CA certs & golden descriptors
└── secure_boot/           # Customer PK/KEK/db/dbx certs & golden PCR policies
```

### 5.2 Composable CC Primitives
| Primitive | Plane | Responsibility |
|---|---|---|
| `cc.configure` | OOB Redfish (Vendor Profile) | Apply and verify BIOS/BMC attributes for `amd-sev-snp`, `intel-tdx`, `pcie-tdisp`, or `nvidia-cc`; reboot cleanly and confirm active values |
| `cc.probe` | In-band (`shoal-live`) | Structured readiness telemetry:<br>• **AMD SEV-SNP:** `/sys/module/kvm_amd/parameters/sev_snp`, `/dev/sev` platform status, API version, current TCB, ASID capacity, RMP status<br>• **Intel TDX:** `/sys/module/kvm_intel/parameters/tdx`, TDX Module version/attributes, TME-MK key IDs, SEAMRR status<br>• **PCIe TDISP & IDE:** sysfs / PCIe extended config scan for **DOE** (Data Object Exchange), **IDE** (Link/Selective Integrity & Data Encryption), **CMA-SPDM**, ACS, and IOMMU isolation groups<br>• **NVIDIA CC:** GPU/NVSwitch CC mode (`nvidia-smi conf-compute -gcs`), PPCIE mode, driver/vBIOS versions, GPU PCIe IDE/TDISP link state |
| `cc.attest` | In-band + Verifier | Collect & verify evidence against the offline HW Trust Bundle:<br>• **AMD SEV-SNP:** ARK → ASK → VCEK chain + `SNP_GET_REPORT` signature & TCB floor (pure Go)<br>• **Intel TDX:** DCAP/TDX quote, PCK chain, QE Identity & TCB status (pure Go)<br>• **PCIe TDISP:** SPDM device certs & measurements over PCIe DOE mailbox + active IDE link check<br>• **NVIDIA CC:** GPU + NVSwitch SPDM/RIM verification (via cached air-gapped `nvtrust` OCI container or pure-Go SPDM verifier) |
| `verify.confidential-compute` | Kernel assertion | Emits a unified composite **Confidential Compute Attestation Receipt** combining Secure Boot + TPM 2.0 + CPU TEE (SEV-SNP/TDX) + PCIe TDISP + NVIDIA CC (with optional Ed25519 signature or explicit unsigned warning) |

### 5.3 Live-Image Additions (Keeping `shoal-live` Lean)
- **Add to `live-image/Dockerfile` / `build.sh`:** `cryptsetup-bin` (`veritysetup`), `hdparm`, `sg3-utils`, `mokutil`, `sbsigntool`, and kernel modules (`tpm_tis`, `tpm_crb`, `dm_verity`, `ccp`, `sev-guest`, `tdx-guest`).
- **Keep external as cached OCI containers (`blob.pull-oci`):** Heavy vendor GPU/SPDM tooling (`nvtrust`, `nvidia-smi`, vendor firmware tools) remain air-gapped container tarballs rather than bloating the base ISO.

---

## 6. Configuration (`SHOAL_*`)

| Variable | Default | Description |
|---|---|---|
| `SHOAL_RECEIPT_SIGNING_KEY_FILE` | *(empty — warns)* | Optional Ed25519 private key file for signing Attestation Receipts & Sanitization Certificates |
| `SHOAL_TRUST_BUNDLES_DIR` | `$SHOAL_DATA_DIR/trust-bundles` | Directory for immutable offline HW Trust Bundle `.tar.gz` archives |
| `SHOAL_ATTEST_POLICIES_DIR` | `$SHOAL_DATA_DIR/attest-policies` | Directory for declarative TPM/CC attestation policy JSON files |
| `SHOAL_SANITIZATION_DIR` | `$SHOAL_DATA_DIR/sanitization` | Directory for durable NIST SP 800-88 Certificates of Sanitization |
| `SHOAL_ATTEST_VERIFIER_URL` | *(empty)* | Optional external attestation verifier endpoint (Keylime / Trustee / Intel Trust Authority) |
| `SHOAL_ATTEST_VERIFIER_CMD` | *(empty)* | Optional external verifier exec helper |

---

## 7. Full-Surface Parity (Full CRUD)

### REST API (`/v1/*`)
- **Signing key:** `GET /v1/security/signing-key`
- **Secure Boot:** `POST /v1/agent/jobs/{id}/redfish/secure-boot`
- **Attestation & Policies:** `POST /v1/agent/jobs/{id}/attest/tpm`, `GET/POST /v1/attest/policies`, `GET/PUT/DELETE /v1/attest/policies/{id}`, `GET /v1/attest/receipts`, `GET /v1/attest/receipts/{id}`
- **Sanitization & Certificates:** `POST /v1/agent/jobs/{id}/guest/sanitize`, `POST /v1/agent/jobs/{id}/redfish/sanitize`, `GET /v1/sanitization/certificates`, `GET /v1/sanitization/certificates/{id}` (`?format=json|markdown`)
- **HW Trust Bundles:** `GET/POST /v1/agent/trust-bundles`, `GET/PUT/DELETE /v1/agent/trust-bundles/{id}`, `POST /v1/agent/trust-bundles/verify`, `GET /v1/agent/trust-bundles/{id}/export`
- **Confidential Computing:** `POST /v1/agent/jobs/{id}/cc/configure`, `POST /v1/agent/jobs/{id}/cc/probe`, `POST /v1/agent/jobs/{id}/cc/attest`

### CLI, MCP & `shoal guide`
- CLI groups: `shoal attest tpm | policy ... | receipt ...`, `shoal sanitize run | cert list | cert get`, `shoal trust-bundle list | get | import | export | verify | delete`, `shoal redfish secure-boot`, `shoal cc configure | probe | attest`.
- MCP: curated tools (`secure_boot`, `attest_verify`, `sanitize`, `cc_manage`) + resources (`shoal://trust-bundles/{id}`, `shoal://sanitization/{id}`, `shoal://attest/receipts/{id}`).
- Update `primitives.Catalog()`, `shoal guide`, `docs/api.md`, `docs/primitives-kernel.md`, `docs/live-image.md`, and `README.md`.

---

## 8. Implementation Milestones & Verification

1. **Receipt signing & warning helper** (`crypto/ed25519`, startup warning + mandatory unsigned `warnings[]` field).
2. **Secure Boot `shoal-live` + `dm-verity` + `redfish.secure-boot` + OS seed updates** (test in OVMF Secure Boot KVM lab).
3. **Pure-Go TPM 2.0 client & verifier + Attestation Policies** (test against `swtpm` in Tier 2 KVM E2E).
4. **NIST SP 800-88 `clear`/`purge` + Certificate of Sanitization** + `deprovision-sanitize-nist800-88` seed.
5. **HW Trust Bundle overlay + AMD SEV-SNP, Intel TDX, PCIe TDISP, and NVIDIA CC** probe/configure/attest with fixture-based cryptographic test vectors.
6. Verify full surface parity with `go run ./scripts/repoaudit`, cross-platform build (`GOOS=windows` compiles cleanly with `//go:build linux` stubs for `/dev/tpmrm0`, `/dev/sev`, `/dev/tdx_guest`), and full test suite.
