// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ContainerSpec describes an air-gapped OCI container invocation executed by shoal-guestd.
type ContainerSpec struct {
	Name    string            `json:"name,omitempty"`
	Image   string            `json:"image"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Profile string            `json:"profile,omitempty"` // "hardware" (default) | "minimal"
}

// ContainerRunner executes an OCI container inside the live image (e.g. via podman).
type ContainerRunner interface {
	Run(ctx context.Context, spec ContainerSpec, workDir string, vars map[string]string) error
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

// BuildArgs constructs the podman CLI arguments for spec (exported for testing).
func (p *PodmanRunner) BuildArgs(spec ContainerSpec, workDir string, vars map[string]string) []string {
	args := []string{"run", "--rm"}
	profile := strings.ToLower(strings.TrimSpace(spec.Profile))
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
	for k, v := range spec.Env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, spec.Image)
	args = append(args, spec.Args...)
	return args
}

// Run executes spec via podman (loading local archive tarballs offline via docker-archive:).
func (p *PodmanRunner) Run(ctx context.Context, spec ContainerSpec, workDir string, vars map[string]string) error {
	if strings.TrimSpace(spec.Image) == "" {
		return fmt.Errorf("agent: container %q missing image", spec.Name)
	}
	bin := p.Binary
	if bin == "" {
		bin = "podman"
	}
	img := strings.TrimSpace(spec.Image)
	if strings.HasSuffix(strings.ToLower(img), ".tar") && !strings.Contains(img, ":") {
		spec.Image = "docker-archive:" + img
	}
	args := p.BuildArgs(spec, workDir, vars)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout = p.Stdout
	cmd.Stderr = p.Stderr
	return cmd.Run()
}

func loadVars(workDir string) map[string]string {
	out := map[string]string{}
	if strings.TrimSpace(workDir) == "" {
		return out
	}
	b, err := os.ReadFile(filepath.Join(workDir, "vars.json"))
	if err != nil {
		return out
	}
	_ = json.Unmarshal(b, &out)
	return out
}

func defaultUdevSettle(ctx context.Context) {
	_ = exec.CommandContext(ctx, "udevadm", "settle", "--timeout=10").Run()
}
