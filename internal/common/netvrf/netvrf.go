// SPDX-License-Identifier: AGPL-3.0-or-later

package netvrf

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const maxIfaceNameLen = 15

var ifaceNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func ValidateName(vrf string) error {
	name := strings.TrimSpace(vrf)
	if name == "" {
		return nil
	}
	if len(name) > maxIfaceNameLen {
		return fmt.Errorf("netvrf: interface name %q exceeds %d characters", name, maxIfaceNameLen)
	}
	if !ifaceNameRe.MatchString(name) {
		return fmt.Errorf("netvrf: invalid interface name %q", name)
	}
	return nil
}

func ListenConfig(vrf string) (*net.ListenConfig, error) {
	name := strings.TrimSpace(vrf)
	ctrl, err := controlFunc(name)
	if err != nil {
		return nil, err
	}
	return &net.ListenConfig{Control: ctrl}, nil
}

func Listen(ctx context.Context, network, addr, vrf string) (net.Listener, error) {
	lc, err := ListenConfig(vrf)
	if err != nil {
		return nil, err
	}
	return lc.Listen(ctx, network, addr)
}

func Dialer(vrf string, timeout time.Duration) (*net.Dialer, error) {
	name := strings.TrimSpace(vrf)
	ctrl, err := controlFunc(name)
	if err != nil {
		return nil, err
	}
	return &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		Control:   ctrl,
	}, nil
}

func ConfigureTransport(tr *http.Transport, vrf string) error {
	name := strings.TrimSpace(vrf)
	if name == "" || tr == nil {
		return nil
	}
	d, err := Dialer(name, 30*time.Second)
	if err != nil {
		return err
	}
	tr.DialContext = d.DialContext
	return nil
}
