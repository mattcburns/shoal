// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/contractmock"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
)

func vendorFixturesRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := wd
	for range 8 {
		cand := filepath.Join(dir, "testdata", "redfish", "vendors")
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("testdata/redfish/vendors not found from ", wd)
	return ""
}

func TestKernelVendorRedfishContracts(t *testing.T) {
	fixturesRoot := vendorFixturesRoot(t)
	cases := []struct {
		dir       string
		profile   contractmock.Profile
		wantTag   string
		testFlash bool
		testRot   bool
	}{
		{
			dir: "dell-idrac9",
			profile: contractmock.Profile{
				VendorName:        "dell-idrac9",
				RequireETagStatus: http.StatusPreconditionFailed,
				DellOEMBoot:       true,
				Username:          "root",
				Password:          "initial-dell",
			},
			wantTag: "manufacturer:dell inc.",
			testRot: true,
		},
		{
			dir: "hpe-ilo6",
			profile: contractmock.Profile{
				VendorName:         "hpe-ilo6",
				RequireETagStatus:  http.StatusPreconditionRequired,
				RejectBootDisabled: true,
				Username:           "Administrator",
				Password:           "initial-hpe",
			},
			wantTag: "vendor:hpe",
		},
		{
			dir: "supermicro-x13",
			profile: contractmock.Profile{
				VendorName: "supermicro-x13",
				Username:   "ADMIN",
				Password:   "initial-sm",
			},
			wantTag:   "vendor:supermicro",
			testFlash: true,
		},
		{
			dir: "openbmc",
			profile: contractmock.Profile{
				VendorName:        "openbmc",
				RequireETagStatus: http.StatusPreconditionFailed,
				SystemScopedVM:    true,
				Username:          "root",
				Password:          "initial-obmc",
			},
			wantTag: "manufacturer:openbmc",
			testRot: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.dir, func(t *testing.T) {
			mock, err := contractmock.LoadFromDir(fixturesRoot, tc.dir, tc.profile)
			if err != nil {
				t.Fatal(err)
			}
			ts := httptest.NewServer(mock)
			defer ts.Close()

			ev := eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
			defer func() { _ = ev.Close() }()
			blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			sec := secrets.NewMemory()
			credRef := "bmc-" + tc.dir
			if err := sec.Put(t.Context(), credRef, secrets.Credential{
				Username: tc.profile.Username,
				Password: tc.profile.Password,
			}); err != nil {
				t.Fatal(err)
			}
			dir := directory.NewMemory()
			devID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
				Name:           tc.dir,
				Serial:         "SN-" + tc.dir,
				BMCIP:          "192.0.2.55",
				CredentialRef:  credRef,
				LifecycleState: models.StateAvailable,
			})
			if err != nil {
				t.Fatal(err)
			}
			kern, err := primitives.NewKernel(primitives.KernelOptions{
				JobsDir:   t.TempDir(),
				Events:    ev,
				Blobs:     blobs,
				Secrets:   sec,
				Directory: dir,
				NewBMC:    redfish.NewBMC,
			})
			if err != nil {
				t.Fatal(err)
			}

			started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
				DeviceID:                devID,
				BMCEndpoint:             ts.URL,
				Intent:                  "vendor contract " + tc.dir,
				AllowDisruptive:         true,
				AllowCredentialMutation: tc.testRot,
			})
			if err != nil {
				t.Fatalf("StartJob: %v", err)
			}
			jobID := started.Job.ID
			defer func() { _, _ = kern.CancelJob(t.Context(), jobID, "cleanup") }()

			if !slices.Contains(started.Job.FingerprintTags, tc.wantTag) {
				t.Fatalf("expected fingerprint tag %q in %v", tc.wantTag, started.Job.FingerprintTags)
			}
			rmap, err := kern.RedfishMap(t.Context(), jobID)
			if err != nil || len(rmap.Systems) != 1 {
				t.Fatalf("RedfishMap: err=%v map=%+v", err, rmap)
			}

			if _, err := kern.MediaInsert(t.Context(), jobID, "http://192.0.2.1/live.iso", true); err != nil {
				t.Fatalf("MediaInsert: %v", err)
			}
			if a, err := kern.VerifyBMCHygiene(t.Context(), jobID); err != nil || a.Passed {
				t.Fatalf("expected hygiene FAIL with media inserted: err=%v assertion=%+v", err, a)
			}
			if _, err := kern.MediaEject(t.Context(), jobID); err != nil {
				t.Fatalf("MediaEject: %v", err)
			}
			if a, err := kern.VerifyBMCHygiene(t.Context(), jobID); err != nil || !a.Passed {
				t.Fatalf("expected hygiene PASS after eject: err=%v assertion=%+v", err, a)
			}

			if tc.testFlash {
				resp, _, err := kern.RedfishRequest(t.Context(), jobID, redfish.RawHTTPRequest{
					Method: http.MethodPost,
					Path:   "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
					Body:   json.RawMessage(`{"ImageURI":"http://192.0.2.1/fw.bin"}`),
				})
				if err != nil || resp.TaskURI == "" {
					t.Fatalf("SimpleUpdate: err=%v resp=%+v", err, resp)
				}
				j, _ := kern.GetJob(jobID)
				if !j.FlashLock {
					t.Fatal("expected flash_lock engaged after SimpleUpdate")
				}
				_, _, err = kern.RedfishRequest(t.Context(), jobID, redfish.RawHTTPRequest{
					Method: http.MethodPost,
					Path:   rmap.Systems[0].ODataID + "/Actions/ComputerSystem.Reset",
					Body:   json.RawMessage(`{"ResetType":"ForceRestart"}`),
				})
				if !errors.Is(err, primitives.ErrPolicyBlocked) {
					t.Fatalf("expected Reset blocked by flash_lock, got %v", err)
				}
				if _, err := kern.RedfishWaitTask(t.Context(), jobID, resp.TaskURI, false, 10*time.Millisecond); err != nil {
					t.Fatalf("RedfishWaitTask: %v", err)
				}
				j, _ = kern.GetJob(jobID)
				if j.FlashLock {
					t.Fatal("expected flash_lock released after task completion")
				}
			}

			if tc.testRot {
				rot, err := kern.RedfishRotatePassword(t.Context(), jobID, primitives.RedfishRotatePasswordRequest{
					Generate: true,
					Length:   24,
				})
				if err != nil {
					t.Fatalf("RedfishRotatePassword: %v", err)
				}
				if rot.CredentialRef == credRef || rot.PreviousCredentialRef != credRef {
					t.Fatalf("expected new credential_ref with previous=%q, got rot=%+v", credRef, rot)
				}
				oldCred, err := sec.Get(t.Context(), credRef)
				if err != nil || oldCred.Password != tc.profile.Password {
					t.Fatalf("expected previous credential preserved untouched: err=%v", err)
				}
				updatedCred, err := sec.Get(t.Context(), rot.CredentialRef)
				if err != nil || updatedCred.Password == tc.profile.Password {
					t.Fatalf("expected secret rotated: err=%v", err)
				}
				if rot.Username != tc.profile.Username || updatedCred.Password != mock.Snapshot().AccountPassword {
					t.Fatalf("rotated credential mismatch: rot=%+v", rot)
				}
				bmc2, err := redfish.NewBMC(redfish.Config{
					BaseURL:  ts.URL,
					Username: updatedCred.Username,
					Password: updatedCred.Password,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := bmc2.Open(t.Context()); err != nil {
					t.Fatalf("fresh Open with rotated password failed: %v", err)
				}
				_ = bmc2.Close(t.Context())
			}

			completed, err := kern.CompleteJob(t.Context(), jobID, "vendor contract verified", false)
			if err != nil || completed.Receipt == nil {
				t.Fatalf("CompleteJob: err=%v receipt=%+v", err, completed.Receipt)
			}

			s2, err := kern.StartJob(t.Context(), primitives.StartJobInput{
				DeviceID:    devID,
				BMCEndpoint: ts.URL,
				Intent:      "sel fault check",
			})
			if err != nil {
				t.Fatalf("StartJob 2: %v", err)
			}
			defer func() { _, _ = kern.CancelJob(t.Context(), s2.Job.ID, "cleanup") }()
			mock.InjectCriticalSEL("DIMM slot A1 uncorrectable ECC")
			a, err := kern.VerifyBMCHygiene(t.Context(), s2.Job.ID)
			if err != nil || a.Passed {
				t.Fatalf("expected hygiene FAIL on critical SEL: err=%v assertion=%+v", err, a)
			}
		})
	}
}

func TestKernelDellJIDJobStateWaitTask(t *testing.T) {
	fixturesRoot := vendorFixturesRoot(t)
	mock, err := contractmock.LoadFromDir(fixturesRoot, "dell-idrac9", contractmock.Profile{
		VendorName:        "dell-idrac9",
		RequireETagStatus: http.StatusPreconditionFailed,
		DellOEMBoot:       true,
		Username:          "root",
		Password:          "initial-dell",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(mock)
	defer ts.Close()

	ev := eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	defer func() { _ = ev.Close() }()
	sec := secrets.NewMemory()
	credRef := "bmc-dell-jid"
	if err := sec.Put(t.Context(), credRef, secrets.Credential{Username: "root", Password: "initial-dell"}); err != nil {
		t.Fatal(err)
	}
	dir := directory.NewMemory()
	devID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "dell-jid",
		Serial:         "SN-DELL-JID",
		BMCIP:          "192.0.2.56",
		CredentialRef:  credRef,
		LifecycleState: models.StateAvailable,
	})
	if err != nil {
		t.Fatal(err)
	}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Directory: dir,
		Secrets:   sec,
		NewBMC:    redfish.NewBMC,
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    devID,
		BMCEndpoint: ts.URL,
		Intent:      "dell jid jobstate wait",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	res, err := kern.RedfishWaitTask(t.Context(), started.Job.ID, "/redfish/v1/Managers/iDRAC.Embedded.1/Oem/Dell/Jobs/JID_123456789", false, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("RedfishWaitTask JID failed: %v", err)
	}
	if res["JobState"] != "Completed" {
		t.Fatalf("expected JobState=Completed, got %+v", res)
	}
	evs, _ := ev.Since(t.Context(), eventlog.SinceFilter{JobID: started.Job.ID, Types: []string{"redfish.task_completed"}})
	if len(evs.Events) != 1 || evs.Events[0].Data["task_state"] != "Completed" {
		t.Fatalf("expected redfish.task_completed event with Completed state, got %+v", evs)
	}
}
