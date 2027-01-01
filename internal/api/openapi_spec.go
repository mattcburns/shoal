// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/doctor"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
	"github.com/mattcburns/shoal/internal/primitives/trustbundle"
)

func openAPIOperations() []OperationSpec {
	return []OperationSpec{
		{Method: http.MethodGet, Path: "/healthz", OperationID: "healthz", Summary: "Liveness check", Tags: []string{"system"}, Public: true},
		{Method: http.MethodGet, Path: "/readyz", OperationID: "readyz", Summary: "Readiness and drain status", Tags: []string{"system"}, Public: true},
		{Method: http.MethodGet, Path: "/metrics", OperationID: "metrics", Summary: "Prometheus metrics scrape endpoint", Tags: []string{"system"}, ContentType: "text/plain", Permission: auth.PermMetricsRead},
		{Method: http.MethodGet, Path: "/v1/guide", OperationID: "guideGet", Summary: "Agent guide context loader", Tags: []string{"meta"}, QueryParams: []ParamSpec{{Name: "format", Description: "json or markdown"}}},
		{Method: http.MethodGet, Path: "/v1/openapi.json", OperationID: "openAPIGet", Summary: "OpenAPI 3.1.0 specification document", Tags: []string{"meta"}, ContentType: "application/openapi+json", Primitive: "openapi.get"},
		{Method: http.MethodGet, Path: "/v1/primitives", OperationID: "primitivesList", Summary: "List kernel primitives", Tags: []string{"meta"}, QueryParams: []ParamSpec{{Name: "group"}}},
		{Method: http.MethodGet, Path: "/v1/primitives/{name}", OperationID: "primitivesDescribe", Summary: "Describe kernel primitive", Tags: []string{"meta"}, ResponseType: primitives.PrimitiveSpec{}},

		{Method: http.MethodGet, Path: "/v1/admin/doctor", OperationID: "adminDoctor", Summary: "Run preflight and live operational diagnostics", Tags: []string{"admin"}, Primitive: "doctor.check", ResponseType: doctor.Report{}, QueryParams: []ParamSpec{{Name: "category", Description: "Comma-separated categories"}, {Name: "probe_bmcs", SchemaType: "boolean"}}},
		{Method: http.MethodPost, Path: "/v1/admin/drain", OperationID: "adminDrain", Summary: "Enter graceful drain mode", Tags: []string{"admin"}, Actionless: true},
		{Method: http.MethodPost, Path: "/v1/admin/db/backup", OperationID: "adminDBBackup", Summary: "Online SQLite backup inside SHOAL_BACKUP_DIR", Tags: []string{"admin"}, RequestType: dbBackupRequest{}},

		{Method: http.MethodGet, Path: "/v1/audit", OperationID: "auditQuery", Summary: "Query append-only audit log", Tags: []string{"audit"}, ResponseType: audit.QueryPage{}, QueryParams: []ParamSpec{{Name: "limit", SchemaType: "integer"}, {Name: "cursor"}, {Name: "device_id"}, {Name: "principal_id"}, {Name: "action"}, {Name: "decision"}, {Name: "since"}, {Name: "until"}}},

		{Method: http.MethodGet, Path: "/v1/auth/whoami", OperationID: "authWhoami", Summary: "Inspect current authenticated principal", Tags: []string{"auth"}},
		{Method: http.MethodGet, Path: "/v1/auth/keys", OperationID: "authKeyList", Summary: "List API keys", Tags: []string{"auth"}},
		{Method: http.MethodPost, Path: "/v1/auth/keys", OperationID: "authKeyCreate", Summary: "Create scoped API key", Tags: []string{"auth"}, StatusCode: http.StatusCreated, RequestType: auth.CreateKeyInput{}, ResponseType: auth.CreateKeyResult{}},
		{Method: http.MethodGet, Path: "/v1/auth/keys/{id}", OperationID: "authKeyGet", Summary: "Get API key metadata", Tags: []string{"auth"}, ResponseType: auth.APIKeyView{}},
		{Method: http.MethodPut, Path: "/v1/auth/keys/{id}", OperationID: "authKeyUpdate", Summary: "Update API key", Tags: []string{"auth"}, RequestType: auth.UpdateKeyInput{}, ResponseType: auth.APIKeyView{}},
		{Method: http.MethodDelete, Path: "/v1/auth/keys/{id}", OperationID: "authKeyDelete", Summary: "Delete API key", Tags: []string{"auth"}},
		{Method: http.MethodPost, Path: "/v1/auth/keys/{id}/revoke", OperationID: "authKeyRevoke", Summary: "Revoke API key", Tags: []string{"auth"}, Actionless: true},
		{Method: http.MethodGet, Path: "/v1/auth/roles", OperationID: "authRoleList", Summary: "List RBAC roles", Tags: []string{"auth"}},
		{Method: http.MethodPost, Path: "/v1/auth/roles", OperationID: "authRoleCreate", Summary: "Create custom RBAC role", Tags: []string{"auth"}, StatusCode: http.StatusCreated, RequestType: auth.Role{}, ResponseType: auth.Role{}},
		{Method: http.MethodGet, Path: "/v1/auth/roles/{id}", OperationID: "authRoleGet", Summary: "Get RBAC role", Tags: []string{"auth"}, ResponseType: auth.Role{}},
		{Method: http.MethodPut, Path: "/v1/auth/roles/{id}", OperationID: "authRolePut", Summary: "Upsert custom RBAC role", Tags: []string{"auth"}, RequestType: auth.Role{}, ResponseType: auth.Role{}},
		{Method: http.MethodDelete, Path: "/v1/auth/roles/{id}", OperationID: "authRoleDelete", Summary: "Delete custom RBAC role", Tags: []string{"auth"}},
		{Method: http.MethodGet, Path: "/v1/auth/oidc-mappings", OperationID: "authOIDCList", Summary: "List OIDC role mappings", Tags: []string{"auth"}},
		{Method: http.MethodPost, Path: "/v1/auth/oidc-mappings", OperationID: "authOIDCCreate", Summary: "Create OIDC role mapping", Tags: []string{"auth"}, StatusCode: http.StatusCreated, RequestType: auth.OIDCMapping{}, ResponseType: auth.OIDCMapping{}},
		{Method: http.MethodGet, Path: "/v1/auth/oidc-mappings/{id}", OperationID: "authOIDCGet", Summary: "Get OIDC role mapping", Tags: []string{"auth"}, ResponseType: auth.OIDCMapping{}},
		{Method: http.MethodPut, Path: "/v1/auth/oidc-mappings/{id}", OperationID: "authOIDCPut", Summary: "Upsert OIDC role mapping", Tags: []string{"auth"}, RequestType: auth.OIDCMapping{}, ResponseType: auth.OIDCMapping{}},
		{Method: http.MethodDelete, Path: "/v1/auth/oidc-mappings/{id}", OperationID: "authOIDCDelete", Summary: "Delete OIDC role mapping", Tags: []string{"auth"}},

		{Method: http.MethodPost, Path: "/v1/discover/ingest", OperationID: "discoverIngest", Summary: "Deterministically ingest asset metadata", Tags: []string{"discover"}, RequestType: models.RawAssetInput{}, ResponseType: models.DeviceIdentity{}, ErrorCodes: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity}},

		{Method: http.MethodGet, Path: "/v1/devices", OperationID: "deviceList", Summary: "List managed devices", Tags: []string{"devices"}, QueryParams: []ParamSpec{{Name: "limit", SchemaType: "integer"}, {Name: "cursor"}, {Name: "label"}}},
		{Method: http.MethodPost, Path: "/v1/devices", OperationID: "deviceCreate", Summary: "Upsert managed device", Tags: []string{"devices"}, RequestType: models.DeviceIdentity{}, ResponseType: models.DeviceIdentity{}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}", OperationID: "deviceGet", Summary: "Get device identity", Tags: []string{"devices"}, ResponseType: models.DeviceIdentity{}},
		{Method: http.MethodDelete, Path: "/v1/devices/{id}", OperationID: "deviceDelete", Summary: "Delete device", Tags: []string{"devices"}},
		{Method: http.MethodPatch, Path: "/v1/devices/{id}/state", OperationID: "devicePatchState", Summary: "Update device lifecycle or maintenance state", Tags: []string{"devices"}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/status", OperationID: "deviceStatus", Summary: "Get aggregated device status", Tags: []string{"observe"}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/events", OperationID: "deviceEvents", Summary: "List device SEL events", Tags: []string{"observe"}, QueryParams: []ParamSpec{{Name: "since"}, {Name: "limit", SchemaType: "integer"}}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/jobs", OperationID: "deviceJobs", Summary: "List jobs for device", Tags: []string{"observe"}, QueryParams: []ParamSpec{{Name: "state"}, {Name: "limit", SchemaType: "integer"}, {Name: "cursor"}}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/sensors", OperationID: "deviceSensors", Summary: "List cached device sensor readings", Tags: []string{"observe"}, QueryParams: []ParamSpec{{Name: "since"}, {Name: "limit", SchemaType: "integer"}}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/firmware", OperationID: "deviceFirmware", Summary: "List cached device firmware inventory", Tags: []string{"observe"}, QueryParams: []ParamSpec{{Name: "limit", SchemaType: "integer"}}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/bios", OperationID: "deviceBIOS", Summary: "Get cached BIOS inventory snapshot", Tags: []string{"observe"}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/storage", OperationID: "deviceStorage", Summary: "Get cached storage inventory snapshot", Tags: []string{"observe"}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/network", OperationID: "deviceNetwork", Summary: "Get cached network inventory snapshot", Tags: []string{"observe"}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/bmc", OperationID: "deviceBMC", Summary: "Get cached BMC inventory snapshot", Tags: []string{"observe"}},
		{Method: http.MethodPost, Path: "/v1/devices/{id}/power", OperationID: "devicePower", Summary: "Execute host power action", Tags: []string{"observe"}, RequestType: DevicePowerRequest{}, ResponseType: DevicePowerResult{}},
		{Method: http.MethodPost, Path: "/v1/devices/{id}/poll", OperationID: "devicePoll", Summary: "Trigger on-demand BMC poll", Tags: []string{"observe"}, RequestType: DevicePollRequest{}, ResponseType: DevicePollResult{}},
		{Method: http.MethodGet, Path: "/v1/devices/{id}/credentials", OperationID: "deviceCredentialsGet", Summary: "Get device credential metadata (never plaintext password)", Tags: []string{"devices"}, ResponseType: DeviceCredentialsView{}},
		{Method: http.MethodPut, Path: "/v1/devices/{id}/credentials", OperationID: "deviceCredentialsPut", Summary: "Update device credentials", Tags: []string{"devices"}, RequestType: DeviceCredentialsPut{}, ResponseType: DeviceCredentialsView{}},

		{Method: http.MethodGet, Path: "/v1/events/since", OperationID: "eventsSince", Summary: "Read events after sequence number", Tags: []string{"events"}, QueryParams: []ParamSpec{{Name: "after_seq", SchemaType: "integer"}, {Name: "job_id"}, {Name: "device_id"}, {Name: "limit", SchemaType: "integer"}}},
		{Method: http.MethodGet, Path: "/v1/events/wait", OperationID: "eventsWait", Summary: "Long-poll for events after sequence number", Tags: []string{"events"}, QueryParams: []ParamSpec{{Name: "after_seq", SchemaType: "integer"}, {Name: "timeout"}, {Name: "job_id"}, {Name: "device_id"}, {Name: "types"}}},
		{Method: http.MethodGet, Path: "/v1/events/history", OperationID: "eventsHistory", Summary: "Read historical events", Tags: []string{"events"}, QueryParams: []ParamSpec{{Name: "job_id"}, {Name: "device_id"}, {Name: "limit", SchemaType: "integer"}}},

		{Method: http.MethodGet, Path: "/v1/agent/jobs", OperationID: "jobList", Summary: "List agent jobs", Tags: []string{"jobs"}, QueryParams: []ParamSpec{{Name: "device_id"}, {Name: "limit", SchemaType: "integer"}, {Name: "cursor"}}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs", OperationID: "jobStart", Summary: "Start leased agent job", Tags: []string{"jobs"}, RequestType: primitives.StartJobInput{}, ResponseType: primitives.StartJobResult{}},
		{Method: http.MethodGet, Path: "/v1/agent/jobs/{id}", OperationID: "jobGet", Summary: "Get agent job status", Tags: []string{"jobs"}, ResponseType: primitives.AgentJob{}},
		{Method: http.MethodGet, Path: "/v1/agent/jobs/{id}/trace", OperationID: "jobTrace", Summary: "Get W3C trace spans for job", Tags: []string{"jobs"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/complete", OperationID: "jobComplete", Summary: "Complete job and release lease", Tags: []string{"jobs"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/cancel", OperationID: "jobCancel", Summary: "Cancel job and clean up resources", Tags: []string{"jobs"}, Actionless: true},
		{Method: http.MethodPut, Path: "/v1/agent/jobs/{id}/plan", OperationID: "jobPlanSet", Summary: "Set dynamic plan ledger", Tags: []string{"jobs"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/plan/checkpoint", OperationID: "jobPlanCheckpoint", Summary: "Checkpoint plan task", Tags: []string{"jobs"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/plan/pause", OperationID: "jobPlanPause", Summary: "Pause job for approval", Tags: []string{"jobs"}},

		{Method: http.MethodGet, Path: "/v1/agent/jobs/{id}/redfish/map", OperationID: "redfishMap", Summary: "Discover Redfish endpoint map", Tags: []string{"redfish"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/request", OperationID: "redfishRequest", Summary: "Execute leased Redfish HTTP request", Tags: []string{"redfish"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/power", OperationID: "redfishPower", Summary: "Execute leased host power action", Tags: []string{"redfish"}, Capability: auth.CapDisruptive, RequestType: primitives.RedfishPowerRequest{}, ResponseType: primitives.RedfishPowerResult{}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/boot-override", OperationID: "redfishBootOverride", Summary: "Set or clear leased Redfish boot override", Tags: []string{"redfish"}, Capability: auth.CapDisruptive, RequestType: primitives.RedfishBootOverrideRequest{}, ResponseType: primitives.RedfishBootOverrideResult{}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/wait-task", OperationID: "redfishWaitTask", Summary: "Wait for Redfish task completion", Tags: []string{"redfish"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/rotate-password", OperationID: "redfishRotatePassword", Summary: "Rotate BMC account password", Tags: []string{"redfish"}, Capability: auth.CapBMCAuthMutation, RequestType: primitives.RedfishRotatePasswordRequest{}, ResponseType: primitives.RedfishRotatePasswordResult{}},
		{Method: http.MethodGet, Path: "/v1/agent/jobs/{id}/redfish/cert", OperationID: "redfishCertInspect", Summary: "Inspect BMC HTTPS TLS certificate and Redfish cert collection", Tags: []string{"redfish"}, Primitive: "redfish.cert.inspect", ResponseType: primitives.RedfishCertInspectResult{}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/cert/csr", OperationID: "redfishCertCSR", Summary: "Generate BMC HTTPS TLS CSR via Redfish CertificateService", Tags: []string{"redfish"}, Primitive: "redfish.cert.csr", Capability: auth.CapBMCAuthMutation, Permission: auth.PermDeviceAuthWrite, RequestType: primitives.RedfishCertCSRRequest{}, ResponseType: primitives.RedfishCertCSRResult{}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/cert/install", OperationID: "redfishCertInstall", Summary: "Install signed BMC HTTPS TLS certificate", Tags: []string{"redfish"}, Primitive: "redfish.cert.install", Capability: auth.CapBMCAuthMutation, Permission: auth.PermDeviceAuthWrite, RequestType: primitives.RedfishCertInstallRequest{}, ResponseType: primitives.RedfishCertInstallResult{}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/push-firmware", OperationID: "redfishPushFirmware", Summary: "Stream cached firmware blob to Redfish push URI", Tags: []string{"redfish"}, RequestType: primitives.RedfishPushFirmwareRequest{}, ResponseType: primitives.RedfishPushFirmwareResult{}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/secure-boot", OperationID: "redfishSecureBoot", Summary: "Inspect or mutate UEFI Secure Boot state", Tags: []string{"security"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/redfish/sanitize", OperationID: "redfishSanitize", Summary: "Execute OOB Redfish drive or OEM sanitization", Tags: []string{"security"}, Capability: auth.CapSanitize},

		{Method: http.MethodGet, Path: "/v1/agent/blobs", OperationID: "blobList", Summary: "List cached blobs", Tags: []string{"blobs"}},
		{Method: http.MethodPost, Path: "/v1/agent/blobs/put", OperationID: "blobPut", Summary: "Upload disk or RAM-only secret blob", Tags: []string{"blobs"}, ResponseType: blobstore.Meta{}},
		{Method: http.MethodPost, Path: "/v1/agent/blobs/fetch", OperationID: "blobFetch", Summary: "Fetch remote URL into blob store", Tags: []string{"blobs"}, RequestType: blobstore.FetchRequest{}, ResponseType: blobstore.Meta{}},
		{Method: http.MethodPost, Path: "/v1/agent/blobs/pull-oci", OperationID: "blobPullOCI", Summary: "Pull OCI container image into blob store", Tags: []string{"blobs"}, ResponseType: blobstore.Meta{}},
		{Method: http.MethodGet, Path: "/v1/agent/blobs/{id}/inspect-iso", OperationID: "blobInspectISO", Summary: "Inspect ISO9660/UDF structure", Tags: []string{"blobs"}},
		{Method: http.MethodDelete, Path: "/v1/agent/blobs/{id}", OperationID: "blobEvict", Summary: "Evict cached blob", Tags: []string{"blobs"}},
		{Method: http.MethodPost, Path: "/v1/agent/blobs/expose", OperationID: "blobExpose", Summary: "Expose blob via capability token URL", Tags: []string{"blobs"}, ResponseType: blobstore.Exposure{}},

		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/media/compose-iso", OperationID: "mediaComposeISO", Summary: "Compose zero-copy VirtualISO overlay", Tags: []string{"media"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/media/insert", OperationID: "mediaInsert", Summary: "Insert VirtualMedia ISO", Tags: []string{"media"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/media/eject", OperationID: "mediaEject", Summary: "Eject VirtualMedia ISO", Tags: []string{"media"}, Actionless: true},

		{Method: http.MethodGet, Path: "/v1/agent/jobs/{id}/console/read", OperationID: "consoleRead", Summary: "Read buffered SOL output", Tags: []string{"console"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/console/expect", OperationID: "consoleExpect", Summary: "Wait for SOL pattern match", Tags: []string{"console"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/console/send", OperationID: "consoleSend", Summary: "Send bytes or keystrokes over SOL", Tags: []string{"console"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/console/screenshot", OperationID: "consoleScreenshot", Summary: "Capture Redfish KVM screenshot", Tags: []string{"console"}},

		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/guest/boot-live", OperationID: "guestBootLive", Summary: "Boot shoal-live image with shoal-guestd", Tags: []string{"guest"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/guest/rpc", OperationID: "guestRPC", Summary: "Send RPC command to shoal-guestd", Tags: []string{"guest"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/guest/sanitize", OperationID: "guestSanitize", Summary: "Run in-band NIST SP 800-88 sanitization", Tags: []string{"security"}, Capability: auth.CapSanitize},

		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/verify/bmc-hygiene", OperationID: "verifyBMCHygiene", Summary: "Verify BMC hygiene state", Tags: []string{"verify"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/verify/redfish", OperationID: "verifyRedfish", Summary: "Verify Redfish assertion", Tags: []string{"verify"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/verify/inband", OperationID: "verifyInband", Summary: "Verify in-band guest check", Tags: []string{"verify"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/verify/boot-evidence", OperationID: "verifyBootEvidence", Summary: "Verify boot evidence", Tags: []string{"verify"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/verify/confidential-compute", OperationID: "verifyConfidentialCompute", Summary: "Verify confidential computing receipt", Tags: []string{"security"}},

		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/attest/tpm", OperationID: "attestTPM", Summary: "Perform TPM 2.0 measured-boot attestation", Tags: []string{"security"}, ResponseType: attest.Receipt{}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/cc/configure", OperationID: "ccConfigure", Summary: "Configure confidential computing BIOS attributes", Tags: []string{"security"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/cc/probe", OperationID: "ccProbe", Summary: "Probe confidential computing capabilities", Tags: []string{"security"}},
		{Method: http.MethodPost, Path: "/v1/agent/jobs/{id}/cc/attest", OperationID: "ccAttest", Summary: "Collect confidential computing attestation", Tags: []string{"security"}},

		{Method: http.MethodGet, Path: "/v1/agent/jobs/{id}/guidance", OperationID: "guidanceForJob", Summary: "Match guidance entries for job", Tags: []string{"guidance"}},
		{Method: http.MethodGet, Path: "/v1/agent/guidance", OperationID: "guidanceSearch", Summary: "Search guidance store", Tags: []string{"guidance"}},
		{Method: http.MethodGet, Path: "/v1/agent/guidance/{id}", OperationID: "guidanceGet", Summary: "Get guidance entry", Tags: []string{"guidance"}},
		{Method: http.MethodPost, Path: "/v1/agent/guidance", OperationID: "guidanceSave", Summary: "Save local guidance entry", Tags: []string{"guidance"}},
		{Method: http.MethodDelete, Path: "/v1/agent/guidance/{id}", OperationID: "guidanceDelete", Summary: "Delete local guidance entry", Tags: []string{"guidance"}},
		{Method: http.MethodPost, Path: "/v1/agent/guidance/{id}/feedback", OperationID: "guidanceFeedback", Summary: "Record guidance feedback", Tags: []string{"guidance"}},

		{Method: http.MethodGet, Path: "/v1/agent/scripts/schema", OperationID: "scriptSchema", Summary: "Get operator script JSON schema", Tags: []string{"scripts"}},
		{Method: http.MethodGet, Path: "/v1/agent/scripts", OperationID: "scriptList", Summary: "List operator scripts", Tags: []string{"scripts"}},
		{Method: http.MethodPost, Path: "/v1/agent/scripts", OperationID: "scriptSave", Summary: "Save local operator script", Tags: []string{"scripts"}},
		{Method: http.MethodPost, Path: "/v1/agent/scripts/validate", OperationID: "scriptValidate", Summary: "Validate operator script", Tags: []string{"scripts"}},
		{Method: http.MethodGet, Path: "/v1/agent/scripts/{id}", OperationID: "scriptGet", Summary: "Get operator script package", Tags: []string{"scripts"}},
		{Method: http.MethodDelete, Path: "/v1/agent/scripts/{id}", OperationID: "scriptDelete", Summary: "Delete local operator script", Tags: []string{"scripts"}},
		{Method: http.MethodPost, Path: "/v1/agent/scripts/{id}/run", OperationID: "scriptRun", Summary: "Run operator script", Tags: []string{"scripts"}},

		{Method: http.MethodGet, Path: "/v1/agent/bundles/schema", OperationID: "bundleSchema", Summary: "Get bundle manifest JSON schema", Tags: []string{"bundles"}},
		{Method: http.MethodGet, Path: "/v1/agent/bundles", OperationID: "bundleList", Summary: "List installed content bundles", Tags: []string{"bundles"}},
		{Method: http.MethodGet, Path: "/v1/agent/bundles/export", OperationID: "bundleExport", Summary: "Export local content as tar.gz bundle", Tags: []string{"bundles"}, ContentType: "application/gzip"},
		{Method: http.MethodPost, Path: "/v1/agent/bundles/import", OperationID: "bundleImport", Summary: "Import content bundle archive", Tags: []string{"bundles"}},
		{Method: http.MethodDelete, Path: "/v1/agent/bundles/{ref}", OperationID: "bundleRemove", Summary: "Remove installed content bundle", Tags: []string{"bundles"}},

		{Method: http.MethodGet, Path: "/v1/agent/vendors/schema", OperationID: "vendorSchema", Summary: "Get vendor profile JSON schema", Tags: []string{"vendors"}},
		{Method: http.MethodGet, Path: "/v1/agent/vendors", OperationID: "vendorList", Summary: "List vendor profiles", Tags: []string{"vendors"}},
		{Method: http.MethodPost, Path: "/v1/agent/vendors", OperationID: "vendorCreate", Summary: "Create local vendor profile", Tags: []string{"vendors"}, RequestType: profiles.Profile{}, ResponseType: profiles.Record{}},
		{Method: http.MethodPost, Path: "/v1/agent/vendors/validate", OperationID: "vendorValidate", Summary: "Validate vendor profile JSON", Tags: []string{"vendors"}, RequestType: profiles.Profile{}},
		{Method: http.MethodPost, Path: "/v1/agent/vendors/match", OperationID: "vendorMatch", Summary: "Match Redfish fingerprint to vendor profile", Tags: []string{"vendors"}, RequestType: profiles.Fingerprint{}, ResponseType: profiles.MatchResult{}},
		{Method: http.MethodGet, Path: "/v1/agent/vendors/{id}", OperationID: "vendorGet", Summary: "Get vendor profile", Tags: []string{"vendors"}, ResponseType: profiles.Record{}},
		{Method: http.MethodPut, Path: "/v1/agent/vendors/{id}", OperationID: "vendorPut", Summary: "Upsert local vendor profile", Tags: []string{"vendors"}, RequestType: profiles.Profile{}, ResponseType: profiles.Record{}},
		{Method: http.MethodDelete, Path: "/v1/agent/vendors/{id}", OperationID: "vendorDelete", Summary: "Delete local vendor profile", Tags: []string{"vendors"}, ResponseType: profiles.DeleteResult{}},

		{Method: http.MethodGet, Path: "/v1/security/signing-key", OperationID: "securitySigningKey", Summary: "Get ML-DSA receipt signing public key", Tags: []string{"security"}},
		{Method: http.MethodPost, Path: "/v1/security/rotations", OperationID: "rotationCreate", Summary: "Create and start a bulk BMC password/TLS rotation run", Tags: []string{"security"}, StatusCode: http.StatusAccepted, Permission: auth.PermDeviceAuthWrite, Capability: auth.CapBMCAuthMutation, RequestType: primitives.CreateRotationRequest{}, ResponseType: primitives.RotationRunSummary{}},
		{Method: http.MethodGet, Path: "/v1/security/rotations", OperationID: "rotationList", Summary: "List bulk rotation runs", Tags: []string{"security"}, Primitive: "rotate.list", ResponseType: primitives.RotationRunPage{}, QueryParams: []ParamSpec{{Name: "state"}, {Name: "kind"}, {Name: "mode"}, {Name: "limit", SchemaType: "integer"}, {Name: "cursor"}}},
		{Method: http.MethodGet, Path: "/v1/security/rotations/{id}", OperationID: "rotationGet", Summary: "Get bulk rotation run summary", Tags: []string{"security"}, Primitive: "rotate.get", ResponseType: primitives.RotationRunSummary{}},
		{Method: http.MethodGet, Path: "/v1/security/rotations/{id}/items", OperationID: "rotationItemsList", Summary: "List per-device items for a bulk rotation run", Tags: []string{"security"}, Primitive: "rotate.items", ResponseType: primitives.RotationItemPage{}, QueryParams: []ParamSpec{{Name: "state"}, {Name: "limit", SchemaType: "integer"}, {Name: "cursor"}}},
		{Method: http.MethodPost, Path: "/v1/security/rotations/{id}/pause", OperationID: "rotationPause", Summary: "Pause a running bulk rotation run", Tags: []string{"security"}, Primitive: "rotate.pause", Permission: auth.PermDeviceAuthWrite, Capability: auth.CapBMCAuthMutation, Actionless: true, ResponseType: primitives.RotationRunSummary{}},
		{Method: http.MethodPost, Path: "/v1/security/rotations/{id}/resume", OperationID: "rotationResume", Summary: "Resume a paused bulk rotation run", Tags: []string{"security"}, Primitive: "rotate.resume", Permission: auth.PermDeviceAuthWrite, Capability: auth.CapBMCAuthMutation, Actionless: true, StatusCode: http.StatusAccepted, ResponseType: primitives.RotationRunSummary{}},
		{Method: http.MethodPost, Path: "/v1/security/rotations/{id}/cancel", OperationID: "rotationCancel", Summary: "Cancel a bulk rotation run", Tags: []string{"security"}, Primitive: "rotate.cancel", Permission: auth.PermDeviceAuthWrite, Capability: auth.CapBMCAuthMutation, Actionless: true, ResponseType: primitives.RotationRunSummary{}},
		{Method: http.MethodPost, Path: "/v1/security/rotations/{id}/retry", OperationID: "rotationRetry", Summary: "Explicitly retry failed, offline, or deferred rotation items", Tags: []string{"security"}, Primitive: "rotate.retry", Permission: auth.PermDeviceAuthWrite, Capability: auth.CapBMCAuthMutation, StatusCode: http.StatusAccepted, RequestType: rotationRetryRequest{}, ResponseType: primitives.RotationRunSummary{}},
		{Method: http.MethodDelete, Path: "/v1/security/rotations/{id}", OperationID: "rotationDelete", Summary: "Delete a terminal bulk rotation run", Tags: []string{"security"}, Primitive: "rotate.delete", Permission: auth.PermDeviceAuthWrite, Capability: auth.CapBMCAuthMutation},
		{Method: http.MethodGet, Path: "/v1/attest/policies", OperationID: "attestPoliciesList", Summary: "List attestation policies", Tags: []string{"security"}},
		{Method: http.MethodPost, Path: "/v1/attest/policies", OperationID: "attestPoliciesCreate", Summary: "Create attestation policy", Tags: []string{"security"}, RequestType: attest.Policy{}, ResponseType: attest.Policy{}},
		{Method: http.MethodGet, Path: "/v1/attest/policies/{id}", OperationID: "attestPolicyGet", Summary: "Get attestation policy", Tags: []string{"security"}, ResponseType: attest.Policy{}},
		{Method: http.MethodPut, Path: "/v1/attest/policies/{id}", OperationID: "attestPolicyPut", Summary: "Upsert attestation policy", Tags: []string{"security"}, RequestType: attest.Policy{}, ResponseType: attest.Policy{}},
		{Method: http.MethodDelete, Path: "/v1/attest/policies/{id}", OperationID: "attestPolicyDelete", Summary: "Delete attestation policy", Tags: []string{"security"}},
		{Method: http.MethodGet, Path: "/v1/attest/receipts", OperationID: "attestReceiptsList", Summary: "List attestation receipts", Tags: []string{"security"}, QueryParams: []ParamSpec{{Name: "device_id"}, {Name: "job_id"}, {Name: "limit", SchemaType: "integer"}, {Name: "cursor"}}},
		{Method: http.MethodGet, Path: "/v1/attest/receipts/{id}", OperationID: "attestReceiptGet", Summary: "Get attestation receipt", Tags: []string{"security"}, ResponseType: attest.Receipt{}},
		{Method: http.MethodGet, Path: "/v1/sanitization/certificates", OperationID: "sanitizationCertsList", Summary: "List NIST SP 800-88 sanitization certificates", Tags: []string{"security"}, QueryParams: []ParamSpec{{Name: "device_id"}, {Name: "job_id"}, {Name: "limit", SchemaType: "integer"}, {Name: "cursor"}}},
		{Method: http.MethodGet, Path: "/v1/sanitization/certificates/{id}", OperationID: "sanitizationCertGet", Summary: "Get sanitization certificate", Tags: []string{"security"}, ResponseType: sanitize.Certificate{}},

		{Method: http.MethodGet, Path: "/v1/agent/trust-bundles", OperationID: "trustBundlesList", Summary: "List offline hardware trust bundles", Tags: []string{"security"}},
		{Method: http.MethodPost, Path: "/v1/agent/trust-bundles", OperationID: "trustBundlesImport", Summary: "Import hardware trust bundle", Tags: []string{"security"}, RequestType: trustbundle.PutInput{}, ResponseType: trustbundle.Info{}},
		{Method: http.MethodPost, Path: "/v1/agent/trust-bundles/verify", OperationID: "trustBundleVerify", Summary: "Verify trust bundle material", Tags: []string{"security"}, ResponseType: trustbundle.VerifyResult{}},
		{Method: http.MethodGet, Path: "/v1/agent/trust-bundles/{id}", OperationID: "trustBundleGet", Summary: "Get trust bundle metadata", Tags: []string{"security"}, ResponseType: trustbundle.Info{}},
		{Method: http.MethodPut, Path: "/v1/agent/trust-bundles/{id}", OperationID: "trustBundlePut", Summary: "Update trust bundle", Tags: []string{"security"}, RequestType: trustbundle.PutInput{}, ResponseType: trustbundle.Info{}},
		{Method: http.MethodDelete, Path: "/v1/agent/trust-bundles/{id}", OperationID: "trustBundleDelete", Summary: "Delete trust bundle", Tags: []string{"security"}},
		{Method: http.MethodGet, Path: "/v1/agent/trust-bundles/{id}/export", OperationID: "trustBundleExport", Summary: "Export trust bundle archive", Tags: []string{"security"}, ContentType: "application/gzip"},

		{Method: http.MethodGet, Path: "/v1/boot/ipxe", OperationID: "bootIPXE", Summary: "Generate iPXE boot script", Tags: []string{"boot"}, ContentType: "text/plain", Public: true},
		{Method: http.MethodGet, Path: "/v1/boot/kernel", OperationID: "bootKernel", Summary: "Stream shoal-live kernel", Tags: []string{"boot"}, ContentType: "application/octet-stream", Public: true},
		{Method: http.MethodGet, Path: "/v1/boot/initrd", OperationID: "bootInitrd", Summary: "Stream shoal-live initrd", Tags: []string{"boot"}, ContentType: "application/octet-stream", Public: true},

		{Method: http.MethodPost, Path: "/v1/guest/ready", OperationID: "guestReady", Summary: "Guest bootstrap handshake", Tags: []string{"guest-transport"}, Public: true},
		{Method: http.MethodGet, Path: "/v1/guest/poll", OperationID: "guestPoll", Summary: "Guest RPC long-poll", Tags: []string{"guest-transport"}, Public: true},
		{Method: http.MethodPost, Path: "/v1/guest/rpc/{id}/result", OperationID: "guestRPCResult", Summary: "Submit guest RPC result", Tags: []string{"guest-transport"}, Public: true},
		{Method: http.MethodGet, Path: "/v1/guest/blobs/{blob_id}", OperationID: "guestBlobGet", Summary: "Download job-scoped blob from guest", Tags: []string{"guest-transport"}, ContentType: "application/octet-stream", Public: true},
		{Method: http.MethodPut, Path: "/v1/guest/blobs/{upload_id}", OperationID: "guestBlobPut", Summary: "Upload guest evidence blob", Tags: []string{"guest-transport"}, Public: true},
	}
}
