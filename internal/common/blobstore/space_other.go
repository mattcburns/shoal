//go:build !unix && !windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

func freeDiskBytes(string) int64 {
	return 0
}
