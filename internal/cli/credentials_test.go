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
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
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

type fakeJobLister struct {
	jobs []primitives.AgentJob
}

func (f fakeJobLister) ListJobs(_ string) []primitives.AgentJob { return f.jobs }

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

	var gotUser, gotPass string
	store := telemetry.NewMemory()
	p := poll.New(nil, store, func(cfg redfish.Config) (redfish.BMC, error) {
		gotUser, gotPass = cfg.Username, cfg.Password
		return redfish.NewFake(), nil
	})
	cfg := config.Config{BMCUsername: "admin", BMCPassword: "password"}
	seedPollTargets(ctx, p, nil, jobs, cfg, sec)

	byDevice := map[string]poll.Target{}
	for _, tgt := range p.Targets() {
		byDevice[tgt.DeviceID] = tgt
	}
	real, ok := byDevice["6"]
	if !ok {
		t.Fatal("device 6 not seeded")
	}
	if real.CredentialRef != "bmc-real" {
		t.Fatalf("credential ref %q", real.CredentialRef)
	}
	if real.BMC.Password != "" || real.BMC.Username != "" {
		t.Fatal("poll target contains a credential")
	}
	if _, err := p.PollOnce(ctx, real); err != nil {
		t.Fatal(err)
	}
	if gotUser != "root" || gotPass != "realpass" {
		t.Fatal("poll did not resolve the credential ref")
	}
	if real.BMC.Password != "" {
		t.Fatal("poll target contains a password")
	}
	lab, ok := byDevice["1"]
	if !ok {
		t.Fatal("device 1 not seeded")
	}
	if lab.CredentialRef != "" || lab.BMC.Password != "" || lab.BMC.Username != "" {
		t.Fatal("empty credential ref was copied onto the target")
	}
	if _, err := p.PollOnce(ctx, lab); err != nil {
		t.Fatal(err)
	}
	if gotUser != "admin" || gotPass != "password" {
		t.Fatal("empty credential ref did not use the configured default")
	}
}
