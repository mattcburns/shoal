// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/mattcburns/shoal/internal/primitives"
)

func TestCLIGuestBootLiveHTTPAndStaticNetFlags(t *testing.T) {
	var gotReq primitives.GuestBootLiveRequest
	var gotPath string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"hello": map[string]any{"os": "linux"}})
	}))
	defer ts.Close()

	code := cmdGuest([]string{
		"boot-live",
		"-api", ts.URL,
		"-job", "agjob_cli_1",
		"-boot-delivery", "virtual_media",
		"-guest-transport", "http",
		"-net-mode", "static",
		"-net-ip", "10.20.30.40/24",
		"-net-gw", "10.20.30.1",
		"-net-dns", "1.1.1.1,8.8.8.8",
		"-net-mac", "aa:bb:cc:dd:ee:ff",
		"-net-vlan", "100",
	})
	if code != 0 {
		t.Fatalf("cmdGuest boot-live exit code: want 0, got %d", code)
	}
	if gotPath != "/v1/agent/jobs/agjob_cli_1/guest/boot-live" {
		t.Fatalf("unexpected path %q", gotPath)
	}
	if gotReq.BootDelivery != "virtual_media" || gotReq.GuestTransport != "http" {
		t.Fatalf("unexpected delivery/transport: %+v", gotReq)
	}
	if gotReq.Net == nil || gotReq.Net.Mode != "static" || gotReq.Net.Address != "10.20.30.40/24" ||
		gotReq.Net.Gateway != "10.20.30.1" || !reflect.DeepEqual(gotReq.Net.DNS, []string{"1.1.1.1", "8.8.8.8"}) ||
		gotReq.Net.MAC != "aa:bb:cc:dd:ee:ff" || gotReq.Net.VLAN != 100 {
		t.Fatalf("unexpected net payload: %+v", gotReq.Net)
	}

	// Invalid CIDR rejected locally with exit code 2.
	badCode := cmdGuest([]string{
		"boot-live",
		"-api", ts.URL,
		"-job", "agjob_cli_1",
		"-guest-transport", "http",
		"-net-mode", "static",
		"-net-ip", "not-a-cidr",
	})
	if badCode != 2 {
		t.Fatalf("invalid CIDR: want exit 2, got %d", badCode)
	}
}
