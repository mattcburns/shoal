// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPushFirmwareMultipartAndRaw(t *testing.T) {
	var gotMultipartCT string
	var gotUpdateParams string
	var gotFileName string
	var gotFileBytes []byte
	var gotRawCT string
	var gotRawBytes []byte

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":     "/redfish/v1/",
				"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
			})
		case "/redfish/v1/UpdateService":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":            "/redfish/v1/UpdateService",
				"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
				"HttpPushUri":          "/redfish/v1/UpdateService/FirmwareInventory",
			})
		case "/redfish/v1/UpdateService/upload":
			gotMultipartCT = r.Header.Get("Content-Type")
			_, params, err := mime.ParseMediaType(gotMultipartCT)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				p, perr := mr.NextPart()
				if perr == io.EOF {
					break
				}
				if perr != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				data, _ := io.ReadAll(p)
				switch p.FormName() {
				case "UpdateParameters":
					gotUpdateParams = string(data)
				case "UpdateFile":
					gotFileName = p.FileName()
					gotFileBytes = data
				}
			}
			w.Header().Set("Location", "/redfish/v1/TaskService/Tasks/42")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":   "/redfish/v1/TaskService/Tasks/42",
				"@odata.type": "#Task.v1_4_3.Task",
				"TaskState":   "Running",
			})
		case "/redfish/v1/UpdateService/FirmwareInventory":
			gotRawCT = r.Header.Get("Content-Type")
			gotRawBytes, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":   "/redfish/v1/TaskService/Tasks/43",
				"@odata.type": "#Task.v1_4_3.Task",
				"TaskState":   "Running",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	bmc, err := NewBMC(Config{BaseURL: ts.URL, AuthMode: "basic"})
	if err != nil {
		t.Fatal(err)
	}
	if err := bmc.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(t.Context()) }()

	pc := bmc.(PushFirmwareClient)
	mpResp, err := pc.PushFirmware(t.Context(), PushFirmwareRequest{
		Filename:  "ilo6.fwpkg",
		Data:      bytes.NewReader([]byte("FWPKG-BYTES")),
		Targets:   []string{"/redfish/v1/Managers/1"},
		ApplyTime: "Immediate",
	})
	if err != nil {
		t.Fatalf("multipart push failed: %v", err)
	}
	if mpResp.StatusCode != http.StatusAccepted || mpResp.TaskURI != "/redfish/v1/TaskService/Tasks/42" {
		t.Fatalf("unexpected multipart resp: %+v", mpResp)
	}
	if !strings.HasPrefix(gotMultipartCT, "multipart/form-data;") || gotFileName != "ilo6.fwpkg" || string(gotFileBytes) != "FWPKG-BYTES" {
		t.Fatalf("multipart mismatch ct=%q file=%q data=%q", gotMultipartCT, gotFileName, string(gotFileBytes))
	}
	if !strings.Contains(gotUpdateParams, "/redfish/v1/Managers/1") || !strings.Contains(gotUpdateParams, "Immediate") {
		t.Fatalf("unexpected UpdateParameters: %s", gotUpdateParams)
	}

	rawResp, err := pc.PushFirmware(t.Context(), PushFirmwareRequest{
		ForceRaw:      true,
		Filename:      "bios.bin",
		Data:          bytes.NewReader([]byte("RAW-BIOS")),
		ContentLength: int64(len("RAW-BIOS")),
	})
	if err != nil {
		t.Fatalf("raw push failed: %v", err)
	}
	if rawResp.StatusCode != http.StatusAccepted || rawResp.TaskURI != "/redfish/v1/TaskService/Tasks/43" {
		t.Fatalf("unexpected raw resp: %+v", rawResp)
	}
	if gotRawCT != "application/octet-stream" || string(gotRawBytes) != "RAW-BIOS" {
		t.Fatalf("raw mismatch ct=%q data=%q", gotRawCT, string(gotRawBytes))
	}
}

func TestCollectInventory(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id": "/redfish/v1/",
				"Systems":   map[string]any{"@odata.id": "/redfish/v1/Systems"},
				"Managers":  map[string]any{"@odata.id": "/redfish/v1/Managers"},
			})
		case "/redfish/v1/Systems":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1"}}})
		case "/redfish/v1/Systems/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":          "/redfish/v1/Systems/1",
				"Id":                 "1",
				"PowerState":         "On",
				"Bios":               map[string]any{"@odata.id": "/redfish/v1/Systems/1/Bios"},
				"Storage":            map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage"},
				"EthernetInterfaces": map[string]any{"@odata.id": "/redfish/v1/Systems/1/EthernetInterfaces"},
			})
		case "/redfish/v1/Systems/1/Bios":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":         "Bios",
				"Attributes": map[string]any{"SriovGlobalEnable": "Enabled"},
			})
		case "/redfish/v1/Systems/1/Storage":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/1"}}})
		case "/redfish/v1/Systems/1/Storage/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":      "1",
				"Name":    "NVMe",
				"Drives":  []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/1/Drives/0"}},
				"Volumes": map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/1/Volumes"},
			})
		case "/redfish/v1/Systems/1/Storage/1/Drives/0":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "0", "Model": "P5520", "SerialNumber": "SN0", "CapacityBytes": 1000})
		case "/redfish/v1/Systems/1/Storage/1/Volumes":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/1/Volumes/0"}}})
		case "/redfish/v1/Systems/1/Storage/1/Volumes/0":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "0", "RAIDType": "RAID1", "CapacityBytes": 1000})
		case "/redfish/v1/Systems/1/EthernetInterfaces":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1/EthernetInterfaces/1"}}})
		case "/redfish/v1/Systems/1/EthernetInterfaces/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "1", "MACAddress": "AA:BB:CC:DD:EE:FF", "SpeedMbps": 25000})
		case "/redfish/v1/Managers":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Managers/1"}}})
		case "/redfish/v1/Managers/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":              "1",
				"FirmwareVersion": "7.10.00",
				"NetworkProtocol": map[string]any{"@odata.id": "/redfish/v1/Managers/1/NetworkProtocol"},
			})
		case "/redfish/v1/Managers/1/NetworkProtocol":
			_ = json.NewEncoder(w).Encode(map[string]any{"HostName": "bmc-01", "Password": "secret"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	bmc, err := NewBMC(Config{BaseURL: ts.URL, AuthMode: "basic"})
	if err != nil {
		t.Fatal(err)
	}
	if err := bmc.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(t.Context()) }()

	inv, err := bmc.(InventoryClient).CollectInventory(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"bios", "storage", "network", "bmc"} {
		if len(inv[kind]) == 0 {
			t.Fatalf("missing inventory kind %q: %+v", kind, inv)
		}
	}
	if raw, _ := json.Marshal(inv["bmc"]); strings.Contains(string(raw), "secret") {
		t.Fatalf("bmc inventory leaked password: %s", raw)
	}
}
