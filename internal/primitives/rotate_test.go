// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

const (
	rotOldPass = "OldRotPass-99!"
	rotNewPass = "NewRotPass-88~"
)

type mockRotateBMC struct {
	mu          sync.Mutex
	user        string
	pass        string
	patchMode   string // "ok" | "fail-unchanged" | "fail-applied" | "fail-broken" | "ok-delayed-2" | "ok-unchanged" | "ok-broken"
	delayLeft   int
	failedAuths int
	lastNewPass string
}

func newMockRotateBMC(t *testing.T, mode string) (*mockRotateBMC, *httptest.Server) {
	t.Helper()
	m := &mockRotateBMC{
		user:      "root",
		pass:      rotOldPass,
		patchMode: mode,
	}
	if mode == "ok-delayed-2" {
		m.delayLeft = 2
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if !m.checkAuth(w, r) {
			return
		}
		writeTestJSON(w, http.StatusOK, map[string]any{
			"@odata.id":      "/redfish/v1/",
			"Systems":        map[string]any{"@odata.id": "/redfish/v1/Systems"},
			"Managers":       map[string]any{"@odata.id": "/redfish/v1/Managers"},
			"AccountService": map[string]any{"@odata.id": "/redfish/v1/AccountService"},
		})
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		if !m.checkAuth(w, r) {
			return
		}
		writeTestJSON(w, http.StatusOK, map[string]any{
			"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1"}},
		})
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		if !m.checkAuth(w, r) {
			return
		}
		if r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusOK)
			return
		}
		writeTestJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/Systems/1",
			"Id":        "1",
			"Name":      "System.1",
			"Boot":      map[string]any{"BootSourceOverrideEnabled": "Disabled", "BootSourceOverrideTarget": "Hdd"},
		})
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, r *http.Request) {
		if !m.checkAuth(w, r) {
			return
		}
		writeTestJSON(w, http.StatusOK, map[string]any{"Members": []any{}})
	})
	mux.HandleFunc("/redfish/v1/AccountService", func(w http.ResponseWriter, r *http.Request) {
		if !m.checkAuth(w, r) {
			return
		}
		writeTestJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/AccountService",
			"Accounts":  map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts"},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts", func(w http.ResponseWriter, r *http.Request) {
		if !m.checkAuth(w, r) {
			return
		}
		writeTestJSON(w, http.StatusOK, map[string]any{
			"Members": []any{map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/1"}},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts/1", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			m.mu.Lock()
			if m.patchMode == "ok-delayed-2" && m.lastNewPass != "" && m.delayLeft > 0 {
				_, p, _ := r.BasicAuth()
				if p == m.lastNewPass {
					m.delayLeft--
					m.failedAuths++
					m.mu.Unlock()
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
			}
			m.mu.Unlock()
			if !m.checkAuth(w, r) {
				return
			}
			w.Header().Set("ETag", `"acct-etag-1"`)
			writeTestJSON(w, http.StatusOK, map[string]any{
				"@odata.id": "/redfish/v1/AccountService/Accounts/1",
				"Id":        "1",
				"UserName":  m.user,
			})
		case http.MethodPatch:
			if !m.checkAuth(w, r) {
				return
			}
			var body struct {
				Password string `json:"Password"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.mu.Lock()
			m.lastNewPass = body.Password
			mode := m.patchMode
			switch mode {
			case "ok", "ok-delayed-2":
				m.pass = body.Password
				m.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			case "ok-unchanged":
				m.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			case "ok-broken":
				m.pass = "corrupted-unknown-bmc-state"
				m.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			case "fail-unchanged":
				m.mu.Unlock()
				http.Error(w, "internal error", http.StatusInternalServerError)
			case "fail-applied":
				m.pass = body.Password
				m.mu.Unlock()
				http.Error(w, "gateway timeout", http.StatusGatewayTimeout)
			case "fail-broken":
				m.pass = "corrupted-unknown-bmc-state"
				m.mu.Unlock()
				http.Error(w, "connection reset", http.StatusBadGateway)
			default:
				m.mu.Unlock()
				http.Error(w, "unknown mode", http.StatusInternalServerError)
			}
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	})
	srv := httptest.NewServer(mux)
	return m, srv
}

func (m *mockRotateBMC) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	u, p, ok := r.BasicAuth()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !ok || u != m.user || p != m.pass {
		m.failedAuths++
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	return true
}

func (m *mockRotateBMC) currentPass() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pass
}

func (m *mockRotateBMC) failures() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failedAuths
}

func writeTestJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func newRotateKernel(t *testing.T, jobsDir string, dir directory.Store, sec secrets.Backend, logs *bytes.Buffer) *Kernel {
	t.Helper()
	if jobsDir == "" {
		jobsDir = t.TempDir()
	}
	k, err := NewKernel(KernelOptions{
		Log:       slog.New(slog.NewTextHandler(logs, nil)),
		JobsDir:   jobsDir,
		Events:    eventlog.NewMemoryStore(256),
		Blobs:     mustBlobStore(t),
		Directory: dir,
		Secrets:   sec,
	})
	if err != nil {
		t.Fatal(err)
	}
	k.rotateBackoffs = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	return k
}

func setupRotateDevice(t *testing.T, dir directory.Store, sec secrets.Backend, devID, bmcURL, ref string) {
	t.Helper()
	ctx := context.Background()
	if err := sec.Put(ctx, ref, secrets.Credential{Username: "root", Password: rotOldPass}); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             devID,
		BMCIP:          bmcURL,
		LifecycleState: models.StateActive,
		CredentialRef:  ref,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGeneratePasswordInvariants(t *testing.T) {
	for _, n := range []int{12, 20, 64} {
		pw, err := generatePassword(n)
		if err != nil {
			t.Fatalf("len %d: %v", n, err)
		}
		if len(pw) != n {
			t.Fatalf("len = %d, want %d", len(pw), n)
		}
		var hasU, hasL, hasD, hasS bool
		for _, r := range pw {
			switch {
			case strings.ContainsRune(pwUpper, r):
				hasU = true
			case strings.ContainsRune(pwLower, r):
				hasL = true
			case strings.ContainsRune(pwDigits, r):
				hasD = true
			case strings.ContainsRune(pwSymbols, r):
				hasS = true
			default:
				t.Fatalf("unexpected char %q in password", r)
			}
		}
		if !hasU || !hasL || !hasD || !hasS {
			t.Fatalf("password missing required character class (u=%v l=%v d=%v s=%v)", hasU, hasL, hasD, hasS)
		}
	}
	for _, bad := range []int{-1, 11, 65} {
		if _, err := generatePassword(bad); !errors.Is(err, ErrValidation) {
			t.Fatalf("len %d: want ErrValidation, got %v", bad, err)
		}
	}
}

func TestRotatePasswordHappyPathGenerateAndFromSecret(t *testing.T) {
	for _, mode := range []string{"generate", "from_secret"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			bmc, srv := newMockRotateBMC(t, "ok")
			defer srv.Close()

			var logs bytes.Buffer
			dir := directory.NewMemory()
			inner := secrets.NewMemory()
			cached := secrets.NewCached(inner, time.Hour)
			const ref = "bmc-rot-ok"
			setupRotateDevice(t, dir, cached, "node-rot", srv.URL, ref)
			k := newRotateKernel(t, "", dir, cached, &logs)

			start, err := k.StartJob(ctx, StartJobInput{
				DeviceID:                "node-rot",
				Intent:                  "rotate bmc password",
				AllowCredentialMutation: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = k.CancelJob(ctx, start.Job.ID, "done") }()

			var opts RotatePasswordOptions
			if mode == "from_secret" {
				blob, err := k.BlobPut(ctx, start.Job.ID, "pw.json", []byte(`{"password":"`+rotNewPass+`"}`), true)
				if err != nil {
					t.Fatal(err)
				}
				opts = RotatePasswordOptions{FromSecret: blob.ID}
			} else {
				opts = RotatePasswordOptions{Generate: true, Length: 24}
			}

			res, err := k.RotatePassword(ctx, start.Job.ID, opts)
			if err != nil {
				t.Fatalf("RotatePassword: %v", err)
			}
			if !res.Rotated || res.LatestSeq == 0 {
				t.Fatalf("unexpected result: %+v", res)
			}
			gotCred, err := cached.Get(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if gotCred.Username != "root" || gotCred.Password != bmc.currentPass() || gotCred.Password == rotOldPass {
				t.Fatal("stored credential does not match rotated BMC password")
			}
			if mode == "generate" && len(gotCred.Password) != 24 {
				t.Fatalf("generated length = %d, want 24", len(gotCred.Password))
			}
			if credExists(t, inner, ref+".pending") {
				t.Fatal("pending ref was not cleaned up")
			}
			j, err := k.GetJob(start.Job.ID)
			if err != nil || j.RotationPending != nil {
				t.Fatalf("job rotation_pending = %+v, err = %v", j.RotationPending, err)
			}
			if bmc.failures() > 0 {
				t.Fatalf("expected 0 failed logins on happy path, got %d", bmc.failures())
			}
			assertNoSecretMaterial(t, k, rotOldPass)
			assertNoSecretMaterial(t, k, gotCred.Password)
			if strings.Contains(logs.String(), gotCred.Password) || strings.Contains(logs.String(), rotOldPass) {
				t.Fatal("password leaked into logs")
			}
		})
	}
}

func TestRotatePasswordPrecheckRejections(t *testing.T) {
	ctx := context.Background()
	_, srv := newMockRotateBMC(t, "ok")
	defer srv.Close()

	var logs bytes.Buffer
	dir := directory.NewMemory()
	sec := secrets.NewMemory()
	setupRotateDevice(t, dir, sec, "node-pre", srv.URL, "bmc-pre")
	k := newRotateKernel(t, "", dir, sec, &logs)

	// 1. Missing allow_credential_mutation -> ErrPolicyBlocked
	jNoFlag, err := k.StartJob(ctx, StartJobInput{DeviceID: "node-pre", Intent: "read only"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.RotatePassword(ctx, jNoFlag.Job.ID, RotatePasswordOptions{}); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("missing flag err = %v, want ErrPolicyBlocked", err)
	}
	_, _ = k.CancelJob(ctx, jNoFlag.Job.ID, "done")

	// 2. Inline agcred-<jobID> rejected -> ErrValidation
	jInline, err := k.StartJob(ctx, StartJobInput{
		DeviceID:                "node-inline",
		BMCEndpoint:             srv.URL,
		BMCUsername:             "root",
		BMCPassword:             rotOldPass,
		Intent:                  "inline rotate",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.RotatePassword(ctx, jInline.Job.ID, RotatePasswordOptions{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("inline ref err = %v, want ErrValidation", err)
	}
	_, _ = k.CancelJob(ctx, jInline.Job.ID, "done")

	// 3. Empty credential_ref rejected -> ErrValidation
	jEmpty, err := k.StartJob(ctx, StartJobInput{
		DeviceID:                "node-empty",
		BMCEndpoint:             srv.URL,
		Intent:                  "empty ref rotate",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.RotatePassword(ctx, jEmpty.Job.ID, RotatePasswordOptions{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("empty ref err = %v, want ErrValidation", err)
	}
	_, _ = k.CancelJob(ctx, jEmpty.Job.ID, "done")

	// 4. Non-RAM CAS blob rejected for from_secret -> ErrValidation
	jPerm, err := k.StartJob(ctx, StartJobInput{
		DeviceID:                "node-pre",
		Intent:                  "rotate",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = k.CancelJob(ctx, jPerm.Job.ID, "done") }()
	casBlob, err := k.BlobPut(ctx, jPerm.Job.ID, "disk.json", []byte(`{"password":"`+rotNewPass+`"}`), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.RotatePassword(ctx, jPerm.Job.ID, RotatePasswordOptions{FromSecret: casBlob.ID}); !errors.Is(err, ErrValidation) {
		t.Fatalf("non-RAM blob err = %v, want ErrValidation", err)
	}

	// 5. Read-only secrets backend returns secrets.ErrNotImplemented
	roSec := &roPutSecrets{inner: sec}
	kRO := newRotateKernel(t, "", dir, roSec, &logs)
	jRO, err := kRO.StartJob(ctx, StartJobInput{
		DeviceID:                "node-pre",
		Intent:                  "rotate ro",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kRO.CancelJob(ctx, jRO.Job.ID, "done") }()
	if _, err := kRO.RotatePassword(ctx, jRO.Job.ID, RotatePasswordOptions{}); !errors.Is(err, secrets.ErrNotImplemented) {
		t.Fatalf("read-only err = %v, want secrets.ErrNotImplemented", err)
	}
}

type roPutSecrets struct{ inner secrets.Backend }

func (r *roPutSecrets) Get(ctx context.Context, ref string) (secrets.Credential, error) {
	return r.inner.Get(ctx, ref)
}
func (r *roPutSecrets) Put(context.Context, string, secrets.Credential) error {
	return secrets.ErrNotImplemented
}
func (r *roPutSecrets) Delete(context.Context, string) error { return secrets.ErrNotImplemented }

func TestRotatePasswordFailureCases(t *testing.T) {
	cases := []struct {
		name            string
		mode            string
		wantErr         bool
		wantStoredPass  string
		wantPendingKept bool
		wantJobState    string
		wantMarkerKept  bool
		maxFailures     int
	}{
		{
			name:           "Case B1: PATCH fails, old still works -> rollback",
			mode:           "fail-unchanged",
			wantErr:        true,
			wantStoredPass: rotOldPass,
			wantJobState:   JobStateActive,
			maxFailures:    5,
		},
		{
			name:           "Case B2: PATCH fails/drops, new actually applied -> commit",
			mode:           "fail-applied",
			wantErr:        false,
			wantStoredPass: rotNewPass,
			wantJobState:   JobStateActive,
			maxFailures:    5,
		},
		{
			name:            "Case B3 -> E: PATCH fails, neither works -> keep both and fail job",
			mode:            "fail-broken",
			wantErr:         true,
			wantStoredPass:  rotOldPass,
			wantPendingKept: true,
			wantJobState:    JobStateFailed,
			wantMarkerKept:  true,
			maxFailures:     5,
		},
		{
			name:           "Case C1: PATCH 2xx, delayed apply succeeds on retry -> commit",
			mode:           "ok-delayed-2",
			wantErr:        false,
			wantStoredPass: rotNewPass,
			wantJobState:   JobStateActive,
			maxFailures:    5,
		},
		{
			name:           "Case C2: PATCH 2xx, never applies, old still works -> rollback",
			mode:           "ok-unchanged",
			wantErr:        true,
			wantStoredPass: rotOldPass,
			wantJobState:   JobStateActive,
			maxFailures:    5,
		},
		{
			name:            "Case C3 -> E: PATCH 2xx, neither works -> keep both and fail job",
			mode:            "ok-broken",
			wantErr:         true,
			wantStoredPass:  rotOldPass,
			wantPendingKept: true,
			wantJobState:    JobStateFailed,
			wantMarkerKept:  true,
			maxFailures:     5,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			bmc, srv := newMockRotateBMC(t, tc.mode)
			defer srv.Close()

			var logs bytes.Buffer
			dir := directory.NewMemory()
			sec := secrets.NewMemory()
			const ref = "bmc-case"
			setupRotateDevice(t, dir, sec, "node-case", srv.URL, ref)
			k := newRotateKernel(t, "", dir, sec, &logs)

			start, err := k.StartJob(ctx, StartJobInput{
				DeviceID:                "node-case",
				Intent:                  "rotate test",
				AllowCredentialMutation: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = k.CancelJob(ctx, start.Job.ID, "done") }()

			blob, err := k.BlobPut(ctx, start.Job.ID, "pw.json", []byte(`{"password":"`+rotNewPass+`"}`), true)
			if err != nil {
				t.Fatal(err)
			}
			_, err = k.RotatePassword(ctx, start.Job.ID, RotatePasswordOptions{FromSecret: blob.ID})
			if tc.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			got, gerr := sec.Get(ctx, ref)
			if gerr != nil || got.Password != tc.wantStoredPass {
				t.Fatalf("stored pass = %q (err=%v), want %q", got.Password, gerr, tc.wantStoredPass)
			}
			if credExists(t, sec, ref+".pending") != tc.wantPendingKept {
				t.Fatalf("pending kept = %v, want %v", credExists(t, sec, ref+".pending"), tc.wantPendingKept)
			}
			j, err := k.GetJob(start.Job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if j.State != tc.wantJobState {
				t.Fatalf("job state = %q, want %q", j.State, tc.wantJobState)
			}
			if (j.RotationPending != nil) != tc.wantMarkerKept {
				t.Fatalf("marker kept = %v, want %v", j.RotationPending != nil, tc.wantMarkerKept)
			}
			if bmc.failures() > tc.maxFailures {
				t.Fatalf("failed logins = %d, exceeded lockout budget %d", bmc.failures(), tc.maxFailures)
			}
			assertNoSecretMaterial(t, k, rotOldPass)
			assertNoSecretMaterial(t, k, rotNewPass)
			if strings.Contains(logs.String(), rotOldPass) || strings.Contains(logs.String(), rotNewPass) {
				t.Fatal("password leaked into logs")
			}
		})
	}
}

func TestReconcileOrphansInterruptedRotation(t *testing.T) {
	tests := []struct {
		name            string
		bmcPass         string
		storedRefPass   string
		wantFinalPass   string
		wantPendingKept bool
		wantMarkerKept  bool
	}{
		{
			name:          "crash after step 2 (BMC unchanged) -> rollback pending",
			bmcPass:       rotOldPass,
			storedRefPass: rotOldPass,
			wantFinalPass: rotOldPass,
		},
		{
			name:          "crash after step 3 (BMC changed) -> commit pending",
			bmcPass:       rotNewPass,
			storedRefPass: rotOldPass,
			wantFinalPass: rotNewPass,
		},
		{
			name:          "crash mid-commit (ref already equals pending) -> delete pending",
			bmcPass:       rotNewPass,
			storedRefPass: rotNewPass,
			wantFinalPass: rotNewPass,
		},
		{
			name:            "neither works -> Case E keeps both refs and marker",
			bmcPass:         "totally-unknown-bmc-pass",
			storedRefPass:   rotOldPass,
			wantFinalPass:   rotOldPass,
			wantPendingKept: true,
			wantMarkerKept:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			bmc, srv := newMockRotateBMC(t, "ok")
			defer srv.Close()
			bmc.mu.Lock()
			bmc.pass = tc.bmcPass
			bmc.mu.Unlock()

			jobsDir := t.TempDir()
			dir := directory.NewMemory()
			sec := secrets.NewMemory()
			const ref = "bmc-rec"
			setupRotateDevice(t, dir, sec, "node-rec", srv.URL, ref)
			_ = sec.Put(ctx, ref, secrets.Credential{Username: "root", Password: tc.storedRefPass})
			_ = sec.Put(ctx, ref+".pending", secrets.Credential{Username: "root", Password: rotNewPass})

			var logs bytes.Buffer
			k1 := newRotateKernel(t, jobsDir, dir, sec, &logs)
			start, err := k1.StartJob(ctx, StartJobInput{
				DeviceID:                "node-rec",
				Intent:                  "rotate crash",
				AllowCredentialMutation: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			// Simulate process crash after persisting RotationPending.
			k1.mu.Lock()
			k1.jobs[start.Job.ID].RotationPending = &RotationPending{
				Ref:        ref,
				PendingRef: ref + ".pending",
				AccountURI: "/redfish/v1/AccountService/Accounts/1",
				StartedAt:  time.Now().UTC(),
			}
			_ = k1.persistJobLocked(k1.jobs[start.Job.ID])
			k1.mu.Unlock()

			// Restart kernel and reconcile.
			k2 := newRotateKernel(t, jobsDir, dir, sec, &logs)
			if n := k2.ReconcileOrphans(ctx); n != 1 {
				t.Fatalf("ReconcileOrphans = %d, want 1", n)
			}

			got, err := sec.Get(ctx, ref)
			if err != nil || got.Password != tc.wantFinalPass {
				t.Fatalf("final stored pass = %q (err=%v), want %q", got.Password, err, tc.wantFinalPass)
			}
			if credExists(t, sec, ref+".pending") != tc.wantPendingKept {
				t.Fatalf("pending kept = %v, want %v", credExists(t, sec, ref+".pending"), tc.wantPendingKept)
			}
			j, err := k2.GetJob(start.Job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if j.State != JobStateFailed {
				t.Fatalf("state = %q, want failed", j.State)
			}
			if (j.RotationPending != nil) != tc.wantMarkerKept {
				t.Fatalf("marker kept = %v, want %v", j.RotationPending != nil, tc.wantMarkerKept)
			}

			// A second restart must not re-probe an already-terminal Case E job.
			failsBefore := bmc.failures()
			k3 := newRotateKernel(t, jobsDir, dir, sec, &logs)
			if n := k3.ReconcileOrphans(ctx); n != 0 {
				t.Fatalf("second ReconcileOrphans = %d, want 0", n)
			}
			if bmc.failures() != failsBefore {
				t.Fatalf("second restart probed BMC (%d -> %d)", failsBefore, bmc.failures())
			}
			assertNoSecretMaterial(t, k2, rotOldPass)
			assertNoSecretMaterial(t, k2, rotNewPass)
		})
	}
}
