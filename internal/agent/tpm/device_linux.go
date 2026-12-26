// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package tpm

import (
	"fmt"
	"os"
)

const (
	eventLogPath   = "/sys/kernel/security/tpm0/binary_bios_measurements"
	secureBootEFIV = "/sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c"
	setupModeEFIV  = "/sys/firmware/efi/efivars/SetupMode-8be4df61-93ca-11d2-aa0d-00e098032b8c"
)

type linuxTransport struct {
	f *os.File
}

func OpenDefault() (*Client, error) {
	var lastErr error
	for _, dev := range []string{"/dev/tpmrm0", "/dev/tpm0"} {
		f, err := os.OpenFile(dev, os.O_RDWR, 0)
		if err == nil {
			return NewClient(&linuxTransport{f: f}), nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("tpm: open device failed: %w", lastErr)
}

func (t *linuxTransport) Transmit(cmd []byte) ([]byte, error) {
	if _, err := t.f.Write(cmd); err != nil {
		return nil, fmt.Errorf("tpm: write: %w", err)
	}
	buf := make([]byte, 4096)
	n, err := t.f.Read(buf)
	if err != nil {
		return nil, fmt.Errorf("tpm: read: %w", err)
	}
	return buf[:n], nil
}

func (t *linuxTransport) Close() error {
	return t.f.Close()
}

func readEventLog() ([]byte, error) {
	return os.ReadFile(eventLogPath)
}

func readSecureBootSummary() string {
	sbRaw, sbErr := os.ReadFile(secureBootEFIV)
	if sbErr != nil || len(sbRaw) < 5 {
		return "unknown"
	}
	smRaw, smErr := os.ReadFile(setupModeEFIV)
	setupMode := false
	if smErr == nil && len(smRaw) >= 5 {
		setupMode = smRaw[4] == 1
	}
	if setupMode {
		return "setup_mode"
	}
	if sbRaw[4] == 1 {
		return "enabled"
	}
	return "disabled"
}
