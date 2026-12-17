// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/primitives/bundle"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func TestBundleEndpoints(t *testing.T) {
	sc, _ := script.NewStore(t.TempDir())
	gd, _ := guidance.New(t.TempDir())
	_, _ = gd.Save(guidance.Entry{
		ID:   "test-quirk",
		Kind: guidance.KindQuirk,
		Tags: []string{"vendor:dell"},
		Body: "# Quirk\nTest body.",
	})
	bs, err := bundle.NewStore(t.TempDir(), "0.8.0", sc, gd)
	if err != nil {
		t.Fatal(err)
	}
	h := New(config.Config{}, nil).WithBundles(bs).Handler()

	// 1. Export
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/agent/bundles/export?id=lab-pack&version=1.0.0", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/gzip" {
		t.Fatalf("export status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	archive := rec.Body.Bytes()

	// 2. Import raw gzip
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/agent/bundles/import", bytes.NewReader(archive))
	req.Header.Set("Content-Type", "application/gzip")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("import status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. List
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/agent/bundles", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d", rec.Code)
	}
	var listResp struct {
		Bundles []bundle.Info `json:"bundles"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Bundles) != 1 || listResp.Bundles[0].Ref != "lab-pack@1.0.0" {
		t.Fatalf("unexpected bundle list: %+v", listResp)
	}

	// 4. Delete
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/v1/agent/bundles/lab-pack@1.0.0", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", rec.Code, rec.Body.String())
	}
}
