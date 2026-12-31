//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

import (
	"math"

	"golang.org/x/sys/unix"
)

func FreeDiskBytes(dir string) int64 {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0
	}
	if st.Bsize <= 0 {
		return 0
	}
	bsize := uint64(st.Bsize)
	if st.Bavail > math.MaxInt64/bsize {
		return math.MaxInt64
	}
	avail := st.Bavail * bsize
	if avail > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(avail)
}

func freeDiskBytes(dir string) int64 {
	return FreeDiskBytes(dir)
}
