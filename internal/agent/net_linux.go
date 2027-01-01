// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

func ConfigureGuestNetwork(ctx context.Context, cfg *GuestNetworkConfig) error {
	if cfg == nil {
		return nil
	}
	deadline := time.Now().Add(60 * time.Second)
	var lastErr error
	for {
		lastErr = configureGuestNetworkOnce(ctx, cfg)
		if lastErr == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func configureGuestNetworkOnce(ctx context.Context, cfg *GuestNetworkConfig) error {
	_ = exec.CommandContext(ctx, "ip", "link", "set", "lo", "up").Run()

	iface := strings.TrimSpace(cfg.Interface)
	if iface == "" {
		var err error
		iface, err = pickDefaultGuestInterface()
		if err != nil {
			return err
		}
	}
	if err := exec.CommandContext(ctx, "ip", "link", "set", iface, "up").Run(); err != nil {
		return fmt.Errorf("guestd: bring up %s: %w", iface, err)
	}

	dev := iface
	if cfg.VLAN > 0 {
		if cfg.VLAN > 4094 {
			return fmt.Errorf("guestd: invalid vlan %d", cfg.VLAN)
		}
		_ = exec.CommandContext(ctx, "modprobe", "8021q").Run()
		vlanDev := iface + "." + strconv.Itoa(cfg.VLAN)
		if _, err := os.Stat("/sys/class/net/" + vlanDev); err != nil {
			if err := exec.CommandContext(ctx, "ip", "link", "add", "link", iface, "name", vlanDev, "type", "vlan", "id", strconv.Itoa(cfg.VLAN)).Run(); err != nil {
				return fmt.Errorf("guestd: create vlan %s: %w", vlanDev, err)
			}
		}
		if err := exec.CommandContext(ctx, "ip", "link", "set", vlanDev, "up").Run(); err != nil {
			return fmt.Errorf("guestd: bring up vlan %s: %w", vlanDev, err)
		}
		dev = vlanDev
	}

	if strings.EqualFold(strings.TrimSpace(cfg.Mode), "static") {
		addr := strings.TrimSpace(cfg.Address)
		if addr == "" {
			return fmt.Errorf("guestd: static network mode requires address")
		}
		if err := exec.CommandContext(ctx, "ip", "addr", "replace", addr, "dev", dev).Run(); err != nil {
			return fmt.Errorf("guestd: assign %s on %s: %w", addr, dev, err)
		}
		if gw := strings.TrimSpace(cfg.Gateway); gw != "" {
			if err := exec.CommandContext(ctx, "ip", "route", "replace", "default", "via", gw, "dev", dev).Run(); err != nil {
				return fmt.Errorf("guestd: set gateway %s via %s: %w", gw, dev, err)
			}
		}
		return nil
	}

	if _, err := exec.LookPath("dhclient"); err == nil {
		if err := exec.CommandContext(ctx, "dhclient", "-1", dev).Run(); err != nil {
			return fmt.Errorf("guestd: dhclient on %s: %w", dev, err)
		}
		return nil
	}
	if _, err := exec.LookPath("udhcpc"); err == nil {
		if err := exec.CommandContext(ctx, "udhcpc", "-i", dev, "-n", "-q").Run(); err != nil {
			return fmt.Errorf("guestd: udhcpc on %s: %w", dev, err)
		}
		return nil
	}
	return fmt.Errorf("guestd: neither dhclient nor udhcpc found for dhcp on %s", dev)
}

func pickDefaultGuestInterface() (string, error) {
	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return "", fmt.Errorf("guestd: list /sys/class/net: %w", err)
	}
	var preferred []string
	var fallback []string
	for _, ent := range entries {
		name := ent.Name()
		if name == "lo" || strings.HasPrefix(name, "bond") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "veth") {
			continue
		}
		if strings.HasPrefix(name, "en") || strings.HasPrefix(name, "eth") {
			preferred = append(preferred, name)
		} else {
			fallback = append(fallback, name)
		}
	}
	sort.Strings(preferred)
	if len(preferred) > 0 {
		return preferred[0], nil
	}
	sort.Strings(fallback)
	if len(fallback) > 0 {
		return fallback[0], nil
	}
	return "", fmt.Errorf("guestd: no network interfaces found")
}
