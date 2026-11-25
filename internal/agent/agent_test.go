package agent_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

type fakeRunner struct {
	fn func(ctx context.Context, step agent.Step, workDir string, vars map[string]string) error
}

func (f fakeRunner) Run(ctx context.Context, step agent.Step, workDir string, vars map[string]string) error {
	return f.fn(ctx, step, workDir, vars)
}

func TestExecutorSimulateAndParseMarkers(t *testing.T) {
	var buf bytes.Buffer
	exec := &agent.Executor{
		Emitter:           agent.NewEmitter(&buf),
		HeartbeatInterval: -1,
	}
	plan := agent.Plan{
		JobID: "job-1",
		Steps: []agent.Step{
			{Name: "sim", Phase: "IMAGE_WRITE", Builtin: "simulate"},
		},
	}
	if err := exec.Run(context.Background(), plan); err != nil {
		t.Fatalf("Run: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) < 5 {
		t.Fatalf("expected >=5 markers, got %d:\n%s", len(lines), buf.String())
	}
	var lastPhase string
	prevSeq := 0
	for _, line := range lines {
		m, ok := sol.ParseLine(line)
		if !ok {
			t.Fatalf("sol.ParseLine rejected emitter line: %q", line)
		}
		if m.Seq <= prevSeq {
			t.Fatalf("seq not strictly increasing: %d <= %d", m.Seq, prevSeq)
		}
		prevSeq = m.Seq
		lastPhase = m.Phase
	}
	if lastPhase != "DONE" {
		t.Fatalf("last phase=%q want DONE", lastPhase)
	}
}

func TestExecutorWipeAndImageWriteGzipWithVarsHandoff(t *testing.T) {
	workDir := t.TempDir()
	targetPath := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(targetPath, bytes.Repeat([]byte("X"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a gzipped payload.
	payloadPath := filepath.Join(t.TempDir(), "os.raw.gz")
	wantContent := []byte("SHOAL-OS-PAYLOAD-BYTES-1234567890")
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(wantContent)
	_ = gw.Close()
	if err := os.WriteFile(payloadPath, gzBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	settled := false
	exec := &agent.Executor{
		Emitter:           agent.NewEmitter(&buf),
		WorkDir:           workDir,
		HeartbeatInterval: -1,
		SettleFn:          func(context.Context) { settled = true },
		Runner: fakeRunner{fn: func(_ context.Context, step agent.Step, wd string, _ map[string]string) error {
			// Simulate a hardware discovery container writing vars.json for downstream steps.
			data, _ := json.Marshal(map[string]string{"TARGET_DISK": targetPath})
			return os.WriteFile(filepath.Join(wd, "vars.json"), data, 0o644)
		}},
	}

	plan := agent.Plan{
		Steps: []agent.Step{
			{Name: "detect", Phase: "DISK_PREP", Image: "shoal/detect:1.0", SettleAfter: true},
			{Name: "wipe", Phase: "DISK_PREP", Builtin: "wipe", Target: "${TARGET_DISK}", WipeLevel: "zero"},
			{Name: "write", Phase: "IMAGE_WRITE", Builtin: "image_write", Source: payloadPath, Target: "${TARGET_DISK}"},
		},
	}
	if err := exec.Run(context.Background(), plan); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !settled {
		t.Fatal("expected SettleFn to run after detect step")
	}
	got, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(got, wantContent) {
		t.Fatalf("target prefix=%q want %q", got[:len(wantContent)], wantContent)
	}
}

func TestExecutorPrepEmitsPrepDone(t *testing.T) {
	targetPath := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(targetPath, make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	exec := &agent.Executor{
		Emitter:           agent.NewEmitter(&buf),
		HeartbeatInterval: -1,
	}
	plan := agent.Plan{
		Kind: "prep",
		Steps: []agent.Step{
			{Name: "wipe", Phase: "WIPE", Builtin: "wipe", Target: targetPath, WipeLevel: "zero"},
		},
	}
	if err := exec.Run(context.Background(), plan); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(buf.String(), "|PREP_DONE|100|OK|") {
		t.Fatalf("expected PREP_DONE marker, got:\n%s", buf.String())
	}
}

func TestExecutorStepTimeoutEmitsError(t *testing.T) {
	var buf bytes.Buffer
	exec := &agent.Executor{
		Emitter:           agent.NewEmitter(&buf),
		HeartbeatInterval: -1,
		Runner: fakeRunner{fn: func(ctx context.Context, _ agent.Step, _ string, _ map[string]string) error {
			<-ctx.Done()
			return ctx.Err()
		}},
	}
	plan := agent.Plan{
		Steps: []agent.Step{
			{Name: "hang", Phase: "RAID", Image: "shoal/perccli:1", Timeout: "50ms"},
		},
	}
	err := exec.Run(context.Background(), plan)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if !strings.Contains(buf.String(), "|ERROR|-|ERROR|") {
		t.Fatalf("expected ERROR marker, got:\n%s", buf.String())
	}
}

func TestPodmanRunnerBuildArgsHardwareProfile(t *testing.T) {
	r := &agent.PodmanRunner{}
	args := r.BuildArgs(agent.Step{
		Name:  "raid",
		Image: "nexus.local/shoal/perccli:1.0",
		Args:  []string{"/c0", "show"},
		Env:   map[string]string{"FOO": "bar"},
	}, "/tmp/work", map[string]string{"DISK": "/dev/sda"})

	joined := strings.Join(args, " ")
	for _, want := range []string{"--privileged", "--pid=host", "--net=host", "--ipc=host", "SHOAL_VAR_DISK=/dev/sda", "FOO=bar", "nexus.local/shoal/perccli:1.0"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in podman args: %s", want, joined)
		}
	}
}

func TestEmitterHeartbeat(t *testing.T) {
	var buf bytes.Buffer
	em := agent.NewEmitter(&buf)
	stop := em.StartHeartbeat(context.Background(), 20*time.Millisecond, func() string { return "RAID" })
	time.Sleep(75 * time.Millisecond)
	stop()
	if !strings.Contains(buf.String(), "|RAID|-|HEARTBEAT|") {
		t.Fatalf("expected HEARTBEAT marker, got:\n%s", buf.String())
	}
}
