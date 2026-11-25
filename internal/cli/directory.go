package cli

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/ocipull"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/deploy/job"
	"github.com/mattcburns/shoal/internal/deploy/jobstore"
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

func openJobStore(cfg config.Config) (jobstore.Store, func(), error) {
	dir := cfg.JobsDir
	if dir == "" {
		dir = defaultDataSubdir("jobs")
	}
	st, err := jobstore.NewFileStore(dir)
	if err != nil {
		return nil, nil, err
	}
	return st, nil, nil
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

func openSecrets(cfg config.Config) secrets.Backend {
	dir := cfg.SecretsDir
	if dir == "" {
		dir = defaultDataSubdir("secrets")
	}
	if fb, err := secrets.NewFile(dir); err == nil {
		return fb
	}
	return secrets.NewMemory()
}

func openImagePuller(cfg config.Config) job.ImagePuller {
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
