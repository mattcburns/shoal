// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"os"
	"path/filepath"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/ocipull"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/state"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

func defaultDataSubdir(name string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".shoal", name)
	}
	return filepath.Join(".", "data", name)
}

func openSecrets(cfg config.Config, db *state.DB) (secrets.Backend, error) {
	return secrets.Open(secrets.Options{
		Backend:     cfg.SecretsBackend,
		DB:          db,
		Key:         cfg.SecretsKey,
		KeyFile:     cfg.SecretsKeyFile,
		AllowDevKey: cfg.SecretsAllowDevKey,
		Cmd:         cfg.SecretsCmd,
		VaultAddr:   cfg.VaultAddr,
		VaultToken:  cfg.VaultToken,
		VaultRoleID: cfg.VaultRoleID,
		VaultSecret: cfg.VaultSecretID,
		VaultMount:  cfg.VaultMount,
		VaultKV:     cfg.VaultKVVersion,
	})
}

func secretsUsesDevKey(cfg config.Config) bool {
	backend := cfg.SecretsBackend
	if backend == "" {
		backend = "local"
	}
	return backend == "local" && cfg.SecretsAllowDevKey && cfg.SecretsKey == "" && cfg.SecretsKeyFile == ""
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
