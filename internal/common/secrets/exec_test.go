// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Re-exec the test binary (os.Args[0]) so the helper runs on Windows
// without a shell script. TestMain impersonates the helper when the
// parent has set execHelperPIDEnv. The testing package patches stdout
// inside a Test function, so the helper has to run from TestMain.

const (
	execHelperPIDEnv = "SHOAL_SECRETS_EXEC_HELPER_PID"
	helperDirEnv     = "SHOAL_SECRETS_HELPER_DIR"
	helperModeEnv    = "SHOAL_SECRETS_HELPER_MODE"
	helperCodeEnv    = "SHOAL_SECRETS_HELPER_CODE"
	helperRecordEnv  = "SHOAL_SECRETS_HELPER_RECORD"

	helperModeStore   = "store"
	helperModeSleep   = "sleep"
	helperModeExit    = "exit"
	helperModeBadJSON = "badjson"

	// badJSONPassword is embedded in the helper's invalid stdout.
	// Error text from Get must not contain it.
	badJSONPassword = "pw-exec-sentinel-badjson"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv(execHelperPIDEnv) != "" {
		os.Exit(execHelperMain())
	}
	if err := os.Setenv(execHelperPIDEnv, strconv.Itoa(os.Getpid())); err != nil {
		fmt.Fprintf(os.Stderr, "secrets exec helper: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func execHelperMain() int {
	args := flag.Args()
	stdin, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return 1
	}
	if err := writeHelperRecord(os.Args, stdin); err != nil {
		return 1
	}
	switch os.Getenv(helperModeEnv) {
	case helperModeSleep:
		time.Sleep(5 * time.Second)
		return 0
	case helperModeExit:
		return helperExitCode()
	case helperModeBadJSON:
		if len(args) > 0 && args[0] == "get" {
			fmt.Fprintf(os.Stdout, `{"username":"u","password":"%s"`, badJSONPassword)
		}
		return 0
	default:
		return helperStore(args, stdin)
	}
}

func helperExitCode() int {
	s := os.Getenv(helperCodeEnv)
	if s == "" {
		return 1
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 1
	}
	return n
}

func writeHelperRecord(args []string, stdin []byte) error {
	dir := os.Getenv(helperRecordEnv)
	if dir == "" {
		return nil
	}
	rec := execTrace{Args: args, Env: os.Environ(), Stdin: string(stdin)}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, strconv.Itoa(os.Getpid())+".json")
	return os.WriteFile(path, raw, 0o600)
}

func helperStore(args []string, stdin []byte) int {
	if len(args) != 2 {
		return 2
	}
	op, ref := args[0], args[1]
	dir := os.Getenv(helperDirEnv)
	if dir == "" {
		return 2
	}
	path := filepath.Join(dir, ref+".json")
	switch op {
	case "get":
		b, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return 66
			}
			return 1
		}
		if _, err := os.Stdout.Write(b); err != nil {
			return 1
		}
		return 0
	case "put":
		if err := os.WriteFile(path, stdin, 0o600); err != nil {
			return 1
		}
		return 0
	case "delete":
		if err := os.Remove(path); err != nil {
			if os.IsNotExist(err) {
				return 66
			}
			return 1
		}
		return 0
	default:
		return 2
	}
}

type execTrace struct {
	Args  []string `json:"args"`
	Env   []string `json:"env"`
	Stdin string   `json:"stdin"`
}

type execFixture struct {
	store  string
	record string
	be     *Exec
}

func newExecFixture(t *testing.T, timeout time.Duration) execFixture {
	t.Helper()
	f := execFixture{store: t.TempDir(), record: t.TempDir()}
	t.Setenv(helperDirEnv, f.store)
	t.Setenv(helperRecordEnv, f.record)
	t.Setenv(helperModeEnv, helperModeStore)
	t.Setenv(helperCodeEnv, "")
	if timeout <= 0 {
		t.Fatal("timeout must be positive; zero selects the 10s default")
	}
	be, err := NewExec(os.Args[0], timeout)
	if err != nil {
		t.Fatal(err)
	}
	f.be = be
	return f
}

func (f execFixture) records(t *testing.T) []execTrace {
	t.Helper()
	entries, err := os.ReadDir(f.record)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]execTrace, 0, len(entries))
	for _, ent := range entries {
		raw, err := os.ReadFile(filepath.Join(f.record, ent.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var rec execTrace
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		out = append(out, rec)
	}
	return out
}

func findTrace(t *testing.T, recs []execTrace, op, ref string) execTrace {
	t.Helper()
	for _, rec := range recs {
		if len(rec.Args) >= 3 && rec.Args[len(rec.Args)-2] == op && rec.Args[len(rec.Args)-1] == ref {
			return rec
		}
	}
	t.Fatalf("no helper record for %s %s", op, ref)
	return execTrace{}
}

// assertNoSecret checks argv and env only. Stdin is allowed to hold the password.
func assertNoSecret(t *testing.T, rec execTrace, secret string) {
	t.Helper()
	if secret == "" {
		t.Fatal("empty secret")
	}
	for _, arg := range rec.Args {
		if strings.Contains(arg, secret) {
			t.Fatal("password appeared in argv")
		}
	}
	for _, env := range rec.Env {
		if strings.Contains(env, secret) {
			t.Fatal("password appeared in env")
		}
	}
	if !envHasPrefix(rec.Env, execHelperPIDEnv+"=") {
		t.Fatal("child environment was not inherited")
	}
}

func envHasPrefix(env []string, prefix string) bool {
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}

func assertParentLacks(t *testing.T, secret string) {
	t.Helper()
	for _, env := range os.Environ() {
		if strings.Contains(env, secret) {
			t.Fatal("test secret collided with the parent environment")
		}
	}
}

func TestNewExecTimeoutAndCommand(t *testing.T) {
	if _, err := NewExec("", time.Second); err == nil {
		t.Fatal("empty command accepted")
	}
	if _, err := NewExec(" \t", time.Second); err == nil {
		t.Fatal("blank command accepted")
	}
	e, err := NewExec("helper-bin", 0)
	if err != nil {
		t.Fatal(err)
	}
	if e.cmd != "helper-bin" || e.timeout != defaultExecTimeout {
		t.Fatalf("cmd %q timeout %s", e.cmd, e.timeout)
	}
	e, err = NewExec("helper-bin", -time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if e.timeout != defaultExecTimeout {
		t.Fatalf("negative timeout became %s", e.timeout)
	}
	e, err = NewExec("helper-bin", 250*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if e.timeout != 250*time.Millisecond {
		t.Fatalf("timeout %s", e.timeout)
	}
}

func TestExecRoundTrip(t *testing.T) {
	const (
		ref  = "bmc-1.pending"
		user = "root"
		pass = "pw-exec-sentinel-roundtrip"
	)
	assertParentLacks(t, pass)
	f := newExecFixture(t, 2*time.Second)
	ctx := context.Background()
	cred := Credential{Username: user, Password: pass}

	if _, err := f.be.Get(ctx, ref); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get: %v, want ErrNotFound", err)
	}
	if err := f.be.Put(ctx, ref, cred); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(f.store, ref+".json"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(credentialWire{Username: user, Password: pass})
	if err != nil {
		t.Fatal(err)
	}
	if string(stored) != string(want) {
		t.Fatal("helper did not receive the username/password json on stdin")
	}
	got, err := f.be.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != user || got.Password != pass {
		t.Fatal("round trip credential mismatch")
	}
	if err := f.be.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := f.be.Get(ctx, ref); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete = %v, want ErrNotFound", err)
	}
	if err := f.be.Delete(ctx, ref); err != nil {
		t.Fatalf("delete missing (exit 66): %v", err)
	}

	recs := f.records(t)
	putRec := findTrace(t, recs, "put", ref)
	assertNoSecret(t, putRec, pass)
	if len(putRec.Args) != 3 || putRec.Args[1] != "put" || putRec.Args[2] != ref {
		t.Fatal("put argv was not command, put, ref")
	}
	if putRec.Stdin != string(want) {
		t.Fatal("put stdin was not the credential json")
	}
	for _, rec := range recs {
		assertNoSecret(t, rec, pass)
		if len(rec.Args) != 3 {
			t.Fatal("helper argv len")
		}
	}
}

func TestExecTimeout(t *testing.T) {
	const ref = "bmc-1.pending"
	f := newExecFixture(t, 500*time.Millisecond)
	t.Setenv(helperModeEnv, helperModeSleep)
	start := time.Now()
	_, err := f.be.Get(context.Background(), ref)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "pw-") {
		t.Fatal("timeout error looked like a credential")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	rec := findTrace(t, f.records(t), "get", ref)
	if len(rec.Args) != 3 || rec.Args[1] != "get" || rec.Args[2] != ref {
		t.Fatal("timeout argv was not command, get, ref")
	}
}

func TestExecNonZeroExit(t *testing.T) {
	const (
		ref  = "bmc-1.pending"
		pass = "pw-exec-sentinel-nonzero"
	)
	assertParentLacks(t, pass)
	f := newExecFixture(t, 2*time.Second)
	t.Setenv(helperModeEnv, helperModeExit)
	t.Setenv(helperCodeEnv, "3")
	err := f.be.Put(context.Background(), ref, Credential{Username: "root", Password: pass})
	if err == nil {
		t.Fatal("expected nonzero exit")
	}
	if errors.Is(err, ErrNotImplemented) || errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), pass) {
		t.Fatal("nonzero exit error included the password")
	}
	if !strings.Contains(err.Error(), "exit 3") {
		t.Fatalf("got %v", err)
	}
	rec := findTrace(t, f.records(t), "put", ref)
	assertNoSecret(t, rec, pass)
	if !strings.Contains(rec.Stdin, pass) {
		t.Fatal("put stdin dropped the password")
	}
}

func TestExecExit78(t *testing.T) {
	const (
		ref  = "bmc-1.pending"
		pass = "pw-exec-sentinel-exit78"
	)
	assertParentLacks(t, pass)
	f := newExecFixture(t, 2*time.Second)
	t.Setenv(helperModeEnv, helperModeExit)
	t.Setenv(helperCodeEnv, "78")
	ctx := context.Background()
	cred := Credential{Username: "root", Password: pass}

	err := f.be.Put(ctx, ref, cred)
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("put: %v", err)
	}
	if strings.Contains(err.Error(), pass) {
		t.Fatal("exit 78 error included the password")
	}
	if _, err := f.be.Get(ctx, ref); !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("get: %v", err)
	}
	if err := f.be.Delete(ctx, ref); !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("delete: %v", err)
	}
	rec := findTrace(t, f.records(t), "put", ref)
	assertNoSecret(t, rec, pass)
	if len(rec.Args) != 3 || rec.Args[1] != "put" || rec.Args[2] != ref {
		t.Fatal("exit 78 argv was not command, put, ref")
	}
	if !strings.Contains(rec.Stdin, pass) {
		t.Fatal("exit 78 put did not keep the password on stdin")
	}
	for _, op := range []string{"get", "delete"} {
		opRec := findTrace(t, f.records(t), op, ref)
		assertNoSecret(t, opRec, pass)
	}
}

func TestExecInvalidJSON(t *testing.T) {
	const ref = "bmc-1.pending"
	f := newExecFixture(t, 2*time.Second)
	t.Setenv(helperModeEnv, helperModeBadJSON)
	_, err := f.be.Get(context.Background(), ref)
	if err == nil {
		t.Fatal("expected invalid json")
	}
	if strings.Contains(err.Error(), badJSONPassword) {
		t.Fatal("invalid json error included the password")
	}
	if !strings.Contains(err.Error(), "invalid json") {
		t.Fatalf("got %v", err)
	}
	if errors.Is(err, ErrNotImplemented) {
		t.Fatalf("got %v", err)
	}
}

func TestExecRejectsBadRef(t *testing.T) {
	f := newExecFixture(t, 2*time.Second)
	t.Setenv(helperModeEnv, helperModeExit)
	t.Setenv(helperCodeEnv, "9")
	ctx := context.Background()
	refs := []string{"", "a/b", `a\b`, ".", "..", "a\x00b"}
	for _, ref := range refs {
		if _, err := f.be.Get(ctx, ref); err == nil {
			t.Fatalf("get %q succeeded", ref)
		}
		if err := f.be.Put(ctx, ref, Credential{Username: "u", Password: "pw-bad-ref"}); err == nil {
			t.Fatalf("put %q succeeded", ref)
		}
		if err := f.be.Delete(ctx, ref); err == nil {
			t.Fatalf("delete %q succeeded", ref)
		}
	}
	if recs := f.records(t); len(recs) != 0 {
		t.Fatalf("helper ran %d times for invalid refs", len(recs))
	}
}

func TestExecCanceled(t *testing.T) {
	const ref = "bmc-1.pending"
	f := newExecFixture(t, 2*time.Second)
	t.Setenv(helperModeEnv, helperModeSleep)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.be.Get(ctx, ref)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if recs := f.records(t); len(recs) != 0 {
		t.Fatalf("helper ran %d times after cancel", len(recs))
	}
}
