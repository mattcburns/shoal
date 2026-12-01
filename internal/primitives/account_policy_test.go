// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
)

const accountPolicySecret = "rotate-block-sentinel"

func TestRotatePasswordCatalog(t *testing.T) {
	var found PrimitiveSpec
	n := 0
	for _, sp := range Catalog() {
		if sp.Name != "redfish.rotate-password" {
			continue
		}
		found = sp
		n++
	}
	if n != 1 {
		t.Fatalf("catalog listings of redfish.rotate-password = %d", n)
	}
	if found.Group != "redfish" || found.HTTPMethod != "POST" || found.HTTPPath != "/v1/agent/jobs/{id}/redfish/rotate-password" {
		t.Fatalf("catalog entry group=%s method=%s path=%s", found.Group, found.HTTPMethod, found.HTTPPath)
	}
	for _, want := range []string{"-job", "-generate", "-from-secret", "-length"} {
		if !strings.Contains(found.CLI, want) {
			t.Fatalf("CLI %q missing %s", found.CLI, want)
		}
	}
	flags := map[string]FlagSpec{}
	for _, f := range found.Flags {
		flags[f.Name] = f
	}
	if !flags["-job"].Required {
		t.Fatal("-job must be required")
	}
	if flags["-generate"].Required {
		t.Fatal("-generate is the default and must not be required")
	}
	if _, ok := flags["-from-secret"]; !ok {
		t.Fatal("missing -from-secret flag")
	}
	if _, ok := flags["-length"]; !ok {
		t.Fatal("missing -length flag")
	}
	if !strings.Contains(strings.Join(found.Capabilities, " "), "allow_credential_mutation") {
		t.Fatalf("capabilities: %v", found.Capabilities)
	}
	described, ok := Describe("redfish.rotate-password")
	if !ok || described.Name != "redfish.rotate-password" {
		t.Fatal("Describe missed redfish.rotate-password")
	}
	spaced, ok := Describe("redfish rotate-password")
	if !ok || spaced.HTTPPath != described.HTTPPath {
		t.Fatal("Describe missed the space form")
	}

	req, ok := Describe("redfish.request")
	if !ok {
		t.Fatal("Describe missed redfish.request")
	}
	if !strings.Contains(strings.Join(req.Capabilities, " "), "allow_credential_mutation") {
		t.Fatalf("redfish.request capabilities: %v", req.Capabilities)
	}
}

func TestAccountServiceMutationPolicy(t *testing.T) {
	const account = "/redfish/v1/AccountService/Accounts/1"
	secretBody := `{"Password":"` + accountPolicySecret + `"}`
	cases := []struct {
		name    string
		job     AgentJob
		method  string
		path    string
		body    string
		wantErr string
	}{
		{
			name:    "flag alone allows non-password account patch",
			job:     AgentJob{AllowCredentialMutation: true},
			method:  "PATCH",
			path:    account,
			body:    `{"Enabled":false,"RoleId":"Operator"}`,
			wantErr: "",
		},
		{
			name:    "flag alone allows PasswordChangeRequired",
			job:     AgentJob{AllowCredentialMutation: true},
			method:  "PATCH",
			path:    account,
			body:    `{"PasswordChangeRequired":false}`,
			wantErr: "",
		},
		{
			name:    "flag alone allows account service settings",
			job:     AgentJob{AllowCredentialMutation: true},
			method:  "PATCH",
			path:    "/redfish/v1/AccountService",
			body:    `{"AuthFailureLoggingThreshold":3,"MinPasswordLength":8}`,
			wantErr: "",
		},
		{
			name:    "denied without the flag",
			job:     AgentJob{AllowDisruptive: true},
			method:  "PATCH",
			path:    account,
			body:    `{"RoleId":"Operator"}`,
			wantErr: "allow_credential_mutation",
		},
		{
			name:    "raw password patch blocked with both flags",
			job:     AgentJob{AllowCredentialMutation: true, AllowDisruptive: true},
			method:  "PATCH",
			path:    account,
			body:    secretBody,
			wantErr: "use redfish.rotate-password",
		},
		{
			name:    "raw password patch blocked without the flag",
			job:     AgentJob{},
			method:  "PATCH",
			path:    account,
			body:    secretBody,
			wantErr: "use redfish.rotate-password",
		},
		{
			name:    "lowercase password key blocked",
			job:     AgentJob{AllowCredentialMutation: true},
			method:  "PATCH",
			path:    "/redfish/v1/AccountService/Accounts/1?$select=UserName",
			body:    `{"password":"` + accountPolicySecret + `"}`,
			wantErr: "use redfish.rotate-password",
		},
		{
			name:    "unicode password key blocked",
			job:     AgentJob{AllowCredentialMutation: true},
			method:  "PATCH",
			path:    "/redfish/v1/ACCOUNTSERVICE/Accounts/root",
			body:    `{"\u0050assword":"` + accountPolicySecret + `"}`,
			wantErr: "use redfish.rotate-password",
		},
		{
			name:    "nested password key blocked",
			job:     AgentJob{AllowCredentialMutation: true},
			method:  "POST",
			path:    account,
			body:    `{"Oem":{"Vendor":{"Password":"` + accountPolicySecret + `"}}}`,
			wantErr: "use redfish.rotate-password",
		},
		{
			name:    "raw password field blocked",
			job:     AgentJob{AllowCredentialMutation: true},
			method:  "PATCH",
			path:    account,
			body:    "Password=" + accountPolicySecret,
			wantErr: "use redfish.rotate-password",
		},
		{
			name:    "get account is not a mutation",
			job:     AgentJob{},
			method:  "GET",
			path:    account,
			body:    secretBody,
			wantErr: "",
		},
		{
			name:    "credential flag does not allow host reset",
			job:     AgentJob{AllowCredentialMutation: true},
			method:  "POST",
			path:    "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
			body:    `{"ResetType":"ForceRestart"}`,
			wantErr: "allow_disruptive",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := evaluateRedfishPolicy(&tc.job, tc.method, tc.path, []byte(tc.body))
			if strings.Contains(tc.body, accountPolicySecret) && err != nil && strings.Contains(err.Error(), accountPolicySecret) {
				t.Fatal("secret leaked into policy error")
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected allow, got %v", err)
				}
				return
			}
			if !errors.Is(err, ErrPolicyBlocked) {
				t.Fatalf("expected ErrPolicyBlocked, got %v", err)
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %v does not contain %q", err, tc.wantErr)
			}
			if tc.wantErr == "use redfish.rotate-password" && err.Error() != "policy_blocked: use redfish.rotate-password" {
				t.Fatalf("error = %q", err.Error())
			}
		})
	}
}

func TestAccountServiceRequestAllowsCredentialFlagOnly(t *testing.T) {
	ctx := context.Background()
	dir := directory.NewMemory()
	_, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "prod-cred",
		BMCIP:          "http://fake-bmc",
		LifecycleState: models.StateActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := eventlog.NewMemoryStore(128)
	fakeBMC := redfish.NewFake()
	k, err := NewKernel(KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Blobs:     mustBlobStore(t),
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Credential-only work is not disruptive, so an active host does not need maintenance_mode.
	start, err := k.StartJob(ctx, StartJobInput{
		DeviceID:                "prod-cred",
		Intent:                  "update account role",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatalf("credential-only StartJob on active host: %v", err)
	}
	jobID := start.Job.ID
	account := "/redfish/v1/AccountService/Accounts/1"

	resp, _, err := k.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: "PATCH",
		Path:   account,
		Body:   json.RawMessage(`{"Enabled":false}`),
	})
	if err != nil {
		t.Fatalf("non-password AccountService PATCH: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	resp, _, err = k.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: "PATCH",
		Path:   account,
		Body:   json.RawMessage(`{"PasswordChangeRequired":false}`),
	})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("PasswordChangeRequired PATCH: status=%d err=%v", resp.StatusCode, err)
	}

	before := ev.LatestSeq()
	_, _, err = k.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: "PATCH",
		Path:   account,
		Body:   json.RawMessage(`{"Password":"` + accountPolicySecret + `"}`),
	})
	if !errors.Is(err, ErrPolicyBlocked) || err.Error() != "policy_blocked: use redfish.rotate-password" {
		t.Fatalf("password PATCH err = %v", err)
	}
	if strings.Contains(err.Error(), accountPolicySecret) {
		t.Fatal("secret leaked into policy error")
	}
	since, err := ev.Since(ctx, eventlog.SinceFilter{JobID: jobID, AfterSeq: before, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	sawBlocked := false
	for _, evn := range since.Events {
		if evn.Type == "redfish.mutated" {
			t.Fatalf("password PATCH reached the BMC: %+v", evn.Type)
		}
		if evn.Type == "policy.blocked" {
			sawBlocked = true
		}
	}
	if !sawBlocked {
		t.Fatal("expected policy.blocked event")
	}
	all, err := ev.Since(ctx, eventlog.SinceFilter{JobID: jobID, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), accountPolicySecret) {
		t.Fatal("secret leaked into events")
	}

	if _, err := k.CancelJob(ctx, jobID, "done"); err != nil {
		t.Fatal(err)
	}

	denied, err := k.StartJob(ctx, StartJobInput{
		DeviceID: "prod-cred",
		Intent:   "inspect accounts",
	})
	if err != nil {
		t.Fatalf("read-only StartJob: %v", err)
	}
	_, _, err = k.RedfishRequest(ctx, denied.Job.ID, redfish.RawHTTPRequest{
		Method: "PATCH",
		Path:   account,
		Body:   json.RawMessage(`{"RoleId":"Operator"}`),
	})
	if !errors.Is(err, ErrPolicyBlocked) || !strings.Contains(err.Error(), "allow_credential_mutation") {
		t.Fatalf("expected missing-flag denial, got %v", err)
	}
	if _, err := k.CancelJob(ctx, denied.Job.ID, "done"); err != nil {
		t.Fatal(err)
	}
}
