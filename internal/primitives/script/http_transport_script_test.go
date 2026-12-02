// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/seediso"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestValidateScriptGuestBootLiveTransportAndNet(t *testing.T) {
	validJSON := `{
		"schema_version": 1,
		"id": "deploy-static-http",
		"version": "1.0.0",
		"title": "Deploy over HTTP transport with static IP",
		"capabilities": { "allow_disruptive": true, "allow_destructive": true },
		"params": {
			"static_ip": { "type": "string", "required": true },
			"gateway":   { "type": "string", "required": true },
			"vlan_id":   { "type": "string", "default": "100" }
		},
		"steps": [
			{
				"id": "boot",
				"title": "Boot shoal-live over HTTP",
				"primitive": "guest.boot-live",
				"with": {
					"boot_delivery": "virtual_media",
					"guest_transport": "http",
					"net": {
						"mode": "static",
						"address": "{{param.static_ip}}",
						"gateway": "{{param.gateway}}",
						"vlan": "{{param.vlan_id}}"
					}
				}
			},
			{
				"id": "hygiene",
				"title": "Verify BMC hygiene",
				"primitive": "verify.bmc-hygiene",
				"with": {}
			}
		]
	}`
	s, err := ParseStrict([]byte(validJSON))
	if err != nil {
		t.Fatalf("ParseStrict valid: %v", err)
	}
	if errs := Validate(Package{Script: s}); len(errs) > 0 {
		t.Fatalf("expected valid script, got errors: %v", errs)
	}

	// Invalid boot_delivery, guest_transport, and CIDR must be rejected.
	badJSON := `{
		"schema_version": 1,
		"id": "bad-http-script",
		"version": "1.0.0",
		"title": "Invalid fields",
		"capabilities": { "allow_disruptive": true },
		"steps": [
			{
				"id": "boot",
				"title": "Bad boot",
				"primitive": "guest.boot-live",
				"with": {
					"boot_delivery": "tftp",
					"guest_transport": "carrier_pigeon",
					"net": { "mode": "static", "address": "bad-cidr", "vlan": 9999 }
				}
			},
			{
				"id": "hygiene",
				"title": "Verify BMC hygiene",
				"primitive": "verify.bmc-hygiene",
				"with": {}
			}
		]
	}`
	sBad, err := ParseStrict([]byte(badJSON))
	if err != nil {
		t.Fatalf("ParseStrict bad: %v", err)
	}
	errs := Validate(Package{Script: sBad})
	joined := strings.Join(errs, "; ")
	for _, want := range []string{"boot_delivery", "guest_transport", "net.address"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected validation error mentioning %q, got: %v", want, errs)
		}
	}
}

type fakeISOStore struct {
	mu   sync.Mutex
	isos map[string]*seediso.VirtualISO
}

func (f *fakeISOStore) Register(name string, iso *seediso.VirtualISO) {
	f.mu.Lock()
	f.isos[name] = iso
	f.mu.Unlock()
}
func (f *fakeISOStore) RegisterObserved(name string, iso *seediso.VirtualISO, _ func(offset int64, n int)) {
	f.Register(name, iso)
}
func (f *fakeISOStore) Unregister(name string) {
	f.mu.Lock()
	delete(f.isos, name)
	f.mu.Unlock()
}
func (f *fakeISOStore) first() *seediso.VirtualISO {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.isos {
		return v
	}
	return nil
}

func TestRunnerTemplatedStaticIPHTTPBootLiveAndBlobStream(t *testing.T) {
	ctx := context.Background()
	liveDir := t.TempDir()
	for _, name := range []string{"vmlinuz", "initrd.gz", "efiboot.img", "isolinux.bin", "ldlinux.c32"} {
		_ = os.WriteFile(filepath.Join(liveDir, name), bytes.Repeat([]byte("X"), 4096), 0o644)
	}

	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	fakeBMC := &redfish.Fake{
		Systems: []redfish.SystemInfo{{ID: "1", PowerState: "Off"}},
		Boot:    map[string]redfish.BootInfo{"1": {OverrideEnabled: "Disabled", OverrideTarget: "None"}},
		Media: map[string]redfish.VirtualMedia{
			"/redfish/v1/Managers/1/VirtualMedia/CD": {
				URI:        "/redfish/v1/Managers/1/VirtualMedia/CD",
				MediaTypes: []string{"CD", "DVD"},
				SupportsCD: true,
			},
		},
		InsertedImage: map[string]string{},
	}
	isoReg := &fakeISOStore{isos: map[string]*seediso.VirtualISO{}}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:            t.TempDir(),
		Events:             eventlog.NewMemoryStore(256),
		Blobs:              bs,
		VirtualISOs:        isoReg,
		ISOBaseURL:         "https://10.0.0.5:8080/iso",
		GuestBaseURL:       "https://10.0.0.5:8080",
		GuestCASHA256:      strings.Repeat("b", 64),
		LiveImageDir:       liveDir,
		DefaultBMCUsername: "admin",
		DefaultBMCPassword: "pass",
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scriptJSON := `{
		"schema_version": 1,
		"id": "http-static-stream",
		"version": "1.0.0",
		"title": "Boot via HTTP static IP and stream blob",
		"capabilities": { "allow_disruptive": true, "allow_destructive": true },
		"params": {
			"static_ip": { "type": "string", "required": true },
			"gateway":   { "type": "string", "required": true },
			"vlan_id":   { "type": "string", "required": true }
		},
		"steps": [
			{
				"id": "stage_img",
				"title": "Stage image blob",
				"primitive": "blob.put",
				"with": { "filename": "os.img", "content_text": "OS_IMAGE_DATA" },
				"register": { "img_blob": "$.blob.blob_id" }
			},
			{
				"id": "boot",
				"title": "Boot shoal-live HTTP",
				"primitive": "guest.boot-live",
				"with": {
					"boot_delivery": "virtual_media",
					"guest_transport": "http",
					"timeout": "15s",
					"net": {
						"mode": "static",
						"address": "{{param.static_ip}}",
						"gateway": "{{param.gateway}}",
						"vlan": "{{param.vlan_id}}"
					}
				}
			},
			{
				"id": "stream",
				"title": "Stream blob image",
				"primitive": "guest.stream-image",
				"with": {
					"source": "blob://{{var.img_blob}}",
					"target": "/dev/vda"
				}
			},
			{
				"id": "eject",
				"title": "Eject media",
				"primitive": "media.eject",
				"with": {}
			},
			{
				"id": "hygiene",
				"title": "Verify BMC hygiene",
				"primitive": "verify.bmc-hygiene",
				"with": {}
			}
		]
	}`
	s, err := ParseStrict([]byte(scriptJSON))
	if err != nil {
		t.Fatalf("ParseStrict: %v", err)
	}
	if _, err := store.Save(Package{Script: s}); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	// Background simulated guest: watches VirtualISO -> parses guestd.json -> exchanges ready -> answers stream_image RPC.
	var parsedBootCfg agent.GuestBootConfig
	var seenStreamSrc string
	guestErrCh := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		var viso *seediso.VirtualISO
		for time.Now().Before(deadline) {
			if v := isoReg.first(); v != nil {
				viso = v
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if viso == nil {
			guestErrCh <- io.ErrUnexpectedEOF
			return
		}
		rdr := viso.NewReader()
		isoBytes, _ := io.ReadAll(rdr)
		_ = rdr.Close()
		isoPath := filepath.Join(t.TempDir(), "script.iso")
		_ = os.WriteFile(isoPath, isoBytes, 0o600)
		idx, err := seediso.IndexISO(isoPath)
		if err != nil {
			guestErrCh <- err
			return
		}
		rawCfg, err := seediso.ReadIndexedFile(idx, "shoal/guestd.json", 64<<10)
		if err != nil {
			guestErrCh <- err
			return
		}
		_ = json.Unmarshal(rawCfg, &parsedBootCfg)
		_, _, sessTok, err := k.GuestBroker().ExchangeReady(ctx, parsedBootCfg.Token, agent.GuestHello{OS: "linux", Arch: "amd64"})
		if err != nil {
			guestErrCh <- err
			return
		}
		req, ok, err := k.GuestBroker().Poll(ctx, sessTok, 5*time.Second)
		if err != nil || !ok {
			guestErrCh <- err
			return
		}
		seenStreamSrc = req.Source
		guestErrCh <- k.GuestBroker().SubmitResult(sessTok, agent.GuestRPCResponse{
			ID:           req.ID,
			OK:           true,
			BytesWritten: 13,
			SHA256:       strings.Repeat("c", 64),
		})
	}()

	runner := &Runner{Store: store, Kernel: k}
	res, err := runner.Run(ctx, RunRequest{
		ScriptID:    "http-static-stream",
		DeviceID:    "dev-script-http",
		BMCEndpoint: "https://192.0.2.88",
		Params: map[string]any{
			"static_ip": "10.55.0.10/24",
			"gateway":   "10.55.0.1",
			"vlan_id":   "42",
		},
	})
	if err != nil {
		t.Fatalf("runner.Run: %v (res=%+v)", err, res)
	}
	if gerr := <-guestErrCh; gerr != nil {
		t.Fatalf("simulated guest error: %v", gerr)
	}
	if parsedBootCfg.Net == nil || parsedBootCfg.Net.Address != "10.55.0.10/24" || parsedBootCfg.Net.Gateway != "10.55.0.1" || parsedBootCfg.Net.VLAN != 42 {
		t.Fatalf("templated net config mismatch in guestd.json: %+v", parsedBootCfg.Net)
	}
	if !strings.HasPrefix(seenStreamSrc, "blob://sha256:") {
		t.Fatalf("expected blob:// source in stream_image RPC, got %q", seenStreamSrc)
	}
}
