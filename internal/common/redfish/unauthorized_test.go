// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsUnauthorizedUnwrapsHTTP401(t *testing.T) {
	if IsUnauthorized(nil) {
		t.Fatal("nil")
	}
	if IsUnauthorized(errors.New("HTTP 401")) {
		t.Fatal("plain text is not a Redfish 401")
	}
	if IsUnauthorized(&rfHTTPError{StatusCode: http.StatusForbidden}) {
		t.Fatal("403")
	}
	if !IsUnauthorized(UnauthorizedError()) {
		t.Fatal("401")
	}
	wrapped := fmt.Errorf("redfish: connect: %w", fmt.Errorf("redfish: create session: %w", UnauthorizedError()))
	if !IsUnauthorized(wrapped) {
		t.Fatal("wrapped 401")
	}
}

func TestIsUnauthorizedRealClientShapes(t *testing.T) {
	const pw = "pw-redfish-401-sentinel"
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"@odata.id": "/redfish/v1/",
			"Id": "RootService",
			"Name": "Root Service",
			"RedfishVersion": "1.9.0",
			"Systems": {"@odata.id": "/redfish/v1/Systems"},
			"Links": {"Sessions": {"@odata.id": "/redfish/v1/SessionService/Sessions"}}
		}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	mux.HandleFunc("/redfish/v1/SessionService/Sessions", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer denied.Close()

	ctx := context.Background()
	basic, err := NewBMC(Config{BaseURL: denied.URL, Username: "root", Password: pw, AuthMode: "basic"})
	if err != nil {
		t.Fatal(err)
	}
	err = basic.Open(ctx)
	if !IsUnauthorized(err) {
		t.Fatalf("basic Open: %v", err)
	}
	if strings.Contains(err.Error(), pw) {
		t.Fatal("basic Open error contains the password")
	}

	session, err := NewBMC(Config{BaseURL: srv.URL, Username: "root", Password: pw, AuthMode: "session"})
	if err != nil {
		t.Fatal(err)
	}
	err = session.Open(ctx)
	if !IsUnauthorized(err) {
		t.Fatalf("session Open: %v", err)
	}
	if strings.Contains(err.Error(), pw) {
		t.Fatal("session Open error contains the password")
	}

	opened, err := NewBMC(Config{BaseURL: srv.URL, Username: "root", Password: pw, AuthMode: "basic"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = opened.Close(context.Background()) }()
	if err := opened.Open(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = opened.ListSystems(ctx)
	if !IsUnauthorized(err) {
		t.Fatalf("ListSystems: %v", err)
	}
	if strings.Contains(err.Error(), pw) {
		t.Fatal("ListSystems error contains the password")
	}
	rc, ok := opened.(RawClient)
	if !ok {
		t.Fatal("client is not a RawClient")
	}
	resp, err := rc.RawRequest(ctx, RawHTTPRequest{Method: http.MethodGet, Path: "/redfish/v1/Systems/1"})
	if err != nil {
		t.Fatalf("RawRequest error: %v", err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if IsUnauthorized(err) {
		t.Fatal("RawRequest 401 is a status code, not an error")
	}
}
