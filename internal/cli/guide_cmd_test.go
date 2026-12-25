// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func TestCLIGuideOfflineAndValidation(t *testing.T) {
	code, out, errOut := runCLI(t, "guide", "-offline")
	if code != 0 {
		t.Fatalf("guide -offline failed code=%d err=%s", code, errOut)
	}
	for _, want := range []string{"# Shoal Agent Guide", "job.start", "deploy-ubuntu-cloud"} {
		if !strings.Contains(out, want) {
			t.Errorf("offline guide missing %q", want)
		}
	}

	code, out, errOut = runCLI(t, "guide", "-offline", "-json", "-sections", "primitives", "-group", "media")
	if code != 0 {
		t.Fatalf("guide -offline -json failed code=%d err=%s", code, errOut)
	}
	var doc primitives.GuideDocument
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("invalid json: %v\nout=%s", err, out)
	}
	if doc.Mode != "offline" || len(doc.Primitives) == 0 {
		t.Fatalf("unexpected doc: %+v", doc)
	}
	for _, sp := range doc.Primitives {
		if sp.Group != "media" {
			t.Fatalf("unexpected primitive group %s", sp.Group)
		}
	}

	if code, _, _ = runCLI(t, "guide", "-offline", "-sections", "invalid"); code != 2 {
		t.Fatalf("expected exit 2 for invalid section, got %d", code)
	}
	if code, _, _ = runCLI(t, "guide", "-offline", "-online"); code != 2 {
		t.Fatalf("expected exit 2 for conflicting flags, got %d", code)
	}
	if code, _, _ = runCLI(t, "guide", "-offline", "-device", "dev-1"); code != 2 {
		t.Fatalf("expected exit 2 for -offline -device, got %d", code)
	}
	if code, _, _ = runCLI(t, "guide", "-format", "xml"); code != 2 {
		t.Fatalf("expected exit 2 for bad format, got %d", code)
	}
}

func TestCLIGuideFallbackAndOnlineAndNewSubcommands(t *testing.T) {
	code, out, errOut := runCLI(t, "guide", "-api", "http://127.0.0.1:1", "-json")
	if code != 0 {
		t.Fatalf("expected offline fallback exit 0, got %d err=%s", code, errOut)
	}
	var fallbackDoc primitives.GuideDocument
	if err := json.Unmarshal([]byte(out), &fallbackDoc); err != nil {
		t.Fatalf("decode fallback json: %v", err)
	}
	if fallbackDoc.Mode != "offline" {
		t.Fatalf("expected fallback mode offline, got %q", fallbackDoc.Mode)
	}

	if code, _, _ = runCLI(t, "guide", "-api", "http://127.0.0.1:1", "-online"); code != 6 {
		t.Fatalf("expected exit 6 when -online daemon unreachable, got %d", code)
	}

	evStore, err := eventlog.NewFileStore(eventlog.FileOptions{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = evStore.Close() }()

	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	blobMeta, err := blobs.Put(t.Context(), blobstore.PutRequest{
		Filename: "test.txt",
		Data:     []byte("hello"),
	})
	if err != nil {
		t.Fatal(err)
	}
	guid, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scStore, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fakeBMC := redfish.NewFake()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:  t.TempDir(),
		Events:   evStore,
		Blobs:    blobs,
		Guidance: guid,
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{APIToken: "tok-1"}, nil).
		WithVersion("1.0.0").
		WithPrimitives(kern).
		WithScripts(scStore, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	if code, _, _ = runCLI(t, "guide", "-api", ts.URL, "-online"); code != 3 {
		t.Fatalf("expected exit 3 on 401, got %d", code)
	}
	code, out, errOut = runCLI(t, "guide", "-api", ts.URL, "-token", "tok-1", "-json")
	if code != 0 {
		t.Fatalf("online guide json failed code=%d err=%s", code, errOut)
	}
	var onlineDoc primitives.GuideDocument
	if err := json.Unmarshal([]byte(out), &onlineDoc); err != nil {
		t.Fatal(err)
	}
	if onlineDoc.Mode != "online" || onlineDoc.ShoalVersion != "1.0.0" {
		t.Fatalf("unexpected online doc: %+v", onlineDoc)
	}
	code, out, errOut = runCLI(t, "guide", "-api", ts.URL, "-token", "tok-1")
	if code != 0 || !strings.Contains(out, "# Shoal Agent Guide") || !strings.Contains(out, "`online`") {
		t.Fatalf("online guide markdown failed code=%d err=%s out=%s", code, errOut, out)
	}

	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    "node-1",
		BMCEndpoint: "https://192.0.2.1",
		Intent:      "trace test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	code, out, errOut = runCLI(t, "guide", "-api", ts.URL, "-token", "tok-1", "-job", started.Job.ID, "-json")
	if code != 0 || !strings.Contains(out, started.Job.ID) {
		t.Fatalf("job-scoped guide failed code=%d err=%s out=%s", code, errOut, out)
	}

	code, out, errOut = runCLI(t, "job", "trace", "-api", ts.URL, "-token", "tok-1", "-job", started.Job.ID)
	if code != 0 || !strings.Contains(out, "spans") {
		t.Fatalf("job trace failed code=%d err=%s out=%s", code, errOut, out)
	}

	code, out, errOut = runCLI(t, "blob", "evict", "-api", ts.URL, "-token", "tok-1", "-blob", blobMeta.ID)
	if code != 0 {
		t.Fatalf("blob evict failed code=%d err=%s out=%s", code, errOut, out)
	}
}
