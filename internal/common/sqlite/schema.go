// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

var shoalMigrations = []migration{
	{
		version: 1,
		stmts: []string{
			`CREATE TABLE devices (
				id TEXT PRIMARY KEY,
				serial TEXT,
				lifecycle_state TEXT NOT NULL,
				maintenance_mode INTEGER NOT NULL DEFAULT 0,
				cleanup_pending INTEGER NOT NULL DEFAULT 0,
				updated_at TEXT NOT NULL,
				data_json TEXT NOT NULL
			)`,
			`CREATE UNIQUE INDEX devices_serial ON devices(serial) WHERE serial IS NOT NULL AND serial != ''`,
			`CREATE INDEX devices_name ON devices(json_extract(data_json, '$.name'))`,
			`CREATE TABLE device_labels (
				device_id TEXT NOT NULL,
				key TEXT NOT NULL,
				value TEXT NOT NULL,
				PRIMARY KEY (device_id, key),
				FOREIGN KEY (device_id) REFERENCES devices(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX device_labels_kv ON device_labels(key, value)`,
			`CREATE TABLE jobs (
				id TEXT PRIMARY KEY,
				device_id TEXT NOT NULL,
				state TEXT NOT NULL,
				created_at TEXT NOT NULL,
				idempotency_key TEXT,
				data_json TEXT NOT NULL
			)`,
			`CREATE INDEX jobs_device_state ON jobs(device_id, state)`,
			`CREATE INDEX jobs_state_created ON jobs(state, created_at DESC, id DESC)`,
			`CREATE INDEX jobs_created_at ON jobs(created_at DESC)`,
			`CREATE INDEX jobs_created_id ON jobs(created_at DESC, id DESC)`,
			`CREATE UNIQUE INDEX jobs_device_idempotency_key ON jobs(device_id, idempotency_key) WHERE idempotency_key IS NOT NULL AND idempotency_key != ''`,
			`CREATE TABLE events (
				seq INTEGER PRIMARY KEY AUTOINCREMENT,
				job_id TEXT,
				device_id TEXT,
				ts TEXT NOT NULL,
				data_json TEXT NOT NULL
			)`,
			`CREATE INDEX events_job_seq ON events(job_id, seq)`,
			`CREATE INDEX events_device_seq ON events(device_id, seq)`,
			`CREATE INDEX events_ts ON events(ts)`,
			`CREATE TABLE audit_log (
				id TEXT PRIMARY KEY,
				ts TEXT NOT NULL,
				device_id TEXT,
				principal_id TEXT,
				action TEXT,
				data_json TEXT NOT NULL
			)`,
			`CREATE INDEX audit_log_ts ON audit_log(ts)`,
			`CREATE INDEX audit_log_device_ts ON audit_log(device_id, ts)`,
			`CREATE INDEX audit_log_principal_ts ON audit_log(principal_id, ts)`,
			`CREATE INDEX audit_log_action_ts ON audit_log(action, ts)`,
			`CREATE TABLE auth_keys (
				key_id TEXT PRIMARY KEY,
				disabled INTEGER NOT NULL DEFAULT 0,
				expires_at TEXT,
				data_json TEXT NOT NULL
			)`,
			`CREATE TABLE auth_roles (
				id TEXT PRIMARY KEY,
				data_json TEXT NOT NULL
			)`,
			`CREATE TABLE auth_oidc_mappings (
				id TEXT PRIMARY KEY,
				claim TEXT,
				data_json TEXT NOT NULL
			)`,
			`CREATE TABLE attest_policies (
				id TEXT PRIMARY KEY,
				updated_at TEXT NOT NULL,
				data_json TEXT NOT NULL
			)`,
			`CREATE TABLE attest_receipts (
				receipt_id TEXT PRIMARY KEY,
				device_id TEXT,
				job_id TEXT,
				issued_at TEXT NOT NULL,
				data_json TEXT NOT NULL
			)`,
			`CREATE INDEX attest_receipts_device_issued ON attest_receipts(device_id, issued_at DESC)`,
			`CREATE INDEX attest_receipts_job_issued ON attest_receipts(job_id, issued_at DESC)`,
			`CREATE TABLE sanitization_certs (
				cert_id TEXT PRIMARY KEY,
				device_id TEXT,
				job_id TEXT,
				completed_at TEXT NOT NULL,
				data_json TEXT NOT NULL
			)`,
			`CREATE INDEX sanitization_certs_device_completed ON sanitization_certs(device_id, completed_at DESC)`,
			`CREATE INDEX sanitization_certs_job_completed ON sanitization_certs(job_id, completed_at DESC)`,
		},
	},
	{
		version: 2,
		stmts: []string{
			`CREATE TABLE rotation_runs (
				id TEXT PRIMARY KEY,
				kind TEXT NOT NULL,
				mode TEXT NOT NULL,
				state TEXT NOT NULL,
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL,
				data_json TEXT NOT NULL
			)`,
			`CREATE INDEX rotation_runs_state_created ON rotation_runs(state, created_at DESC, id DESC)`,
			`CREATE INDEX rotation_runs_created_id ON rotation_runs(created_at DESC, id DESC)`,
			`CREATE TABLE rotation_items (
				run_id TEXT NOT NULL,
				device_id TEXT NOT NULL,
				state TEXT NOT NULL,
				attempt_count INTEGER NOT NULL DEFAULT 0,
				updated_at TEXT NOT NULL,
				data_json TEXT NOT NULL,
				PRIMARY KEY (run_id, device_id),
				FOREIGN KEY (run_id) REFERENCES rotation_runs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX rotation_items_run_state ON rotation_items(run_id, state)`,
		},
	},
	{
		version: 3,
		stmts: []string{
			`DROP TABLE IF EXISTS rotation_items`,
			`DROP TABLE IF EXISTS rotation_runs`,
		},
	},
	{
		version: 4,
		stmts: []string{
			`DROP TABLE IF EXISTS auth_roles`,
			`DROP TABLE IF EXISTS auth_oidc_mappings`,
			`DROP TABLE IF EXISTS attest_policies`,
		},
	},
	{
		version: 5,
		stmts: []string{
			`CREATE TABLE job_console_traces (
				job_id TEXT NOT NULL,
				step_seq INTEGER NOT NULL,
				ts TEXT NOT NULL,
				data_json TEXT NOT NULL,
				PRIMARY KEY (job_id, step_seq)
			)`,
			`CREATE INDEX job_console_traces_ts ON job_console_traces(ts)`,
		},
	},
}

var telemetryMigrations = []migration{
	{
		version: 1,
		stmts: []string{
			`CREATE TABLE telemetry_power (
				device_id TEXT PRIMARY KEY,
				ts TEXT NOT NULL,
				data_json TEXT NOT NULL
			)`,
			`CREATE INDEX telemetry_power_ts ON telemetry_power(ts)`,
			`CREATE TABLE telemetry_sensors_latest (
				device_id TEXT NOT NULL,
				sensor TEXT NOT NULL,
				ts TEXT NOT NULL,
				data_json TEXT NOT NULL,
				PRIMARY KEY (device_id, sensor)
			)`,
			`CREATE TABLE telemetry_sensors_history (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				device_id TEXT NOT NULL,
				ts TEXT NOT NULL,
				data_json TEXT NOT NULL
			)`,
			`CREATE INDEX telemetry_sensors_history_device_ts ON telemetry_sensors_history(device_id, ts DESC)`,
			`CREATE INDEX telemetry_sensors_history_ts ON telemetry_sensors_history(ts)`,
			`CREATE TABLE telemetry_firmware_latest (
				device_id TEXT NOT NULL,
				component_id TEXT NOT NULL,
				ts TEXT NOT NULL,
				data_json TEXT NOT NULL,
				PRIMARY KEY (device_id, component_id)
			)`,
			`CREATE TABLE telemetry_sel (
				device_id TEXT NOT NULL,
				entry_key TEXT NOT NULL,
				ts TEXT NOT NULL,
				data_json TEXT NOT NULL,
				UNIQUE (device_id, entry_key)
			)`,
			`CREATE INDEX telemetry_sel_device_ts ON telemetry_sel(device_id, ts DESC)`,
			`CREATE INDEX telemetry_sel_ts ON telemetry_sel(ts)`,
		},
	},
	{
		version: 2,
		stmts: []string{
			`CREATE TABLE telemetry_inventory_latest (
				device_id TEXT NOT NULL,
				kind TEXT NOT NULL,
				ts TEXT NOT NULL,
				data_json TEXT NOT NULL,
				PRIMARY KEY (device_id, kind)
			)`,
		},
	},
}
