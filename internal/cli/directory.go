// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/ocipull"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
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

// buildDirectory opens the local file-backed device directory store.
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

func openTelemetryStore(cfg config.Config) (telemetry.Store, func(), error) {
	dir := cfg.TelemetryDir
	if dir == "" {
		dir = defaultDataSubdir("telemetry")
	}
	st, err := telemetry.NewFileStore(dir)
	if err != nil {
		return nil, nil, err
	}
	return st, nil, nil
}

// openSecrets builds the SHOAL_SECRETS_BACKEND store.
// encrypted_file is the default. vault and exec are wrapped in a TTL cache.
// Misconfiguration returns an error so startup fails closed.
func openSecrets(cfg config.Config, log *slog.Logger) (secrets.Backend, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.SecretsBackend)) {
	case "", "encrypted_file":
		return openEncryptedFile(cfg, log)
	case "vault":
		v, err := secrets.NewVault(secrets.VaultConfig{
			Addr:      cfg.VaultAddr,
			Token:     cfg.VaultToken,
			TokenFile: cfg.VaultTokenFile,
			RoleID:    cfg.VaultRoleID,
			SecretID:  cfg.VaultSecretID,
			Mount:     cfg.VaultMount,
			Prefix:    cfg.VaultPrefix,
			Namespace: cfg.VaultNamespace,
			CAFile:    cfg.VaultCAFile,
		})
		if err != nil {
			return nil, err
		}
		return secrets.NewCached(v, cfg.SecretsCacheTTL), nil
	case "exec":
		// A non-positive timeout selects the 10s helper default.
		ex, err := secrets.NewExec(cfg.SecretsCmd, 0)
		if err != nil {
			return nil, err
		}
		return secrets.NewCached(ex, cfg.SecretsCacheTTL), nil
	default:
		return nil, fmt.Errorf("secrets: unknown backend %q", cfg.SecretsBackend)
	}
}

func openEncryptedFile(cfg config.Config, log *slog.Logger) (secrets.Backend, error) {
	dir := cfg.SecretsDir
	if dir == "" {
		dir = defaultDataSubdir("secrets")
	}
	key, err := secrets.LoadKey(secrets.KeyConfig{
		Key:             cfg.SecretsKey,
		KeyFile:         cfg.SecretsKeyFile,
		Dir:             dir,
		RequireExternal: cfg.SecretsRequireExternalKey,
		Log:             log,
	})
	if err != nil {
		return nil, err
	}
	return secrets.NewEncryptedFile(dir, key)
}

func openImagePuller(cfg config.Config) primitives.ImagePuller {
	dir := cfg.OCICacheDir
	if dir == "" {
		dir = defaultDataSubdir("oci-cache")
	}
	c, err := ocipull.New(ocipull.Config{
		CacheDir: dir,
		Username: cfg.OCIUsername,
		Password: cfg.OCIPassword,
		Insecure: cfg.OCIInsecure,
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
	if dir == "" {
		dir = defaultDataSubdir("blobs")
	}
	return blobstore.New(blobstore.Options{
		Dir:           dir,
		ISODir:        cfg.ISODir,
		MaxCacheBytes: cfg.ArtifactCacheMaxGB * (1 << 30),
		AllowedHosts:  cfg.ArtifactAllowedHosts,
		Username:      cfg.ArtifactUser,
		Password:      cfg.ArtifactPass,
		BearerToken:   cfg.ArtifactBearerToken,
		CAFile:        cfg.ArtifactCAFile,
	})
}

func openGuidanceStore(cfg config.Config) (*guidance.Store, error) {
	dir := cfg.KnowledgeDir
	if dir == "" {
		dir = defaultDataSubdir("knowledge")
	}
	return guidance.New(dir)
}

func jobsDir(cfg config.Config) string {
	if cfg.JobsDir != "" {
		return cfg.JobsDir
	}
	return defaultDataSubdir("jobs")
}
