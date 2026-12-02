// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
)

// GuestNetConfig specifies how shoal-live configures its transit NIC for HTTP transport.
type GuestNetConfig = models.GuestNetConfig

// GuestBootConfig is serialized to shoal/guestd.json on VirtualISO overlays.
type GuestBootConfig struct {
	Mode          string          `json:"mode"`
	ReadOnlyDisks bool            `json:"read_only_disks"`
	Transport     string          `json:"transport,omitempty"` // "sol" (default) | "http"
	URL           string          `json:"url,omitempty"`
	Token         string          `json:"token,omitempty"`
	CASHA256      string          `json:"ca_sha256,omitempty"`
	Net           *GuestNetConfig `json:"net,omitempty"`
}

var ifaceNameRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,32}$`)

// NormalizeMAC validates and normalizes a MAC address to lowercase colon-separated form.
// Accepts both ":" and "-" separators (e.g. "AA-BB-CC-DD-EE-FF" -> "aa:bb:cc:dd:ee:ff").
func NormalizeMAC(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("mac address is empty")
	}
	hw, err := net.ParseMAC(strings.ReplaceAll(s, "-", ":"))
	if err != nil {
		return "", fmt.Errorf("invalid mac address %q: %w", raw, err)
	}
	return strings.ToLower(hw.String()), nil
}

// ValidateGuestNetConfig validates a GuestNetConfig (nil is valid).
func ValidateGuestNetConfig(cfg *GuestNetConfig) error {
	if cfg == nil {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	switch mode {
	case "", "dhcp", "static":
	default:
		return fmt.Errorf("invalid net.mode %q (want dhcp or static)", cfg.Mode)
	}

	addr := strings.TrimSpace(cfg.Address)
	if mode == "static" {
		if addr == "" {
			return fmt.Errorf("net.address (CIDR) is required when net.mode is static")
		}
		if _, err := netip.ParsePrefix(addr); err != nil {
			return fmt.Errorf("invalid net.address %q: %w", cfg.Address, err)
		}
	} else if addr != "" {
		return fmt.Errorf("net.address is only valid when net.mode is static")
	}

	if gw := strings.TrimSpace(cfg.Gateway); gw != "" {
		if _, err := netip.ParseAddr(gw); err != nil {
			return fmt.Errorf("invalid net.gateway %q: %w", cfg.Gateway, err)
		}
	}
	for _, dns := range cfg.DNS {
		d := strings.TrimSpace(dns)
		if d == "" {
			continue
		}
		if _, err := netip.ParseAddr(d); err != nil {
			return fmt.Errorf("invalid net.dns entry %q: %w", dns, err)
		}
	}
	if iface := strings.TrimSpace(cfg.Interface); iface != "" {
		if !ifaceNameRe.MatchString(iface) {
			return fmt.Errorf("invalid net.interface %q", cfg.Interface)
		}
	}
	if mac := strings.TrimSpace(cfg.MAC); mac != "" {
		if _, err := NormalizeMAC(mac); err != nil {
			return fmt.Errorf("invalid net.mac: %w", err)
		}
	}
	if cfg.VLAN < 0 || cfg.VLAN > 4094 {
		return fmt.Errorf("invalid net.vlan %d (must be 0 or 1..4094)", cfg.VLAN)
	}
	return nil
}

// ParseCmdlineNet parses shoal.* kernel command-line networking parameters:
//   - shoal.net=dhcp (with optional shoal.vlan=<id>, shoal.mac=<mac>, shoal.iface=<if>)
//   - shoal.ip=<addr/prefix>::<gw>[:<dns1,dns2>][:<iface_or_mac>][:<vlan>]
//
// Returns (nil, nil) if no networking parameters are present.
func ParseCmdlineNet(cmdline map[string]string) (*GuestNetConfig, error) {
	if len(cmdline) == 0 {
		return nil, nil
	}
	rawIP := strings.TrimSpace(cmdline["shoal.ip"])
	rawNet := strings.TrimSpace(cmdline["shoal.net"])
	rawVLAN := strings.TrimSpace(cmdline["shoal.vlan"])
	rawMAC := strings.TrimSpace(cmdline["shoal.mac"])
	rawIface := strings.TrimSpace(cmdline["shoal.iface"])

	if rawIP == "" && rawNet == "" && rawVLAN == "" && rawMAC == "" && rawIface == "" {
		return nil, nil
	}

	cfg := &GuestNetConfig{}
	if rawIP != "" {
		cfg.Mode = "static"
		addrPart, rest, hasRest := strings.Cut(rawIP, "::")
		cfg.Address = strings.TrimSpace(addrPart)
		if hasRest && rest != "" {
			fields := strings.Split(rest, ":")
			if len(fields) >= 1 {
				cfg.Gateway = strings.TrimSpace(fields[0])
			}
			if len(fields) >= 2 && strings.TrimSpace(fields[1]) != "" {
				for _, d := range strings.Split(fields[1], ",") {
					if td := strings.TrimSpace(d); td != "" {
						cfg.DNS = append(cfg.DNS, td)
					}
				}
			}
			if len(fields) >= 3 && strings.TrimSpace(fields[2]) != "" {
				cand := strings.TrimSpace(fields[2])
				if normMAC, err := NormalizeMAC(cand); err == nil {
					cfg.MAC = normMAC
				} else {
					cfg.Interface = cand
				}
			}
			if len(fields) >= 4 && strings.TrimSpace(fields[3]) != "" {
				v, err := strconv.Atoi(strings.TrimSpace(fields[3]))
				if err != nil {
					return nil, fmt.Errorf("invalid vlan in shoal.ip %q: %w", rawIP, err)
				}
				cfg.VLAN = v
			}
			if len(fields) > 4 {
				return nil, fmt.Errorf("too many fields in shoal.ip %q", rawIP)
			}
		}
	} else {
		if rawNet != "" {
			cfg.Mode = strings.ToLower(rawNet)
		} else {
			cfg.Mode = "dhcp"
		}
	}

	if rawMAC != "" {
		normMAC, err := NormalizeMAC(rawMAC)
		if err != nil {
			return nil, fmt.Errorf("invalid shoal.mac: %w", err)
		}
		cfg.MAC = normMAC
	}
	if rawIface != "" {
		cfg.Interface = rawIface
	}
	if rawVLAN != "" {
		v, err := strconv.Atoi(rawVLAN)
		if err != nil {
			return nil, fmt.Errorf("invalid shoal.vlan %q: %w", rawVLAN, err)
		}
		cfg.VLAN = v
	}

	if err := ValidateGuestNetConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// DefaultExecNetCmd executes a network configuration command via os/exec.
func DefaultExecNetCmd(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// ConfigureNetwork brings up the guest's transit interface (DHCP or static IP,
// optional MAC/interface selection and 802.1Q VLAN) using iproute2 / DHCP tools.
// sysNetDir defaults to "/sys/class/net"; execCmd defaults to DefaultExecNetCmd.
func ConfigureNetwork(ctx context.Context, cfg GuestNetConfig, sysNetDir string, execCmd func(ctx context.Context, name string, args ...string) error) error {
	return configureNetworkWithOptions(ctx, cfg, sysNetDir, "/etc/resolv.conf", 5*time.Second, execCmd)
}

func configureNetworkWithOptions(
	ctx context.Context,
	cfg GuestNetConfig,
	sysNetDir string,
	resolvConfPath string,
	carrierWait time.Duration,
	execCmd func(ctx context.Context, name string, args ...string) error,
) error {
	if err := ValidateGuestNetConfig(&cfg); err != nil {
		return err
	}
	if strings.TrimSpace(sysNetDir) == "" {
		sysNetDir = "/sys/class/net"
	}
	if execCmd == nil {
		execCmd = DefaultExecNetCmd
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = "dhcp"
	}

	// 1. Bring loopback up.
	if err := execCmd(ctx, "ip", "link", "set", "lo", "up"); err != nil {
		return fmt.Errorf("netcfg: bring lo up: %w", err)
	}

	// 2. Resolve target physical NIC.
	nic, err := resolvePhysicalNIC(ctx, cfg, sysNetDir, carrierWait, execCmd)
	if err != nil {
		return err
	}

	// 3. Bring parent NIC up.
	if err := execCmd(ctx, "ip", "link", "set", nic, "up"); err != nil {
		return fmt.Errorf("netcfg: bring %s up: %w", nic, err)
	}

	target := nic
	// 4. Optional 802.1Q VLAN subinterface.
	if cfg.VLAN > 0 {
		_ = execCmd(ctx, "modprobe", "8021q") // best-effort; 8021q may be built-in
		vlanIf := fmt.Sprintf("%s.%d", nic, cfg.VLAN)
		if _, statErr := os.Stat(filepath.Join(sysNetDir, vlanIf)); statErr != nil {
			if err := execCmd(ctx, "ip", "link", "add", "link", nic, "name", vlanIf, "type", "vlan", "id", strconv.Itoa(cfg.VLAN)); err != nil {
				return fmt.Errorf("netcfg: create vlan %s: %w", vlanIf, err)
			}
		}
		if err := execCmd(ctx, "ip", "link", "set", vlanIf, "up"); err != nil {
			return fmt.Errorf("netcfg: bring vlan %s up: %w", vlanIf, err)
		}
		target = vlanIf
	}

	// 5. Configure IPv4/IPv6 addressing.
	if mode == "static" {
		if err := execCmd(ctx, "ip", "addr", "replace", strings.TrimSpace(cfg.Address), "dev", target); err != nil {
			return fmt.Errorf("netcfg: set static address on %s: %w", target, err)
		}
		if gw := strings.TrimSpace(cfg.Gateway); gw != "" {
			if err := execCmd(ctx, "ip", "route", "replace", "default", "via", gw, "dev", target); err != nil {
				return fmt.Errorf("netcfg: set default route via %s on %s: %w", gw, target, err)
			}
		}
		if len(cfg.DNS) > 0 && strings.TrimSpace(resolvConfPath) != "" {
			var b strings.Builder
			for _, d := range cfg.DNS {
				if td := strings.TrimSpace(d); td != "" {
					b.WriteString("nameserver ")
					b.WriteString(td)
					b.WriteByte('\n')
				}
			}
			if b.Len() > 0 {
				if err := os.WriteFile(resolvConfPath, []byte(b.String()), 0o644); err != nil {
					return fmt.Errorf("netcfg: write %s: %w", resolvConfPath, err)
				}
			}
		}
		return nil
	}

	// 6. DHCP (default): prefer dhclient, fall back to busybox udhcpc.
	if err := execCmd(ctx, "dhclient", "-1", target); err != nil {
		if err2 := execCmd(ctx, "udhcpc", "-i", target, "-n", "-q"); err2 != nil {
			return fmt.Errorf("netcfg: dhcp on %s failed (dhclient: %v; udhcpc: %w)", target, err, err2)
		}
	}
	return nil
}

func resolvePhysicalNIC(
	ctx context.Context,
	cfg GuestNetConfig,
	sysNetDir string,
	carrierWait time.Duration,
	execCmd func(ctx context.Context, name string, args ...string) error,
) (string, error) {
	if mac := strings.TrimSpace(cfg.MAC); mac != "" {
		wantMAC, err := NormalizeMAC(mac)
		if err != nil {
			return "", fmt.Errorf("netcfg: %w", err)
		}
		entries, err := os.ReadDir(sysNetDir)
		if err != nil {
			return "", fmt.Errorf("netcfg: read %s: %w", sysNetDir, err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.Name() != "lo" {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			raw, rerr := os.ReadFile(filepath.Join(sysNetDir, name, "address"))
			if rerr != nil {
				continue
			}
			gotMAC, merr := NormalizeMAC(string(raw))
			if merr == nil && gotMAC == wantMAC {
				return name, nil
			}
		}
		return "", fmt.Errorf("netcfg: no network interface matching MAC %s in %s", wantMAC, sysNetDir)
	}

	if iface := strings.TrimSpace(cfg.Interface); iface != "" {
		if _, err := os.Stat(filepath.Join(sysNetDir, iface)); err != nil {
			return "", fmt.Errorf("netcfg: interface %q not found in %s: %w", iface, sysNetDir, err)
		}
		return iface, nil
	}

	entries, err := os.ReadDir(sysNetDir)
	if err != nil {
		return "", fmt.Errorf("netcfg: read %s: %w", sysNetDir, err)
	}
	var candidates []string
	for _, e := range entries {
		if e.Name() == "lo" {
			continue
		}
		candidates = append(candidates, e.Name())
	}
	sort.Strings(candidates)
	if len(candidates) == 0 {
		return "", fmt.Errorf("netcfg: no non-loopback network interfaces found in %s", sysNetDir)
	}

	for _, c := range candidates {
		_ = execCmd(ctx, "ip", "link", "set", c, "up")
	}

	deadline := time.Now().Add(carrierWait)
	for {
		for _, c := range candidates {
			if hasCarrierOrUp(sysNetDir, c) {
				return c, nil
			}
		}
		if carrierWait <= 0 || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return candidates[0], nil
}

func hasCarrierOrUp(sysNetDir, iface string) bool {
	if b, err := os.ReadFile(filepath.Join(sysNetDir, iface, "carrier")); err == nil {
		if strings.TrimSpace(string(b)) == "1" {
			return true
		}
	}
	if b, err := os.ReadFile(filepath.Join(sysNetDir, iface, "operstate")); err == nil {
		if strings.EqualFold(strings.TrimSpace(string(b)), "up") {
			return true
		}
	}
	return false
}
