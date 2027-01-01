// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/observe/poll"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestDeviceCredsPutGetNoPasswordLeak(t *testing.T) {
	dir := directory.NewMemory()
	_, err := dir.UpsertDevice(context.Background(), models.DeviceIdentity{
		Name: "C784MH3", Serial: "C784MH3", BMCIP: "172.16.21.202",
	})
	if err != nil {
		t.Fatal(err)
	}
	d := deviceCreds{secrets: secrets.NewMemory(), dir: dir}
	view, err := d.Put(context.Background(), "C784MH3", api.DeviceCredentialsPut{
		Username: "root", Password: "s3cret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.Username != "root" || !view.HasPassword || view.CredentialRef != "bmc-C784MH3" {
		t.Fatalf("%+v", view)
	}
	got, err := d.Get(context.Background(), "C784MH3", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "root" || !got.HasPassword {
		t.Fatalf("%+v", got)
	}
	u, p, err := d.Resolve(context.Background(), "C784MH3")
	if err != nil || u != "root" || p != "s3cret" {
		t.Fatalf("resolve %q %q %v", u, p, err)
	}
	dev, _ := dir.GetDevice(context.Background(), "C784MH3")
	if dev.CredentialRef != "bmc-C784MH3" {
		t.Fatalf("directory ref %q", dev.CredentialRef)
	}
}

func TestDeviceCredsKeepPasswordOnUsernameUpdate(t *testing.T) {
	d := deviceCreds{secrets: secrets.NewMemory()}
	if _, err := d.Put(context.Background(), "6", api.DeviceCredentialsPut{Username: "root", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	got, err := d.Put(context.Background(), "6", api.DeviceCredentialsPut{Username: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "admin" || !got.HasPassword {
		t.Fatalf("%+v", got)
	}
	_, p, err := d.Resolve(context.Background(), "6")
	if err != nil || p != "pw" {
		t.Fatalf("password not kept: %q %v", p, err)
	}
}

func TestDeviceCredsPutDoesNotWipeClassification(t *testing.T) {
	dir := directory.NewMemory()
	id, err := dir.UpsertDevice(context.Background(), models.DeviceIdentity{
		Name: "C784MH3", Serial: "C784MH3", BMCIP: "172.16.21.202",
		Vendor: "Dell Inc.", Model: "PowerEdge R750",
	})
	if err != nil {
		t.Fatal(err)
	}
	d := deviceCreds{secrets: secrets.NewMemory(), dir: dir}
	view, err := d.Put(context.Background(), id, api.DeviceCredentialsPut{Username: "root", Password: "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if view.CredentialRef != "bmc-C784MH3" || view.Username != "root" {
		t.Fatalf("%+v", view)
	}
	dev, err := dir.GetDevice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if dev.Vendor != "Dell Inc." || dev.Model != "PowerEdge R750" {
		t.Fatalf("classification wiped: %+v", dev)
	}
	if dev.CredentialRef != "bmc-C784MH3" || dev.BMCIP != "172.16.21.202" {
		t.Fatalf("cf %+v", dev)
	}
}

func TestDeviceCredsGetWithHint(t *testing.T) {
	dir := directory.NewMemory()
	sec := secrets.NewMemory()
	d := deviceCreds{secrets: sec, dir: dir}
	if err := sec.Put(context.Background(), "bmc-C784MH3", secrets.Credential{Username: "root", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	got, err := d.Get(context.Background(), "6", "bmc-C784MH3")
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "root" || !got.HasPassword || got.CredentialRef != "bmc-C784MH3" {
		t.Fatalf("%+v", got)
	}
}

func TestDeviceCredsGetEmptyWhenUnknown(t *testing.T) {
	d := deviceCreds{secrets: secrets.NewMemory(), dir: directory.NewMemory()}
	got, err := d.Get(context.Background(), "6", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.HasPassword || got.Username != "" {
		t.Fatalf("%+v", got)
	}
}

func TestDeviceCredsPutRequiresPasswordForNew(t *testing.T) {
	d := deviceCreds{secrets: secrets.NewMemory()}
	_, err := d.Put(context.Background(), "6", api.DeviceCredentialsPut{Username: "root"})
	if err == nil || !strings.Contains(err.Error(), "password is required") {
		t.Fatalf("err %v", err)
	}
}

func TestDeviceCredsPointerSwapRollbackAndHistoryCap(t *testing.T) {
	ctx := context.Background()
	dir := directory.NewMemory()
	sec := secrets.NewMemory()
	_ = sec.Put(ctx, "bmc-v0", secrets.Credential{Username: "root", Password: "p0"})
	_ = sec.Put(ctx, "bmc-v1", secrets.Credential{Username: "root", Password: "p1"})
	_ = sec.Put(ctx, "bmc-v2", secrets.Credential{Username: "root", Password: "p2"})
	_ = sec.Put(ctx, "bmc-v3", secrets.Credential{Username: "root", Password: "p3"})
	_ = sec.Put(ctx, "bmc-v4", secrets.Credential{Username: "root", Password: "p4"})
	if _, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID: "dev-rb", Serial: "SN-RB", CredentialRef: "bmc-v0",
	}); err != nil {
		t.Fatal(err)
	}
	d := deviceCreds{secrets: sec, dir: dir}
	for _, ref := range []string{"bmc-v1", "bmc-v2", "bmc-v3", "bmc-v4"} {
		view, err := d.Put(ctx, "dev-rb", api.DeviceCredentialsPut{CredentialRef: ref})
		if err != nil {
			t.Fatalf("pointer swap to %s: %v", ref, err)
		}
		if view.CredentialRef != ref || !view.HasPassword {
			t.Fatalf("unexpected view: %+v", view)
		}
	}
	got, err := d.Get(ctx, "dev-rb", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.PreviousCredentials) != models.MaxPreviousCredentials {
		t.Fatalf("expected %d history entries, got %+v", models.MaxPreviousCredentials, got.PreviousCredentials)
	}
	if got.PreviousCredentials[0].CredentialRef != "bmc-v3" ||
		got.PreviousCredentials[1].CredentialRef != "bmc-v2" ||
		got.PreviousCredentials[2].CredentialRef != "bmc-v1" {
		t.Fatalf("unexpected history order: %+v", got.PreviousCredentials)
	}
	if _, err := d.Put(ctx, "dev-rb", api.DeviceCredentialsPut{CredentialRef: "bmc-missing"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not found for missing ref, got %v", err)
	}
}

type fakeJobLister struct {
	jobs []primitives.AgentJob
}

func (f fakeJobLister) ListJobs(_ string) []primitives.AgentJob { return f.jobs }

func (f fakeJobLister) ListLeaseHoldingJobs() []primitives.AgentJob {
	var out []primitives.AgentJob
	for _, j := range f.jobs {
		if j.State == primitives.JobStateActive || j.State == primitives.JobStateAwaitingApproval {
			out = append(out, j)
		}
	}
	return out
}

func TestSeedPollTargetsUsesJobCredentialRef(t *testing.T) {
	ctx := context.Background()
	sec := secrets.NewMemory()
	if err := sec.Put(ctx, "bmc-real", secrets.Credential{Username: "root", Password: "realpass"}); err != nil {
		t.Fatal(err)
	}
	jobs := fakeJobLister{jobs: []primitives.AgentJob{
		{
			ID: "agjob_real", DeviceID: "6", State: primitives.JobStateActive,
			BMCEndpoint: "https://172.16.21.202", CredentialRef: "bmc-real",
		},
		{
			ID: "agjob_lab", DeviceID: "1", State: primitives.JobStateActive,
			BMCEndpoint: "http://127.0.0.1:8001",
		},
	}}

	p := poll.New(nil, nil, nil)
	cfg := config.Config{BMCUsername: "admin", BMCPassword: "password"}
	seedPollTargets(ctx, p, nil, jobs, cfg, sec, nil)

	byDevice := map[string]poll.Target{}
	for _, tgt := range p.Targets() {
		byDevice[tgt.DeviceID] = tgt
	}
	realTgt, ok := byDevice["6"]
	if !ok {
		t.Fatal("device 6 not seeded")
	}
	if realTgt.BMC.Username != "root" || realTgt.BMC.Password != "realpass" {
		t.Fatalf("real device got wrong creds: %+v", realTgt.BMC)
	}
	lab, ok := byDevice["1"]
	if !ok {
		t.Fatal("device 1 not seeded")
	}
	if lab.BMC.Username != "admin" || lab.BMC.Password != "password" {
		t.Fatalf("no-CredentialRef device should fall back to global default: %+v", lab.BMC)
	}
}

func TestSeedPollTargetsIgnoresCompletedJobs(t *testing.T) {
	jobs := fakeJobLister{jobs: []primitives.AgentJob{
		{
			ID: "agjob_done", DeviceID: "done-dev", State: primitives.JobStateCompleted,
			BMCEndpoint: "https://192.0.2.9",
		},
		{
			ID: "agjob_live", DeviceID: "live-dev", State: primitives.JobStateActive,
			BMCEndpoint: "https://192.0.2.10",
		},
	}}
	p := poll.New(nil, nil, nil)
	seedPollTargets(context.Background(), p, nil, jobs, config.Config{}, nil, nil)
	got := map[string]bool{}
	for _, tgt := range p.Targets() {
		got[tgt.DeviceID] = true
	}
	if got["done-dev"] {
		t.Fatal("completed job should not seed poll targets")
	}
	if !got["live-dev"] {
		t.Fatal("active lease-holding job should seed poll targets")
	}
}
