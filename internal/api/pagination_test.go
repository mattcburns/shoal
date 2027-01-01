// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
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
	assertPaged("/v1/jobs", "jobs")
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

func TestRBACPaginationDoesNotDropLastPageItems(t *testing.T) {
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
	authStore, err := auth.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	createdKey, err := authStore.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:   "scoped-reader",
		Roles:  []string{auth.RoleReadonly},
		Scopes: []auth.Scope{{DeviceSelector: map[string]string{"team": "a"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		team := "b"
		if i == 0 || i == 4 || i == 5 {
			team = "a"
		}
		id := fmt.Sprintf("rbac-dev-%d", i)
		if _, err := devStore.UpsertDevice(t.Context(), models.DeviceIdentity{
			ID:     id,
			Name:   id,
			Serial: "SN-" + id,
			Labels: map[string]string{"team": team},
		}); err != nil {
			t.Fatal(err)
		}
		if err := jobStore.SaveJob(primitives.AgentJob{
			ID:        fmt.Sprintf("rbac-job-%d", i),
			DeviceID:  id,
			State:     primitives.JobStateCompleted,
			CreatedAt: time.Date(2026, 2, 1, 0, 0, 6-i, 0, time.UTC),
		}); err != nil {
			t.Fatal(err)
		}
	}
	k, err := primitives.NewKernel(primitives.KernelOptions{JobStore: jobStore, Directory: devStore})
	if err != nil {
		t.Fatal(err)
	}
	authenticator := auth.NewAuthenticator(auth.Config{AuthRequired: true, Store: authStore})
	h := api.New(config.Config{AuthRequired: true}, nil).WithAuth(authStore, authenticator).WithDirectory(devStore).WithPrimitives(k).Handler()

	collectHTTP := func(path, key string) []string {
		t.Helper()
		var ids []string
		cursor := ""
		for range 10 {
			u := path + "?limit=2"
			if cursor != "" {
				u += "&cursor=" + cursor
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, u, http.NoBody)
			req.Header.Set("Authorization", "Bearer "+createdKey.Token)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status=%d body=%s", u, rec.Code, rec.Body.String())
			}
			var body struct {
				NextCursor string           `json:"next_cursor"`
				Devices    []map[string]any `json:"devices"`
				Jobs       []map[string]any `json:"jobs"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if key == "devices" {
				for _, d := range body.Devices {
					ids = append(ids, d["id"].(string))
				}
			} else {
				for _, j := range body.Jobs {
					ids = append(ids, j["job_id"].(string))
				}
			}
			if body.NextCursor == "" {
				break
			}
			cursor = body.NextCursor
		}
		return ids
	}

	gotDevs := collectHTTP("/v1/devices", "devices")
	if len(gotDevs) != 3 {
		t.Fatalf("HTTP RBAC devices dropped item: got %v, want 3", gotDevs)
	}
	gotJobs := collectHTTP("/v1/jobs", "jobs")
	if len(gotJobs) != 3 {
		t.Fatalf("HTTP RBAC jobs dropped item: got %v, want 3", gotJobs)
	}

	collectMCP := func(tool, field, idField string) []string {
		t.Helper()
		var ids []string
		cursor := ""
		for range 10 {
			args := map[string]any{"action": "list", "limit": 2}
			if cursor != "" {
				args["cursor"] = cursor
			}
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"method":  "tools/call",
				"params":  map[string]any{"name": tool, "arguments": args},
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", bytes.NewReader(payload))
			req.Header.Set("Authorization", "Bearer "+createdKey.Token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("mcp %s status=%d body=%s", tool, rec.Code, rec.Body.String())
			}
			var rpc struct {
				Result struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &rpc); err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(rpc.Result.Content[0].Text), &body); err != nil {
				t.Fatal(err)
			}
			items, _ := body[field].([]any)
			for _, it := range items {
				m := it.(map[string]any)
				ids = append(ids, m[idField].(string))
			}
			next, _ := body["next_cursor"].(string)
			if next == "" {
				break
			}
			cursor = next
		}
		return ids
	}

	gotMCPDevs := collectMCP("device_manage", "devices", "id")
	if len(gotMCPDevs) != 3 {
		t.Fatalf("MCP RBAC devices dropped item: got %v, want 3", gotMCPDevs)
	}
	gotMCPJobs := collectMCP("job_manage", "jobs", "job_id")
	if len(gotMCPJobs) != 3 {
		t.Fatalf("MCP RBAC jobs dropped item: got %v, want 3", gotMCPJobs)
	}
}
