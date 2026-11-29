// SPDX-License-Identifier: AGPL-3.0-or-later

package agent_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
)

func TestPodmanRunnerBuildArgsHardwareProfile(t *testing.T) {
	r := &agent.PodmanRunner{}
	args := r.BuildArgs(agent.ContainerSpec{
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
