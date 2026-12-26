// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type TransportMode string

const (
	TransportSOL   TransportMode = "sol"
	TransportHTTPS TransportMode = "https"
	TransportDual  TransportMode = "dual"
)

func ParseTransportMode(raw string) (TransportMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(TransportSOL):
		return TransportSOL, nil
	case string(TransportHTTPS):
		return TransportHTTPS, nil
	case string(TransportDual):
		return TransportDual, nil
	default:
		return "", fmt.Errorf("guestd: invalid transport mode %q (want sol, https, or dual)", raw)
	}
}

type GuestNetworkConfig struct {
	Mode      string `json:"mode,omitempty"`
	Interface string `json:"interface,omitempty"`
	Address   string `json:"address,omitempty"`
	Gateway   string `json:"gateway,omitempty"`
	VLAN      int    `json:"vlan,omitempty"`
}

type GuestConfig struct {
	Mode           string              `json:"mode,omitempty"`
	Transport      string              `json:"transport,omitempty"`
	APIURL         string              `json:"api_url,omitempty"`
	BootstrapToken string              `json:"bootstrap_token,omitempty"`
	CASHA256       string              `json:"ca_sha256,omitempty"`
	Network        *GuestNetworkConfig `json:"network,omitempty"`
	ReadOnlyDisks  bool                `json:"read_only_disks,omitempty"`
}

type GuestTransport interface {
	Name() string
	Start(ctx context.Context, hello GuestHello, handler func(context.Context, GuestRPCRequest) GuestRPCResponse) error
}

var defaultGuestConfigPaths = []string{
	"/mnt/cdrom/shoal/guestd.json",
	"/mnt/cdrom/SHOAL/GUESTD.JSON",
	"/mnt/seed/shoal/guestd.json",
	"/cdrom/shoal/guestd.json",
}

func LoadGuestConfig(path string) (GuestConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return GuestConfig{}, err
	}
	var cfg GuestConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return GuestConfig{}, fmt.Errorf("guestd: parse config %s: %w", path, err)
	}
	return cfg, nil
}

func FindGuestConfig(explicitPath string) (string, GuestConfig, error) {
	if p := strings.TrimSpace(explicitPath); p != "" {
		cfg, err := LoadGuestConfig(p)
		if err != nil {
			return "", GuestConfig{}, err
		}
		return p, cfg, nil
	}
	for _, cand := range defaultGuestConfigPaths {
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			cfg, err := LoadGuestConfig(cand)
			if err != nil {
				return cand, GuestConfig{}, err
			}
			return cand, cfg, nil
		}
	}
	return "", GuestConfig{}, nil
}

type SOLTransport struct {
	daemon *GuestDaemon
}

func (s *SOLTransport) Name() string {
	return string(TransportSOL)
}

func (s *SOLTransport) Start(ctx context.Context, hello GuestHello, handler func(context.Context, GuestRPCRequest) GuestRPCResponse) error {
	return s.daemon.serveSOL(ctx, hello, handler)
}
