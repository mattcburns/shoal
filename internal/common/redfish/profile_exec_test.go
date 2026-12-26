// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

func TestCustomLayer2ProfileHotOverride(t *testing.T) {
	reg, err := profiles.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	b64PNG := base64.StdEncoding.EncodeToString(pngBytes)

	var patchedOEM bool
	var shotCalled bool
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"/redfish/v1/Systems"},"Managers":{"@odata.id":"/redfish/v1/Managers"}}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/Systems/1","Id":"1","Name":"AcmeBox","Manufacturer":"Acme Hardware","Model":"X900","PowerState":"On","Boot":{"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideTarget":"None"}}`)
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Members":[{"@odata.id":"/redfish/v1/Managers/bmc1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Managers/bmc1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/Managers/bmc1","Id":"bmc1","Name":"AcmeBMC","NetworkProtocol":{"@odata.id":"/redfish/v1/Managers/bmc1/NetworkProtocol"}}`)
	})
	mux.HandleFunc("/redfish/v1/Managers/bmc1/Oem/Acme/BootOnce", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			patchedOEM = true
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/redfish/v1/Managers/bmc1/Oem/Acme/Shot", func(w http.ResponseWriter, _ *http.Request) {
		shotCalled = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"CustomFrame": b64PNG})
	})
	mux.HandleFunc("/acme-ws-sol", func(w http.ResponseWriter, r *http.Request) {
		fr, conn, err := wsTestAccept(w, r)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = fr.writeFrame(wsOpText, []byte("SHOAL|1|1|2026-12-25T00:00:00Z|BOOT|1|OK|acme-ws\n"))
		for {
			if _, _, err := fr.ReadMessage(); err != nil {
				return
			}
		}
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	if _, err := reg.Save(profiles.Profile{
		SchemaVersion: 1,
		ID:            "acme-bmc",
		Version:       "1.0.0",
		Priority:      200,
		Match:         profiles.MatchRules{ManufacturerAny: []string{"acme"}},
		Boot: profiles.BootConfig{
			OneTimeCD: []profiles.BootAction{{
				Kind:  "manager_patch",
				Paths: []string{"{manager}/Oem/Acme/BootOnce"},
				Body:  map[string]any{"Mode": "VirtualCD"},
			}},
		},
		SOL: profiles.SOLConfig{
			Order:     []string{"websocket", "ssh", "ipmi"},
			WebSocket: &profiles.SOLWebSocketConfig{Paths: []string{"/acme-ws-sol"}},
		},
		Screenshot: profiles.ScreenshotConfig{
			Current: []profiles.ScreenshotStep{{
				Source:         "acme_custom_shot",
				Method:         http.MethodPost,
				Paths:          []string{"{manager}/Oem/Acme/Shot"},
				ResponseFields: []string{"CustomFrame"},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	bmc, err := NewBMC(Config{
		BaseURL:        ts.URL,
		Username:       "admin",
		Password:       "pass",
		AuthMode:       "basic",
		VendorProfiles: reg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := bmc.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	rmap, err := bmc.(RawClient).DiscoverMap(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rmap.MatchedVendorProfile == nil || rmap.MatchedVendorProfile.ID != "acme-bmc" || rmap.MatchedVendorProfile.Layer != profiles.LayerLocal {
		t.Fatalf("expected acme-bmc local match, got %+v", rmap.MatchedVendorProfile)
	}
	if err := bmc.SetBootOverrideOnceCD(context.Background(), "1"); err != nil || !patchedOEM {
		t.Fatalf("expected custom OEM boot patch executed: err=%v patched=%v", err, patchedOEM)
	}
	shot, err := bmc.CaptureScreenshot(context.Background(), "1", ScreenshotCurrent)
	if err != nil || !shotCalled || !bytes.Equal(shot.Image, pngBytes) || shot.Source != "acme_custom_shot" {
		t.Fatalf("unexpected screenshot result: err=%v called=%v shot=%+v", err, shotCalled, shot)
	}
	stream, err := bmc.OpenSOL(context.Background(), "1")
	if err != nil {
		t.Fatalf("OpenSOL: %v", err)
	}
	defer func() { _ = stream.Close() }()
	buf := make([]byte, 128)
	n, _ := stream.Read(buf)
	if stream.Kind != SOLConnectWebSocket || !strings.Contains(string(buf[:n]), "acme-ws") {
		t.Fatalf("unexpected SOL stream: kind=%s data=%q", stream.Kind, string(buf[:n]))
	}
}

func TestSupermicroTwoStepScreenshotViaProfile(t *testing.T) {
	jpegBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"/redfish/v1/Systems"},"Managers":{"@odata.id":"/redfish/v1/Managers"}}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/Systems/1","Id":"1","Manufacturer":"Supermicro","Model":"SYS-111C-NR"}`)
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Members":[{"@odata.id":"/redfish/v1/Managers/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Managers/1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/Managers/1","Id":"1","Name":"BMC"}`)
	})
	mux.HandleFunc("/redfish/v1/Managers/1/Actions/Oem/SmcManagerActions.ScreenCapture", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Download":"/redfish/v1/Managers/1/Oem/Supermicro/ScreenCapture/Download"}`)
	})
	mux.HandleFunc("/redfish/v1/Managers/1/Oem/Supermicro/ScreenCapture/Download", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := openFakeClient(t, ts.URL)

	shot, err := c.CaptureScreenshot(context.Background(), "1", ScreenshotCurrent)
	if err != nil {
		t.Fatalf("CaptureScreenshot: %v", err)
	}
	if shot.Vendor != VendorSupermicro || shot.MediaType != "image/jpeg" || !bytes.Equal(shot.Image, jpegBytes) {
		t.Fatalf("unexpected supermicro screenshot: %+v", shot)
	}
}

func TestHPEProfileSSHAttachAndDetach(t *testing.T) {
	sshLines := []string{"SHOAL|1|1|2026-12-25T00:00:00Z|BOOT|1|OK|hpe-vsp"}
	rec := &fakeSSHRecorder{}
	sshPort := startFakeSSHServer(t, fakeSSHOptions{
		user:           "admin",
		pass:           "password",
		lines:          sshLines,
		rejectExecOnce: "vsp",
		keepOpen:       true,
		rec:            rec,
	})
	srv := newFakeSOLServer(t, fakeSOLServerOpts{
		systemJSON:          `{"@odata.id":"/redfish/v1/Systems/1","Id":"1","Manufacturer":"HPE","Model":"ProLiant DL380 Gen11","PowerState":"On"}`,
		managerJSON:         managerJSONWithNetworkProtocol(),
		networkProtocolJSON: networkProtocolJSON(true, sshPort),
	})
	c := openFakeClient(t, srv.URL)

	stream, err := c.OpenSOL(context.Background(), "1")
	if err != nil {
		t.Fatalf("OpenSOL: %v", err)
	}
	if stream.Vendor != VendorHPE || stream.Kind != SOLConnectSSH {
		_ = stream.Close()
		t.Fatalf("unexpected stream: vendor=%s kind=%s", stream.Vendor, stream.Kind)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := rec.execs(); len(got) != 2 || got[0] != "vsp" || got[1] != "start /system1/oemhp_vsp1" {
		t.Fatalf("expected HPE exec sequence [vsp, start /system1/oemhp_vsp1], got %v", got)
	}
	if !strings.Contains(rec.stdin(), "\x1b(") {
		t.Fatalf("expected HPE detach ESC (, got %q", rec.stdin())
	}
}

func TestSetBootOverrideOncePXE(t *testing.T) {
	var patched map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"/redfish/v1/Systems"},"Managers":{"@odata.id":"/redfish/v1/Managers"}}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			_ = json.NewDecoder(r.Body).Decode(&patched)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/Systems/1","Id":"1","Boot":{"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideTarget":"None"}}`)
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Members":[]}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	c := openFakeClient(t, ts.URL)
	if err := c.SetBootOverrideOncePXE(context.Background(), "1"); err != nil {
		t.Fatalf("SetBootOverrideOncePXE: %v", err)
	}
	boot, _ := patched["Boot"].(map[string]any)
	if boot["BootSourceOverrideEnabled"] != "Once" || boot["BootSourceOverrideTarget"] != "Pxe" {
		t.Fatalf("unexpected boot patch: %+v", patched)
	}
}

func TestSetBootOverrideOnceCDOmitsBootMode(t *testing.T) {
	var patched map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"/redfish/v1/Systems"},"Managers":{"@odata.id":"/redfish/v1/Managers"}}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			_ = json.NewDecoder(r.Body).Decode(&patched)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"@odata.id":"/redfish/v1/Systems/1","Id":"1","Boot":{"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideTarget":"None","BootSourceOverrideMode":"UEFI"}}`)
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"Members":[]}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	c := openFakeClient(t, ts.URL)
	if err := c.SetBootOverrideOnceCD(context.Background(), "1"); err != nil {
		t.Fatalf("SetBootOverrideOnceCD: %v", err)
	}
	boot, _ := patched["Boot"].(map[string]any)
	if boot["BootSourceOverrideEnabled"] != "Once" || boot["BootSourceOverrideTarget"] != "Cd" {
		t.Fatalf("unexpected boot patch: %+v", patched)
	}
	if _, hasMode := boot["BootSourceOverrideMode"]; hasMode {
		t.Fatalf("expected BootSourceOverrideMode to be omitted, got %+v", patched)
	}
}
