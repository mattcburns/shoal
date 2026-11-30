// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/state"
)

func TestAdminBackupRoundTripAndAck(t *testing.T) {
	dir := t.TempDir()
	db, err := state.Open(filepath.Join(dir, "state.db"), state.Options{SiteID: "lab", TenantID: "default"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	st := directory.NewBolt(db)
	id, err := st.UpsertDevice(context.Background(), models.DeviceIdentity{Serial: "SN-BACKUP", Name: "node-a"})
	if err != nil {
		t.Fatal(err)
	}

	srv := api.New(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.WithState(db)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/v1/admin/backup")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("backup status %d body %s", resp.StatusCode, body)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("empty backup")
	}
	snapPath := filepath.Join(dir, "snap.db")
	if err := os.WriteFile(snapPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := state.Open(snapPath, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snap.Close() })
	got, err := directory.NewBolt(snap).GetDevice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Serial != "SN-BACKUP" || got.SiteID != "lab" {
		t.Fatalf("restored device %+v", got)
	}

	ack, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/internal/events/ack", strings.NewReader(`{"name":"hub","acked_seq":4}`))
	if err != nil {
		t.Fatal(err)
	}
	ack.Header.Set("Content-Type", "application/json")
	aresp, err := http.DefaultClient.Do(ack)
	if err != nil {
		t.Fatal(err)
	}
	defer aresp.Body.Close()
	if aresp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(aresp.Body)
		t.Fatalf("ack status %d body %s", aresp.StatusCode, body)
	}
	seq, ok := db.MinCursor()
	if !ok || seq != 4 {
		t.Fatalf("min cursor %d ok %v", seq, ok)
	}

	back, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/internal/events/ack", strings.NewReader(`{"name":"hub","acked_seq":1}`))
	if err != nil {
		t.Fatal(err)
	}
	bresp, err := http.DefaultClient.Do(back)
	if err != nil {
		t.Fatal(err)
	}
	defer bresp.Body.Close()
	_, _ = io.Copy(io.Discard, bresp.Body)
	seq, _ = db.MinCursor()
	if seq != 4 {
		t.Fatalf("cursor moved backward to %d", seq)
	}
}

func TestAdminBackupWithoutState(t *testing.T) {
	srv := api.New(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/admin/backup", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.Bytes())
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/internal/events/ack", bytes.NewReader([]byte(`{"name":"hub","acked_seq":1}`))))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ack status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/internal/events/tail?after_seq=0", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("tail status %d", rec.Code)
	}
}
