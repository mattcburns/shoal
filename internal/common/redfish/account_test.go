// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	accountUser    = "root"
	accountOther   = "ops"
	accountOldPass = `old-pw-sentinel`
	accountNewPass = `new-"pw"-&\<>sentinel`
	accountToken   = "bmc-token-field-sentinel"
	accountHeader  = `W/"acct-1"`
	accountBodyTag = `"ops-etag"`
)

func TestAccountServiceHelper(t *testing.T) {
	logs := captureLogs(t)
	var srvLog bytes.Buffer
	var (
		mu       sync.Mutex
		pass     = accountOldPass
		patches  int
		probes   int
		probeURL string
		patchHit = map[string]string{}
		patchRaw []byte
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/redfish/v1/" && r.URL.Path != "/redfish/v1" {
			http.NotFound(w, r)
			return
		}
		if !basicOK(w, r, accountUser, accountOldPass) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id":      "/redfish/v1/",
			"Id":             "RootService",
			"Name":           "Root",
			"RedfishVersion": "1.11.0",
			"AccountService": map[string]any{"@odata.id": "/redfish/v1/AccountService"},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService", func(w http.ResponseWriter, r *http.Request) {
		if !basicOK(w, r, accountUser, accountOldPass) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/AccountService",
			"Accounts":  map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts"},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts", func(w http.ResponseWriter, r *http.Request) {
		if !basicOK(w, r, accountUser, accountOldPass) {
			return
		}
		if r.URL.RawQuery == "page=2" {
			writeJSON(w, http.StatusOK, map[string]any{
				"@odata.id": "/redfish/v1/AccountService/Accounts",
				"Members": []any{
					map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/1"},
				},
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id":              "/redfish/v1/AccountService/Accounts",
			"Members":                []any{map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/2"}},
			"Members@odata.nextLink": "/redfish/v1/AccountService/Accounts?page=2",
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts/2", func(w http.ResponseWriter, r *http.Request) {
		if !basicOK(w, r, accountUser, accountOldPass) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id":   "/redfish/v1/AccountService/Accounts/2",
			"@odata.etag": accountBodyTag,
			"Id":          "2",
			"UserName":    accountOther,
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts/1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		current := pass
		mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			if !basicOK(w, r, accountUser, current) {
				return
			}
			if r.URL.String() != "" && strings.Contains(r.URL.RequestURI(), accountNewPass) {
				t.Errorf("account GET URL contains the new password")
			}
			mu.Lock()
			probes++
			probeURL = r.URL.RequestURI()
			mu.Unlock()
			w.Header().Set("ETag", accountHeader)
			writeJSON(w, http.StatusOK, map[string]any{
				"@odata.id":   "/redfish/v1/AccountService/Accounts/1",
				"@odata.etag": `"not-the-header"`,
				"Id":          "1",
				"UserName":    accountUser,
			})
		case http.MethodPatch:
			if !basicOK(w, r, accountUser, accountOldPass) {
				return
			}
			raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			mu.Lock()
			patches++
			patchRaw = append([]byte(nil), raw...)
			patchHit["If-Match"] = r.Header.Get("If-Match")
			patchHit["Content-Type"] = r.Header.Get("Content-Type")
			mu.Unlock()
			var body struct {
				Password string `json:"Password"`
			}
			if json.Unmarshal(raw, &body) != nil || body.Password != accountNewPass {
				http.Error(w, "bad password body", http.StatusBadRequest)
				return
			}
			mu.Lock()
			pass = accountNewPass
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	})

	srv := httptest.NewUnstartedServer(mux)
	srv.Config.ErrorLog = log.New(&srvLog, "", 0)
	srv.Start()
	defer srv.Close()

	ctx := context.Background()
	bmc, err := NewBMC(Config{BaseURL: srv.URL, Username: accountUser, Password: accountOldPass, AuthMode: "basic"})
	if err != nil {
		t.Fatal(err)
	}
	if err := bmc.Open(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(ctx) }()
	accounts, ok := bmc.(AccountClient)
	if !ok {
		t.Fatal("client does not implement AccountClient")
	}

	root, err := accounts.FindAccount(ctx, accountUser)
	if err != nil {
		t.Fatal(err)
	}
	if root.URI != "/redfish/v1/AccountService/Accounts/1" || root.ID != "1" || root.Username != accountUser {
		t.Fatalf("account identity %+v", root)
	}
	if root.ETag != accountHeader {
		t.Fatalf("etag %q", root.ETag)
	}
	ops, err := accounts.FindAccount(ctx, accountOther)
	if err != nil {
		t.Fatal(err)
	}
	if ops.ID != "2" || ops.ETag != accountBodyTag {
		t.Fatalf("ops account %+v", ops)
	}
	if _, err := accounts.FindAccount(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing account err %v", err)
	}

	if err := accounts.SetAccountPassword(ctx, root.URI, root.ETag, accountNewPass); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotPatches := patches
	gotMatch := patchHit["If-Match"]
	gotType := patchHit["Content-Type"]
	gotRaw := append([]byte(nil), patchRaw...)
	mu.Unlock()
	if gotPatches != 1 {
		t.Fatalf("patches = %d", gotPatches)
	}
	if gotMatch != accountHeader {
		t.Fatalf("If-Match %q", gotMatch)
	}
	if !strings.Contains(gotType, "application/json") {
		t.Fatalf("content-type %q", gotType)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(gotRaw, &keys); err != nil || len(keys) != 1 || keys["Password"] == nil {
		t.Fatal("patch body must be only Password")
	}

	mu.Lock()
	probes = 0
	mu.Unlock()
	if err := ProbeLogin(ctx, Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: accountNewPass,
	}, root.URI); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotProbes := probes
	gotProbeURL := probeURL
	mu.Unlock()
	if gotProbes != 1 {
		t.Fatalf("probe requests = %d", gotProbes)
	}
	if gotProbeURL != "/redfish/v1/AccountService/Accounts/1" {
		t.Fatalf("probe url %q", gotProbeURL)
	}

	err = ProbeLogin(ctx, Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: accountOldPass,
	}, root.URI)
	if !IsUnauthorized(err) {
		t.Fatal("old password should be unauthorized")
	}
	assertNoSecret(t, "probe error", err.Error(), accountOldPass, accountNewPass)
	assertNoSecret(t, "logs", logs.String()+srvLog.String(), accountOldPass, accountNewPass)
}

func TestAccountPasswordAbsentFromErrors(t *testing.T) {
	logs := captureLogs(t)
	var srvLog bytes.Buffer
	var patches atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if !basicOK(w, r, accountUser, accountOldPass) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id":      "/redfish/v1/",
			"AccountService": map[string]any{"@odata.id": "/redfish/v1/AccountService"},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts/1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		if !basicOK(w, r, accountUser, accountOldPass) {
			return
		}
		patches.Add(1)
		if r.Header.Get("If-Match") != accountHeader {
			http.Error(w, "etag", http.StatusPreconditionFailed)
			return
		}
		payload, err := json.Marshal(map[string]string{
			"Password":     accountNewPass,
			"bmc_password": accountToken,
			"note":         "rejected " + accountNewPass,
		})
		if err != nil {
			http.Error(w, "encode", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(payload)
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.ErrorLog = log.New(&srvLog, "", 0)
	srv.Start()
	defer srv.Close()

	ctx := context.Background()
	bmc := openAccountBMC(t, srv.URL, accountOldPass)
	defer func() { _ = bmc.Close(ctx) }()
	err := bmc.(AccountClient).SetAccountPassword(ctx, "/redfish/v1/AccountService/Accounts/1", accountHeader, accountNewPass)
	if err == nil {
		t.Fatal("expected patch error")
	}
	if IsUnauthorized(err) {
		t.Fatal("400 must not look like 401")
	}
	var httpErr *rfHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatal("want redfish http error")
	}
	if httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d", httpErr.StatusCode)
	}
	if patches.Load() != 1 {
		t.Fatalf("patches = %d", patches.Load())
	}
	combined := err.Error() + "\n" + httpErr.Body + "\n" + httpErr.URL + "\n" + logs.String() + srvLog.String()
	assertNoSecret(t, "patch error", combined, accountOldPass, accountNewPass, accountToken)
	if !strings.Contains(httpErr.Body, "[REDACTED]") {
		t.Fatal("error body was not redacted")
	}
}

func TestProbeLoginRedactsUnauthorizedBody(t *testing.T) {
	logs := captureLogs(t)
	const pass = accountNewPass
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/redfish/v1/AccountService/Accounts/1" {
			http.NotFound(w, r)
			return
		}
		if _, _, ok := r.BasicAuth(); !ok {
			http.Error(w, "no auth", http.StatusUnauthorized)
			return
		}
		if r.URL.User != nil || strings.Contains(r.URL.String(), pass) {
			t.Errorf("probe URL contains the password")
		}
		payload, _ := json.Marshal(map[string]string{
			"Password": pass,
			"note":     "denied " + pass,
		})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	err := ProbeLogin(context.Background(), Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: pass,
	}, "/redfish/v1/AccountService/Accounts/1")
	if !IsUnauthorized(err) {
		t.Fatal("want unauthorized")
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d", hits.Load())
	}
	var httpErr *rfHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatal("want redfish http error")
	}
	assertNoSecret(t, "probe", err.Error()+"\n"+httpErr.Body+"\n"+logs.String(), pass)
}

func TestFindAccountDefaultServicePath(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if !basicOK(w, r, accountUser, accountOldPass) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"@odata.id": "/redfish/v1/", "Name": "Root"})
	})
	mux.HandleFunc("/redfish/v1/AccountService", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/AccountService",
			"Accounts":  map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts"},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"Members": []any{map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/7"}},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts/7", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", accountHeader)
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/AccountService/Accounts/7",
			"Id":        "7",
			"UserName":  accountUser,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx := context.Background()
	bmc := openAccountBMC(t, srv.URL, accountOldPass)
	defer func() { _ = bmc.Close(ctx) }()
	acct, err := bmc.(AccountClient).FindAccount(ctx, accountUser)
	if err != nil {
		t.Fatal(err)
	}
	if acct.URI != "/redfish/v1/AccountService/Accounts/7" || acct.ID != "7" || acct.ETag != accountHeader {
		t.Fatalf("account %+v", acct)
	}
}

func TestProbeLoginCancelled(t *testing.T) {
	const pass = "pw-cancel-sentinel"
	entered := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	err := ProbeLogin(ctx, Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: pass,
	}, "/redfish/v1/AccountService/Accounts/1")
	if !errors.Is(err, context.Canceled) {
		t.Fatal("want context canceled")
	}
	assertNoSecret(t, "cancel", err.Error(), pass)
}

func TestProbeLoginRejectsSecretEndpoint(t *testing.T) {
	const pass = accountNewPass
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "should not be called", http.StatusOK)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("root", pass)
	err = ProbeLogin(context.Background(), Config{
		BaseURL:  u.String(),
		Username: accountUser,
		Password: pass,
	}, "/redfish/v1/AccountService/Accounts/1")
	if err == nil {
		t.Fatal("expected invalid endpoint")
	}
	if hits.Load() != 0 {
		t.Fatalf("secret endpoint was dialed %d times", hits.Load())
	}
	assertNoSecret(t, "endpoint", err.Error(), pass)

	for _, badURI := range []string{"../1", "/redfish/v1/AccountService/../1", "http://evil/redfish/v1/AccountService/Accounts/1", "/redfish/v1/Accounts/" + pass + "?q=1"} {
		err = ProbeLogin(context.Background(), Config{
			BaseURL:  srv.URL,
			Username: accountUser,
			Password: pass,
		}, badURI)
		if err == nil {
			t.Fatalf("expected invalid account uri for %q", badURI)
		}
		if hits.Load() != 0 {
			t.Fatal("invalid account uri was dialed")
		}
		assertNoSecret(t, "account uri", err.Error(), pass)
	}
}

func TestProbeLoginTLSAndSessionModes(t *testing.T) {
	logs := captureLogs(t)
	var srvLog bytes.Buffer
	const sessionTok = "sess-tok-sentinel"
	var deletedSessions atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/",
			"Links": map[string]any{
				"Sessions": map[string]any{"@odata.id": "/redfish/v1/SessionService/Sessions"},
			},
		})
	})
	mux.HandleFunc("/redfish/v1/SessionService/Sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			UserName string `json:"UserName"`
			Password string `json:"Password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.UserName != accountUser || body.Password != accountNewPass {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"denied ` + body.Password + `"}`))
			return
		}
		w.Header().Set("X-Auth-Token", sessionTok)
		w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/42")
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/redfish/v1/SessionService/Sessions/42", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.Header.Get("X-Auth-Token") == sessionTok {
			deletedSessions.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "bad session delete", http.StatusBadRequest)
	})
	// Non-standard Manager account URI to verify AccountURI is used directly.
	const managerAcctURI = "/redfish/v1/Managers/iDRAC.Embedded.1/Accounts/2"
	mux.HandleFunc(managerAcctURI, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") == sessionTok {
			writeJSON(w, http.StatusOK, map[string]any{"@odata.id": managerAcctURI, "Id": "2", "UserName": accountUser})
			return
		}
		if !basicOK(w, r, accountUser, accountNewPass) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"@odata.id": managerAcctURI, "Id": "2", "UserName": accountUser})
	})

	srv := httptest.NewUnstartedServer(mux)
	srv.Config.ErrorLog = log.New(&srvLog, "", 0)
	srv.StartTLS()
	defer srv.Close()

	ctx := context.Background()

	// 1. Default TLSMode ("off") rejects self-signed HTTPS BMC without leaking password.
	err := ProbeLogin(ctx, Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: accountNewPass,
		TLSMode:  "off",
	}, managerAcctURI)
	if err == nil || IsUnauthorized(err) {
		t.Fatalf("expected TLS verification failure with TLSMode=off, got %v", err)
	}
	assertNoSecret(t, "tls off error", err.Error(), accountNewPass)

	// 2. TLSMode="insecure" succeeds on self-signed HTTPS BMC.
	if err := ProbeLogin(ctx, Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: accountNewPass,
		TLSMode:  "insecure",
	}, managerAcctURI); err != nil {
		t.Fatalf("insecure TLS probe failed: %v", err)
	}

	// 3. TLSMode="custom_ca" succeeds with the server's CA PEM.
	caPath := filepath.Join(t.TempDir(), "bmc-ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ProbeLogin(ctx, Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: accountNewPass,
		TLSMode:  "custom_ca",
		CAFile:   caPath,
	}, managerAcctURI); err != nil {
		t.Fatalf("custom_ca probe failed: %v", err)
	}

	// 4. AuthMode="session" logs in, GETs the account, and DELETEs the session immediately.
	if err := ProbeLogin(ctx, Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: accountNewPass,
		AuthMode: "session",
		TLSMode:  "custom_ca",
		CAFile:   caPath,
	}, managerAcctURI); err != nil {
		t.Fatalf("session probe failed: %v", err)
	}
	if deletedSessions.Load() != 1 {
		t.Fatalf("deleted sessions = %d, want 1", deletedSessions.Load())
	}

	// 5. Wrong password in session mode returns IsUnauthorized with password scrubbed.
	err = ProbeLogin(ctx, Config{
		BaseURL:  srv.URL,
		Username: accountUser,
		Password: accountOldPass,
		AuthMode: "session",
		TLSMode:  "custom_ca",
		CAFile:   caPath,
	}, managerAcctURI)
	if !IsUnauthorized(err) {
		t.Fatalf("expected unauthorized on bad session password, got %v", err)
	}
	assertNoSecret(t, "session 401", err.Error()+"\n"+logs.String(), accountOldPass, accountNewPass, sessionTok)
}

func TestSetAccountPasswordRequiresOpenClient(t *testing.T) {
	bmc, err := NewBMC(Config{BaseURL: "http://127.0.0.1:1", Username: "root", Password: accountOldPass})
	if err != nil {
		t.Fatal(err)
	}
	err = bmc.(AccountClient).SetAccountPassword(context.Background(), "/redfish/v1/AccountService/Accounts/1", accountHeader, accountNewPass)
	if err == nil || !strings.Contains(err.Error(), "not open") {
		t.Fatalf("err %v", err)
	}
	assertNoSecret(t, "not open", err.Error(), accountOldPass, accountNewPass)
}

func openAccountBMC(t *testing.T, baseURL, password string) BMC {
	t.Helper()
	bmc, err := NewBMC(Config{BaseURL: baseURL, Username: accountUser, Password: password, AuthMode: "basic"})
	if err != nil {
		t.Fatal(err)
	}
	if err := bmc.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	return bmc
}

func basicOK(w http.ResponseWriter, r *http.Request, user, pass string) bool {
	gotUser, gotPass, ok := r.BasicAuth()
	if !ok || gotUser != user || gotPass != pass {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func assertNoSecret(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(text, secret) {
			t.Fatalf("%s contains secret material", label)
		}
		quoted, err := json.Marshal(secret)
		if err != nil || len(quoted) < 2 {
			continue
		}
		escaped := string(quoted[1 : len(quoted)-1])
		if escaped != secret && strings.Contains(text, escaped) {
			t.Fatalf("%s contains escaped secret material", label)
		}
	}
}
