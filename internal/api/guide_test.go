// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func newGuideTestServer(t *testing.T, apiToken string) (*httptest.Server, *primitives.Kernel, string) {
	t.Helper()
	fakeBMC := redfish.NewFake()
	fakeBMC.Systems[0].Manufacturer = "Dell Inc."
	fakeBMC.Systems[0].Model = "PowerEdge R750"

	dir, err := directory.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	devID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "r750-01",
		Serial:         "SN750",
		Vendor:         "Dell Inc.",
		Model:          "PowerEdge R750",
		LifecycleState: models.StateAvailable,
		BMCIP:          "192.0.2.10",
		CredentialRef:  "super-secret-cred-ref",
	})
	if err != nil {
		t.Fatal(err)
	}
	evStore, err := eventlog.NewFileStore(eventlog.FileOptions{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = evStore.Close() })

	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	guid, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guid.Save(guidance.Entry{
		ID:    "dell-r750-vcd",
		Kind:  guidance.KindQuirk,
		Title: "Dell R750 VCD quirk",
		Tags:  []string{"vendor:dell", "model:poweredge r750"},
		Body:  "Use FirstBootDevice=VCD-DVD on iDRAC9.",
	}); err != nil {
		t.Fatal(err)
	}
	scStore, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    evStore,
		Blobs:     blobs,
		Guidance:  guid,
		Directory: dir,
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		APIToken:       apiToken,
		TLSPQCMode:     "hybrid",
		BMCTLSPQCMode:  "hybrid",
		SecretsBackend: "encrypted_file",
		LiveImageDir:   t.TempDir(),
	}
	srv := api.New(cfg, nil).
		WithVersion("0.9.9").
		WithDirectory(dir).
		WithPrimitives(kern).
		WithScripts(scStore, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, kern, devID
}

func doGuideGet(t *testing.T, url, bearer, accept string) (status int, contentType, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
}

func TestGuideEndpointFormatsFiltersAndRedaction(t *testing.T) {
	ts, kern, devID := newGuideTestServer(t, "tok-secret-123")

	status, _, _ := doGuideGet(t, ts.URL+"/v1/guide", "", "")
	if status != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", status)
	}

	status, _, body := doGuideGet(t, ts.URL+"/v1/guide", "tok-secret-123", "")
	if status != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", status, body)
	}
	for _, secret := range []string{"tok-secret-123", "super-secret-cred-ref"} {
		if strings.Contains(body, secret) {
			t.Fatalf("guide leaked %q", secret)
		}
	}
	var doc primitives.GuideDocument
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode guide json: %v", err)
	}
	if doc.Mode != "online" || doc.ShoalVersion != "0.9.9" || doc.Runtime == nil || !doc.Runtime.LiveImageConfigured || !doc.Runtime.AuthEnabled {
		t.Fatalf("unexpected doc metadata/runtime: %+v", doc)
	}
	if len(doc.Devices) != 1 || !doc.Devices[0].HasBMCIP || len(doc.Scripts) == 0 || len(doc.Guidance) != 1 {
		t.Fatalf("unexpected doc contents: devices=%d scripts=%d guidance=%d", len(doc.Devices), len(doc.Scripts), len(doc.Guidance))
	}
	if doc.Guidance[0].Body != "" {
		t.Fatalf("expected guidance body omitted by default, got %q", doc.Guidance[0].Body)
	}

	status, ct, md := doGuideGet(t, ts.URL+"/v1/guide?format=markdown", "tok-secret-123", "")
	if status != http.StatusOK || !strings.HasPrefix(ct, "text/markdown") || !strings.Contains(md, "# Shoal Agent Guide") {
		t.Fatalf("unexpected markdown response: status=%d ct=%s", status, ct)
	}

	status, _, mdAccept := doGuideGet(t, ts.URL+"/v1/guide", "tok-secret-123", "text/markdown")
	if status != http.StatusOK || !strings.Contains(mdAccept, "# Shoal Agent Guide") {
		t.Fatalf("expected Accept: text/markdown to return markdown, status=%d", status)
	}

	status, _, body = doGuideGet(t, ts.URL+"/v1/guide?sections=primitives&group=media", "tok-secret-123", "")
	if status != http.StatusOK {
		t.Fatalf("filtered guide failed: %d %s", status, body)
	}
	var filtered primitives.GuideDocument
	if err := json.Unmarshal([]byte(body), &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Primitives) == 0 || filtered.Runtime != nil {
		t.Fatalf("unexpected filtered doc: %+v", filtered)
	}
	for _, sp := range filtered.Primitives {
		if sp.Group != "media" {
			t.Fatalf("unexpected group %s", sp.Group)
		}
	}

	if st, _, _ := doGuideGet(t, ts.URL+"/v1/guide?format=yaml", "tok-secret-123", ""); st != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad format, got %d", st)
	}
	if st, _, _ := doGuideGet(t, ts.URL+"/v1/guide?sections=bogus", "tok-secret-123", ""); st != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad section, got %d", st)
	}
	if st, _, _ := doGuideGet(t, ts.URL+"/v1/guide?device=missing", "tok-secret-123", ""); st != http.StatusNotFound {
		t.Fatalf("expected 404 for missing device, got %d", st)
	}
	if st, _, _ := doGuideGet(t, ts.URL+"/v1/guide?job=missing", "tok-secret-123", ""); st != http.StatusNotFound {
		t.Fatalf("expected 404 for missing job, got %d", st)
	}

	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    devID,
		BMCEndpoint: "https://192.0.2.10",
		Intent:      "Inspect Dell R750",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "test cleanup") }()

	status, _, body = doGuideGet(t, ts.URL+"/v1/guide?job="+started.Job.ID+"&include_body=true", "tok-secret-123", "")
	if status != http.StatusOK {
		t.Fatalf("job-scoped guide failed: %d %s", status, body)
	}
	var jobDoc primitives.GuideDocument
	if err := json.Unmarshal([]byte(body), &jobDoc); err != nil {
		t.Fatal(err)
	}
	if jobDoc.ActiveJob == nil || jobDoc.ActiveJob.ID != started.Job.ID {
		t.Fatalf("expected active job %s, got %+v", started.Job.ID, jobDoc.ActiveJob)
	}
	if len(jobDoc.Guidance) == 0 || !strings.Contains(jobDoc.Guidance[0].Body, "VCD-DVD") {
		t.Fatalf("expected guidance body included, got %+v", jobDoc.Guidance)
	}
}
