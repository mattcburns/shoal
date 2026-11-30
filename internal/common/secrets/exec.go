// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const execExitReadOnly = 78

// Exec runs SHOAL_SECRETS_CMD get|put|delete <ref>.
// Put sends the credential JSON on stdin. The password is not placed on argv
// or in the child environment. Exit 78 on put or delete is ErrNotImplemented.
// Exit 2 is ErrNotFound. Delete treats ErrNotFound as success.
type Exec struct {
	cmd     string
	timeout time.Duration
}

// NewExec returns an exec backend. cmd is a single executable path.
func NewExec(cmd string) (*Exec, error) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return nil, fmt.Errorf("secrets: SHOAL_SECRETS_CMD is required")
	}
	return &Exec{cmd: cmd, timeout: 10 * time.Second}, nil
}

func (e *Exec) Put(ctx context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	_, err = e.run(ctx, "put", ref, raw)
	return err
}

func (e *Exec) Get(ctx context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	out, err := e.run(ctx, "get", ref, nil)
	if err != nil {
		return Credential{}, err
	}
	var cred Credential
	if err := json.Unmarshal(out, &cred); err != nil {
		return Credential{}, fmt.Errorf("secrets: exec get %s: invalid JSON", ref)
	}
	return cred, nil
}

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

func (e *Exec) run(ctx context.Context, op, ref string, stdin []byte) ([]byte, error) {
	timeout := e.timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.cmd, op, ref)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		switch ee.ExitCode() {
		case execExitReadOnly:
			if op != "get" {
				return nil, fmt.Errorf("%w", ErrNotImplemented)
			}
		case 2:
			return nil, ErrNotFound
		}
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("secrets: exec %s %s: %w", op, ref, ctx.Err())
	}
	return nil, fmt.Errorf("secrets: exec %s %s failed", op, ref)
}
