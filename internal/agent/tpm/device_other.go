// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package tpm

func OpenDefault() (*Client, error) {
	return nil, ErrUnsupportedPlatform
}

func readEventLog() ([]byte, error) {
	return nil, ErrUnsupportedPlatform
}

func readSecureBootSummary() string {
	return "unknown"
}
