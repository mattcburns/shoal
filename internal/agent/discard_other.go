//go:build !linux

package agent

import (
	"fmt"
	"os"
)

// discardDevice is a Linux-only block ioctl; non-Linux platforms fall back to zero-wipe in tests.
func discardDevice(_ *os.File) (bool, error) {
	return false, fmt.Errorf("blkdiscard unsupported on this OS")
}
