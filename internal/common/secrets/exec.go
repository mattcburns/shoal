// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// ErrNotImplemented is returned when a backend cannot perform the
// operation. Exec returns it when the helper exits 78 (EX_CONFIG).
var ErrNotImplemented = errors.New("secrets: not implemented")

const (
	// defaultExecTimeout matches the exec helper contract.
	defaultExecTimeout = 10 * time.Second
	// exitNotFound is sysexits.h EX_NOINPUT (missing credential).
	exitNotFound = 66
	// exitNotImplemented is sysexits.h EX_CONFIG (read-only helper).
	exitNotImplemented = 78
	// maxExecOutput bounds a helper's stdout so a bad helper cannot
	// grow memory without limit. Credentials are far smaller.
	maxExecOutput = 256 << 10
)

// Exec is a Backend that delegates to an external helper executable.
// The helper is not a shell command.
//
//	get <ref>     stdout is {"username","password"}
//	put <ref>     that JSON is written on stdin and nowhere else
//	delete <ref>
//
// Stderr is discarded so a helper cannot push a password into Shoal's
// error text. The process environment is inherited and never extended
// with the credential.
type Exec struct {
	cmd     string
	timeout time.Duration
}

// NewExec returns a helper-command backend.
// A timeout of zero or less uses the 10s default.
// cmd is the executable path, not a shell line. An empty command is rejected.
func NewExec(cmd string, timeout time.Duration) (*Exec, error) {
	if strings.TrimSpace(cmd) == "" {
		return nil, fmt.Errorf("secrets: empty exec command")
	}
	if timeout <= 0 {
		timeout = defaultExecTimeout
	}
	return &Exec{cmd: cmd, timeout: timeout}, nil
}

var _ Backend = (*Exec)(nil)

// Put runs "<cmd> put <ref>" with the credential JSON on stdin.
func (e *Exec) Put(ctx context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	plain, err := json.Marshal(credentialWire{Username: cred.Username, Password: cred.Password})
	if err != nil {
		// Do not wrap err. Marshal's error text can include the value.
		return fmt.Errorf("secrets: marshal: invalid credential")
	}
	defer wipe(plain)
	_, err = e.run(ctx, "put", ref, plain)
	return err
}

// Get runs "<cmd> get <ref>" and decodes {"username","password"} from stdout.
func (e *Exec) Get(ctx context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	out, err := e.run(ctx, "get", ref, nil)
	if err != nil {
		return Credential{}, err
	}
	defer wipe(out)
	var wire credentialWire
	if err := json.Unmarshal(out, &wire); err != nil {
		return Credential{}, fmt.Errorf("secrets: exec get: invalid json")
	}
	return Credential{Username: wire.Username, Password: wire.Password}, nil
}

// Delete runs "<cmd> delete <ref>". Exit 66 (not found) is not an error.
func (e *Exec) Delete(ctx context.Context, ref string) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	_, err := e.run(ctx, "delete", ref, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// run executes e.cmd with op and ref as the only arguments.
// stdin is attached only when non-nil. The password is not added to
// argv or the environment.
func (e *Exec) run(ctx context.Context, op, ref string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, e.cmd, op, ref)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Stderr = io.Discard
	stdout := &cappedBuffer{max: maxExecOutput}
	cmd.Stdout = stdout

	err := cmd.Run()
	if err != nil {
		wipe(stdout.bytes())
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("secrets: exec %s: timeout: %w", op, context.DeadlineExceeded)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, fmt.Errorf("secrets: exec %s: %w", op, context.Canceled)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			switch exitErr.ExitCode() {
			case exitNotFound:
				return nil, ErrNotFound
			case exitNotImplemented:
				return nil, ErrNotImplemented
			}
			return nil, fmt.Errorf("secrets: exec %s: exit %d", op, exitErr.ExitCode())
		}
		return nil, fmt.Errorf("secrets: exec %s: %w", op, err)
	}
	if stdout.overflow {
		wipe(stdout.bytes())
		return nil, fmt.Errorf("secrets: exec %s: output too large", op)
	}
	return stdout.bytes(), nil
}

// cappedBuffer keeps at most max bytes. Further writes are discarded
// and overflow is set, so a large stdout cannot fill the pipe and stall
// the helper.
type cappedBuffer struct {
	b        bytes.Buffer
	max      int
	overflow bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	remain := c.max - c.b.Len()
	if remain <= 0 {
		c.overflow = true
		return len(p), nil
	}
	if len(p) > remain {
		c.overflow = true
		_, _ = c.b.Write(p[:remain])
		return len(p), nil
	}
	return c.b.Write(p)
}

func (c *cappedBuffer) bytes() []byte {
	return c.b.Bytes()
}
