package job

import (
	"fmt"
	"path"
	"strings"
)

// Install modes for live/install media strategies.
const (
	InstallModeSimulate    = "simulate"
	InstallModeWrite       = "write"
	InstallModeAutoinstall = "autoinstall"
	InstallModePrep        = "prep"
)

// ResolveISOFromProfile turns a profile's iso_base into a BMC-reachable HTTP(S) URL.
//
// Rules:
//   - empty iso_base → error
//   - http(s)://… → returned as-is
//   - otherwise requires baseURL and appends .iso if missing
func ResolveISOFromProfile(isoBase, baseURL string) (string, error) {
	isoBase = strings.TrimSpace(isoBase)
	if isoBase == "" {
		return "", fmt.Errorf("iso: profile iso_base is empty")
	}
	lower := strings.ToLower(isoBase)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return isoBase, nil
	}
	name := isoBase
	if !strings.HasSuffix(lower, ".iso") {
		name += ".iso"
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if base == "" {
		return "", fmt.Errorf("iso: empty base URL")
	}
	if name == "" || name == "." || name == "/" {
		return "", fmt.Errorf("iso: empty filename")
	}
	return base + "/" + name, nil
}
