// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestValidateGuestNetConfig(t *testing.T) {
	if err := ValidateGuestNetConfig(nil); err != nil {
		t.Fatalf("nil config should be valid: %v", err)
	}
	validCases := []*GuestNetConfig{
		{},
		{Mode: "dhcp", VLAN: 100, MAC: "AA:BB:CC:DD:EE:FF"},
		{Mode: "static", Address: "10.20.30.40/24", Gateway: "10.20.30.1", DNS: []string{"1.1.1.1", "8.8.8.8"}, Interface: "ens3f0", VLAN: 4094},
		{Mode: "static", Address: "192.168.1.50/24", MAC: "aa-bb-cc-dd-ee-ff"},
	}
	for i, tc := range validCases {
		if err := ValidateGuestNetConfig(tc); err != nil {
			t.Fatalf("valid case %d failed: %v", i, err)
		}
	}

	invalidCases := []*GuestNetConfig{
		{Mode: "manual"},
		{Mode: "static"},                                 // missing address
		{Mode: "static", Address: "10.20.30.40"},         // missing prefix
		{Mode: "dhcp", Address: "10.20.30.40/24"},        // address with dhcp
		{Mode: "static", Address: "10.20.30.40/24", Gateway: "not-an-ip"},
		{Mode: "static", Address: "10.20.30.40/24", DNS: []string{"bad-dns"}},
		{Mode: "dhcp", MAC: "not-a-mac"},
		{Mode: "dhcp", Interface: "eth0;rm -rf /"},
		{Mode: "dhcp", VLAN: -1},
		{Mode: "dhcp", VLAN: 4095},
	}
	for i, tc := range invalidCases {
		if err := ValidateGuestNetConfig(tc); err == nil {
			t.Fatalf("invalid case %d unexpectedly passed: %+v", i, tc)
		}
	}
}

func TestParseCmdlineNet(t *testing.T) {
	if cfg, err := ParseCmdlineNet(map[string]string{"shoal.ro": "1"}); err != nil || cfg != nil {
		t.Fatalf("expected (nil, nil) when no net params, got (%+v, %v)", cfg, err)
	}

	cfg, err := ParseCmdlineNet(map[string]string{
		"shoal.net":  "dhcp",
		"shoal.vlan": "200",
		"shoal.mac":  "AA-BB-CC-DD-EE-FF",
	})
	if err != nil {
		t.Fatalf("ParseCmdlineNet dhcp: %v", err)
	}
	if cfg.Mode != "dhcp" || cfg.VLAN != 200 || cfg.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("unexpected dhcp cfg: %+v", cfg)
	}

	cfg, err = ParseCmdlineNet(map[string]string{
		"shoal.ip": "10.20.30.40/24::10.20.30.1:8.8.8.8,1.1.1.1:ens3f0:100",
	})
	if err != nil {
		t.Fatalf("ParseCmdlineNet static: %v", err)
	}
	if cfg.Mode != "static" || cfg.Address != "10.20.30.40/24" || cfg.Gateway != "10.20.30.1" ||
		!reflect.DeepEqual(cfg.DNS, []string{"8.8.8.8", "1.1.1.1"}) || cfg.Interface != "ens3f0" || cfg.VLAN != 100 {
		t.Fatalf("unexpected static cfg: %+v", cfg)
	}

	cfg, err = ParseCmdlineNet(map[string]string{
		"shoal.ip": "10.20.30.40/24::10.20.30.1::aa-bb-cc-dd-ee-ff:55",
	})
	if err != nil {
		t.Fatalf("ParseCmdlineNet static+mac: %v", err)
	}
	if cfg.MAC != "aa:bb:cc:dd:ee:ff" || cfg.Interface != "" || cfg.VLAN != 55 {
		t.Fatalf("unexpected static+mac cfg: %+v", cfg)
	}

	if _, err := ParseCmdlineNet(map[string]string{"shoal.ip": "not-a-cidr"}); err == nil {
		t.Fatalf("expected error on invalid shoal.ip")
	}
}

func makeFakeSysNet(t *testing.T, nics map[string]struct {
	mac       string
	carrier   string
	operstate string
}) string {
	t.Helper()
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "lo"), 0o755)
	for name, info := range nics {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if info.mac != "" {
			_ = os.WriteFile(filepath.Join(dir, "address"), []byte(info.mac+"\n"), 0o644)
		}
		if info.carrier != "" {
			_ = os.WriteFile(filepath.Join(dir, "carrier"), []byte(info.carrier+"\n"), 0o644)
		}
		if info.operstate != "" {
			_ = os.WriteFile(filepath.Join(dir, "operstate"), []byte(info.operstate+"\n"), 0o644)
		}
	}
	return root
}

func TestConfigureNetworkStaticWithMACAndVLAN(t *testing.T) {
	sysNet := makeFakeSysNet(t, map[string]struct {
		mac       string
		carrier   string
		operstate string
	}{
		"eth0": {mac: "11:22:33:44:55:66", carrier: "0"},
		"eth1": {mac: "aa:bb:cc:dd:ee:ff", carrier: "1"},
	})
	resolv := filepath.Join(t.TempDir(), "resolv.conf")

	var cmds []string
	runner := func(_ context.Context, name string, args ...string) error {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		return nil
	}

	err := configureNetworkWithOptions(context.Background(), GuestNetConfig{
		Mode:    "static",
		Address: "10.20.30.40/24",
		Gateway: "10.20.30.1",
		DNS:     []string{"1.1.1.1", "9.9.9.9"},
		MAC:     "AA:BB:CC:DD:EE:FF",
		VLAN:    100,
	}, sysNet, resolv, 10*time.Millisecond, runner)
	if err != nil {
		t.Fatalf("configureNetworkWithOptions: %v", err)
	}

	want := []string{
		"ip link set lo up",
		"ip link set eth1 up",
		"modprobe 8021q",
		"ip link add link eth1 name eth1.100 type vlan id 100",
		"ip link set eth1.100 up",
		"ip addr replace 10.20.30.40/24 dev eth1.100",
		"ip route replace default via 10.20.30.1 dev eth1.100",
	}
	if !reflect.DeepEqual(cmds, want) {
		t.Fatalf("commands mismatch:\n got: %v\nwant: %v", cmds, want)
	}
	rawResolv, err := os.ReadFile(resolv)
	if err != nil {
		t.Fatalf("read resolv.conf: %v", err)
	}
	if string(rawResolv) != "nameserver 1.1.1.1\nnameserver 9.9.9.9\n" {
		t.Fatalf("unexpected resolv.conf: %q", string(rawResolv))
	}
}

func TestConfigureNetworkDHCPCarrierFallbackAndUdhcpc(t *testing.T) {
	sysNet := makeFakeSysNet(t, map[string]struct {
		mac       string
		carrier   string
		operstate string
	}{
		"eth0": {mac: "11:22:33:44:55:66", carrier: "0", operstate: "down"},
		"eth1": {mac: "aa:bb:cc:dd:ee:ff", carrier: "1", operstate: "up"},
	})

	var cmds []string
	runner := func(_ context.Context, name string, args ...string) error {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		if name == "dhclient" {
			return errors.New("dhclient not found")
		}
		return nil
	}

	err := configureNetworkWithOptions(context.Background(), GuestNetConfig{
		Mode: "dhcp",
		VLAN: 20,
	}, sysNet, "", 10*time.Millisecond, runner)
	if err != nil {
		t.Fatalf("configureNetworkWithOptions dhcp: %v", err)
	}

	want := []string{
		"ip link set lo up",
		"ip link set eth0 up",
		"ip link set eth1 up",
		"ip link set eth1 up",
		"modprobe 8021q",
		"ip link add link eth1 name eth1.20 type vlan id 20",
		"ip link set eth1.20 up",
		"dhclient -1 eth1.20",
		"udhcpc -i eth1.20 -n -q",
	}
	if !reflect.DeepEqual(cmds, want) {
		t.Fatalf("commands mismatch:\n got: %v\nwant: %v", cmds, want)
	}
}

func TestConfigureNetworkNoCarrierFallsBackToFirstSortedNIC(t *testing.T) {
	sysNet := makeFakeSysNet(t, map[string]struct {
		mac       string
		carrier   string
		operstate string
	}{
		"ens4": {carrier: "0", operstate: "down"},
		"ens3": {carrier: "0", operstate: "down"},
	})

	var gotDHCP string
	runner := func(_ context.Context, name string, args ...string) error {
		if name == "dhclient" {
			gotDHCP = strings.Join(args, " ")
		}
		return nil
	}

	err := configureNetworkWithOptions(context.Background(), GuestNetConfig{
		Mode: "dhcp",
	}, sysNet, "", 0, runner)
	if err != nil {
		t.Fatalf("configureNetworkWithOptions: %v", err)
	}
	if gotDHCP != "-1 ens3" {
		t.Fatalf("expected fallback to first sorted NIC ens3, got dhclient %q", gotDHCP)
	}
}
