# Design: Access Control, Scoped RBAC & Auditing

**Status:** Implemented (Phase 3)  
**Related:** [storage-and-secrets.md](./storage-and-secrets.md), [inband-http-transport.md](./inband-http-transport.md), [confidential-computing-and-security.md](./confidential-computing-and-security.md), [mcp-interface.md](./mcp-interface.md)  
**Scope:** Replacing the single all-or-nothing `SHOAL_API_TOKEN` with multi-principal authentication (scoped API keys and pure-Go OIDC/JWT verification), device-label-scoped RBAC enforced uniformly across REST and MCP, and a dedicated append-only audit log—with zero new `go.mod` dependencies.

---

## 1. Motivation

A single shared Bearer token (`SHOAL_API_TOKEN`) cannot distinguish between a CI deployer, a read-only dashboard, a security officer running NIST SP 800-88 sanitization, or an external AI agent. It also prevents scoping callers to specific racks/tenants or attributing sensitive operations (secret rotation, sanitization, attestation verification) to a verified principal.

This design introduces:
1. **Scoped API Keys** (first-class, salted Argon2id hashed on disk, expiring, revocable).
2. **Pure-Go OIDC / JWT Bearer Verification** (stdlib `crypto/rsa`, `crypto/ecdsa`, `crypto/ed25519` against cached JWKS—zero external OIDC SDK dependencies).
3. **Label-Scoped RBAC & Capability Ceilings** enforced uniformly in HTTP middleware and inside `primitives.Kernel`.
4. **Dedicated Append-Only Audit Log** separate from operational `eventlog`, with independent retention and optional webhook/syslog forwarding.

---

## 2. Authentication (`internal/common/auth/`)

### 2.1 Scoped API Keys
- **Key format:** `shoal_ak_<key_id>_<32-byte-base64url-secret>`
  - `key_id` is a short public identifier (e.g., `ak_01j...`) used for fast lookup and audit attribution without logging the secret.
- **Storage:** `auth_keys` in `$SHOAL_DATA_DIR/shoal.db` (mode `0600` on the database files). Stores **only**:
  - `key_id`, `name`, `salt_hex`, `secret_hash_hex`, `roles[]`, `scopes[]`, `expires_at`, `disabled`, `created_at`, `created_by`, `last_used_at`.
  - Plaintext secret is returned **once** at creation and never persisted or logged.
- **Constant-time verification:** Always compare derived Argon2id digests with `crypto/subtle.ConstantTimeCompare`.

### 2.2 Pure-Go OIDC / JWT Bearer Tokens
Verify external IdP tokens (Okta, Keycloak, GitHub Actions OIDC, Dex, Microsoft Entra ID) using Go stdlib only:
- **JWKS discovery & caching:** Fetch `SHOAL_OIDC_JWKS_URL` (or auto-discover via `<SHOAL_OIDC_ISSUER>/.well-known/openid-configuration`). Cache keys in memory; on an unknown `kid`, trigger a rate-limited background/inline refresh (at most once per `30s`) to handle seamless key rotation.
- **Supported algorithms:** `RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512` (`crypto/rsa`, >=2048 bits or >=3072 bits under `cnsa2`), `ES256`, `ES384`, `ES512` (`crypto/ecdsa`), `EdDSA` (`crypto/ed25519`). Explicitly reject `alg: "none"` and HMAC symmetric tokens. `SHOAL_OIDC_ALLOWED_ALGS` restricts accepted algorithms; `SHOAL_TLS_PQC_MODE=cnsa2` defaults to `ES384`/`ES512`/`PS384`/`PS512`/`RS384`/`RS512` (RSA >= 3072).
- **Claim validation:** Strict verification of `iss`, `aud`, `exp`, `nbf` (with small clock skew leeway, default `30s`).
- **Declarative Claim Mapping (`auth_oidc_mappings` in `shoal.db`):** Map OIDC claims (`roles`, `groups`, `sub`, `repository`, `environment`, etc.) to Shoal roles, `device_selector`, and optional capability ceilings.

### 2.3 Bootstrap Compatibility & Fail-Closed Mode
- If `SHOAL_API_TOKEN` is set, it acts as a built-in static bootstrap `admin` principal (`principal_id: "static:api-token"`, `principal_type: "static_token"`).
- If neither `SHOAL_API_TOKEN`, `SHOAL_OIDC_ISSUER`, nor any API keys exist:
  - Default (`SHOAL_AUTH_REQUIRED=false`): explicit local/dev mode (`principal_id: "anonymous:local"`, logs startup warning).
  - Production (`SHOAL_AUTH_REQUIRED=true`): refuses to serve unauthenticated `/v1/*` or `/mcp` requests (fails closed with `401 Unauthorized` or refuses startup if no auth source is configured).

### 2.4 Route Class Isolation
| Path Prefix | Auth Mechanism | Notes |
|---|---|---|
| `/healthz`, `/readyz` | Unauthenticated | Minimal liveness/readiness JSON only |
| `/iso/*` | Unauthenticated (plus capability token for `/iso/blobs/<tok>`) | Consumed directly by BMCs |
| `/v1/boot/*`, `/v1/guest/*` | Single-use bootstrap token (`gtok_...`) → job-scoped `gsess_...` | Separate from operator RBAC ([Phase 4](./inband-http-transport.md)) |
| `/v1/*`, `/mcp`, `/metrics`*, `/debug/pprof/*` | RBAC (`auth.Principal` via API key, OIDC JWT, or `SHOAL_API_TOKEN`) | `/metrics` allows unauthenticated scrape only if `SHOAL_METRICS_PUBLIC=true`; `/debug/pprof/*` is restricted to loopback when auth is disabled |

---

## 3. Scoped RBAC Model

### 3.1 Device Labels
Add `Labels map[string]string` to `DeviceIdentity` in `internal/common/models/models.go` (e.g., `site=iad1`, `rack=r12`, `env=staging`, `tenant=ml-prod`, `confidential=true`).
- Update `POST /v1/devices`, `PATCH /v1/devices/{id}/state` (or `PATCH /v1/devices/{id}`), and `GET /v1/devices?label=k=v` to support full label management and filtering.
- **`device_list` / `device_create` / events / security read scope:** `device_list` (API, CLI, and MCP) automatically filters results to devices matching the caller's `device_selector`. `POST /v1/devices` verifies `device_selector` against both the requested labels and any existing device matching `serial`/`name` (preventing cross-scope hijack). `/v1/events/{since,wait,history}`, `/v1/attest/receipts[/{id}]`, and `/v1/sanitization/certificates[/{id}]` enforce `device_selector` / `AuthorizeDevice` filtering.

### 3.2 Built-In Roles (+ Custom Roles in `shoal.db` `auth_roles`)

| Role | Permitted Operations | Max Job Capability Ceiling |
|---|---|---|
| `viewer` | Read devices, status, events, jobs, traces, guide, primitives, scripts, guidance, vendors, certs, attestation receipts, trust bundles (`security:attest:read`, `security:sanitize:read`) | Read-only (cannot start mutating jobs or call mutating security `POST` endpoints) |
| `operator` | `viewer` + poll, non-destructive power, rescue console/screenshot, non-destructive jobs, guidance feedback | `allow_disruptive` |
| `provisioner` | `operator` + OS provisioning, disk streaming, VirtualISO, script runs, destructive jobs | `allow_disruptive`, `allow_destructive` |
| `security-officer` | `viewer` + attestation verify/policies (`security:attest`), NIST SP 800-88 sanitization (`security:sanitize`), Secure Boot/CC config, BMC password rotation, Trust Bundle CRUD | `allow_disruptive`, `allow_destructive`, `allow_credential_mutation`, `allow_sanitize`, `allow_trust_write` |
| `auditor` | `viewer` + query/export `/v1/audit`, sanitization certificates, attestation receipts (`security:attest:read`, `security:sanitize:read`) | Read-only (no mutating `security:attest` / `security:sanitize`) |
| `admin` | Full access including API keys, roles, OIDC mappings, `/v1/admin/drain`, vendor profiles, bundles | Uncapped |

### 3.3 Scopes & Defense-in-Depth Enforcement
Each API key or OIDC mapping carries one or more `Scope` bindings:
```json
{
  "device_selector": { "site": "iad1", "env": "staging" },
  "max_capabilities": ["allow_disruptive", "allow_destructive"]
}
```
- An empty selector `{}` matches **nothing** (fail closed); `{"*": "*"}` explicitly grants fleet-wide scope.
- **Effective permissions** = union of assigned roles' permissions, bounded by the caller's `max_capabilities` ceiling (if set).
- **Double enforcement:**
  1. HTTP middleware extracts and validates `auth.Principal`, attaches it to `r.Context()`, and checks route-level permission.
  2. `primitives.Kernel` checks `device_selector` against the target device's `Labels` and checks requested job capabilities (`allow_disruptive`, `allow_destructive`, `allow_credential_mutation`, `allow_sanitize`, `allow_trust_write`) against the principal's ceiling. This guarantees REST, CLI-over-HTTP, and `/mcp` share identical security boundaries.

---

## 4. Dedicated Audit Log (`internal/common/audit/`)

The audit log is intentionally **separate** from operational `eventlog` so security/compliance records have independent retention, strict schemas, and dedicated access (`auditor`/`admin`):

- **Storage:** Append-only `audit_log` rows in `$SHOAL_DATA_DIR/shoal.db`. API key `last_used_at` updates are throttled (at most once per minute per key) and persisted to `auth_keys` in `shoal.db`. Audit `resource` and `reason` values are scrubbed with `internal/common/redact.Text` (including URL userinfo/query redaction), and `trace_id`, `device_id`, and `job_id` are populated on both HTTP and MCP records when known.
- **Retention:** `SHOAL_AUDIT_RETENTION_DAYS` (default `365`; `0` disables pruning).
- **Record schema:**
  ```json
  {
    "ts": "2026-12-25T18:30:00Z",
    "audit_id": "aud_01j...",
    "principal_id": "key:ak_ci_deploy",
    "principal_type": "api_key",
    "roles": ["provisioner"],
    "source_ip": "10.0.4.22",
    "surface": "mcp",
    "action": "guest.sanitize",
    "resource": "/v1/agent/jobs/job_123/guest/sanitize",
    "device_id": "srv-r12-04",
    "job_id": "job_123",
    "decision": "allow",
    "status_code": 200,
    "reason": "",
    "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736",
    "warnings": []
  }
  ```
- **What is recorded:** Every auth failure (`401`), RBAC/scope denial (`403`), API/MCP mutation, job start/complete/cancel, credential rotation, sanitization, attestation verdict, trust bundle change, and auth/role CRUD mutation. All sensitive parameters pass through `internal/common/redact`.
- **Optional SIEM forwarding (pure stdlib):**
  - `SHOAL_AUDIT_WEBHOOK_URL` — Async batched HTTP POST JSON forwarder (optional bearer token via `SHOAL_AUDIT_WEBHOOK_TOKEN`).
  - `SHOAL_AUDIT_SYSLOG_ADDR` — RFC 5424 syslog over UDP/TCP/TLS (`net.Dial`).

---

## 5. Configuration (`SHOAL_*`)

| Variable | Default | Description |
|---|---|---|
| `SHOAL_AUTH_REQUIRED` | `false` | Fail closed when no API token, API keys, or OIDC issuer are configured |
| `SHOAL_OIDC_ISSUER` | *(empty)* | OIDC issuer URL (enables JWT Bearer verification and `.well-known` discovery) |
| `SHOAL_OIDC_AUDIENCE` | *(empty)* | Expected JWT `aud` claim |
| `SHOAL_OIDC_JWKS_URL` | *(auto-discovered)* | Override JWKS endpoint URL |
| `SHOAL_OIDC_ROLES_CLAIM` | `roles` | JWT claim name carrying role/group identifiers |
| `SHOAL_OIDC_SCOPE_CLAIM` | *(empty)* | Optional JWT claim carrying device scope tags |
| `SHOAL_OIDC_CA_FILE` | *(empty)* | Custom PEM CA bundle for OIDC issuer/JWKS TLS |
| `SHOAL_OIDC_ALLOWED_ALGS` | *(auto)* | Optional comma-separated allowlist of accepted JWT signing algorithms |
| `SHOAL_AUDIT_RETENTION_DAYS` | `365` | Audit log row retention days in `shoal.db` (`0` disables pruning) |
| `SHOAL_AUDIT_WEBHOOK_URL` | *(empty)* | Optional HTTP endpoint for async SIEM audit forwarding |
| `SHOAL_AUDIT_WEBHOOK_TOKEN` | *(empty)* | Optional Bearer token for `SHOAL_AUDIT_WEBHOOK_URL` |
| `SHOAL_AUDIT_SYSLOG_ADDR` | *(empty)* | Optional RFC 5424 syslog address (`udp://...`, `tcp://...`, `tls://...`) |

---

## 6. Full-Surface Parity (Full CRUD)

### REST API (`/v1/*`)
| Method | Path | Action |
|---|---|---|
| `GET` | `/v1/auth/whoami` | Return active principal identity, roles, scopes, and capability ceilings |
| `GET` / `POST` | `/v1/auth/keys` | List API keys (metadata only) / create API key (returns plaintext once) |
| `GET` / `PUT` / `DELETE` | `/v1/auth/keys/{id}` | Inspect, update (roles/scopes/disabled/expiry), or delete API key |
| `POST` | `/v1/auth/keys/{id}/revoke` | Immediately revoke API key |
| `GET` / `POST` | `/v1/auth/roles` | List builtin + custom roles / create custom role |
| `GET` / `PUT` / `DELETE` | `/v1/auth/roles/{id}` | Inspect, update, or delete custom role |
| `GET` / `POST` | `/v1/auth/oidc-mappings` | List / create OIDC claim-to-role/scope mappings |
| `GET` / `PUT` / `DELETE` | `/v1/auth/oidc-mappings/{id}` | Inspect, update, or delete OIDC mapping |
| `GET` | `/v1/audit` | Query audit log (`?principal=`, `?device=`, `?job=`, `?action=`, `?decision=`, `?since=`, `?until=`, `?limit=`, `?cursor=`) |

### CLI (`shoal auth ...`, `shoal audit ...`)
- `shoal auth whoami [-json]`
- `shoal auth key list | get <id> | create -name <n> -roles <r> [-selector k=v] [-expires <dur>] | update <id> | revoke <id> | delete <id> [-json]`
- `shoal auth role list | get <id> | put -file <path> | delete <id> [-json]`
- `shoal auth oidc-mapping list | get <id> | put -file <path> | delete <id> [-json]`
- `shoal audit query [-principal <p>] [-device <d>] [-action <a>] [-decision allow|deny] [-since <ts>] [-limit <n>] [-cursor <token>] [-json]`

### MCP & `shoal guide`
- Add `whoami` and `audit_query` tools to `internal/api/mcp_tools.go`.
- Filter `device_list` and all job/device reads through the authenticated principal's `device_selector`.
- Register all `auth.*` and `audit.*` specs in `primitives.Catalog()` and update `shoal guide`, `docs/api.md`, `docs/primitives-kernel.md`, and `README.md`.

---

## 7. Implementation Milestones & Verification

1. Add `Labels` to `DeviceIdentity` and label filtering on `/v1/devices`.
2. Build `internal/common/auth/` (scoped API key store, pure-Go OIDC/JWKS verifier, role & scope evaluator, HTTP middleware).
3. Build `internal/common/audit/` (append-only SQLite `audit_log` store in `shoal.db`, retention pruner, optional webhook/syslog forwarders).
4. Wire principal enforcement into `primitives.Kernel` (device label scopes + capability ceilings) and `/mcp`.
5. Expose full CRUD endpoints, CLI verbs, `primitives.Catalog()`, `shoal guide`, and docs.
6. Test RS256/ES256/EdDSA JWT verification + rotation, `alg:none` rejection, expired/revoked API keys, cross-scope `403` denials, audit log redaction, and pass `go run ./scripts/repoaudit` + full test matrix.
