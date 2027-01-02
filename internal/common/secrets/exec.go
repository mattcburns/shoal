// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	defaultExecTimeout = 10 * time.Second
	exitCodeNotFound   = 44
	exitCodeReadOnly   = 78
)

type ExecOptions struct {
	Command string
	Args    []string
	Timeout time.Duration
}

type Exec struct {
	cmd     string
	args    []string
	timeout time.Duration
}

func ParseExecCommand(raw string) (cmd string, args []string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil, fmt.Errorf("secrets: empty exec command")
	}
	if info, err := os.Stat(trimmed); err == nil && !info.IsDir() {
		return trimmed, nil, nil
	}
	var tokens []string
	var cur strings.Builder
	var quote rune
	escaped := false
	inToken := false
	flush := func() {
		if inToken {
			tokens = append(tokens, cur.String())
			cur.Reset()
			inToken = false
		}
	}
	for _, r := range trimmed {
		if escaped {
			if r != '"' {
				cur.WriteByte('\\')
			}
			cur.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}
		if r == '\\' && quote == '"' {
			escaped = true
			inToken = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			inToken = true
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			inToken = true
		case ' ', '\t':
			flush()
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return "", nil, fmt.Errorf("secrets: unterminated quote in exec command")
	}
	if escaped {
		cur.WriteByte('\\')
	}
	flush()
	if len(tokens) == 0 || tokens[0] == "" {
		return "", nil, fmt.Errorf("secrets: empty exec command")
	}
	return tokens[0], tokens[1:], nil
}

func NewExec(opts ExecOptions) (*Exec, error) {
	cmd := strings.TrimSpace(opts.Command)
	if cmd == "" {
		return nil, fmt.Errorf("secrets: empty exec command")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultExecTimeout
	}
	args := make([]string, len(opts.Args))
	copy(args, opts.Args)
	return &Exec{
		cmd:     cmd,
		args:    args,
		timeout: timeout,
	}, nil
}

func (e *Exec) buildArgs(op, ref string) []string {
	out := make([]string, 0, len(e.args)+2)
	out = append(out, e.args...)
	out = append(out, op, ref)
	return out
}

func (e *Exec) Get(ctx context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, e.cmd, e.buildArgs("get", ref)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			code := exitErr.ExitCode()
			if code == exitCodeNotFound || (code == 2 && strings.Contains(strings.ToLower(stderr.String()), "not found")) {
				return Credential{}, ErrNotFound
			}
			return Credential{}, fmt.Errorf("secrets: exec get exited %d", code)
		}
		return Credential{}, fmt.Errorf("secrets: exec get: %w", err)
	}
	var payload struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		return Credential{}, fmt.Errorf("secrets: exec get decode: %w", err)
	}
	return Credential{Username: payload.Username, Password: payload.Password}, nil
}

func (e *Exec) Put(ctx context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	tctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	stdinData, err := json.Marshal(map[string]string{
		"username": cred.Username,
		"password": cred.Password,
	})
	if err != nil {
		return fmt.Errorf("secrets: exec put marshal: %w", err)
	}
	cmd := exec.CommandContext(tctx, e.cmd, e.buildArgs("put", ref)...)
	cmd.Stdin = bytes.NewReader(stdinData)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			if exitErr.ExitCode() == exitCodeReadOnly {
				return ErrReadOnly
			}
			return fmt.Errorf("secrets: exec put exited %d", exitErr.ExitCode())
		}
		return fmt.Errorf("secrets: exec put: %w", err)
	}
	return nil
}

func (e *Exec) Delete(ctx context.Context, ref string) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	tctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, e.cmd, e.buildArgs("delete", ref)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			switch exitErr.ExitCode() {
			case exitCodeReadOnly:
				return ErrReadOnly
			case exitCodeNotFound:
				return nil
			}
			return fmt.Errorf("secrets: exec delete exited %d", exitErr.ExitCode())
		}
		return fmt.Errorf("secrets: exec delete: %w", err)
	}
	return nil
}
