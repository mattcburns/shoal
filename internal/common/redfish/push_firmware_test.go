// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func openTestPushClient(t *testing.T, srv *httptest.Server, pass string) *client {
	t.Helper()
	b, err := NewBMC(Config{
		BaseURL:  srv.URL,
		Username: "admin",
		Password: pass,
		AuthMode: "basic",
		TLSMode:  "off",
	})
	if err != nil {
		t.Fatalf("NewBMC: %v", err)
	}
	if err := b.Open(context.Background()); err != nil {
		t.Fatalf("Open: %v", err)
	}
	return b.(*client)
}

func TestPushFirmwareMultipartAndTargets(t *testing.T) {
	var gotParams struct {
		Targets []string `json:"Targets"`
	}
	var gotFile []byte

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":     "/redfish/v1/",
			"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":            "/redfish/v1/UpdateService",
			"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
			"HttpPushUri":          "/redfish/v1/UpdateService/legacy-push",
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService/upload", func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "bad multipart: "+err.Error(), http.StatusBadRequest)
			return
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			data, _ := io.ReadAll(part)
			switch part.FormName() {
			case "UpdateParameters":
				_ = json.Unmarshal(data, &gotParams)
			case "UpdateFile":
				gotFile = data
			}
		}
		w.Header().Set("Location", "/redfish/v1/TaskService/Tasks/42")
		w.WriteHeader(http.StatusAccepted)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := openTestPushClient(t, srv, "secret-pass")
	defer func() { _ = c.Close(context.Background()) }()
	payload := []byte("firmware-image-bytes-12345")
	targets := []string{"/redfish/v1/Managers/1"}

	taskURI, err := c.PushFirmware(context.Background(), bytes.NewReader(payload), int64(len(payload)), targets)
	if err != nil {
		t.Fatalf("PushFirmware: %v", err)
	}
	if taskURI != "/redfish/v1/TaskService/Tasks/42" {
		t.Fatalf("taskURI = %q, want /redfish/v1/TaskService/Tasks/42", taskURI)
	}
	if string(gotFile) != string(payload) {
		t.Fatalf("UpdateFile = %q, want %q", string(gotFile), string(payload))
	}
	if len(gotParams.Targets) != 1 || gotParams.Targets[0] != targets[0] {
		t.Fatalf("Targets = %+v, want %+v", gotParams.Targets, targets)
	}
}

func TestPushFirmwareOctetStreamFallbackAndBodyTaskURI(t *testing.T) {
	var gotCT string
	var gotCL int64
	var gotBody []byte

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":     "/redfish/v1/",
			"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":   "/redfish/v1/UpdateService",
			"HttpPushUri": "/redfish/v1/UpdateService/firmware-inventory",
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService/firmware-inventory", func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		gotCL = r.ContentLength
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.type": "#Task.v1_4_3.Task",
			"@odata.id":   "/redfish/v1/TaskService/Tasks/99",
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := openTestPushClient(t, srv, "secret-pass")
	defer func() { _ = c.Close(context.Background()) }()
	payload := []byte("raw-octet-firmware")
	taskURI, err := c.PushFirmware(context.Background(), bytes.NewReader(payload), int64(len(payload)), nil)
	if err != nil {
		t.Fatalf("PushFirmware: %v", err)
	}
	if taskURI != "/redfish/v1/TaskService/Tasks/99" {
		t.Fatalf("taskURI = %q, want /redfish/v1/TaskService/Tasks/99", taskURI)
	}
	if gotCT != "application/octet-stream" {
		t.Fatalf("Content-Type = %q, want application/octet-stream", gotCT)
	}
	if gotCL != int64(len(payload)) {
		t.Fatalf("Content-Length = %d, want %d", gotCL, len(payload))
	}
	if string(gotBody) != string(payload) {
		t.Fatalf("body = %q, want %q", string(gotBody), string(payload))
	}
}

func TestPushFirmwareNeitherURIPresent(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":     "/redfish/v1/",
			"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id": "/redfish/v1/UpdateService",
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := openTestPushClient(t, srv, "secret-pass")
	defer func() { _ = c.Close(context.Background()) }()
	_, err := c.PushFirmware(context.Background(), bytes.NewReader([]byte("x")), 1, nil)
	if err == nil || !strings.Contains(err.Error(), "neither MultipartHttpPushUri nor HttpPushUri") {
		t.Fatalf("expected missing URI error, got: %v", err)
	}
}

func TestPushFirmwareLicenseGateHintsAndCredentialScrub(t *testing.T) {
	const secret = "SuperSecretBMCPass!99"
	for _, code := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotImplemented} {
		mux := http.NewServeMux()
		mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":     "/redfish/v1/",
				"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
			})
		})
		mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":            "/redfish/v1/UpdateService",
				"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
			})
		})
		mux.HandleFunc("/redfish/v1/UpdateService/upload", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(code)
			_, _ = w.Write([]byte("license required; echoed=" + secret))
		})

		srv := httptest.NewServer(mux)
		c := openTestPushClient(t, srv, secret)
		_, err := c.PushFirmware(context.Background(), bytes.NewReader([]byte("fw")), 2, nil)
		_ = c.Close(context.Background())
		srv.Close()
		if err == nil {
			t.Fatalf("HTTP %d: expected error", code)
		}
		if !strings.Contains(err.Error(), "guest.boot-live") {
			t.Fatalf("HTTP %d: expected guest.boot-live fallback hint, got: %v", code, err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("HTTP %d: password leaked in error: %v", code, err)
		}
	}
}

// syncStreamReader yields chunk 1, then blocks until gate is closed by the
// HTTP server handler after it has already read chunk 1. If PushFirmware tried
// to buffer the entire reader before sending the HTTP request, this would deadlock.
type syncStreamReader struct {
	step int
	gate <-chan struct{}
}

func (s *syncStreamReader) Read(p []byte) (int, error) {
	switch s.step {
	case 0:
		s.step++
		return copy(p, []byte("CHUNK-ONE-")), nil
	case 1:
		<-s.gate
		s.step++
		return copy(p, []byte("CHUNK-TWO")), nil
	default:
		return 0, io.EOF
	}
}

func TestPushFirmwareStreamsWithoutFullBuffering(t *testing.T) {
	gate := make(chan struct{})
	var received string

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":     "/redfish/v1/",
			"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":            "/redfish/v1/UpdateService",
			"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService/upload", func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if part.FormName() == "UpdateFile" {
				buf := make([]byte, 10)
				n, _ := io.ReadFull(part, buf)
				if string(buf[:n]) == "CHUNK-ONE-" {
					close(gate)
				}
				rest, _ := io.ReadAll(part)
				received = string(buf[:n]) + string(rest)
			} else {
				_, _ = io.Copy(io.Discard, part)
			}
		}
		w.Header().Set("Location", "/redfish/v1/TaskService/Tasks/stream-1")
		w.WriteHeader(http.StatusAccepted)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := openTestPushClient(t, srv, "secret-pass")
	defer func() { _ = c.Close(context.Background()) }()
	taskURI, err := c.PushFirmware(context.Background(), &syncStreamReader{gate: gate}, -1, nil)
	if err != nil {
		t.Fatalf("PushFirmware streaming: %v", err)
	}
	if taskURI != "/redfish/v1/TaskService/Tasks/stream-1" {
		t.Fatalf("taskURI = %q", taskURI)
	}
	if received != "CHUNK-ONE-CHUNK-TWO" {
		t.Fatalf("received = %q, want CHUNK-ONE-CHUNK-TWO", received)
	}
}
