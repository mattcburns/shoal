// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/ocipull"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

func defaultDataSubdir(name string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".shoal", name)
	}
	return filepath.Join(".", "data", name)
}

func defaultDeviceStoreDir() string {
	return defaultDataSubdir("devices")
}

func buildDirectory(cfg config.Config, log *slog.Logger) (directory.Store, error) {
	dir := cfg.DeviceStoreDir
	if dir == "" {
		dir = defaultDeviceStoreDir()
	}
	st, err := directory.NewFileStore(dir)
	if err != nil {
		return nil, fmt.Errorf("device store: %w", err)
	}
	if log != nil {
		log.Info("local device store enabled", "dir", dir)
	}
	return st, nil
}

func openTelemetryStore(cfg config.Config) (telemetry.Store, error) {
	if cfg.TelemetryStore == "memory" {
		return telemetry.NewMemory(), nil
	}
	dir := cfg.TelemetryDir
	if dir == "" {
		dir = defaultDataSubdir("telemetry")
	}
	return telemetry.NewFileStore(dir)
}

func openSecrets(cfg config.Config, log *slog.Logger) (secrets.Backend, error) {
	backend := cfg.SecretsBackend
	if backend == "" {
		backend = "encrypted_file"
	}
	switch backend {
	case "encrypted_file":
		dir := cfg.SecretsDir
		if dir == "" {
			dir = defaultDataSubdir("secrets")
		}
		return secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
			Dir:                dir,
			Key:                cfg.SecretsKey,
			KeyFile:            cfg.SecretsKeyFile,
			RequireExternalKey: cfg.SecretsRequireExternalKey,
			Logger:             log,
		})
	case "vault":
		v, err := secrets.NewVault(secrets.VaultOptions{
			Addr:       cfg.VaultAddr,
			Token:      cfg.VaultToken,
			TokenFile:  cfg.VaultTokenFile,
			RoleID:     cfg.VaultRoleID,
			SecretID:   cfg.VaultSecretID,
			Mount:      cfg.VaultMount,
			Prefix:     cfg.VaultPrefix,
			Namespace:  cfg.VaultNamespace,
			CAFile:     cfg.VaultCAFile,
			TLSPQCMode: tlsutil.PQCMode(cfg.TLSPQCMode),
		})
		if err != nil {
			return nil, err
		}
		return secrets.NewCached(v, cfg.SecretsCacheTTL), nil
	case "exec":
		cmd, args, err := secrets.ParseExecCommand(cfg.SecretsCmd)
		if err != nil {
			return nil, err
		}
		e, err := secrets.NewExec(secrets.ExecOptions{Command: cmd, Args: args})
		if err != nil {
			return nil, err
		}
		return secrets.NewCached(e, cfg.SecretsCacheTTL), nil
	default:
		return nil, fmt.Errorf("secrets: unsupported backend %q", backend)
	}
}

func openImagePuller(cfg config.Config) primitives.ImagePuller {
	dir := cfg.OCICacheDir
	if cfg.StorageProfile == "switch" && cfg.EphemeralDir != "" {
		dir = filepath.Join(cfg.EphemeralDir, "oci-cache")
	}
	if dir == "" {
		dir = defaultDataSubdir("oci-cache")
	}
	c, err := ocipull.New(ocipull.Config{
		CacheDir:   dir,
		Username:   cfg.OCIUsername,
		Password:   cfg.OCIPassword,
		Insecure:   cfg.OCIInsecure,
		TLSPQCMode: tlsutil.PQCMode(cfg.TLSPQCMode),
		VRF:        cfg.ArtifactVRF,
	})
	if err != nil {
		return nil
	}
	return c
}

func openEventStore(cfg config.Config) (eventlog.Store, error) {
	dir := cfg.EventsDir
	if dir == "" {
		dir = defaultDataSubdir("events")
	}
	return eventlog.NewFileStore(eventlog.FileOptions{Dir: dir})
}

func openBlobStore(cfg config.Config) (*blobstore.Store, error) {
	dir := cfg.BlobsDir
	if cfg.StorageProfile != "switch" && dir == "" {
		dir = defaultDataSubdir("blobs")
	}
	return blobstore.New(blobstore.Options{
		Dir:                 dir,
		ISODir:              cfg.ISODir,
		StorageProfile:      cfg.StorageProfile,
		EphemeralDir:        cfg.EphemeralDir,
		PassthroughBufferMB: cfg.PassthroughBufferMB,
		ArtifactVRF:         cfg.ArtifactVRF,
		MaxCacheBytes:       cfg.ArtifactCacheMaxGB * (1 << 30),
		AllowedHosts:        cfg.ArtifactAllowedHosts,
		Username:            cfg.ArtifactUser,
		Password:            cfg.ArtifactPass,
		BearerToken:         cfg.ArtifactBearerToken,
		CAFile:              cfg.ArtifactCAFile,
		TLSPQCMode:          tlsutil.PQCMode(cfg.TLSPQCMode),
	})
}

func openGuidanceStore(cfg config.Config) (*guidance.Store, error) {
	dir := cfg.KnowledgeDir
	if dir == "" {
		dir = defaultDataSubdir("knowledge")
	}
	return guidance.New(dir)
}

func openVendorRegistry(cfg config.Config) (*profiles.Registry, error) {
	dir := cfg.VendorsDir
	if dir == "" {
		dir = defaultDataSubdir("vendors")
	}
	return profiles.NewRegistry(dir)
}

func openAuthStore(cfg config.Config) (*auth.Store, error) {
	dir := cfg.AuthDir
	if dir == "" {
		dir = defaultDataSubdir("auth")
	}
	return auth.NewStore(dir)
}

func openAuditStore(cfg config.Config, log *slog.Logger) (*audit.SegmentedFileStore, error) {
	dir := cfg.AuditDir
	if dir == "" {
		dir = defaultDataSubdir("audit")
	}
	st, err := audit.NewFileStore(audit.FileOptions{Dir: dir})
	if err != nil {
		return nil, err
	}
	var fwds []audit.Forwarder
	if cfg.AuditWebhookURL != "" {
		fwds = append(fwds, audit.NewWebhookForwarder(cfg.AuditWebhookURL, cfg.AuditWebhookToken, log))
	}
	if cfg.AuditSyslogAddr != "" {
		if sf, serr := audit.NewSyslogForwarder(cfg.AuditSyslogAddr, log); serr == nil {
			fwds = append(fwds, sf)
		} else if log != nil {
			log.Warn("audit syslog forwarder disabled", "err", serr.Error())
		}
	}
	if len(fwds) > 0 {
		st.SetForwarders(fwds...)
	}
	return st, nil
}

func jobsDir(cfg config.Config) string {
	if cfg.JobsDir != "" {
		return cfg.JobsDir
	}
	return defaultDataSubdir("jobs")
}
