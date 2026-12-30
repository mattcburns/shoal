//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

import (
	"math"

	"golang.org/x/sys/windows"
)

func FreeDiskBytes(dir string) int64 {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	var freeAvail, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeAvail, &total, &totalFree); err != nil {
		return 0
	}
	if freeAvail > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(freeAvail)
}

func freeDiskBytes(dir string) int64 {
	return FreeDiskBytes(dir)
}
