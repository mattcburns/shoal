// SPDX-License-Identifier: AGPL-3.0-or-later

package doctor

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/security"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/script"
	"github.com/mattcburns/shoal/internal/primitives/trustbundle"
)

type Status string

const (
	StatusPass Status = "pass"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
	StatusSkip Status = "skip"

	warnDiskBytes     = int64(2) << 30
	failDiskBytes     = int64(256) << 20
	warnWALBytes      = int64(64) << 20
	maxBMCProbeCount  = 32
	bmcProbeWorkers   = 8
	defaultProbeDelay = 5 * time.Second
)

type CheckResult struct {
	ID          string         `json:"id"`
	Category    string         `json:"category"`
	Status      Status         `json:"status"`
	Summary     string         `json:"summary"`
	Details     map[string]any `json:"details,omitempty"`
	Remediation string         `json:"remediation,omitempty"`
	DurationMS  int64          `json:"duration_ms"`
}

type Report struct {
	Status    Status         `json:"status"`
	Mode      string         `json:"mode"`
	Version   string         `json:"version,omitempty"`
	CheckedAt time.Time      `json:"checked_at"`
	Counts    map[string]int `json:"counts"`
	Checks    []CheckResult  `json:"checks"`
}

type Options struct {
	Mode           string
	Version        string
	Config         config.Config
	Categories     []string
	ProbeBMCs      bool
	ProbeTimeout   time.Duration
	DBPair         *sqlite.Pair
	Directory      directory.Store
	Kernel         *primitives.Kernel
	AuthActive     bool
	SecretsBackend secrets.Backend
	TrustBundles   *trustbundle.Store
	VendorProfiles *profiles.Registry
	ScriptStore    *script.Store
	HTTPClient     *http.Client
	Now            func() time.Time
}

func Run(ctx context.Context, opts Options) Report {
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = "local"
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	probeTimeout := opts.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = defaultProbeDelay
	}
	opts.ProbeTimeout = probeTimeout
	opts.Mode = mode

	catSet := make(map[string]bool)
	for _, c := range opts.Categories {
		if t := strings.ToLower(strings.TrimSpace(c)); t != "" {
			catSet[t] = true
		}
	}
	wantCat := func(cat string) bool {
		return len(catSet) == 0 || catSet[cat]
	}

	checks := make([]CheckResult, 0, 20)
	add := func(id, category string, fn func() (Status, string, map[string]any, string)) {
		if !wantCat(category) {
			return
		}
		start := time.Now()
		status, summary, details, rem := fn()
		checks = append(checks, CheckResult{
			ID:          id,
			Category:    category,
			Status:      status,
			Summary:     summary,
			Details:     details,
			Remediation: rem,
			DurationMS:  time.Since(start).Milliseconds(),
		})
	}

	add("iso_base_url", "config", func() (Status, string, map[string]any, string) {
		return checkISOBaseURL(opts.Config)
	})
	add("data_dir_perms", "config", func() (Status, string, map[string]any, string) {
		return checkDataDir(opts.Config)
	})
	add("backup_dir", "config", func() (Status, string, map[string]any, string) {
		return checkBackupDir(opts.Config)
	})
	add("storage_profile", "config", func() (Status, string, map[string]any, string) {
		return checkStorageProfile(opts.Config)
	})
	add("pprof_guard", "config", func() (Status, string, map[string]any, string) {
		return checkPprofGuard(opts.Config, opts.AuthActive)
	})

	add("sqlite_shoal_db", "storage", func() (Status, string, map[string]any, string) {
		return checkSQLiteDB(ctx, opts, sqlite.KindShoal, "shoal.db")
	})
	add("sqlite_telemetry_db", "storage", func() (Status, string, map[string]any, string) {
		if strings.EqualFold(opts.Config.TelemetryStore, "memory") {
			return StatusSkip, "telemetry store uses in-memory mode", map[string]any{"telemetry_store": "memory"}, ""
		}
		return checkSQLiteDB(ctx, opts, sqlite.KindTelemetry, "telemetry.db")
	})
	add("disk_headroom", "storage", func() (Status, string, map[string]any, string) {
		return checkDiskHeadroom(opts.Config)
	})

	add("auth_mode", "security", func() (Status, string, map[string]any, string) {
		return checkAuthMode(opts.Config, opts.AuthActive)
	})
	add("secrets_backend", "security", func() (Status, string, map[string]any, string) {
		return checkSecretsBackend(opts.Config, opts.SecretsBackend)
	})
	add("receipt_signing_key", "security", func() (Status, string, map[string]any, string) {
		return checkReceiptSigningKey(opts.Config)
	})
	add("crypto_policy", "security", func() (Status, string, map[string]any, string) {
		return checkCryptoPolicy(opts.Config)
	})
	add("server_tls_cert", "security", func() (Status, string, map[string]any, string) {
		return checkServerTLSCert(opts.Config, nowFn())
	})
	add("trust_bundles", "security", func() (Status, string, map[string]any, string) {
		return checkTrustBundles(opts.TrustBundles)
	})

	add("live_image", "media", func() (Status, string, map[string]any, string) {
		return checkLiveImage(ctx, opts)
	})

	add("drain_state", "runtime", func() (Status, string, map[string]any, string) {
		if mode == "local" || opts.Kernel == nil {
			return StatusSkip, "runtime kernel check skipped in local mode", nil, ""
		}
		draining := opts.Kernel.IsDraining()
		active := opts.Kernel.ActiveJobCount()
		details := map[string]any{"draining": draining, "active_jobs": active}
		if draining {
			return StatusWarn, "server is currently draining", details, "Wait for active jobs to finish or restart shoal serve."
		}
		return StatusPass, fmt.Sprintf("accepting jobs (%d active)", active), details, ""
	})
	add("cleanup_pending", "runtime", func() (Status, string, map[string]any, string) {
		if mode == "local" || opts.Directory == nil {
			return StatusSkip, "cleanup_pending check skipped in local mode", nil, ""
		}
		devs, err := opts.Directory.ListDevices(ctx)
		if err != nil {
			return StatusFail, fmt.Sprintf("list devices failed: %v", err), nil, "Inspect shoal.db connectivity and directory store health."
		}
		count := 0
		for _, d := range devs {
			if d.CleanupPending {
				count++
			}
		}
		details := map[string]any{"cleanup_pending_count": count, "device_count": len(devs)}
		if count > 0 {
			return StatusWarn, fmt.Sprintf("%d device(s) have cleanup_pending=true", count), details, "Verify BMC connectivity so the cleanup sweeper can clear mounted media/boot overrides."
		}
		return StatusPass, "no devices awaiting cleanup", details, ""
	})
	add("compromised_creds", "runtime", func() (Status, string, map[string]any, string) {
		if mode == "local" || opts.Directory == nil {
			return StatusSkip, "compromised credential check skipped in local mode", nil, ""
		}
		devs, err := opts.Directory.ListDevices(ctx)
		if err != nil {
			return StatusFail, fmt.Sprintf("list devices failed: %v", err), nil, "Inspect shoal.db connectivity."
		}
		count := 0
		for _, d := range devs {
			if strings.EqualFold(d.Labels["credential_compromised"], "true") {
				count++
			}
		}
		details := map[string]any{"compromised_count": count}
		if count > 0 {
			return StatusWarn, fmt.Sprintf("%d device(s) flagged credential_compromised=true", count), details, "Run bulk password rotation to clear compromised device credentials."
		}
		return StatusPass, "no devices flagged credential_compromised", details, ""
	})
	add("store_validation", "runtime", func() (Status, string, map[string]any, string) {
		if mode == "local" || (opts.VendorProfiles == nil && opts.ScriptStore == nil) {
			return StatusSkip, "store validation check skipped in local mode", nil, ""
		}
		details := make(map[string]any)
		if opts.VendorProfiles != nil {
			vs, err := opts.VendorProfiles.List("")
			if err != nil {
				return StatusFail, fmt.Sprintf("vendor profiles error: %v", err), details, "Fix invalid local vendor profile JSON files."
			}
			details["vendor_profiles"] = len(vs)
		}
		if opts.ScriptStore != nil {
			details["scripts"] = len(opts.ScriptStore.List(""))
		}
		return StatusPass, "vendor profile and script registries loaded cleanly", details, ""
	})

	add("vrf_interfaces", "network", func() (Status, string, map[string]any, string) {
		return checkVRFInterfaces(opts.Config)
	})
	add("bmc_probes", "network", func() (Status, string, map[string]any, string) {
		if !opts.ProbeBMCs {
			return StatusSkip, "BMC probing disabled (pass --probe-bmcs / ?probe_bmcs=true to enable)", nil, ""
		}
		return checkBMCProbes(ctx, opts, nowFn())
	})

	counts := map[string]int{
		string(StatusPass): 0,
		string(StatusWarn): 0,
		string(StatusFail): 0,
		string(StatusSkip): 0,
	}
	for _, c := range checks {
		counts[string(c.Status)]++
	}
	overall := StatusPass
	if counts[string(StatusFail)] > 0 {
		overall = StatusFail
	} else if counts[string(StatusWarn)] > 0 {
		overall = StatusWarn
	}

	return Report{
		Status:    overall,
		Mode:      mode,
		Version:   opts.Version,
		CheckedAt: nowFn().UTC(),
		Counts:    counts,
		Checks:    checks,
	}
}

func checkISOBaseURL(cfg config.Config) (status Status, summary string, details map[string]any, rem string) {
	raw := strings.TrimSpace(cfg.ISOBaseURL)
	if raw == "" {
		return StatusWarn, "SHOAL_ISO_BASE_URL is not set", nil, "Set SHOAL_ISO_BASE_URL to an address reachable by target BMCs."
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return StatusFail, "SHOAL_ISO_BASE_URL is invalid", map[string]any{"value": raw}, "Set SHOAL_ISO_BASE_URL to a valid http(s)://host:port/iso URL."
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return StatusWarn, "SHOAL_ISO_BASE_URL points to loopback", map[string]any{"host": host}, "Remote BMCs cannot reach loopback; use a management-VLAN IP or DNS name."
	}
	return StatusPass, "SHOAL_ISO_BASE_URL is valid", map[string]any{"scheme": u.Scheme, "host": u.Host}, ""
}

func checkDataDir(cfg config.Config) (status Status, summary string, details map[string]any, rem string) {
	dir := strings.TrimSpace(cfg.DataDir)
	if dir == "" {
		return StatusWarn, "SHOAL_DATA_DIR is not set (using ephemeral or default path)", nil, "Set SHOAL_DATA_DIR to a persistent directory."
	}
	info, err := os.Stat(dir)
	if err != nil {
		return StatusFail, fmt.Sprintf("SHOAL_DATA_DIR unavailable: %v", err), map[string]any{"path": dir}, "Create SHOAL_DATA_DIR and grant write permission to the shoal user."
	}
	if !info.IsDir() {
		return StatusFail, "SHOAL_DATA_DIR is not a directory", map[string]any{"path": dir}, "Point SHOAL_DATA_DIR to a directory."
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o002 != 0 {
		return StatusWarn, "SHOAL_DATA_DIR is world-writable", map[string]any{"path": dir, "mode": fmt.Sprintf("%04o", info.Mode().Perm())}, "Run chmod 0750 on SHOAL_DATA_DIR."
	}
	return StatusPass, "SHOAL_DATA_DIR is accessible", map[string]any{"path": dir}, ""
}

func checkBackupDir(cfg config.Config) (status Status, summary string, details map[string]any, rem string) {
	dir := strings.TrimSpace(cfg.BackupDir)
	if dir == "" {
		return StatusSkip, "SHOAL_BACKUP_DIR is not set", nil, ""
	}
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return StatusFail, "SHOAL_BACKUP_DIR is not a directory", map[string]any{"path": dir}, "Point SHOAL_BACKUP_DIR to a directory."
		}
		return StatusPass, "SHOAL_BACKUP_DIR exists", map[string]any{"path": dir}, ""
	}
	parent := filepath.Dir(dir)
	if _, perr := os.Stat(parent); perr != nil {
		return StatusFail, fmt.Sprintf("SHOAL_BACKUP_DIR parent missing: %v", perr), map[string]any{"path": dir}, "Create the parent directory for SHOAL_BACKUP_DIR."
	}
	return StatusPass, "SHOAL_BACKUP_DIR parent exists (created on backup)", map[string]any{"path": dir}, ""
}

func checkStorageProfile(cfg config.Config) (status Status, summary string, details map[string]any, rem string) {
	if err := cfg.Validate(); err != nil {
		return StatusFail, fmt.Sprintf("config validation failed: %v", err), map[string]any{"storage_profile": cfg.StorageProfile}, "Fix invalid SHOAL_* environment settings."
	}
	return StatusPass, fmt.Sprintf("storage profile %q is valid", cfg.StorageProfile), map[string]any{"storage_profile": cfg.StorageProfile}, ""
}

func checkPprofGuard(cfg config.Config, authActive bool) (status Status, summary string, details map[string]any, rem string) {
	if !cfg.PprofEnabled {
		return StatusPass, "pprof endpoint disabled", nil, ""
	}
	authConfigured := authActive || cfg.APIToken != "" || cfg.OIDCIssuer != ""
	if authConfigured {
		return StatusPass, "pprof enabled with authentication active", nil, ""
	}
	host, _, err := net.SplitHostPort(cfg.HTTPAddr)
	if err == nil && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return StatusPass, "pprof enabled on loopback listener", map[string]any{"http_addr": cfg.HTTPAddr}, ""
	}
	return StatusWarn, "pprof enabled without authentication on non-loopback address", map[string]any{"http_addr": cfg.HTTPAddr}, "Enable authentication or disable SHOAL_PPROF_ENABLED in production."
}

func checkSQLiteDB(ctx context.Context, opts Options, kind sqlite.Kind, filename string) (status Status, summary string, details map[string]any, rem string) {
	var db *sqlite.DB
	var walPath string
	owned := false
	if opts.DBPair != nil {
		if kind == sqlite.KindShoal {
			db = opts.DBPair.Shoal
		} else {
			db = opts.DBPair.Telemetry
		}
	}
	if opts.Config.DataDir != "" {
		walPath = filepath.Join(opts.Config.DataDir, filename+"-wal")
	}
	if db == nil {
		if opts.Config.DataDir == "" {
			return StatusSkip, fmt.Sprintf("%s skipped (SHOAL_DATA_DIR unset)", filename), nil, ""
		}
		dbPath := filepath.Join(opts.Config.DataDir, filename)
		if _, err := os.Stat(dbPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return StatusSkip, fmt.Sprintf("%s not created yet", filename), map[string]any{"path": dbPath}, ""
			}
			return StatusFail, fmt.Sprintf("stat %s failed: %v", filename, err), map[string]any{"path": dbPath}, "Check filesystem permissions."
		}
		opened, err := sqlite.Open(ctx, sqlite.Options{Path: dbPath, Kind: kind})
		if err != nil {
			return StatusFail, fmt.Sprintf("open %s failed: %v", filename, err), map[string]any{"path": dbPath}, "Inspect SQLite file integrity or restore from backup."
		}
		db = opened
		owned = true
	}
	if owned {
		defer func() { _ = db.Close() }()
	}

	var checkResult string
	if err := db.Reader().QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&checkResult); err != nil {
		return StatusFail, fmt.Sprintf("%s quick_check error: %v", filename, err), nil, "Run SQLite recovery or restore from backup."
	}
	var userVersion int
	_ = db.Reader().QueryRowContext(ctx, `PRAGMA user_version`).Scan(&userVersion)

	details = map[string]any{
		"quick_check":  checkResult,
		"user_version": userVersion,
	}
	if checkResult != "ok" {
		return StatusFail, fmt.Sprintf("%s quick_check reported %q", filename, checkResult), details, "Restore from a verified shoal db backup."
	}
	if walPath != "" {
		if info, err := os.Stat(walPath); err == nil {
			details["wal_bytes"] = info.Size()
			if info.Size() > warnWALBytes {
				return StatusWarn, fmt.Sprintf("%s WAL file is large (%d MiB)", filename, info.Size()>>20), details, "Run a WAL checkpoint or verify no long-running reader is blocking checkpoints."
			}
		}
	}
	return StatusPass, fmt.Sprintf("%s healthy (user_version=%d)", filename, userVersion), details, ""
}

func checkDiskHeadroom(cfg config.Config) (status Status, summary string, details map[string]any, rem string) {
	dir := strings.TrimSpace(cfg.DataDir)
	if dir == "" {
		dir = "."
	}
	free := blobstore.FreeDiskBytes(dir)
	if free <= 0 {
		return StatusSkip, "free disk space unavailable on this platform", map[string]any{"dir": dir}, ""
	}
	details = map[string]any{"dir": dir, "free_bytes": free, "free_mib": free >> 20}
	if free < failDiskBytes {
		return StatusFail, fmt.Sprintf("critically low free disk space (%d MiB)", free>>20), details, "Evict unused blobs or expand disk capacity."
	}
	if free < warnDiskBytes {
		return StatusWarn, fmt.Sprintf("low free disk space (%d MiB)", free>>20), details, "Consider evicting unused blobs or expanding disk capacity."
	}
	return StatusPass, fmt.Sprintf("%d MiB free", free>>20), details, ""
}

func checkAuthMode(cfg config.Config, authActive bool) (status Status, summary string, details map[string]any, rem string) {
	if authActive || strings.TrimSpace(cfg.APIToken) != "" || strings.TrimSpace(cfg.OIDCIssuer) != "" {
		return StatusPass, "API authentication enabled", nil, ""
	}
	return StatusWarn, "API authentication is disabled", nil, "Set SHOAL_API_TOKEN, create scoped API keys, or configure OIDC."
}

func checkSecretsBackend(cfg config.Config, backend secrets.Backend) (status Status, summary string, details map[string]any, rem string) {
	details = make(map[string]any)
	if cfg.SecretsBackend != "" {
		details["backend"] = cfg.SecretsBackend
	}
	if cfg.SecretsDir != "" {
		if info, err := os.Stat(cfg.SecretsDir); err == nil {
			if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
				details["mode"] = fmt.Sprintf("%04o", info.Mode().Perm())
				return StatusWarn, "SHOAL_SECRETS_DIR is accessible to group/others", details, "Run chmod 0700 on SHOAL_SECRETS_DIR."
			}
		}
	}
	if backend == nil && strings.TrimSpace(cfg.SecretsDir) == "" && strings.TrimSpace(cfg.VaultAddr) == "" && strings.TrimSpace(cfg.SecretsCmd) == "" {
		return StatusWarn, "no secrets backend configured", details, "Configure SHOAL_SECRETS_DIR, Vault, or exec secrets backend."
	}
	return StatusPass, "secrets backend configured", details, ""
}

func checkReceiptSigningKey(cfg config.Config) (status Status, summary string, details map[string]any, rem string) {
	keyFile := strings.TrimSpace(cfg.ReceiptSigningKeyFile)
	if keyFile == "" {
		return StatusWarn, "SHOAL_RECEIPT_SIGNING_KEY_FILE not set (receipt_signing_disabled)", nil, "Generate a FIPS 204 ML-DSA key with 'shoal security keygen -alg ml-dsa-87 -out ...' to sign attestation and sanitization receipts."
	}
	info, err := os.Stat(keyFile)
	if err != nil {
		return StatusFail, fmt.Sprintf("receipt signing key unreadable: %v", err), map[string]any{"path": keyFile}, "Verify SHOAL_RECEIPT_SIGNING_KEY_FILE exists and is readable."
	}
	signer, err := security.NewReceiptSignerFromFile(keyFile)
	if err != nil {
		return StatusFail, fmt.Sprintf("receipt signing key invalid: %v", err), map[string]any{"path": keyFile}, "Generate a FIPS 204 ML-DSA key with 'shoal security keygen -alg ml-dsa-87 -out ...'."
	}
	pub := signer.PublicKeyInfo()
	details = map[string]any{
		"path":   keyFile,
		"alg":    pub.Alg,
		"key_id": pub.KeyID,
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		details["mode"] = fmt.Sprintf("%04o", info.Mode().Perm())
		return StatusWarn, fmt.Sprintf("receipt signing key (%s) has loose permissions", pub.Alg), details, "Run chmod 0600 on the receipt signing key file."
	}
	return StatusPass, fmt.Sprintf("receipt signing key valid (%s)", pub.Alg), details, ""
}

func checkCryptoPolicy(cfg config.Config) (status Status, summary string, details map[string]any, rem string) {
	details = map[string]any{
		"tls_pqc_mode":           cfg.TLSPQCMode,
		"redfish_insecure":       cfg.RedfishInsecure,
		"bmc_ssh_require_pq_kex": cfg.BMCSSHRequirePQKEX,
		"oidc_allowed_algs":      cfg.OIDCAllowedAlgs,
	}
	summary = fmt.Sprintf("TLS=%s REDFISH_INSECURE=%v SSH_PQ_KEX=%v", cfg.TLSPQCMode, cfg.RedfishInsecure, cfg.BMCSSHRequirePQKEX)
	if len(cfg.OIDCAllowedAlgs) > 0 {
		summary += " OIDC_ALGS=" + strings.Join(cfg.OIDCAllowedAlgs, ",")
	}
	return StatusPass, summary, details, ""
}

func checkServerTLSCert(cfg config.Config, now time.Time) (status Status, summary string, details map[string]any, rem string) {
	certFile := strings.TrimSpace(cfg.TLSCertFile)
	if certFile == "" {
		return StatusSkip, "SHOAL_TLS_CERT_FILE not set", nil, ""
	}
	root, err := os.OpenRoot(filepath.Dir(certFile))
	if err != nil {
		return StatusFail, fmt.Sprintf("open TLS cert dir failed: %v", err), map[string]any{"path": certFile}, "Check SHOAL_TLS_CERT_FILE path."
	}
	raw, err := root.ReadFile(filepath.Base(certFile))
	_ = root.Close()
	if err != nil {
		return StatusFail, fmt.Sprintf("read TLS cert failed: %v", err), map[string]any{"path": certFile}, "Verify SHOAL_TLS_CERT_FILE is readable."
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return StatusFail, "TLS cert file does not contain valid PEM data", map[string]any{"path": certFile}, "Replace SHOAL_TLS_CERT_FILE with a valid PEM certificate."
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return StatusFail, fmt.Sprintf("parse TLS cert failed: %v", err), map[string]any{"path": certFile}, "Replace SHOAL_TLS_CERT_FILE with a valid X.509 certificate."
	}
	cryptoInfo := tlsutil.AnalyzeCertCrypto(cert)
	base := map[string]any{
		"path":                 certFile,
		"subject":              cert.Subject.CommonName,
		"public_key_algorithm": cryptoInfo.PublicKeyAlgorithm,
		"signature_algorithm":  cryptoInfo.SignatureAlgorithm,
	}
	if len(cryptoInfo.Warnings) > 0 {
		base["crypto_warnings"] = cryptoInfo.Warnings
	}
	status, summary, details, rem = evaluateCertExpiry(cert, now, base)
	switch cryptoInfo.Severity {
	case "fail":
		return StatusFail, summary + "; " + strings.Join(cryptoInfo.Warnings, "; "), details, "Replace server TLS certificate immediately with ML-DSA or ECDSA P-384/P-521 (or RSA >= 3072)."
	case "warn":
		if status == StatusPass {
			status = StatusWarn
			rem = "Rotate server TLS certificate to ML-DSA or ECDSA P-384/P-521 (or RSA >= 3072)."
		}
		summary += "; " + strings.Join(cryptoInfo.Warnings, "; ")
	}
	return status, summary, details, rem
}

func evaluateCertExpiry(cert *x509.Certificate, now time.Time, in map[string]any) (status Status, summary string, details map[string]any, rem string) {
	details = in
	if details == nil {
		details = make(map[string]any)
	}
	days := int(cert.NotAfter.Sub(now).Hours() / 24)
	details["not_after"] = cert.NotAfter.UTC().Format(time.RFC3339)
	details["days_remaining"] = days
	if now.After(cert.NotAfter) {
		return StatusFail, "TLS certificate is expired", details, "Renew and replace the expired TLS certificate immediately."
	}
	if days < 7 {
		return StatusFail, fmt.Sprintf("TLS certificate expires in %d day(s)", days), details, "Renew and replace the TLS certificate immediately."
	}
	if days < 30 {
		return StatusWarn, fmt.Sprintf("TLS certificate expires in %d day(s)", days), details, "Schedule TLS certificate renewal."
	}
	return StatusPass, fmt.Sprintf("TLS certificate valid (%d days remaining)", days), details, ""
}

func checkTrustBundles(store *trustbundle.Store) (status Status, summary string, details map[string]any, rem string) {
	if store == nil {
		return StatusSkip, "trust bundle store not configured", nil, ""
	}
	items := store.List()
	return StatusPass, fmt.Sprintf("%d trust bundle(s) loaded", len(items)), map[string]any{"bundle_count": len(items)}, ""
}

func checkLiveImage(ctx context.Context, opts Options) (status Status, summary string, details map[string]any, rem string) {
	dir := strings.TrimSpace(opts.Config.LiveImageDir)
	if dir == "" {
		return StatusWarn, "SHOAL_LIVE_IMAGE_DIR is not set", nil, "Set SHOAL_LIVE_IMAGE_DIR to enable in-band shoal-guestd workflows."
	}
	if strings.HasPrefix(dir, "http://") || strings.HasPrefix(dir, "https://") {
		client := opts.HTTPClient
		if client == nil {
			client = &http.Client{Timeout: opts.ProbeTimeout}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, dir, http.NoBody)
		if err != nil {
			return StatusFail, fmt.Sprintf("invalid live image URL: %v", err), map[string]any{"url": dir}, "Check SHOAL_LIVE_IMAGE_DIR URL."
		}
		resp, err := client.Do(req)
		if err != nil {
			return StatusFail, fmt.Sprintf("live image HEAD failed: %v", err), map[string]any{"url": dir}, "Verify the upstream artifact server is reachable."
		}
		_ = resp.Body.Close()
		acceptRanges := resp.Header.Get("Accept-Ranges")
		details := map[string]any{"url": dir, "status_code": resp.StatusCode, "accept_ranges": acceptRanges}
		if resp.StatusCode != http.StatusOK {
			return StatusFail, fmt.Sprintf("live image HEAD returned HTTP %d", resp.StatusCode), details, "Verify the remote live image URL exists."
		}
		if !strings.EqualFold(acceptRanges, "bytes") {
			return StatusWarn, "remote live image server did not advertise Accept-Ranges: bytes", details, "Enable HTTP byte-range support for pass-through VirtualISOs."
		}
		return StatusPass, "remote live image reachable with HTTP Range support", details, ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return StatusFail, fmt.Sprintf("read SHOAL_LIVE_IMAGE_DIR failed: %v", err), map[string]any{"path": dir}, "Verify SHOAL_LIVE_IMAGE_DIR exists and contains shoal-live artifacts."
	}
	return StatusPass, fmt.Sprintf("SHOAL_LIVE_IMAGE_DIR readable (%d entries)", len(entries)), map[string]any{"path": dir, "entries": len(entries)}, ""
}

func checkVRFInterfaces(cfg config.Config) (status Status, summary string, details map[string]any, rem string) {
	vrfs := []string{cfg.HTTPVRF, cfg.ISOHTTPVRF, cfg.BMCVRF, cfg.ArtifactVRF}
	var configured []string
	for _, v := range vrfs {
		t := strings.TrimSpace(v)
		if t != "" && !slices.Contains(configured, t) {
			configured = append(configured, t)
		}
	}
	if len(configured) == 0 {
		return StatusSkip, "no VRF interfaces configured", nil, ""
	}
	var missing []string
	for _, name := range configured {
		if _, err := net.InterfaceByName(name); err != nil {
			missing = append(missing, name)
		}
	}
	details = map[string]any{"configured": configured, "missing": missing}
	if len(missing) > 0 {
		return StatusFail, fmt.Sprintf("missing VRF interface(s): %s", strings.Join(missing, ", ")), details, "Verify VRF netdevices exist on the host."
	}
	return StatusPass, fmt.Sprintf("all %d VRF interface(s) present", len(configured)), details, ""
}

func checkBMCProbes(ctx context.Context, opts Options, now time.Time) (status Status, summary string, details map[string]any, rem string) {
	if opts.Directory == nil {
		return StatusSkip, "device directory unavailable for BMC probes", nil, ""
	}
	devs, err := opts.Directory.ListDevices(ctx)
	if err != nil {
		return StatusFail, fmt.Sprintf("list devices failed: %v", err), nil, "Check shoal.db connectivity."
	}
	targets := make([]string, 0, len(devs))
	for _, d := range devs {
		if ip := strings.TrimSpace(d.BMCIP); ip != "" {
			targets = append(targets, ip)
			if len(targets) >= maxBMCProbeCount {
				break
			}
		}
	}
	if len(targets) == 0 {
		return StatusSkip, "no devices with bmc_ip to probe", nil, ""
	}

	pqcMode, err := tlsutil.ParsePQCMode(opts.Config.TLSPQCMode)
	if err != nil {
		pqcMode = tlsutil.PQCMode("hybrid")
	}
	caDir := ""
	if strings.TrimSpace(opts.Config.TrustDir) != "" {
		caDir = filepath.Join(opts.Config.TrustDir, "bmc-cas")
	}
	tlsCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
		Surface:            "bmc_doctor",
		Mode:               pqcMode,
		CAFile:             opts.Config.RedfishCAFile,
		CADir:              caDir,
		IncludeSystemRoots: true,
	})
	if err != nil {
		return StatusFail, fmt.Sprintf("build BMC TLS config failed: %v", err), nil, "Check SHOAL_REDFISH_CA_FILE, SHOAL_TRUST_DIR, and SHOAL_TLS_PQC_MODE."
	}

	var (
		mu          sync.Mutex
		reachable   int
		unreachable int
		expiring    int
		expired     int
		selfSigned  int
		weakCrypto  int
		nonPQCTLS   int
		sem         = make(chan struct{}, bmcProbeWorkers)
		wg          sync.WaitGroup
	)
	for _, raw := range targets {
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			addr := normalizeBMCHostPort(target)
			dialer := tls.Dialer{
				NetDialer: &net.Dialer{Timeout: opts.ProbeTimeout},
				Config:    tlsCfg.Clone(),
			}
			conn, derr := dialer.DialContext(ctx, "tcp", addr)
			mu.Lock()
			defer mu.Unlock()
			if derr != nil {
				if _, ok := errors.AsType[x509.UnknownAuthorityError](derr); ok {
					reachable++
					selfSigned++
					return
				}
				if _, ok := errors.AsType[x509.CertificateInvalidError](derr); ok {
					reachable++
					expired++
					return
				}
				unreachable++
				return
			}
			reachable++
			if tc, ok := conn.(*tls.Conn); ok {
				state := tc.ConnectionState()
				if !tlsutil.IsPQCCurve(state.CurveID) {
					nonPQCTLS++
				}
				if len(state.PeerCertificates) > 0 {
					leaf := state.PeerCertificates[0]
					if now.After(leaf.NotAfter) {
						expired++
					} else if int(leaf.NotAfter.Sub(now).Hours()/24) < 30 {
						expiring++
					}
					if ci := tlsutil.AnalyzeCertCrypto(leaf); ci.Severity != "ok" {
						weakCrypto++
					}
				}
			}
			_ = conn.Close()
		}(raw)
	}
	wg.Wait()

	details = map[string]any{
		"probed":      len(targets),
		"reachable":   reachable,
		"unreachable": unreachable,
		"expiring":    expiring,
		"expired":     expired,
		"self_signed": selfSigned,
		"weak_crypto": weakCrypto,
		"non_pqc_tls": nonPQCTLS,
	}
	if expired > 0 {
		return StatusFail, fmt.Sprintf("%d/%d BMC(s) have expired/invalid TLS certs", expired, len(targets)), details, "Rotate BMC TLS certificates via redfish.cert primitives."
	}
	if unreachable > 0 || expiring > 0 || selfSigned > 0 || weakCrypto > 0 {
		return StatusWarn, fmt.Sprintf("probed %d BMC(s): %d reachable, %d unreachable, %d expiring, %d self-signed, %d weak_crypto, %d non_pqc_tls", len(targets), reachable, unreachable, expiring, selfSigned, weakCrypto, nonPQCTLS), details, "Inspect unreachable BMCs and schedule TLS certificate renewal (prefer ML-DSA or ECDSA P-384/P-521)."
	}
	return StatusPass, fmt.Sprintf("all %d probed BMC(s) reachable with valid TLS certificates", len(targets)), details, ""
}

func normalizeBMCHostPort(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			s = u.Host
		}
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	return net.JoinHostPort(s, "443")
}
