// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package tpm

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const (
	eventLogStash   = "/var/lib/shoal/tpm-eventlog"
	securityFSPath  = "/sys/kernel/security"
	secureBootEFIV  = "/sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c"
	setupModeEFIV   = "/sys/firmware/efi/efivars/SetupMode-8be4df61-93ca-11d2-aa0d-00e098032b8c"
	eventLogRetries = 20
	eventLogWait    = 250 * time.Millisecond
)

type linuxTransport struct {
	fd int
}

func OpenDefault() (*Client, error) {
	var lastErr error
	for _, dev := range []string{"/dev/tpmrm0", "/dev/tpm0"} {
		fd, err := unix.Open(dev, unix.O_RDWR|unix.O_CLOEXEC, 0)
		if err == nil {
			return NewClient(&linuxTransport{fd: fd}), nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("tpm: open device failed: %w", lastErr)
}

func (t *linuxTransport) Transmit(cmd []byte) ([]byte, error) {
	for {
		n, err := unix.Write(t.fd, cmd)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("tpm: write: %w", err)
		}
		if n != len(cmd) {
			return nil, fmt.Errorf("tpm: short write (%d of %d bytes)", n, len(cmd))
		}
		break
	}
	buf := make([]byte, 4096)
	for {
		n, err := unix.Read(t.fd, buf)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("tpm: read: %w", err)
		}
		if n == 0 {
			return nil, fmt.Errorf("tpm: read: %w", io.EOF)
		}
		return buf[:n], nil
	}
}

func (t *linuxTransport) Close() error {
	if t.fd < 0 {
		return nil
	}
	fd := t.fd
	t.fd = -1
	return unix.Close(fd)
}

func ensureSecurityFS() {
	_ = os.MkdirAll(securityFSPath, 0o750)
	_ = unix.Mount("securityfs", securityFSPath, "securityfs", 0, "")
}

func eventLogCandidates() []string {
	out := []string{eventLogStash}
	matches, err := filepath.Glob("/sys/kernel/security/tpm*/binary_bios_measurements")
	if err == nil {
		out = append(out, matches...)
	}
	return out
}

func readEventLog() ([]byte, error) {
	ensureSecurityFS()
	var lastErr error
	for range eventLogRetries {
		for _, path := range eventLogCandidates() {
			b, err := os.ReadFile(path)
			if err == nil && len(b) > 0 {
				return b, nil
			}
			if err != nil {
				lastErr = err
			} else {
				lastErr = fmt.Errorf("tpm: empty event log at %s", path)
			}
		}
		time.Sleep(eventLogWait)
		ensureSecurityFS()
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("tpm: event log unavailable")
	}
	return nil, lastErr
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
