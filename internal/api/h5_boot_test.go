// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestH5SwitchBootPassthrough(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live/vmlinuz":
			http.ServeContent(w, r, "vmlinuz", time.Time{}, strings.NewReader("fake-kernel-bytes"))
		case "/live/initrd.gz":
			http.ServeContent(w, r, "initrd.gz", time.Time{}, strings.NewReader("fake-initrd-bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := blobstore.New(blobstore.Options{
		StorageProfile: "switch",
		AllowedHosts:   []string{u.Hostname()},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := eventlog.NewMemoryStore(32)
	defer func() { _ = ev.Close() }()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:      t.TempDir(),
		Events:       ev,
		Blobs:        blobs,
		LiveImageDir: upstream.URL + "/live",
		NewBMC:       func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{LiveImageDir: upstream.URL + "/live"}, nil).WithPrimitives(kern)
	h := srv.Handler()

	rrK := httptest.NewRecorder()
	h.ServeHTTP(rrK, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/boot/kernel", http.NoBody))
	if rrK.Code != http.StatusOK || rrK.Body.String() != "fake-kernel-bytes" {
		t.Fatalf("boot kernel passthrough code=%d body=%q", rrK.Code, rrK.Body.String())
	}

	rrI := httptest.NewRecorder()
	h.ServeHTTP(rrI, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/boot/initrd", http.NoBody))
	if rrI.Code != http.StatusOK || rrI.Body.String() != "fake-initrd-bytes" {
		t.Fatalf("boot initrd passthrough code=%d body=%q", rrI.Code, rrI.Body.String())
	}
}
