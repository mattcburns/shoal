// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
)

func TestSQLCursorPaginationSurfaces(t *testing.T) {
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "shoal.db"), Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	devStore, err := directory.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	jobStore, err := primitives.NewSQLiteJobStore(db)
	if err != nil {
		t.Fatal(err)
	}
	auditStore, err := audit.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()
	attStore, err := attest.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	sanStore, err := sanitize.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}

	for i := range 3 {
		id := fmt.Sprintf("dev-%d", i)
		if _, err := devStore.UpsertDevice(t.Context(), models.DeviceIdentity{ID: id, Name: id, Serial: "SN-" + id}); err != nil {
			t.Fatal(err)
		}
		created := time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC)
		jobDev := id
		if i > 0 {
			jobDev = "dev-0"
		}
		if err := jobStore.SaveJob(primitives.AgentJob{ID: fmt.Sprintf("job-%d", i), DeviceID: jobDev, State: primitives.JobStateCompleted, CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
		if _, err := auditStore.Append(t.Context(), audit.Record{AuditID: fmt.Sprintf("aud-%d", i), TS: created, Action: "GET /v1/devices", Decision: audit.DecisionAllow}); err != nil {
			t.Fatal(err)
		}
		if _, err := attStore.SaveReceipt(t.Context(), attest.Receipt{ReceiptID: fmt.Sprintf("att-%d", i), DeviceID: id, IssuedAt: created}); err != nil {
			t.Fatal(err)
		}
		if _, err := sanStore.Save(t.Context(), sanitize.Certificate{CertID: fmt.Sprintf("san-%d", i), Device: sanitize.DeviceMetadata{DeviceID: id}, CompletedAt: created}); err != nil {
			t.Fatal(err)
		}
	}

	k, err := primitives.NewKernel(primitives.KernelOptions{JobStore: jobStore, Directory: devStore, AttestStore: attStore, SanitizeStore: sanStore, AuditStore: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	h := api.New(config.Config{}, nil).WithDirectory(devStore).WithPrimitives(k).WithAudit(auditStore).Handler()

	assertPaged := func(path, key string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path+"?limit=2", http.NoBody))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		items, _ := body[key].([]any)
		if len(items) != 2 {
			t.Fatalf("%s first page len=%d body=%s", path, len(items), rec.Body.String())
		}
		next, _ := body["next_cursor"].(string)
		if next == "" {
			t.Fatalf("%s missing next_cursor: %s", path, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path+"?limit=2&cursor="+next, http.NoBody))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s page2 status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		items, _ = body[key].([]any)
		if len(items) != 1 {
			t.Fatalf("%s second page len=%d body=%s", path, len(items), rec.Body.String())
		}
	}

	assertPaged("/v1/devices", "devices")
	assertPaged("/v1/agent/jobs", "jobs")
	assertPaged("/v1/devices/dev-0/jobs", "jobs")
	assertPaged("/v1/audit", "events")
	assertPaged("/v1/attest/receipts", "receipts")
	assertPaged("/v1/sanitization/certificates", "certificates")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/devices?cursor=not-a-cursor", http.NoBody))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid cursor status=%d body=%s", rec.Code, rec.Body.String())
	}
}
