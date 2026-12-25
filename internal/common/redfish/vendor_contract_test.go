// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/contractmock"
)

type vendorCase struct {
	dir     string
	profile contractmock.Profile
	wantSys string
	wantVM  string
	wantVnd string
}

func vendorCases() []vendorCase {
	return []vendorCase{
		{
			dir: "dell-idrac9",
			profile: contractmock.Profile{
				VendorName:        "dell-idrac9",
				RequireETagStatus: http.StatusPreconditionFailed,
				DellOEMBoot:       true,
				Username:          "root",
				Password:          "dell-pass",
			},
			wantSys: "System.Embedded.1",
			wantVM:  "/redfish/v1/Managers/iDRAC.Embedded.1/VirtualMedia/CD",
			wantVnd: "dell",
		},
		{
			dir: "hpe-ilo6",
			profile: contractmock.Profile{
				VendorName:         "hpe-ilo6",
				RequireETagStatus:  http.StatusPreconditionRequired,
				RejectBootDisabled: true,
				Username:           "Administrator",
				Password:           "hpe-pass",
			},
			wantSys: "1",
			wantVM:  "/redfish/v1/Managers/1/VirtualMedia/2",
			wantVnd: "hpe",
		},
		{
			dir: "supermicro-x13",
			profile: contractmock.Profile{
				VendorName: "supermicro-x13",
				Username:   "ADMIN",
				Password:   "sm-pass",
			},
			wantSys: "1",
			wantVM:  "/redfish/v1/Managers/1/VirtualMedia/CD1",
			wantVnd: "supermicro",
		},
		{
			dir: "openbmc",
			profile: contractmock.Profile{
				VendorName:        "openbmc",
				RequireETagStatus: http.StatusPreconditionFailed,
				SystemScopedVM:    true,
				Username:          "root",
				Password:          "obmc-pass",
			},
			wantSys: "system",
			wantVM:  "/redfish/v1/Systems/system/VirtualMedia/Slot_0",
			wantVnd: "unknown",
		},
	}
}

func TestVendorRedfishContracts(t *testing.T) {
	fixturesRoot := filepath.Join(repoRoot(t), "testdata", "redfish", "vendors")
	for _, tc := range vendorCases() {
		t.Run(tc.dir, func(t *testing.T) {
			for _, authMode := range []string{"basic", "session"} {
				t.Run(authMode, func(t *testing.T) {
					mock, err := contractmock.LoadFromDir(fixturesRoot, tc.dir, tc.profile)
					if err != nil {
						t.Fatal(err)
					}
					ts := httptest.NewServer(mock)
					defer ts.Close()

					bmc, err := redfish.NewBMC(redfish.Config{
						BaseURL:  ts.URL,
						Username: tc.profile.Username,
						Password: tc.profile.Password,
						AuthMode: authMode,
					})
					if err != nil {
						t.Fatal(err)
					}
					if err := bmc.Open(t.Context()); err != nil {
						t.Fatalf("Open: %v", err)
					}

					rc := bmc.(redfish.RawClient)
					rmap, err := rc.DiscoverMap(t.Context())
					if err != nil {
						t.Fatalf("DiscoverMap: %v", err)
					}
					if rmap.VendorHint != tc.wantVnd || len(rmap.Systems) != 1 || rmap.Systems[0].ID != tc.wantSys {
						t.Fatalf("unexpected map: %+v", rmap)
					}
					if rmap.UpdateServiceURI == "" {
						t.Fatal("expected UpdateServiceURI populated")
					}

					vms, err := bmc.ListVirtualMedia(t.Context(), "")
					if err != nil || len(vms) != 1 || vms[0].URI != tc.wantVM {
						t.Fatalf("ListVirtualMedia: err=%v vms=%+v", err, vms)
					}
					if err := bmc.InsertVirtualMedia(t.Context(), tc.wantVM, "http://192.0.2.1/boot.iso"); err != nil {
						t.Fatalf("InsertVirtualMedia: %v", err)
					}
					if snap := mock.Snapshot(); !snap.MediaInserted || snap.MediaImage != "http://192.0.2.1/boot.iso" {
						t.Fatalf("expected media inserted, got %+v", snap)
					}
					if err := bmc.SetBootOverrideOnceCD(t.Context(), tc.wantSys); err != nil {
						t.Fatalf("SetBootOverrideOnceCD: %v", err)
					}
					snap := mock.Snapshot()
					if tc.profile.DellOEMBoot {
						if snap.DellBootOnce != "Enabled" || snap.DellBootDevice != "VCD-DVD" {
							t.Fatalf("expected Dell OEM boot override, got %+v", snap)
						}
					} else if snap.OverrideEnabled != "Once" || snap.OverrideTarget != "Cd" {
						t.Fatalf("expected standard Once/Cd override, got %+v", snap)
					}
					if err := bmc.Reset(t.Context(), tc.wantSys, "ForceRestart"); err != nil {
						t.Fatalf("Reset: %v", err)
					}
					if err := bmc.EjectVirtualMedia(t.Context(), tc.wantVM); err != nil {
						t.Fatalf("EjectVirtualMedia: %v", err)
					}
					if err := bmc.ClearBootOverride(t.Context(), tc.wantSys); err != nil {
						t.Fatalf("ClearBootOverride: %v", err)
					}
					snap = mock.Snapshot()
					if tc.profile.RejectBootDisabled {
						if snap.OverrideEnabled != "Continuous" || snap.OverrideTarget != "Hdd" {
							t.Fatalf("expected HPE Continuous/Hdd fallback, got %+v", snap)
						}
					}
					rawResp, err := rc.RawRequest(t.Context(), redfish.RawHTTPRequest{
						Method: http.MethodPatch,
						Path:   rmap.Systems[0].ODataID,
						Body:   json.RawMessage(`{"Boot":{"BootSourceOverrideTarget":"Hdd"}}`),
					})
					if err != nil || rawResp.StatusCode != http.StatusOK {
						t.Fatalf("RawRequest PATCH failed: err=%v status=%d", err, rawResp.StatusCode)
					}
					if tc.profile.RequireETagStatus != 0 && mock.Snapshot().ETagRejections == 0 {
						t.Fatalf("expected ETag rejection+retry on %s", tc.dir)
					}
					if err := bmc.Close(t.Context()); err != nil {
						t.Fatalf("Close: %v", err)
					}
					if authMode == "session" {
						s := mock.Snapshot()
						if s.SessionCreated != 1 || s.SessionDeleted != 1 {
							t.Fatalf("expected session create+delete=1/1, got %+v", s)
						}
					}
				})
			}
		})
	}
}
