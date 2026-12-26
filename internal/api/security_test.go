// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/security"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
	"github.com/mattcburns/shoal/internal/primitives/trustbundle"
)

func TestSecurityHTTPAndMCPEndpoints(t *testing.T) {
	tbStore, err := trustbundle.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	attStore, err := attest.NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sanStore, err := sanitize.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       t.TempDir(),
		NewBMC:        func(_ redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
		ReceiptSigner: security.NewDisabledSigner(),
		TrustBundles:  tbStore,
		AttestStore:   attStore,
		SanitizeStore: sanStore,
	})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := sanStore.Save(sanitize.Certificate{
		JobID:    "agjob_1",
		Device:   sanitize.DeviceMetadata{DeviceID: "node-1"},
		Level:    "clear",
		Plane:    "inband",
		Passed:   true,
		Warnings: []string{security.ReceiptSigningDisabledWarning},
	})
	if err != nil {
		t.Fatal(err)
	}
	rcpt, err := attStore.SaveReceipt(attest.Receipt{
		Kind:     "tpm",
		DeviceID: "node-1",
		Passed:   true,
		Warnings: []string{security.ReceiptSigningDisabledWarning},
	})
	if err != nil {
		t.Fatal(err)
	}

	authStore, err := auth.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(config.Config{}, nil).WithPrimitives(k).WithAuth(authStore, auth.NewAuthenticator(auth.Config{Store: authStore}))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx := context.Background()
	doReq := func(method, url, contentType, body string) *http.Response {
		t.Helper()
		var rdr *strings.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		} else {
			rdr = strings.NewReader("")
		}
		req, err := http.NewRequestWithContext(ctx, method, url, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := doReq(http.MethodGet, ts.URL+"/v1/security/signing-key", "", "")
	defer func() { _ = resp.Body.Close() }()
	var keyInfo security.PublicKeyInfo
	if err := json.NewDecoder(resp.Body).Decode(&keyInfo); err != nil {
		t.Fatal(err)
	}
	if keyInfo.Enabled || len(keyInfo.Warnings) == 0 {
		t.Fatalf("expected disabled key warning, got %+v", keyInfo)
	}

	tbPayload := `{"id":"api-tb","version":"1.0.0","files":[{"category":"amd_sev","path":"amd_sev/min_tcb.json","content":"{\"boot_loader\":1}"}]}`
	tbResp := doReq(http.MethodPut, ts.URL+"/v1/agent/trust-bundles/api-tb", "application/json", tbPayload)
	_ = tbResp.Body.Close()
	if tbResp.StatusCode != http.StatusOK {
		t.Fatalf("trust bundle put status=%d", tbResp.StatusCode)
	}

	polResp := doReq(http.MethodPost, ts.URL+"/v1/attest/policies", "application/json", `{"id":"pol-1","pcr_bank":"sha256"}`)
	_ = polResp.Body.Close()
	if polResp.StatusCode != http.StatusCreated {
		t.Fatalf("policy create status=%d", polResp.StatusCode)
	}

	mdResp := doReq(http.MethodGet, ts.URL+"/v1/sanitization/certificates/"+cert.CertID+"?format=markdown", "", "")
	defer func() { _ = mdResp.Body.Close() }()
	var mdBuf bytes.Buffer
	_, _ = mdBuf.ReadFrom(mdResp.Body)
	if !strings.Contains(mdBuf.String(), "Certificate of Sanitization") {
		t.Fatalf("expected markdown certificate, got %s", mdBuf.String())
	}

	for _, uri := range []string{
		"shoal://trust-bundles/api-tb",
		"shoal://sanitization/" + cert.CertID,
		"shoal://attest/receipts/" + rcpt.ReceiptID,
	} {
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "resources/read",
			"params":  map[string]string{"uri": uri},
		})
		mResp := doReq(http.MethodPost, ts.URL+"/mcp", "application/json", string(body))
		var out map[string]any
		_ = json.NewDecoder(mResp.Body).Decode(&out)
		_ = mResp.Body.Close()
		if out["error"] != nil {
			t.Fatalf("MCP read %s failed: %+v", uri, out)
		}
	}

	toolsBody := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	tlResp := doReq(http.MethodPost, ts.URL+"/mcp", "application/json", toolsBody)
	defer func() { _ = tlResp.Body.Close() }()
	var tlBuf bytes.Buffer
	_, _ = tlBuf.ReadFrom(tlResp.Body)
	for _, toolName := range []string{"secure_boot", "attest_verify", "sanitize", "cc_manage"} {
		if !strings.Contains(tlBuf.String(), toolName) {
			t.Fatalf("MCP tools/list missing %s", toolName)
		}
	}
}
