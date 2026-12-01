# Shoal Execution Plan — Remaining Designs

Hand this file to an implementing agent. **Do one task at a time, strictly in the order written.** Each task is a single PR-sized unit. Do not start a task until the previous one is merged and green.

**Progress:** 1.1–7.2 are done. Phase 8 is frozen.

## Scope

| Design | Status | Phases |
|---|---|---|
| `storage-and-secrets.md` | Proposed | 1 (secrets), 2 (rotate-password), 3 (retention) |
| `firmware-and-config.md` | Implemented except helper `redfish.push-firmware` | 4 |
| `mcp-interface.md` | Proposed | 5 (core), 6 (tools) |
| — | Docs and lab sign-off | 7 |
| `inband-http-transport.md` | Exploratory | 8 (**frozen**, do not start) |

Execution order: **1 → 2 → 3 → 4 → 5 → 6 → 7**. MCP comes last so its tools wrap finished kernel primitives (`rotate-password`, `push-firmware`). That way MCP docs are never marked done and then reopened.

## Rules for every task

- Follow `/root/shoal/AGENTS.md`:
  - `CGO_ENABLED=0`, stdlib only, no new `go.mod` dependencies.
  - SPDX header on every `.go` file.
  - Windows-safe tests: no `:` in fixture names, and close handles before `ts.Close()`.
  - Clean cutover, no migration shims.
- Never log, persist in plaintext, or return passwords. Tests must assert this where secrets are involved.
- Add tests in the same task. Finish each task with all of these passing:

```bash
go vet ./... && go test -count=1 ./... && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
```

- **Docs ownership:** feature tasks document only the env vars and CLI flags they add. Only Phase 7 flips design-doc statuses and edits `AGENTS.md`.

## Facts about the current code (read before starting)

- `secrets.Backend` (`Put`/`Get`/`Delete`, no `List`) is in `internal/common/secrets/secrets.go`. `ValidateRef` forbids `/`, `\`, NUL, `.` and `..`.
- `openSecrets` (`internal/cli/directory.go`) builds `SHOAL_SECRETS_BACKEND` (`encrypted_file` by default, `vault`, or `exec`). `vault` and `exec` are wrapped in `Cached`. Misconfiguration fails startup. The kernel still defaults to `NewMemory()` when given nil.
- `StartJob` writes `agcred-<jobID>` only for inline `bmc_username`/`bmc_password`. `releaseInlineCredential` is the only delete of that ref: the job must be terminal, the device must have no `cleanup_pending`, and `ErrNotFound` is success. Directory refs stay. Callers are `CompleteJob`, `CancelJob` after cleanup succeeds (not when cleanup fails or `flash_lock` skips it), the sweeper after `cleanup_pending` clears, and the end of each `ReconcileOrphans` iteration. `SHOAL_BMC_USERNAME`/`PASSWORD` are not copied into a per-job ref. A read-only `Put` fails `job.start` with `ErrValidation` (`register the credential externally`).
- Credential reads:
  - `openBMCWith` (`internal/primitives/bmc_auth.go`) is the only kernel BMC constructor. `openJobBMC` wraps it. `probeFingerprint` and `SweepPendingCleanups` call it directly. It resolves the ref with `secrets.Get` and falls back to `defBMCUser`/`defBMCPass` when the ref is empty or `Get` fails. `dialBMC` retries `Open` once on `redfish.IsUnauthorized`: `Invalidate(ref)` when the backend implements `secrets.Invalidator`, then re-resolve and open again. A second 401 is returned. The returned client is `authRetryBMC`, which retries one later `IsUnauthorized` from `getJSON` (and `FindAccount`) the same way. Reopen calls `dialBMC`, so that second attempt does not retry again. `Invalidate` is a no-op when the backend does not implement `Invalidator` (memory, and unwrapped `encrypted_file`); the call still re-resolves and retries once. `Cached` implements `Invalidator`. Vault itself does not.
  - `rawWithAuthRetry` is what `RedfishRequest` and `RedfishWaitTask` (`pollTaskOnce`) use. A `RawRequest` 401 is `StatusCode == 401` with a nil error, so `IsUnauthorized` does not see it. The helper invalidates, reopens through `openBMCWith`, and retries that call once. The second 401 is returned as a status code. `authRetryBMC.RawRequest` does not retry.
  - `BlobPut` (kernel.go about line 1149) expands `{{secret:}}` placeholders. It does not open a BMC, invalidate the cache, or retry.
  - SOL (`internal/observe/sol/redfish_transport.go`) builds its own client and does not use `openBMCWith`. When `CredentialRef` is empty it falls back to `DefaultUsername`/`DefaultPassword` (`SHOAL_BMC_*` wired via `sol.RedfishSOLConfig`). On an unauthorized `Open` only (not `OpenSOL`), it invalidates, re-resolves, and retries `Open` once. A second 401 is returned. `openBMC` wraps a constructor failure as `sol: redfish transport: new bmc:` and an `Open` failure as `sol: redfish transport: open bmc:`.
  - `seedPollTargets` (`internal/cli/cli.go`) runs at startup and again every 30s. It stores `CredentialRef` and the serve secrets backend on `poll.Target`. `SetDefaultCreds` holds `SHOAL_BMC_*`. `SetTarget` clears `BMC.Username` and `BMC.Password` (either field alone is treated as an explicit credential). `PollOnce` resolves the ref when `Get` succeeds, then an in-flight username or password, then those defaults. On `IsUnauthorized` from `Open`, `ListSEL`, `ListSensors`, `ListFirmware`, or `GetSystem`, it invalidates and retries that cycle once, before any telemetry write. `POST /v1/devices/{id}/poll` still accepts `bmc_password`; `devicePoll` uses it for that call only when the seeded target has no ref, and does not store it.
- Redfish 401 shape. `SHOAL_REDFISH_AUTH_MODE` defaults to `basic`. `*rfHTTPError` is unexported. `redfish.IsUnauthorized` unwraps it when the status is 401. `redfish.UnauthorizedError` returns that error for tests.
  - `client.Open` GETs `/redfish/v1/`. In basic mode (the default) that GET carries the password, and a rejection returns from `Open` as a wrapped `*rfHTTPError` (`redfish: connect:`). In session mode the GET is unauthenticated and the same error type comes back from `createSession` (`redfish: create session:`, then the connect wrap).
  - Later `getJSON` callers (`GetSystem`, `DiscoverMap`, `ListSEL`, and the other inventory calls) return that error **after** `Open` has succeeded, when the service root allowed the first GET.
  - `RawRequest` / `doRawOnce` returns `StatusCode: 401` and a nil error. `IsUnauthorized` does not see that status.
- AccountService helpers are in `internal/common/redfish/account.go`. `(*client).FindAccount` matches `UserName` exactly and returns `Account` (`URI`, `ETag`, `ID`, `Username`). The ETag is the response header, or `@odata.etag` when the header is empty. `SetAccountPassword` PATCHes `{"Password": ...}` and sets `If-Match` when the etag is non-empty. `ProbeLogin(ctx, cfg, accountURI)` verifies `cfg.Username`/`cfg.Password` against `accountURI` on `cfg.BaseURL` (no userinfo, no redirects), honoring `cfg.TLSMode`, `cfg.CAFile`, and `cfg.AuthMode` (`basic` GET or `session` login + GET + immediate session `DELETE`). A non-2xx is `*rfHTTPError`; a 401 satisfies `IsUnauthorized`. Passwords are stripped from errors with `redact.Map` and a literal scrub. `AccountClient` is implemented by `*client` and forwarded by `authRetryBMC` (`FindAccount` retries once on 401; `SetAccountPassword` does not auto-retry).
- `secrets.Exec` maps exit `66` (`EX_NOINPUT`) to `secrets.ErrNotFound` (idempotent on `Delete`) and exit `78` (`EX_CONFIG`) to `secrets.ErrNotImplemented`. `writePrimitiveErr` maps `secrets.ErrNotImplemented` to HTTP `501`, and `requiresAPIAuth` (`internal/api/auth.go`) already covers `/v1/*`, `/mcp`, and `/debug/pprof/*`.
- `evaluateRedfishPolicy` rejects mutations on `/AccountService/Accounts/{id}` whose body sets a `Password` field (`policy_blocked: use redfish.rotate-password`) before the AccountService allow return. The match is a JSON key named `Password` (any case, including `\u` escapes) or a raw `Password` field; `PasswordChangeRequired` and `MinPasswordLength` are not that field. Other AccountService mutations require only `allow_credential_mutation` and return without checking `allow_disruptive`. `redfish.rotate-password` is in the primitive catalog (`-job`, `-generate` default or `-from-secret <blob_id>`, optional `-length`). The kernel method is task 2.3; the CLI and HTTP handlers are task 2.5.
- `allow_disruptive`, `allow_destructive` and `allow_credential_mutation` are **job-level** flags set at `job.start`, enforced by `evaluateRedfishPolicy`. The `maintenance_mode` gate runs **only in `StartJob`**, and only when the job is disruptive or destructive. Credential-only jobs therefore skip that gate.
- `flash_lock` engages automatically in `RedfishRequest` on any 2xx mutation to an `UpdateService` path (kernel.go about lines 934–981). `clearFlashLockIfMatch` clears the lock when `FlashTaskURI` is empty **or** equals the URI it was given, so an empty URI matches every `RedfishWaitTask` and the in-band clear `"inband:guest.exec"`. `RedfishRequest` takes a buffered `[]byte` body.
- `eventlog.segmentMeta` already tracks `minSeq`, `maxSeq`, `minTS` and `maxTS`. Count-based `enforceRetentionLocked` must stay.
- `telemetry.FileStore` writes **one shared** `events.jsonl`, `sensors.jsonl` and `firmware.jsonl` for all devices (not per device), plus `power.json`. It loads everything into unbounded in-RAM slices (`telemetry.Memory`) at startup.
- Script step types live in four places: `prompts/schemas/script.v1.json` (enum), `script/validate.go` (`allowedPrimitives`, `disruptivePrimitives`, `destructivePrimitives`) and `script/runner.go` (`execStep` switch).
- `blob.pull-oci` has a kernel method, API route and CLI command, but **no entry** in `primitives/spec.go`.

---

## Phase 1 — Secrets backends

Design: `storage-and-secrets.md` §2.

> [!NOTE]
> **This supersedes the design table.** `encrypted_file` stores one file per ref, `<dir>/<ref>.enc`, not the single `secrets/secrets.enc` the design table mentions. One file per ref is what makes `AAD = ref` and atomic per-ref writes work. Do not implement both.

### 1.1 Encrypted file backend (done)
- **Goal:** `secrets.NewEncryptedFile(dir string, key []byte)`.
  - AES-256-GCM, a fresh 12-byte `crypto/rand` nonce per write, `AAD = ref`.
  - File `<dir>/<ref>.enc` = nonce ‖ ciphertext, mode 0600.
  - Atomic write: `.tmp`, then `fsync`, then `os.Rename`.
- **Files:** `internal/common/secrets/encrypted_file.go` and `_test.go`.
- **Done when:** Tests cover:
  - round-trip
  - wrong key
  - tampered ciphertext
  - a ciphertext copied to another ref's file fails to decrypt
  - `ErrNotFound`
  - `ValidateRef` rejection
  - no plaintext username or password bytes appear in the file

### 1.2 Key loading (done)
- **Goal:** `secrets.LoadKey(cfg)`. Priority:
  1. `SHOAL_SECRETS_KEY` (64 hex chars or base64 of 32 bytes).
  2. `SHOAL_SECRETS_KEY_FILE`.
  3. Auto-generated `<SecretsDir>/master.key` (0600) with a one-time startup notice.
  - `SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY=true` disables step 3.
- **Files:** `key.go` and `key_test.go`.
- **Done when:** Each source is tested, plus the require-external flag, a bad key length, and malformed hex or base64.

### 1.3 Cached wrapper (done)
- **Goal:** `secrets.NewCached(inner Backend, ttl time.Duration)`.
  - Caches `Get` and invalidates on `Put`/`Delete`.
  - Implements a new optional interface `secrets.Invalidator { Invalidate(ref string) }`.
  - Takes an injectable clock.
- **Files:** `cached.go` and `cached_test.go`.
- **Done when:** Tests cover TTL expiry, invalidation on write, explicit `Invalidate`, and concurrency under `-race`.

### 1.4 Exec backend (done)
- **Goal:** `secrets.NewExec(cmd string, timeout time.Duration)` with a 10s default timeout.
  - `get <ref>`: JSON `{"username","password"}` on stdout.
  - `put <ref>`: JSON on **stdin only**.
  - `delete <ref>`.
  - Exit code 66 (`EX_NOINPUT`) maps to `secrets.ErrNotFound` (idempotent on `Delete`); exit code 78 (`EX_CONFIG`) maps to `secrets.ErrNotImplemented`.
- **Files:** `exec.go` and `exec_test.go`. Use the `os.Args[0]` re-exec helper pattern so it works on Windows.
- **Done when:** Tests cover success, timeout, nonzero exit, exit 78, invalid JSON, and that the password never appears in argv or env.

### 1.5 Vault KV v2 backend (static token) (done)
- **Goal:** `secrets.NewVault(cfg)` over `net/http`.
  - Endpoints: `GET`/`POST /v1/<mount>/data/<prefix>/<ref>` and `DELETE /v1/<mount>/metadata/<prefix>/<ref>`.
  - Config: `SHOAL_VAULT_ADDR`, `SHOAL_VAULT_TOKEN`, `SHOAL_VAULT_MOUNT` (default `secret`), `SHOAL_VAULT_PREFIX` (default `shoal/bmc`), `SHOAL_VAULT_NAMESPACE`, `SHOAL_VAULT_CA_FILE`.
- **Files:** `vault.go` and `vault_test.go` (`httptest`).
- **Done when:** Tests cover get, put, delete, 404 → `ErrNotFound`, the `X-Vault-Token` and `X-Vault-Namespace` headers, and the custom CA. Errors never include the token.

### 1.6 Vault token file and AppRole (done)
- **Goal:**
  - `SHOAL_VAULT_TOKEN_FILE`: re-read the file on 403.
  - AppRole login with `SHOAL_VAULT_ROLE_ID` and `SHOAL_VAULT_SECRET_ID`, renewing at 2/3 of the TTL.
- **Files:** `vault_auth.go` and its test.
- **Done when:** A mock Vault test covers login, renewal, re-login after a 403, and token-file rotation.

### 1.7 Config, wiring and clean cutover (done)
- **Goal:**
  - Add `SHOAL_SECRETS_BACKEND` (`encrypted_file` default, `vault`, `exec`), `SHOAL_SECRETS_CMD`, `SHOAL_SECRETS_CACHE_TTL` (default `60s`, applies to `vault` and `exec` only), and all `SHOAL_SECRETS_KEY*` / `SHOAL_VAULT_*` fields to `internal/common/config`.
  - Rewrite `openSecrets` in `internal/cli/directory.go` to build the selected backend and wrap `vault`/`exec` in `Cached`.
  - **Fail startup on misconfiguration** instead of silently falling back to memory.
  - Delete `secrets/file.go` (the plaintext `secrets.File`) and its tests, and fix the callers.
  - `PUT /v1/devices/{id}/credentials` returns 501 on `ErrNotImplemented`.
- **Done when:**
  - The plaintext file backend and its constructor are gone.
  - Config tests cover every variable.
  - A startup test shows a bad backend config exits nonzero.
  - The env-var list is added to `packaging/` (env template only).

### 1.8 Per-job credential lifecycle (done)
- **Goal:** Stop leaking `agcred-<jobID>` refs. Add one helper, `releaseInlineCredential(job)`, and make it the only delete site.
  - It deletes `job.CredentialRef` only when that ref is `agcred-<job.ID>`, the job is terminal, and the device has no `cleanup_pending`. `ErrNotFound` is fine. Directory refs (`bmc-<id>` and anything else) stay.
  - **Inline credentials** (`bmc_username`/`bmc_password` in `job.start`): keep writing `agcred-<jobID>` so crash recovery can still eject media. Call the helper from `CompleteJob`, from `CancelJob` when cleanup succeeded, from the `cleanup_pending` sweeper after cleanup succeeds, and at the **end** of each `ReconcileOrphans` iteration.
  - If `Put` returns `ErrNotImplemented` (read-only backend), `job.start` fails with a validation error telling the operator to register the credential externally.
  - **Default credentials** (`SHOAL_BMC_USERNAME`/`PASSWORD`): stop copying them into a per-job ref. `openBMCWith`, `poller`, and `sol.RedfishTransport` apply `defBMCUser`/`defBMCPass` when the ref is empty.
- **Files:** `internal/primitives/kernel.go` and the kernel tests.
- **Done when:** Tests cover:
  - deleted on complete and on cancel
  - kept while `cleanup_pending`, then deleted by the sweeper
  - deleted at the end of `ReconcileOrphans`
  - a directory credential ref is not deleted
  - a read-only backend rejects inline credentials
  - default credentials never touch the backend

### 1.9 Invalidate the cache on Redfish 401 (done)
- **Goal:** `Cached` already drops an entry on `Put` and `Delete`, so a secret Shoal itself writes is visible on the next `Get`. This task is for a 401 caused by a secret that changed without a local `Put`, and for the password copied onto a poll target between reseeds.
  - Add `redfish.IsUnauthorized(err error) bool`. It unwraps to `*rfHTTPError` with status 401.
  - **`openBMCWith`:** if `bmc.Open` is unauthorized, call `Invalidate(ref)` when the backend implements `secrets.Invalidator`, re-resolve, and retry `Open` once. That covers a rejected `GET /redfish/v1/` and a rejected session login. Do not touch `BlobPut`.
  - **After `Open`:** `GetSystem`, `DiscoverMap`, `ListSEL`, and the other `getJSON` calls can still return `IsUnauthorized` once `Open` has succeeded. Invalidate, reopen, and retry that call once. One shared helper is enough. A second 401 is returned to the caller.
  - **`RawRequest`:** a 401 is `RawHTTPResponse.StatusCode == 401` with a nil error, so `IsUnauthorized` does not see it. `RedfishRequest` and `RedfishWaitTask` (`pollTaskOnce`) treat that status the same way: invalidate, reopen, and retry the call once.
  - **SOL** (`observe/sol/redfish_transport.go`): it builds its own client. On an unauthorized `Open`, invalidate and retry once.
  - **Poller:** `seedPollTargets` already runs every 30s. Store the credential ref on `poll.Target` instead of the password, and resolve it inside `PollOnce`. On an unauthorized `Open` or a later `IsUnauthorized` from `ListSEL`, `ListSensors`, `ListFirmware`, or `GetSystem`, invalidate, re-resolve, and retry that cycle once. Keep the `SHOAL_BMC_*` fallback when the ref is empty.
- **Done when:**
  - Tests cover an `Open` 401, a post-`Open` `getJSON` 401, and a `RawRequest` status 401. The new credential is used on the single retry, and a second 401 is not retried.
  - SOL and the poller have the same one-retry coverage.
  - `poll.Target` no longer contains a password.
  - `BlobPut` is unchanged.

---

## Phase 2 — `redfish.rotate-password`

Design: `storage-and-secrets.md` §4 Phase 2.

### 2.1 Redfish AccountService helper (done)
- **Goal:** In `internal/common/redfish`:
  - `FindAccount(ctx, username)` returns the account URI and ETag.
  - `SetAccountPassword(ctx, uri, etag, password)` sends `PATCH {"Password": ...}` with `If-Match`.
  - `ProbeLogin(ctx, cfg, accountURI)` verifies `cfg.Username`/`cfg.Password` against `accountURI`, honoring `cfg.TLSMode`, `cfg.CAFile`, and `cfg.AuthMode` (`basic` GET or `session` login + GET + immediate session logout).
- **Done when:** A mock-BMC test passes (including `insecure`/`custom_ca` TLS and `session` mode), and the password is absent from all errors and logs (use `internal/common/redact`).

### 2.2 Policy change, spec and raw-PATCH guard (done)
- **Goal:**
  - **Block raw password changes first:** reject `redfish.request` mutations on `/AccountService/Accounts/*` whose body contains `Password`, with `policy_blocked: use redfish.rotate-password`. This check runs before the early return below, or that return makes it unreachable. A raw PATCH would leave the stored credential stale and lock Shoal out of the BMC.
  - Then, in `evaluateRedfishPolicy`, AccountService mutations require **only** `allow_credential_mutation`. Return nil after that rule instead of falling through to the `allow_disruptive` rule.
    - Consequence: credential-only jobs do not need `allow_disruptive`, so they also skip the `maintenance_mode` gate.
  - Register `redfish.rotate-password` in `primitives/spec.go`. Parameters: `-job`, then either `-generate` (default) or `-from-secret <blob_id>`, and optional `-length`.
- **Done when:** Tests cover:
  - the flag alone is sufficient
  - the call is denied without the flag
  - a raw PATCH containing `Password` is blocked
  - other AccountService PATCHes still pass
  - the catalog lists the primitive

### 2.3 Atomic rotate flow (kernel) (done)
- **Goal:** `Kernel.RotatePassword(ctx, jobID, opts)`.
- **Password source:**
  - **`generate`:**
    - `crypto/rand` with rejection sampling (no modulo bias).
    - Alphabet `A-Z a-z 0-9` plus `-_.~`.
    - Length 20 by default (accepted range 12–64).
    - At least one upper-case letter, one lower-case letter, one digit and one symbol.
  - **`from_secret`:** a blobstore id created with `blob put -secret` (RAM-only), containing JSON `{"password":"..."}`. Reject non-RAM blobs (`!res.Meta.EphemeralRAM`) and blobs owned by another job (`res.Meta.JobID != "" && res.Meta.JobID != jobID`). The username never changes.
  - The new password **never** appears in the job result, events, PlanLedger, trace attributes or logs.
- **Steps:**
  1. **Pre-check:** caller holds the lease and `allow_credential_mutation`. Require a **durable** `job.CredentialRef`: reject empty `job.CredentialRef` (env-var default only) and ephemeral `agcred-*` inline refs with `ErrValidation` (`register a durable device credential before rotating password`) so a generated password can never be written to an ephemeral ref that `CompleteJob` deletes. Resolve the old credential from `job.CredentialRef`. Call `FindAccount`.
  2. **Write pending:** `Put("<ref>.pending", newCred)`, then persist on the job record `RotationPending{Ref, PendingRef, AccountURI, StartedAt}` with `persistJobLocked`. **Both must succeed before step 3.** If `Put` returns `secrets.ErrNotImplemented`, return it directly so the API returns HTTP `501`.
  3. **PATCH:** call `SetAccountPassword` using the old credential.
  4. **Verify:** `ProbeLogin(ctx, cfg, accountURI)` with the new credential, passing the Kernel's `TLSMode`, `CAFile`, and `AuthMode`.
  5. **Commit:** `Put(ref, newCred)`, then `Delete(pendingRef)`, clear `RotationPending`, call `Invalidate(ref)`, and emit `credential.rotated` (data: ref and account URI only).
- **Outcomes:**

| Case | Action | Result |
|---|---|---|
| A. Failure in steps 1–2 | Delete the pending ref (ignore `ErrNotFound`) and clear the marker | Old credential untouched. Error. |
| B. PATCH returns non-2xx, times out or the connection drops | Probe the old credential once. If it works: as case A. If not, probe the new one once. If that works: commit (step 5). If neither works: case E. | — |
| C. PATCH 2xx but verify fails | Retry the new-credential probe up to 3 times (5s, 10s, 20s), since some BMCs apply asynchronously. Then probe the old credential once. If the old works: as case A. If not: case E. | — |
| D. Process dies after step 2 | Handled by reconcile (task 2.4) | — |
| E. Neither credential works | **Delete nothing.** Keep both refs and the marker. Emit a critical `credential.rotation_unknown` event. Fail the job with reason `credential_state_unknown`. | Operator must intervene. |

  - **Invariant:** the pending ref is deleted **only** after the old credential is proven to work or the new one is committed.
  - **Lockout:** total failed logins per rotation must stay at 5 or fewer, to avoid BMC account lockout. No retry loops beyond the table above.
- **Done when:** A mock-BMC test exists for each of cases A, B (each sub-branch), C (late success and give-up), E, the happy path, rejection of empty/`agcred-*` refs, and rejection of non-RAM `-from-secret` blobs. Each test asserts the backend state and that no password leaks.

### 2.4 Startup reconcile of interrupted rotations (done)
- **Goal:** Extend `ReconcileOrphans`. Run rotation reconciliation **before** `cleanupJobBMC` (and before `releaseInlineCredential`) so `cleanupJobBMC` never dials the BMC with a stale credential and burns lockout attempts before the probes run. Leave already-terminal Case E jobs untouched across restarts so restarts do not re-probe and trigger account lockout.
  - For any non-terminal orphaned job with `RotationPending`:
    - if the credential stored at `ref` already equals the credential stored at `pendingRef` (crash after the commit `Put`, not equal ref strings), just delete the pending ref and clear the marker
    - otherwise probe the pending credential once via `ProbeLogin(ctx, cfg, rp.AccountURI)`; if it works, commit
    - otherwise probe the old credential once; if it works, delete the pending ref and clear the marker
    - otherwise apply case E (keep both refs and marker, emit `credential.rotation_unknown`, skip `cleanupJobBMC`)
    - Mark the job failed with reason `interrupted_rotation` (or `credential_state_unknown` for case E).
  - Then run the existing `cleanupJobBMC` / `teardownJobEphemeral` / `releaseInlineCredential` steps when not in case E.
- **Done when:** Tests cover a crash after step 2 (BMC unchanged), a crash after step 3 (BMC changed), a crash mid-commit, and neither credential working (both durable ref and `<ref>.pending` kept, `cleanupJobBMC` skipped, and an already-terminal Case E job is not re-probed on a subsequent restart).

### 2.5 CLI and HTTP surface (done)
- **Goal:**
  - `shoal redfish rotate-password -job $JOB [-generate | -from-secret <blob_id>] [-length N]`. There is **no** per-call permission flag; the job must be started with `-allow-credential-mutation`.
  - `POST /v1/agent/jobs/{id}/redfish/rotate-password` returns `{ "rotated": true, "latest_seq": N }`.
- **Done when:** CLI and API tests pass, the help text is updated, and 501 is returned if the backend is read-only (`writePrimitiveErr` already maps `secrets.ErrNotImplemented` to 501).

### 2.6 Script runner support for `redfish.rotate-password` (done)
- **Goal:** Add `redfish.rotate-password` to `prompts/schemas/script.v1.json` (enum), `script/validate.go` (`allowedPrimitives` and a `credentialMutationPrimitives` map requiring `capabilities.allow_credential_mutation`), and `script/runner.go` (`execStep`). Step fields: `generate` (bool, default true), `from_secret` (blob id), `length` (int).
- **Done when:** The validator accepts a rotate-password script with `capabilities.allow_credential_mutation: true`, rejects it without that capability, and a runner test with a fake/mock BMC rotates the password without leaking it into `RunResult.Vars`.

---

## Phase 3 — Retention pruning

Design: `storage-and-secrets.md` §3.

### 3.1 `eventlog` PruneOlderThan (done)
- **Goal:** `(*SegmentedFileStore).PruneOlderThan(cutoff time.Time, minKeepSeq uint64) (removed int, err error)`.
  - Remove closed segments where `maxTS < cutoff` **and** `maxSeq < minKeepSeq`, using the existing `segmentMeta`. Never remove the active segment.
  - Keep count-based `enforceRetentionLocked` unchanged.
  - Keep in-memory ring and `Since`/`History` behaviour consistent: queries below the oldest retained seq return what remains, with no error.
- **Done when:** Tests cover old and new segments, the active segment, `minKeepSeq` protection, and `Since`/`History` after a prune.

### 3.2 `telemetry` PruneOlderThan (done)
- **Goal:** `(*FileStore).PruneOlderThan(cutoff time.Time) error`.
  - Rewrite each of `events.jsonl`, `sensors.jsonl` and **`firmware.jsonl`** atomically (`.tmp`, `fsync`, rename) under `f.mu`, dropping records older than the cutoff.
  - **Always keep the newest sample per `(device_id, sensor)`, and every firmware row that shares the newest timestamp for that device**, even when those rows are older than the cutoff. One leftover row per device drops the rest of the inventory.
  - Trim the in-RAM `telemetry.Memory` slices the same way.
  - `power.json` is untouched.
- **Done when:** Tests cover pruning, keeping the latest snapshot, a no-op case, a torn trailing line, RAM and disk matching after reload, and `-race` with concurrent writes.

### 3.3 Pruner loop and config (done)
- **Goal:**
  - Add `SHOAL_EVENT_RETENTION_DAYS` (default 30) and `SHOAL_TELEMETRY_RETENTION_DAYS` (default 14). **0 disables** that pruner.
  - A daily goroutine in `shoal serve` with an injectable ticker. It runs once at startup and stops on shutdown or drain.
  - `minKeepSeq` = the minimum `StartSeq` over non-terminal jobs and jobs with `cleanup_pending`. **With no such jobs, use `math.MaxUint64`** (age-only pruning).
- **Done when:** Config tests pass. Tests cover an active job's events surviving, 0 disabling a pruner, and the no-active-jobs path.

---

## Phase 4 — `redfish.push-firmware`

Design: `firmware-and-config.md` §2.1 (Push Mode).

### 4.1 Redfish push client (done)
- **Goal:** In `internal/common/redfish`:
  - Read `/redfish/v1/UpdateService` and prefer `MultipartHttpPushUri`, falling back to `HttpPushUri`.
  - `PushFirmware(ctx, r io.Reader, size int64, targets []string)`:
    - Multipart: `io.Pipe` with `mime/multipart`. Part `UpdateParameters` is JSON `{"Targets": [...]}`, followed by part `UpdateFile`.
    - Octet-stream: raw body with `Content-Length`.
    - Return the task URI from `Location` or the body.
  - Constant memory, about 1 MiB.
- **Done when:** `httptest` tests cover:
  - both modes and targets
  - task URI extraction
  - neither URI present (clear error)
  - 400/403/501, mapped to a "fall back to `guest.boot-live` in-band" hint (the Supermicro licence gate)
  - a streaming test that never buffers the whole body
  - no credentials logged

### 4.2 Kernel refactor and primitive (done)
- **Goal:**
  - Refactor the policy check and the post-mutation event and `flash_lock` block out of `RedfishRequest` (kernel.go about lines 934–981) into shared helpers. No behaviour change: the existing tests must pass unchanged.
  - Add `Kernel.PushFirmware(ctx, jobID, blobID, targets)`:
    - Uses the same policy check. A POST to `UpdateService` requires `allow_disruptive`.
    - Pin the blob (`k.blobs.Pin(jobID, blobID)`) and open it with `os.Open(res.DiskPath)` (falling back to `bytes.NewReader(res.RAMData)` when `DiskPath` is empty) so LRU eviction cannot delete it mid-stream.
    - Engages `flash_lock` **before** streaming with `FlashTaskURI` set to the sentinel `push-pending`. An empty URI matches every caller of `clearFlashLockIfMatch` (`RedfishWaitTask` and the in-band `"inband:guest.exec"` clear), so a concurrent wait during the stream would drop the lock.
    - On 2xx, replace the sentinel with the real task URI. If the BMC returns no task URI, set `FlashTaskURI` to `""` only after the push call has returned, which is the existing match-any behaviour for a `SimpleUpdate` that had no `Location`.
    - On push failure, release the lock directly. Do not leave the sentinel or an empty URI behind.
    - Emits the same events and a PlanLedger note. Returns `{task_uri, latest_seq}`.
  - Register `redfish.push-firmware` in `spec.go`.
- **Done when:** Tests cover:
  - the gate denial
  - the lock held and the task URI set on success
  - the lock released on push failure, with no `push-pending` left behind
  - a `RedfishWaitTask` for another URI during the stream leaves `push-pending` in place
  - a missing blob
  - a reset or cancel refused while the lock is held
  - `RedfishWaitTask` of the returned task URI releasing the lock

### 4.3 CLI and HTTP routing (done)
- **Goal:** `shoal redfish push-firmware -job $JOB -blob $BLOB [-targets a,b]` and `POST /v1/agent/jobs/{id}/redfish/push-firmware`. No per-call permission flag; the job needs `allow_disruptive`.
- **Done when:** CLI and API tests pass and the help text is updated.

### 4.4 Script runner support (done)
- **Goal:** Add `redfish.push-firmware` to the schema enum, `allowedPrimitives`, `disruptivePrimitives` and the runner `execStep` switch. Step fields: `blob_id` and `targets`. Output: `task_uri`, usable by a following `redfish.wait-task` step.
- **Done when:** The validator accepts a push-then-wait script and rejects it without `allow_disruptive`. A runner test with a fake kernel runs both steps in order.

---

## Phase 5 — MCP core (`internal/api/mcp.go`)

Design: `mcp-interface.md` §2, §4 and §5. The tool input schemas are fixed in **Appendix A**.

### 5.1 Transport and `initialize` (done)
- **Goal:** `POST /mcp` behind `withAPIAuth`. Enabled when primitives are enabled, with the opt-out `SHOAL_MCP_ENABLED=false`.
  - JSON-RPC 2.0: single requests only (no batches). Return parse error -32700, invalid request -32600, unknown method -32601, invalid params -32602.
  - **`initialize` result:**
    ```json
    {"protocolVersion": "<negotiated>",
     "capabilities": {"tools": {"listChanged": false}, "resources": {"subscribe": false, "listChanged": false}},
     "serverInfo": {"name": "shoal", "version": "<build version>"}}
    ```
    Negotiation: if the client's `protocolVersion` is supported (`2025-06-18`, `2025-03-26`), echo it. Otherwise return the latest supported. Check the current MCP spec version at implementation time and add it if it is newer.
  - `notifications/initialized` and other notifications return **202** with no body. `ping` returns `{}`.
  - **Sessions:** stateless. Never issue `Mcp-Session-Id`, and ignore it if a client sends one.
  - **Headers:**
    - Accept `MCP-Protocol-Version`; return 400 if it is present but unsupported.
    - Validate `Origin` when present (allow same host or `SHOAL_MCP_ALLOWED_ORIGINS`, else 403).
    - `GET /mcp` and `DELETE /mcp` return 405.
- **Done when:** `mcp_test.go` covers initialize negotiation, ping, a notification returning 202, every JSON-RPC error code, 401 without a token, a bad `Origin`, a bad protocol header, 405 on GET, and the disabled flag.

### 5.2 Tool registry, `tools/list` and result format (done)
- **Goal:**
  - Registry `tool{name, description, inputSchema, handler}`, plus `tools/list` and `tools/call`.
  - Every call returns `CallToolResult`:
    ```json
    {"content": [{"type": "text", "text": "<compact JSON of result>"}], "structuredContent": <result object>, "isError": false}
    ```
  - Kernel errors map to `isError: true` with structured content `{"code": ..., "error": ...}`:

| Kernel error | `code` |
|---|---|
| `ErrPolicyBlocked` / `script.ErrBuiltinReadOnly` | `policy_blocked` |
| `ErrLeaseConflict` | `lease_conflict` |
| `ErrTimeout` / `context.DeadlineExceeded` | `timeout` |
| `ErrHardware` | `hardware_error` |
| `ErrDraining` | `draining` |
| `ErrValidation` / `script.ErrValidation` / bad arguments | `invalid_argument` |
| `ErrNotFound` / `script.ErrNotFound` | `not_found` |
| `secrets.ErrNotImplemented` | `not_implemented` |

  - Unknown tool name returns JSON-RPC -32602. Argument validation is a minimal hand-rolled check of required fields, types and enums.
  - Output passes through `redact`.
- **Done when:** Tests with a dummy tool cover every error-code mapping, an unknown tool, bad arguments and enum rejection.

### 5.3 Resources (done)
- **Goal:**
  - `resources/list`, `resources/templates/list` and `resources/read` for `shoal://scripts/{id}`, `shoal://guidance/{id}`, `shoal://jobs/{id}/trace` and `shoal://primitives/{name}`.
  - Add the missing `blob.pull-oci` entry to `primitives/spec.go`.
- **Done when:** Tests cover each URI, an unknown URI (-32002), that `blob.pull-oci` resolves, and no secrets in the output.

### 5.4 Stdio bridge (done)
- **Goal:** `shoal mcp -api <url> [-token <tok>]` (the token can also come from `SHOAL_API_TOKEN`). Reads newline-delimited JSON-RPC from stdin, POSTs each line, and writes the response line to stdout. A 202 produces no output. HTTP errors become a JSON-RPC error with the request id.
- **Files:** `internal/cli/mcp_cmd.go`, a test, and registration in `cli.go`.
- **Done when:** An `httptest` round-trip test passes, including the notification case and the server-down case.

---

## Phase 6 — MCP tools (one task each)

Implement each tool exactly as specified in **Appendix A**. Every task must:
- call the kernel, script runner or directory directly
- use the Appendix A schema as `inputSchema`
- include a happy-path test and a `policy_blocked` or `invalid_argument` test
- assert that no password crosses `/mcp`

- **6.1 (done)** `device_list` and `device_set_state`. Move the `handlePatchDeviceState` logic into a shared helper used by both REST and MCP.
- **6.2 (done)** `script_list` and `script_run`.
- **6.3 (done)** `job_start`, `job_status`, `job_complete` and `job_cancel`.
- **6.4 (done)** `events_wait`.
- **6.5 (done)** `redfish_map` and `redfish_request` with all four actions: `request`, `wait_task`, `rotate_password` and `push_firmware`.
- **6.6 (done)** `blob_stage` and `media_manage`.
- **6.7 (done)** `guest_boot_live` and `guest_rpc`.
- **6.8 (done)** `verify`.
- **6.9 (done)** End-to-end MCP flow: `job_start` → `script_run inspect-hardware` → `job_complete`, against fakes. Assert that `tools/list` returns **exactly the 16 tools** in Appendix A.

---

## Phase 7 — Docs and sign-off (owns all status and `AGENTS.md` edits)
- **7.1 (done)** Mark `storage-and-secrets.md` and `mcp-interface.md` as **Implemented**, and mark push mode implemented in `firmware-and-config.md`. Move them in the `AGENTS.md` design list. Add the `<ref>.enc` per-ref note to the secrets design table. Document the MCP endpoint and `shoal mcp` in `docs/`.
- **7.2 (done)** Live KVM lab run:
  - Start with `ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook lab/ansible/playbooks/rebuild-shoal.yml`, then `smoke-test.yml`.
  - Add rotate-password to the smoke test if `sushy-tools` supports AccountService PATCH, and push-firmware if it supports `UpdateService` push. Otherwise record each as unsupported in the lab README.

## Phase 8 — Deferred: in-band HTTP transport (**frozen**)
Do not implement without explicit approval. Only respect the guardrails in `inband-http-transport.md` §5. If approved later, split it as:
1. A `GuestTransport` interface with a `sol` adapter and no behaviour change.
2. The `/v1/guest/*` endpoints with the token exchange.
3. The HTTP transport in `shoal-guestd`.
4. `/v1/boot/ipxe`, kernel and initrd serving, and TLS pinning.

---

## Appendix A — MCP tool contracts (16 tools)

Conventions:
- **Multi-action tools select the action with a required `action` string enum.**
- Field names are snake_case. Optional fields are marked `?`.
- No tool accepts or returns a BMC password. `bmc_username` and `bmc_password` from `StartJobInput` are **deliberately excluded**.
- Results are the JSON of the listed kernel return value, plus `latest_seq` where the kernel provides it.

| # | Tool | Inputs | Calls |
|---|---|---|---|
| 1 | `device_list` | `lifecycle_state?`, `vendor?` | `directory.ListDevices` (filter in handler). Returns `id, name, serial, vendor, model, lifecycle_state, maintenance_mode, cleanup_pending` per device. |
| 2 | `device_set_state` | `device_id`, `state?` (`enroll\|manageable\|available\|active\|rescue`), `maintenance_mode?` (bool), `maintenance_reason?`. At least one of `state` / `maintenance_mode` is required. | Shared helper from `handlePatchDeviceState` |
| 3 | `script_list` | `tag?`, `match_job?` (job id: match on the job's fingerprint tags and intent) | `scriptStore.List(tag)` / `scriptStore.Match(tags, intent, limit)` |
| 4 | `script_run` | `script_id`, `device_id`, `params?` (object), `on_error?` (`pause\|cleanup_and_fail`), `dry_run?`, `maintenance_override?`, `idempotency_key?`, `serial_target?` | `scriptRunner.Run(script.RunRequest)` |
| 5 | `job_start` | `device_id`, `intent`, `allow_disruptive?`, `allow_destructive?`, `allow_credential_mutation?`, `maintenance_override?`, `idempotency_key?`, `bmc_endpoint?`, `system_id?`, `serial_target?`, `transport?` | `Kernel.StartJob(StartJobInput)`. Returns `job`, `matched_guidance`, `latest_seq`. |
| 6 | `job_status` | `job_id` | `Kernel.GetJob` |
| 7 | `job_complete` | `job_id`, `summary?`, `hold_rescue?` | `Kernel.CompleteJob` |
| 8 | `job_cancel` | `job_id`, `reason?` | `Kernel.CancelJob` |
| 9 | `events_wait` | `after_seq`, `job_id?`, `device_id?`, `until?` ([]string), `types?` ([]string), `limit?`, `timeout_s?` (default 30, **max 60**; `0` means return immediately) | `timeout_s == 0` calls `Events().Since`. Otherwise `Events().Wait(WaitFilter)` under a context timeout, which also honours the request context. |
| 10 | `redfish_map` | `job_id` | `Kernel.RedfishMap` |
| 11 | `redfish_request` | `job_id`, `action` (`request\|wait_task\|rotate_password\|push_firmware`), plus per action: **request:** `method`, `path` (`/redfish/...`), `headers?`, `body?`. **wait_task:** `task_uri`, `bmc_reboot_expected?`, `timeout_s?`. **rotate_password:** `generate?` (default true) or `from_secret?` (blob id), `length?`. **push_firmware:** `blob_id`, `targets?` | `Kernel.RedfishRequest` / `RedfishWaitTask` / `RotatePassword` / `PushFirmware` |
| 12 | `blob_stage` | `action` (`fetch\|pull_oci\|expose`), `job_id`, plus per action: **fetch:** `source`, `sha256?`, `filename?`. **pull_oci:** `image_ref`. **expose:** `blob_id`, `filename?` | `Kernel.BlobFetch` / `BlobPullOCI` / `BlobExpose` |
| 13 | `media_manage` | `action` (`compose_iso\|insert\|eject`), `job_id`, plus per action: **compose_iso:** `base` (`shoal-live\|empty\|<blob_id>`), `overlays?` ([{`iso_path`, `blob_id?`, `inline_text?`}]), `volume_label?`. **insert:** `image_url`, `boot_once?`. **eject:** none | `Kernel.ComposeISO` / `MediaInsert` / `MediaEject` |
| 14 | `guest_boot_live` | `job_id`, `overlays?` (same shape as above), `serial_target?`, `timeout?` (Go duration string) | `Kernel.GuestBootLive(GuestBootLiveRequest)` |
| 15 | `guest_rpc` | `job_id`, `action` (`exec\|stream_image\|put_file\|get_file`), `serial_target?`, `timeout?`, plus per action: **exec:** `command`, `args?`, `env?`, `container_tar?`, `firmware_flash?` (bool). **stream_image:** `source`, `target`. **put_file:** `path`, `content_base64`, `mode?`. **get_file:** `path`, `max_bytes?` | `Kernel.CallGuestRPC(agent.GuestRPCRequest{Method: action, ID: <server-generated>, ...}, firmwareFlash, serialTarget)`. `ping` and `inband_check` are not exposed; in-band checks go through `verify`. |
| 16 | `verify` | `job_id`, `action` (`bmc_hygiene\|redfish\|inband\|boot_evidence`), plus per action: **redfish:** `path`, `expect` (object of string → string). **inband:** `checks` ([`InbandCheckSpec`]), `serial_target?`. **boot_evidence:** `scheme?`, `sol_pattern?`, `params?`. **bmc_hygiene:** none | `Kernel.VerifyBMCHygiene` / `VerifyRedfish` / `VerifyInband` / `VerifyBootEvidence` |

Per-action fields that do not belong to the selected action are rejected with `invalid_argument`.
