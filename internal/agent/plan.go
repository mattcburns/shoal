package agent

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Plan is the declarative intra-boot step manifest executed by shoal-agent.
type Plan struct {
	JobID string `json:"job_id,omitempty"`
	// Kind is "install" (default, emits DONE) or "prep" (emits PREP_DONE).
	Kind  string `json:"kind,omitempty"`
	Steps []Step `json:"steps"`
}

// Step is one sequential action inside a live-image boot.
type Step struct {
	Name    string `json:"name,omitempty"`
	Phase   string `json:"phase"`
	Builtin string `json:"builtin,omitempty"` // simulate | wipe | image_write

	// Built-in parameters
	Target    string `json:"target,omitempty"`
	Source    string `json:"source,omitempty"`
	WipeLevel string `json:"wipe_level,omitempty"` // discard | zero

	// Container step parameters (used when Builtin == "")
	Image   string            `json:"image,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Profile string            `json:"profile,omitempty"` // "hardware" (default) | "minimal"
	// Preloaded indicates the image is already baked into the base live ISO, so
	// Shoal's seed-ISO bundler does not pull or attach it per job.
	Preloaded bool `json:"preloaded,omitempty"`

	// Per-step timeout (e.g. "10m"). Default 15m.
	Timeout string `json:"timeout,omitempty"`
	// SettleAfter triggers a best-effort udevadm settle after the step.
	SettleAfter bool `json:"settle_after,omitempty"`
}

// ContainerRunner executes an OCI container step (e.g. via podman).
type ContainerRunner interface {
	Run(ctx context.Context, step Step, workDir string, vars map[string]string) error
}

// PodmanRunner runs OCI images using daemonless podman with the Shoal hardware mount profile.
type PodmanRunner struct {
	Binary string // default "podman"
	Stdout io.Writer
	Stderr io.Writer
}

// HardwareMounts are the host paths hardware vendor tools (perccli, storcli,
// mlxconfig, efibootmgr, nvme-cli, dmidecode) expect inside a container.
var HardwareMounts = []string{
	"/dev:/dev",
	"/sys:/sys",
	"/run/udev:/run/udev",
	"/lib/modules:/lib/modules:ro",
}

// BuildArgs constructs the podman CLI arguments for step (exported for testing).
func (p *PodmanRunner) BuildArgs(step Step, workDir string, vars map[string]string) []string {
	args := []string{"run", "--rm"}
	profile := strings.ToLower(strings.TrimSpace(step.Profile))
	if profile == "" || profile == "hardware" {
		args = append(args,
			"--privileged",
			"--pid=host",
			"--net=host",
			"--ipc=host",
		)
		for _, m := range HardwareMounts {
			hostPath := strings.SplitN(m, ":", 2)[0]
			if _, err := os.Stat(hostPath); err == nil {
				args = append(args, "-v", m)
			}
		}
	}
	if workDir != "" {
		args = append(args, "-v", workDir+":/shoal/work")
		args = append(args, "-e", "SHOAL_WORK_DIR=/shoal/work")
	}
	for k, v := range vars {
		args = append(args, "-e", "SHOAL_VAR_"+k+"="+v)
	}
	for k, v := range step.Env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, step.Image)
	args = append(args, step.Args...)
	return args
}

// Run executes step via podman (loading local archive tarballs if needed).
func (p *PodmanRunner) Run(ctx context.Context, step Step, workDir string, vars map[string]string) error {
	if strings.TrimSpace(step.Image) == "" {
		return fmt.Errorf("agent: container step %q missing image", step.Name)
	}
	bin := p.Binary
	if bin == "" {
		bin = "podman"
	}
	// If step.Image points to a local .tar OCI/Docker archive, ensure podman can
	// run it directly offline via docker-archive: unless already prefixed.
	img := strings.TrimSpace(step.Image)
	if strings.HasSuffix(strings.ToLower(img), ".tar") && !strings.Contains(img, ":") {
		step.Image = "docker-archive:" + img
	}
	args := p.BuildArgs(step, workDir, vars)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout = p.Stdout
	cmd.Stderr = p.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("podman step %q (%s): %w", step.Name, step.Image, err)
	}
	return nil
}

// Executor runs a Plan sequentially, emitting SHOAL|1|... markers and heartbeats.
type Executor struct {
	Emitter           *Emitter
	Runner            ContainerRunner
	WorkDir           string
	HeartbeatInterval time.Duration
	SettleFn          func(ctx context.Context) // optional hook (defaults to best-effort udevadm settle)

	mu           sync.RWMutex
	currentPhase string
}

func (x *Executor) setPhase(p string) {
	x.mu.Lock()
	x.currentPhase = p
	x.mu.Unlock()
}

func (x *Executor) phase() string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.currentPhase
}

// Run executes plan from start to terminal marker (DONE, PREP_DONE, or ERROR).
func (x *Executor) Run(ctx context.Context, plan Plan) error {
	if x.Emitter == nil {
		return fmt.Errorf("agent: emitter required")
	}
	if len(plan.Steps) == 0 {
		return fmt.Errorf("agent: plan has no steps")
	}
	if x.WorkDir != "" {
		if err := os.MkdirAll(x.WorkDir, 0o755); err != nil {
			return fmt.Errorf("agent: mkdir workdir: %w", err)
		}
	}

	x.setPhase("BOOT")
	_ = x.Emitter.Emit("BOOT", 0, "OK", "shoal-agent started")

	hbInterval := x.HeartbeatInterval
	if hbInterval == 0 {
		hbInterval = 15 * time.Second
	}
	stopHB := x.Emitter.StartHeartbeat(ctx, hbInterval, x.phase)
	defer stopHB()

	for i, step := range plan.Steps {
		phase := strings.ToUpper(strings.TrimSpace(step.Phase))
		if phase == "" {
			phase = "STEP"
		}
		x.setPhase(phase)

		timeout := 15 * time.Minute
		if strings.TrimSpace(step.Timeout) != "" {
			d, err := time.ParseDuration(strings.TrimSpace(step.Timeout))
			if err != nil || d <= 0 {
				err := fmt.Errorf("step %d (%s): invalid timeout %q", i, step.Name, step.Timeout)
				_ = x.Emitter.Emit("ERROR", -1, "ERROR", err.Error())
				return err
			}
			timeout = d
		}

		vars := loadVars(x.WorkDir)
		stepCtx, cancel := context.WithTimeout(ctx, timeout)
		err := x.runStep(stepCtx, phase, step, vars)
		cancel()
		if err != nil {
			_ = x.Emitter.Emit("ERROR", -1, "ERROR", err.Error())
			return err
		}

		if step.SettleAfter {
			if x.SettleFn != nil {
				x.SettleFn(ctx)
			} else {
				defaultUdevSettle(ctx)
			}
		}
	}

	if strings.EqualFold(strings.TrimSpace(plan.Kind), "prep") {
		x.setPhase("PREP_DONE")
		_ = x.Emitter.Emit("PREP_DONE", 100, "OK", "prep complete")
		return nil
	}
	x.setPhase("DONE")
	_ = x.Emitter.Emit("DONE", 100, "OK", "provisioning complete")
	return nil
}

func (x *Executor) runStep(ctx context.Context, phase string, step Step, vars map[string]string) error {
	switch strings.ToLower(strings.TrimSpace(step.Builtin)) {
	case "simulate":
		_ = x.Emitter.Emit(phase, 10, "OK", "simulate start")
		_ = x.Emitter.Emit(phase, 50, "OK", "simulate progress")
		_ = x.Emitter.Emit(phase, 100, "OK", "simulate complete")
		return nil
	case "wipe":
		return x.runWipe(ctx, phase, step, vars)
	case "image_write":
		return x.runImageWrite(ctx, phase, step, vars)
	case "":
		if x.Runner == nil {
			return fmt.Errorf("agent: container runner not configured for step %q", step.Name)
		}
		_ = x.Emitter.Emit(phase, 0, "OK", "running "+step.Image)
		if err := x.Runner.Run(ctx, step, x.WorkDir, vars); err != nil {
			return err
		}
		_ = x.Emitter.Emit(phase, 100, "OK", "completed "+step.Image)
		return nil
	default:
		return fmt.Errorf("agent: unknown builtin %q", step.Builtin)
	}
}

func (x *Executor) runWipe(ctx context.Context, phase string, step Step, vars map[string]string) error {
	target := resolveVar(step.Target, vars)
	if target == "" {
		return fmt.Errorf("wipe: target required")
	}
	level := strings.ToLower(strings.TrimSpace(step.WipeLevel))
	if level == "" {
		level = "discard"
	}
	if level != "discard" && level != "zero" {
		return fmt.Errorf("wipe: invalid level %q (want discard|zero)", level)
	}

	f, err := os.OpenFile(target, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("wipe: open %s: %w", target, err)
	}
	defer f.Close()

	_ = x.Emitter.Emit(phase, 0, "OK", fmt.Sprintf("wiping %s (%s)", target, level))
	if level == "discard" {
		if ok, err := discardDevice(f); ok && err == nil {
			_ = f.Sync()
			_ = x.Emitter.Emit(phase, 100, "OK", "discard complete on "+target)
			return nil
		}
		// Fallback to zeroing the first 16 MiB (partition tables + metadata) if discard unavailable.
	}

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("wipe: stat %s: %w", target, err)
	}
	total := info.Size()
	if total <= 0 {
		total = 16 << 20 // 16 MiB wipe fallback when size is unknown
	}
	buf := make([]byte, 1<<20)
	var written int64
	lastPct := -1
	for written < total {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wipe: %w", err)
		}
		chunk := int64(len(buf))
		if rem := total - written; rem < chunk {
			chunk = rem
		}
		n, err := f.Write(buf[:chunk])
		written += int64(n)
		if err != nil {
			return fmt.Errorf("wipe: write %s: %w", target, err)
		}
		pct := int((written * 100) / total)
		if pct >= lastPct+10 {
			lastPct = pct
			_ = x.Emitter.Emit(phase, pct, "OK", fmt.Sprintf("zeroed %d/%d bytes", written, total))
		}
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("wipe: sync %s: %w", target, err)
	}
	_ = x.Emitter.Emit(phase, 100, "OK", "wipe complete on "+target)
	return nil
}

func (x *Executor) runImageWrite(ctx context.Context, phase string, step Step, vars map[string]string) error {
	srcPath := resolveVar(step.Source, vars)
	dstPath := resolveVar(step.Target, vars)
	if srcPath == "" || dstPath == "" {
		return fmt.Errorf("image_write: source and target required")
	}

	inFile, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("image_write: open source %s: %w", srcPath, err)
	}
	defer inFile.Close()

	inInfo, err := inFile.Stat()
	if err != nil {
		return fmt.Errorf("image_write: stat source: %w", err)
	}
	totalBytes := inInfo.Size()

	var reader io.Reader = inFile
	if strings.HasSuffix(strings.ToLower(srcPath), ".gz") {
		gz, err := gzip.NewReader(inFile)
		if err != nil {
			return fmt.Errorf("image_write: gzip: %w", err)
		}
		defer gz.Close()
		reader = gz
		totalBytes = 0 // uncompressed length unknown in advance
	}

	outFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("image_write: open target %s: %w", dstPath, err)
	}
	defer outFile.Close()

	_ = x.Emitter.Emit(phase, 0, "OK", fmt.Sprintf("writing %s to %s", filepath.Base(srcPath), dstPath))
	buf := make([]byte, 1<<20)
	var written int64
	lastPct := -1
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("image_write: %w", err)
		}
		n, rerr := reader.Read(buf)
		if n > 0 {
			if _, werr := outFile.Write(buf[:n]); werr != nil {
				return fmt.Errorf("image_write: write %s: %w", dstPath, werr)
			}
			written += int64(n)
			if totalBytes > 0 {
				pct := int((written * 100) / totalBytes)
				if pct >= lastPct+10 && pct < 100 {
					lastPct = pct
					_ = x.Emitter.Emit(phase, pct, "OK", fmt.Sprintf("written %d bytes", written))
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("image_write: read %s: %w", srcPath, rerr)
		}
	}
	if err := outFile.Sync(); err != nil {
		return fmt.Errorf("image_write: sync %s: %w", dstPath, err)
	}
	_ = x.Emitter.Emit(phase, 100, "OK", fmt.Sprintf("wrote %d bytes to %s", written, dstPath))
	return nil
}

func loadVars(workDir string) map[string]string {
	out := map[string]string{}
	if workDir == "" {
		return out
	}
	b, err := os.ReadFile(filepath.Join(workDir, "vars.json"))
	if err != nil {
		return out
	}
	_ = json.Unmarshal(b, &out)
	return out
}

func resolveVar(val string, vars map[string]string) string {
	val = strings.TrimSpace(val)
	if strings.HasPrefix(val, "${") && strings.HasSuffix(val, "}") {
		key := strings.TrimSpace(val[2 : len(val)-1])
		if v, ok := vars[key]; ok {
			return v
		}
	}
	return val
}

func defaultUdevSettle(ctx context.Context) {
	if _, err := exec.LookPath("udevadm"); err != nil {
		return
	}
	settleCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_ = exec.CommandContext(settleCtx, "udevadm", "settle").Run()
}
