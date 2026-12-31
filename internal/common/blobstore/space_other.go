//go:build !unix && !windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

func FreeDiskBytes(string) int64 {
	return 0
}

func freeDiskBytes(dir string) int64 {
	return FreeDiskBytes(dir)
}
