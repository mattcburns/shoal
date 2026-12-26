// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/discover"
	"github.com/mattcburns/shoal/internal/primitives"
)

func newDiscoverAndScreenshotServer(t *testing.T, shotBytes []byte) (*httptest.Server, *primitives.Kernel, directory.Store) {
	t.Helper()
	dir, err := directory.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sec := secrets.NewMemory()
	disc := discover.New(nil, sec, dir)

	fakeBMC := redfish.NewFake()
	fakeBMC.Systems[0].Manufacturer = "Dell Inc."
	fakeBMC.Systems[0].Model = "PowerEdge R750"
	fakeBMC.Screenshot = &redfish.Screenshot{
		Vendor:    redfish.VendorDell,
		MediaType: "image/png",
		Kind:      redfish.ScreenshotCurrent,
		Source:    "dell_export_server_screenshot",
		Image:     shotBytes,
	}

	evStore := eventlog.NewMemoryStore(64)
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    evStore,
		Blobs:     blobs,
		Directory: dir,
		Secrets:   sec,
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{SecretsBackend: "encrypted_file", TLSPQCMode: "hybrid", BMCTLSPQCMode: "hybrid"}, nil).
		WithDiscover(disc).
		WithDirectory(dir).
		WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = evStore.Close()
	})
	return ts, kern, dir
}

func doJSONReq(t *testing.T, method, url, body string) (status int, rawBody []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, raw
}

func TestDiscoverIngestDeterministicAndConfirmRemoved(t *testing.T) {
	ts, _, dir := newDiscoverAndScreenshotServer(t, []byte{0x89, 0x50, 0x4e, 0x47})

	st, raw := doJSONReq(t, http.MethodPost, ts.URL+"/v1/discover/ingest", `{
		"kind": "redfish_json",
		"redfish_json": {"SerialNumber": "SN-API-1", "Manufacturer": "Dell", "Model": "R750"},
		"bmc_ip": "10.0.0.10",
		"bmc_username": "admin",
		"bmc_password": "secret"
	}`)
	if st != http.StatusOK {
		t.Fatalf("redfish_json ingest status=%d body=%s", st, raw)
	}
	var res discover.IngestResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.DeviceID == "" || res.Asset.Serial != "SN-API-1" || res.Asset.CredentialRef == "" {
		t.Fatalf("unexpected ingest result: %+v", res)
	}
	if _, err := dir.GetDevice(t.Context(), res.DeviceID); err != nil {
		t.Fatalf("expected device saved in directory: %v", err)
	}

	st, raw = doJSONReq(t, http.MethodPost, ts.URL+"/v1/discover/ingest", `{
		"kind": "csv",
		"csv_row": {"serial": "SN-API-CSV", "vendor": "HPE", "model": "DL380", "bmc_ip": "10.0.0.11"}
	}`)
	if st != http.StatusOK || !strings.Contains(string(raw), "SN-API-CSV") {
		t.Fatalf("csv ingest status=%d body=%s", st, raw)
	}

	st, raw = doJSONReq(t, http.MethodPost, ts.URL+"/v1/discover/ingest", `{
		"kind": "redfish_json",
		"redfish_json": {"Id": "1", "Name": "incomplete", "Password": "top-secret"},
		"bmc_ip": "10.0.0.12"
	}`)
	if st != http.StatusUnprocessableEntity {
		t.Fatalf("incomplete ingest expected 422, got %d body=%s", st, raw)
	}
	var mf struct {
		MissingFields []string               `json:"missing_fields"`
		Partial       models.NormalizedAsset `json:"partial"`
		RedactedInput map[string]any         `json:"redacted_input"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(mf.MissingFields, "serial") {
		t.Fatalf("expected missing serial in %v", mf.MissingFields)
	}
	if mf.Partial.BMCIP != "10.0.0.12" {
		t.Fatalf("expected partial bmc_ip preserved, got %+v", mf.Partial)
	}
	if mf.RedactedInput["Password"] == "top-secret" {
		t.Fatalf("expected Password redacted, got %+v", mf.RedactedInput)
	}

	st, raw = doJSONReq(t, http.MethodPost, ts.URL+"/v1/discover/ingest", `{"kind":"photo","photo_base64":"AAAA"}`)
	if st != http.StatusBadRequest {
		t.Fatalf("photo ingest expected 400, got %d body=%s", st, raw)
	}

	st, _ = doJSONReq(t, http.MethodPost, ts.URL+"/v1/discover/confirm", `{}`)
	if st != http.StatusNotFound && st != http.StatusMethodNotAllowed {
		t.Fatalf("discover/confirm expected 404 or 405, got %d", st)
	}
}

func TestConsoleScreenshotInlineOptions(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	ts, kern, _ := newDiscoverAndScreenshotServer(t, pngBytes)

	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    "shot-node-1",
		BMCEndpoint: "https://192.0.2.50",
		Intent:      "screenshot api test",
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID := started.Job.ID
	defer func() { _, _ = kern.CancelJob(t.Context(), jobID, "cleanup") }()

	st, raw := doJSONReq(t, http.MethodPost, ts.URL+"/v1/agent/jobs/"+jobID+"/console/screenshot", `{"kind":"current"}`)
	if st != http.StatusOK {
		t.Fatalf("default screenshot status=%d body=%s", st, raw)
	}
	var res primitives.ConsoleScreenshotResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.Blob.ID == "" || res.Vendor != "dell" || res.MediaType != "image/png" || res.ImageBase64 != "" {
		t.Fatalf("unexpected default screenshot result: %+v", res)
	}

	for _, tc := range []struct {
		name string
		url  string
		body string
	}{
		{"body_inline", ts.URL + "/v1/agent/jobs/" + jobID + "/console/screenshot", `{"kind":"current","inline":true}`},
		{"query_inline_true", ts.URL + "/v1/agent/jobs/" + jobID + "/console/screenshot?inline=true", `{}`},
		{"query_inline_1", ts.URL + "/v1/agent/jobs/" + jobID + "/console/screenshot?inline=1", `{}`},
	} {
		st, raw = doJSONReq(t, http.MethodPost, tc.url, tc.body)
		if st != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", tc.name, st, raw)
		}
		var inlineRes primitives.ConsoleScreenshotResult
		if err := json.Unmarshal(raw, &inlineRes); err != nil {
			t.Fatal(err)
		}
		got, err := base64.StdEncoding.DecodeString(inlineRes.ImageBase64)
		if err != nil || !bytes.Equal(got, pngBytes) {
			t.Fatalf("%s decoded bytes mismatch err=%v", tc.name, err)
		}
	}
}
