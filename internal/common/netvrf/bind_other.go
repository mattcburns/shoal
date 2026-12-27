//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package netvrf

import (
	"fmt"
	"syscall"
)

func controlFunc(vrf string) (func(network, address string, c syscall.RawConn) error, error) {
	if err := ValidateName(vrf); err != nil {
		return nil, err
	}
	if vrf == "" {
		return nil, nil
	}
	return nil, fmt.Errorf("netvrf: VRF binding %q is only supported on Linux", vrf)
}
