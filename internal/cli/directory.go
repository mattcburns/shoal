// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/ocipull"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
)

type runtimeStores struct {
	pair      *sqlite.Pair
	dir       directory.Store
	events    eventlog.Store
	auth      *auth.Store
	audit     audit.Store
	attest    *attest.Store
	sanitize  *sanitize.Store
	jobs      primitives.JobStore
	rotations primitives.RotationStore
	telem     telemetry.Store
}

func defaultDataSubdir(name string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".shoal", name)
	}
	return filepath.Join(".", "data", name)
}

func dataDir(cfg config.Config) string {
	if cfg.DataDir != "" {
		return cfg.DataDir
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".shoal")
	}
	return filepath.Join(".", "data")
}

func openRuntimeStores(cfg config.Config, log *slog.Logger) (*runtimeStores, error) {
	backupDir := strings.TrimSpace(cfg.BackupDir)
	if backupDir == "" {
		backupDir = filepath.Join(dataDir(cfg), "backups")
	}
	pair, err := sqlite.OpenLayout(context.Background(), sqlite.Layout{
		DataDir:        dataDir(cfg),
		StorageProfile: cfg.StorageProfile,
		EphemeralDir:   cfg.EphemeralDir,
		BackupDir:      backupDir,
	})
	if err != nil {
		return nil, err
	}
	rs := &runtimeStores{pair: pair}
	dirStore, err := directory.NewSQLiteStore(pair.Shoal)
	if err != nil {
		_ = pair.Close()
		return nil, err
	}
	rs.dir = dirStore
	evStore, err := eventlog.NewSQLiteStore(pair.Shoal, eventlog.DefaultRingCapacity)
	if err != nil {
		_ = pair.Close()
		return nil, err
	}
	rs.events = evStore
	authStore, err := auth.NewSQLiteStore(pair.Shoal)
	if err != nil {
		_ = pair.Close()
		return nil, err
	}
	rs.auth = authStore
	auditStore, err := audit.NewSQLiteStore(pair.Shoal)
	if err != nil {
		_ = pair.Close()
		return nil, err
	}
	rs.audit = auditStore
	attStore, err := attest.NewSQLiteStore(pair.Shoal)
	if err != nil {
		_ = pair.Close()
		return nil, err
	}
	rs.attest = attStore
	sanStore, err := sanitize.NewSQLiteStore(pair.Shoal)
	if err != nil {
		_ = pair.Close()
		return nil, err
	}
	rs.sanitize = sanStore
	jobStore, err := primitives.NewSQLiteJobStore(pair.Shoal)
	if err != nil {
		_ = pair.Close()
		return nil, err
	}
	rs.jobs = jobStore
	rotStore, err := primitives.NewSQLiteRotationStore(pair.Shoal)
	if err != nil {
		_ = pair.Close()
		return nil, err
	}
	rs.rotations = rotStore
	if cfg.TelemetryStore == "memory" {
		rs.telem = telemetry.NewMemory()
	} else {
		telem, err := telemetry.NewSQLiteStore(pair.Telemetry)
		if err != nil {
			_ = pair.Close()
			return nil, err
		}
		rs.telem = telem
	}
	if log != nil {
		log.Info("sqlite operational stores enabled", "shoal_db", pair.Shoal.Path(), "telemetry_memory", pair.Telemetry.Memory())
	}
	return rs, nil
}

func (r *runtimeStores) Close() error {
	if r == nil {
		return nil
	}
	if r.events != nil {
		_ = r.events.Close()
	}
	if r.audit != nil {
		_ = r.audit.Close()
	}
	if r.pair != nil {
		return r.pair.Close()
	}
	return nil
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

func jobsDir(cfg config.Config) string {
	if cfg.JobsDir != "" {
		return cfg.JobsDir
	}
	return defaultDataSubdir("jobs")
}
