// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPushFirmwareStreamsMultipart(t *testing.T) {
	payload := bytes.Repeat([]byte("F"), 64)
	var got []byte
	var targets string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/redfish/v1/" || r.URL.Path == "/redfish/v1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"RedfishVersion":"1.0","UpdateService":{"@odata.id":"/redfish/v1/UpdateService"}}`)
		case r.URL.Path == "/redfish/v1/UpdateService":
			_, _ = io.WriteString(w, `{"MultipartHttpPushUri":"/redfish/v1/UpdateService/update-multipart"}`)
		default:
			_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				http.Error(w, "content-type", http.StatusBadRequest)
				return
			}
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					http.Error(w, "part", http.StatusBadRequest)
					return
				}
				b, _ := io.ReadAll(part)
				if part.FormName() == "UpdateFile" {
					got = b
				}
				if part.FormName() == "UpdateParameters" {
					targets = string(b)
				}
			}
			w.Header().Set("Location", "/redfish/v1/TaskService/Tasks/9")
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer srv.Close()

	bmc, err := NewBMC(Config{BaseURL: srv.URL, AuthMode: "basic", TLSMode: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if err := bmc.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()
	task, err := bmc.(FirmwarePushClient).PushFirmware(context.Background(), bytes.NewReader(payload), int64(len(payload)), "fw.bin", []string{"/redfish/v1/UpdateService/FirmwareInventory/BMC", "http://nope"})
	if err != nil {
		t.Fatal(err)
	}
	if task != "/redfish/v1/TaskService/Tasks/9" {
		t.Fatalf("task %s", task)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("streamed %d bytes", len(got))
	}
	if !strings.Contains(targets, "/redfish/v1/UpdateService/FirmwareInventory/BMC") || strings.Contains(targets, "http://nope") {
		t.Fatalf("targets %s", targets)
	}
}

func TestSetAccountPasswordDoesNotEchoPassword(t *testing.T) {
	const password = "pw-account-7f3a"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redfish/v1/" || r.URL.Path == "/redfish/v1" {
			_, _ = io.WriteString(w, `{"RedfishVersion":"1.0"}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte(password)) {
			http.Error(w, "missing", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"Password":"`+password+`"}`)
	}))
	defer srv.Close()

	bmc, err := NewBMC(Config{BaseURL: srv.URL, AuthMode: "basic", TLSMode: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if err := bmc.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()
	err = bmc.(AccountPasswordClient).SetAccountPassword(context.Background(), "1", "root", password)
	if err == nil {
		t.Fatal("expected HTTP failure")
	}
	if strings.Contains(err.Error(), password) {
		t.Fatal("error contains the password")
	}
}
