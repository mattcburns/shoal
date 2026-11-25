//go:build linux

package agent

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	ioctlBLKDISCARD   = 0x1277
	ioctlBLKGETSIZE64 = 0x80081272
)

// discardDevice issues Linux BLKDISCARD on a block device when supported.
// Returns (true, nil) if discard succeeded, or (false, err) if unsupported/failed.
func discardDevice(f *os.File) (bool, error) {
	var size uint64
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), ioctlBLKGETSIZE64, uintptr(unsafe.Pointer(&size))); errno != 0 {
		return false, fmt.Errorf("blkgetsize64: %w", errno)
	}
	if size == 0 {
		return false, fmt.Errorf("blkdiscard: device size is 0")
	}
	rng := [2]uint64{0, size}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), ioctlBLKDISCARD, uintptr(unsafe.Pointer(&rng[0]))); errno != 0 {
		return false, fmt.Errorf("blkdiscard: %w", errno)
	}
	return true, nil
}
