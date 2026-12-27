//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package netvrf

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func controlFunc(vrf string) (func(network, address string, c syscall.RawConn) error, error) {
	if err := ValidateName(vrf); err != nil {
		return nil, err
	}
	if vrf == "" {
		return nil, nil
	}
	return func(_, _ string, c syscall.RawConn) error {
		var sockErr error
		err := c.Control(func(fd uintptr) {
			sockErr = unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, vrf)
		})
		if err != nil {
			return err
		}
		return sockErr
	}, nil
}
