# Security & Code Quality Roadmap

Status: **Phases 0–6 complete (PR #1, branch `Linting-Refactor`)**

This roadmap tracks security, static analysis, fuzzing, supply-chain integrity, and runtime hardening across `shoal` (`github.com/mattcburns/shoal`). Check off items as PRs land, and promote new CI checks into GitHub Repository Ruleset `#30434241` (`Protect default branch (CI Hard Gates)`) on `~DEFAULT_BRANCH` (`master`) once they are green.

---

## Progress Overview

| Phase | Focus | Status | Primary Tools & Artifacts |
| --- | --- | --- | --- |
| **Phase 0** | Baseline Hygiene & CI Hard Gates | Complete (`Linting-Refactor`) | `AGENTS.md`, `scripts/repoaudit`, `.golangci.yml` v2, Go 1.26, `govulncheck`, 6-job `ci.yml`, Ruleset `#30434241` |
| **Phase 1** | Repo, CI & Supply-Chain Hardening | Complete (PR #1) | SHA-pinned Actions, Dependabot, CodeQL, `actionlint`, `zizmor`, `gitleaks`, `shellcheck`, `hadolint`, `SECURITY.md` |
| **Phase 2** | Deeper Go Static Analysis & Test Hardening | Complete (PR #1) | `-shuffle=on`, coverage, `sloglint`, `contextcheck`, `exhaustive`, `gocheckcompilerdirectives`, `wastedassign`, `reassign`, `deadcode` (enforced), `repoaudit` security rules |
| **Phase 3** | Native Go Fuzzing for Untrusted Parsers | Complete (PR #1) | 12 fuzz targets, `go test -fuzz`, CI `Fuzz Smoke` job |
| **Phase 4** | Release Integrity, Container Scanning & Posture | Complete (PR #1) | `trivy`, `actions/attest-build-provenance`, `syft`/`sbom-action` SBOMs, OpenSSF Scorecard |
| **Phase 5** | Runtime & Application Security Hardening | Complete (PR #1) | Encrypted secrets at rest (`encrypted_file`/`vault`/`exec`/`cached`), `redfish.rotate-password`, strict BMC SSH host key pinning, retention pruning |
| **Phase 6** | Post-Quantum Cryptography (PQC) & Crypto-Agility | Complete (PR #1) | `tlsutil` hybrid/`strict_pq` policy, TLS handshake `/metrics`, native TLS 1.3 + mTLS, `SHOAL_BMC_SSH_REQUIRE_PQ_KEX`, `shoal secrets rekey`, `repoaudit` crypto rules |

---

## Phase 0 — Baseline Hygiene & CI Hard Gates

Completed on branch `Linting-Refactor` (ready for PR and merge):

- [x] Ban prose comments and `//nolint` directives in Go code via `AGENTS.md` (allowing only `// SPDX-License-Identifier: AGPL-3.0-or-later` before `package` and standard `//go:*` compiler directives).
- [x] Strip all non-directive comments across 155 `.go` files using `go/scanner` and `go/format` while preserving SPDX headers, `//go:build`, and `//go:embed`.
- [x] Add zero-dependency AST & repo hygiene gate (`scripts/repoaudit/main.go` and `scripts/repoaudit/main_test.go`) enforcing SPDX headers, zero prose/`//nolint`/`// +build` comments, minimal `go.mod` allowlist (`golang.org/x/crypto` and `golang.org/x/sys`), and Windows-safe filenames.
- [x] Configure `.golangci.yml` (v2 schema) with `asciicheck`, `bidichk`, `bodyclose`, `copyloopvar`, `durationcheck`, `errcheck`, `errorlint`, `exptostd`, `fatcontext`, `gocritic`, `gosec`, `govet`, `ineffassign`, `intrange`, `makezero`, `misspell`, `modernize`, `nilerr`, `noctx`, `revive`, `staticcheck`, `thelper`, `unconvert`, `unparam`, `unused`, `usetesting`, plus `gofmt`/`goimports`.
- [x] Resolve all 1,000 `golangci-lint` findings down to **0 issues** with narrow file+rule exclusions only for intentional protocol/domain behavior (no `//nolint`).
- [x] Upgrade `go.mod` to `go 1.26.0`, `golang.org/x/crypto v0.62.0`, and `golang.org/x/sys v0.51.0` to patch 8 reachable `ssh` CVEs (`govulncheck ./...` reports `No vulnerabilities found.`).
- [x] Align Go version to `1.26` in `.github/workflows/ci.yml`, `.github/workflows/release.yml`, `Dockerfile`, `live-image/Dockerfile`, and `AGENTS.md`.
- [x] Fix 3 pre-existing Windows test failures (`internal/agent/guestd_test.go`, `internal/primitives/console_guest_test.go`, `internal/cli/primitives_test.go`) so all 36 tested packages pass on Windows.
- [x] Upgrade `.github/workflows/ci.yml` to 6 hard-gate jobs: `Repo Audit & Hygiene`, `Lint & Static Analysis`, `Vulnerability Scan`, `Test Linux (Race)`, `Test Windows`, and `Cross-Compile (CGO_ENABLED=0)`.
- [x] Activate GitHub Repository Ruleset `#30434241` (`Protect default branch (CI Hard Gates)`) on `~DEFAULT_BRANCH` (`master`) blocking deletion and force-push, requiring PRs, and requiring all 6 CI checks with strict up-to-date enforcement.

---

## Phase 1 — Repo, CI & Supply-Chain Hardening

Goal: lock down the GitHub repository, workflows, dependencies, shell scripts, and Dockerfiles against supply-chain, secret-leak, and workflow-injection risks.

### GitHub Repository Settings & Disclosure Policy
- [x] Enable `dependabot_security_updates` on `mattcburns/shoal`.
- [ ] Enable `secret_scanning_non_provider_patterns` on `mattcburns/shoal` (in addition to already-enabled `secret_scanning` and `secret_scanning_push_protection`). _(API returned 200 unchanged; requires enabling in GitHub UI if available for the account/plan.)_
- [x] Add `SECURITY.md` documenting supported versions, private vulnerability reporting, and response SLA.

### Dependabot & Scheduled Vulnerability Scans
- [x] Create `.github/dependabot.yml` covering:
  - `gomod` (weekly updates for `golang.org/x/crypto` and `golang.org/x/sys`)
  - `github-actions` (weekly updates for SHA-pinned actions)
  - `docker` (weekly updates for `Dockerfile` and `live-image/Dockerfile`)
- [x] Add a weekly `schedule` cron trigger to `vulncheck` in `.github/workflows/ci.yml` (or a dedicated `.github/workflows/vulncheck.yml`) so newly published CVEs surface even during quiet weeks.

### Workflow Hardening & Static Analysis
- [x] Pin every GitHub Action in `.github/workflows/ci.yml`, `.github/workflows/release.yml`, and `.github/workflows/live-image.yml` to a full 40-character commit SHA with a version comment (YAML).
- [x] Add `.github/workflows/codeql.yml` running CodeQL SAST for both `go` and `actions` on PRs, pushes to `master`, and a weekly schedule.
- [x] Add CI checks (and verify clean runs):
  - [x] `actionlint` — validates GitHub Actions YAML syntax, expressions, and shell steps.
  - [x] `zizmor` — audits workflows for script injection, over-broad `permissions`, and unpinned actions.
  - [x] `gitleaks` — scans PR diffs/history for generic BMC passwords, tokens, and private keys.
  - [x] `shellcheck` — lints all 4 shell scripts:
    - `scripts/install.sh` (runs as `root` on operator hosts)
    - `internal/primitives/script/seeds/deploy-ubuntu-cloud/files/seed-cidata.sh` (runs as `root` during provisioning)
    - `live-image/build.sh`
    - `lab/bootstrap.sh`
  - [x] `hadolint` — lints `Dockerfile` and `live-image/Dockerfile`.

### Promotion & Verification
- [x] Add green Phase 1 jobs (`CodeQL`, workflow/shell/Dockerfile checks, `gitleaks`) as required checks in Ruleset `#30434241`. _(11 required checks active: `Repo Audit & Hygiene`, `Lint & Static Analysis`, `Vulnerability Scan`, `Test Linux (Race)`, `Test Windows`, `Cross-Compile (CGO_ENABLED=0)`, `Security & Config Hygiene`, `Analyze (go)`, `Analyze (actions)`, `Fuzz Smoke`, `Container & Config Scan`.)_

---

## Phase 2 — Deeper Go Static Analysis & Test Hardening

Goal: catch interprocedural nil dereferences, dead exported code, logging bugs, context drops, test-order coupling, and Shoal-specific security anti-patterns.

### Test Suite Hardening
- [x] Add `-shuffle=on` to `Test Linux (Race)` (`CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./...`) and `Test Windows` (`go test -shuffle=on -count=1 ./...`) in `.github/workflows/ci.yml`.
- [x] Enable test coverage collection (`-coverprofile=coverage.out`) and publish a summary/artifact in CI.

### Additional `golangci-lint` Rules
Enable in `.golangci.yml` and fix all surfaced findings cleanly (no `//nolint` or prose comments):
- [x] `sloglint` — enforces consistent `log/slog` key/value pairing and naming.
- [x] `contextcheck` — catches functions dropping an in-scope `ctx` and falling back to `context.Background()`.
- [x] `exhaustive` — requires exhaustive switches on enum/state types (`JobState`, `VendorID`, `Severity`).
- [x] `gocheckcompilerdirectives` — validates all `//go:*` directives to prevent silent typos.
- [x] `wastedassign` — flags unused variable assignments.
- [x] `reassign` — prevents accidental mutation of package-level sentinel errors.

### Whole-Program & Interprocedural Analyzers
- [ ] Add `nilaway` (Uber's interprocedural nil-dereference analyzer) as a CI job and resolve findings. _(Evaluated on Go 1.26: runs cleanly, but emits high false-positive noise on stdlib `http.Client.Do` and unguarded test helpers; defer gating until tuned/scoped.)_
- [x] Add `deadcode` (`golang.org/x/tools/cmd/deadcode -test ./...`) as a hard CI gate in `Lint & Static Analysis` (triaged and removed all 8 unreachable functions).

### Custom Shoal Invariants in `scripts/repoaudit`
- [x] Extend `scripts/repoaudit/main.go` (and `scripts/repoaudit/main_test.go`) with project-specific AST security rules:
  - [x] Ban `http.DefaultClient` and package-level `http.Get`/`http.Post` in non-test code so all outbound HTTP clients configure explicit timeouts.
  - [x] Ban raw `os.Open`/`os.Create`/`os.ReadFile` on request-derived paths inside `internal/api/` in favor of `os.OpenRoot`.
  - [x] Keep `scripts/repoaudit` passing with zero prose comments and zero third-party dependencies.

### Promotion & Verification
- [x] Verify locally and in CI:
  ```bash
  go run ./scripts/repoaudit
  golangci-lint fmt --diff
  golangci-lint run ./...
  go run golang.org/x/tools/cmd/deadcode@latest ./cmd/shoal ./cmd/shoal-agent
  CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./...
  ```

---

## Phase 3 — Native Go Fuzzing for Untrusted Parsers

Goal: fuzz every binary, network, archive, and serial parser that consumes untrusted input from BMCs, networks, or uploads.

### Fuzz Targets to Add
- [x] `internal/common/redfish/internal/ipmi` — `FuzzParseRMCPPlus`, `FuzzParseSessionless`, `FuzzParseLANResponse` (raw UDP BMC input).
- [x] `internal/common/seediso` — `FuzzIndexReaderAt` (binary ISO9660 / El Torito images).
- [x] `internal/common/redfish` — `FuzzWSFramerReadMessage` WebSocket frame parser fuzz target (`ws.go`, plus total message size cap).
- [x] `internal/observe/sol` & `internal/agent` — `FuzzParseLine`, `FuzzParseUplinkDataDetail`, `FuzzDecodeUplinkChunks` (noisy UART/SOL streams).
- [x] `internal/primitives/bundle` & `internal/primitives/script` — `FuzzParseAndValidateBundle` (`.tar.gz` archive/zip-bomb safety) and `FuzzParseAndValidateScript` (JSON validation).
- [x] `internal/common/redact` — `FuzzRedact` (ensure no panics and zero secret leakage across edge-case inputs).

### CI Integration & Regression Corpus
- [x] Seed corpora embedded via `f.Add(...)` for every target so regression cases always run under normal `go test ./...`.
- [x] Add a time-boxed CI fuzz smoke job (`Fuzz Smoke`, `-fuzztime=5s` per target on PRs).
- [x] Confirm any discovered panics, out-of-bounds slices, or unbounded allocations are fixed.

---

## Phase 4 — Release Integrity, Container Scanning & Posture Scoring

Goal: produce verifiable, attested release artifacts and continuously monitor OS/image vulnerabilities and repository security posture.

- [x] Add `trivy` vulnerability scanning in CI (`Container & Config Scan`) for both `Dockerfile` and `live-image/Dockerfile` (fail on `HIGH`/`CRITICAL` with fixes available).
- [x] Generate SBOMs (`spdx-json` via `anchore/sbom-action`) and attach them to releases in `.github/workflows/release.yml` and `.github/workflows/live-image.yml`.
- [x] Add Sigstore build provenance attestations (`actions/attest-build-provenance`) for release archives, container images, and `shoal-live` ISOs (minimal `id-token: write` and `attestations: write` permissions on the attesting jobs only).
- [x] Add a weekly OpenSSF Scorecard workflow (`.github/workflows/scorecard.yml`, `ossf/scorecard-action`) uploading SARIF results to GitHub Code Scanning.
- [x] Document artifact verification commands (`gh attestation verify`, `sha256sum -c`) in `SECURITY.md`.

---

## Phase 5 — Runtime & Application Security Hardening

Goal: close remaining runtime security gaps in the Shoal codebase itself.

- [x] **Encrypt secrets at rest & external backends** (see `docs/design/storage-and-secrets.md`):
  - [x] Replace plaintext JSON storage in `internal/common/secrets/file.go` (`0o600`) with `encrypted_file` (AES-256-GCM + `AAD=ref` + `os.OpenRoot`), `vault` (pure-stdlib KV v2 with token/token_file/AppRole), `exec` (stdin/stdout JSON helper with exit 78 -> `ErrReadOnly`), and `cached` (TTL RAM cache wrapper).
  - [x] Add `redfish.rotate-password` helper primitive and ensure secret handles remain opaque (`secret_ref`) across logs, API responses, and receipts.
- [x] **Opt-in BMC SSH host key pinning / TOFU** in `internal/common/redfish/sol_ssh.go`:
  - [x] Add configurable `SSHHostKeyFingerprint` (`SHA256:...`) verification using constant-time compare and debug-step fingerprint logging; removed `G106` exclusion from `.golangci.yml`.
  - [x] Wire `SHOAL_BMC_SSH_HOST_KEY_FINGERPRINT` and `SHOAL_BMC_SSH_STRICT_HOST_KEY` into daemon config, primitives kernel, SOL transport, poller, and CLI commands (strict fail-closed mode when unpinned).
- [x] Re-audit `.golangci.yml` exclusions (removed `internal/common/secrets/file.go` `G117` exclusion; consolidated `G402` into `internal/common/tlsutil/tlsutil.go`; added narrow `internal/common/secrets/exec.go` `G204` exclusion for the operator-configured helper command).
- [x] Automated event & telemetry JSONL retention pruning (`SHOAL_EVENT_RETENTION_DAYS`, `SHOAL_TELEMETRY_RETENTION_DAYS`) completing `docs/design/storage-and-secrets.md`.

---

## Phase 6 — Post-Quantum Cryptography (PQC) & Crypto-Agility Hardening

Goal: eliminate classical-only ECC/RSA downgrade risks where peers support FIPS 203 hybrid key exchange, gain full visibility into negotiated TLS groups across BMCs and control-plane peers, and enforce crypto-agility guardrails without adding dependencies.

- [x] **Centralized PQC-aware TLS builder (`internal/common/tlsutil`)** replacing ad-hoc `tls.Config` setup across Redfish, Redfish WebSocket, Vault, OCI pull, and artifact blobstore:
  - [x] `SHOAL_TLS_PQC_MODE` (non-BMC peers) and `SHOAL_BMC_TLS_PQC_MODE` (BMCs): `hybrid` (default: TLS 1.2+ with Go 1.26 default `X25519MLKEM768`, `SecP256r1MLKEM768`, `SecP384r1MLKEM1024` + fallback) or `strict_pq` (TLS 1.3 only, hybrid ML-KEM groups only).
- [x] **Crypto inventory & downgrade telemetry:**
  - [x] Record outbound and inbound TLS handshakes by `(surface, tls_version, curve_id)` and expose `shoal_tls_handshakes_total` on `/metrics` plus structured debug logs.
- [x] **Native TLS 1.3 + optional mTLS on `shoal serve`:**
  - [x] Added `SHOAL_TLS_CERT_FILE`, `SHOAL_TLS_KEY_FILE`, and `SHOAL_TLS_CLIENT_CA_FILE` using `tlsutil.ServerConfig` (`MinVersion: tls.VersionTLS13`, hybrid PQ curves).
- [x] **Opt-in strict PQ SSH KEX for SOL (`SHOAL_BMC_SSH_REQUIRE_PQ_KEX`):**
  - [x] Restricts `ssh.ClientConfig.KeyExchanges` to `mlkem768x25519-sha256` when enabled; default remains hybrid-first with legacy BMC fallback.
- [x] **Offline/online secrets rekeying (`shoal secrets rekey`):**
  - [x] Added `EncryptedFile.Rekey` (race-safe under `sync.RWMutex`, AES-256-GCM fresh nonces with `AAD=ref`, atomic `os.OpenRoot` rewrites) and `shoal secrets rekey` CLI command.
- [x] **Crypto-agility AST guardrails in `scripts/repoaudit`:**
  - [x] Ban `crypto/md5`, `crypto/rc4`, `crypto/des`, `crypto/dsa`, and non-allowlisted `crypto/sha1` (allowing only RFC-required `ws.go`, `ipmi/rakp.go`, `ipmi/fake.go`).
  - [x] Ban `tls.VersionSSL30`, `tls.VersionTLS10`, `tls.VersionTLS11`.
  - [x] Ban `CurvePreferences` overrides outside `internal/common/tlsutil/` so Go 1.26's default ML-KEM hybrid KEX cannot be silently disabled.
- [x] **Upstream ecosystem tracking (no custom crypto):**
  - [x] Track FIPS 204 (`ML-DSA`) / FIPS 205 (`SLH-DSA`) support in Go `crypto/x509` and Sigstore/Fulcio (`actions/attest-build-provenance`) via Dependabot and Go toolchain upgrades.

---

## Standard Verification Checklist

Run before merging any PR that advances a phase:

```bash
go run ./scripts/repoaudit
golangci-lint fmt --diff
golangci-lint run ./...
govulncheck ./...
go mod tidy -diff
go vet ./...
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./...
go test -shuffle=on -count=1 ./...
CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./... # Linux/CGO hosts
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./...
```
