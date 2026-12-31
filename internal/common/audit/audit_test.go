// SPDX-License-Identifier: AGPL-3.0-or-later

package audit_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestSQLiteStoreRecoveryQueryAndPrune(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shoal.db")
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := audit.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	oldTS := time.Now().UTC().Add(-48 * time.Hour)
	for range 5 {
		if _, err := st.Append(t.Context(), audit.Record{
			TS:            oldTS,
			PrincipalID:   "key:ak_old",
			PrincipalType: "api_key",
			Surface:       "http",
			Action:        "device.power",
			Resource:      "/v1/devices/srv-1/power",
			DeviceID:      "srv-1",
			Decision:      audit.DecisionAllow,
			Reason:        "password=supersecret",
		}); err != nil {
			t.Fatal(err)
		}
	}
	nowTS := time.Now().UTC()
	if _, err := st.Append(t.Context(), audit.Record{
		TS:            nowTS,
		PrincipalID:   "key:ak_new",
		PrincipalType: "api_key",
		Surface:       "mcp",
		Action:        "mcp:job_start",
		Resource:      "/mcp",
		DeviceID:      "srv-2",
		Decision:      audit.DecisionDeny,
		Reason:        "outside scope",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	st2, err := audit.NewSQLiteStore(db2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()

	denied, err := st2.Query(t.Context(), audit.QueryFilter{Decision: audit.DecisionDeny})
	if err != nil || len(denied) != 1 || denied[0].PrincipalID != "key:ak_new" {
		t.Fatalf("expected 1 deny record, got err=%v recs=%+v", err, denied)
	}
	all, err := st2.Query(t.Context(), audit.QueryFilter{Principal: "key:ak_old", Limit: 10})
	if err != nil || len(all) != 5 {
		t.Fatalf("expected 5 old records, got err=%v len=%d", err, len(all))
	}
	if strings.Contains(all[0].Reason, "supersecret") {
		t.Fatalf("expected secret redacted in audit reason, got %q", all[0].Reason)
	}

	if _, err := st2.Append(t.Context(), audit.Record{
		TS:            nowTS,
		PrincipalID:   "key:ak_url",
		PrincipalType: "api_key",
		Surface:       "http",
		Action:        "blob.fetch",
		Resource:      "https://user:pw@s3.example.com/a.iso?X-Amz-Signature=sig123",
		Decision:      audit.DecisionAllow,
		Reason:        "source=https://example.com/b.iso?token=tok456",
	}); err != nil {
		t.Fatal(err)
	}
	urlRecs, err := st2.Query(t.Context(), audit.QueryFilter{Principal: "key:ak_url", Limit: 5})
	if err != nil || len(urlRecs) != 1 {
		t.Fatalf("expected 1 url audit record, got err=%v recs=%+v", err, urlRecs)
	}
	for _, leak := range []string{"pw@", "sig123", "tok456"} {
		if strings.Contains(urlRecs[0].Resource, leak) || strings.Contains(urlRecs[0].Reason, leak) {
			t.Fatalf("audit record leaked %q: %+v", leak, urlRecs[0])
		}
	}

	pruned, err := st2.PruneOlderThan(t.Context(), time.Now().UTC().Add(-24*time.Hour))
	if err != nil || pruned == 0 {
		t.Fatalf("expected expired audit rows pruned, got err=%v pruned=%d", err, pruned)
	}
}

func TestWebhookAndSyslogForwarders(t *testing.T) {
	var webhookHits atomic.Int32
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = io.ReadAll(r.Body)
		webhookHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	var lc net.ListenConfig
	pc, err := lc.ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()

	wh := audit.NewWebhookForwarder(ts.URL, "siem-tok", "", nil)
	sl, err := audit.NewSyslogForwarder("udp://"+pc.LocalAddr().String(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	mem := audit.NewMemoryStore(16)
	mem.SetForwarders(wh, sl)

	if _, err := mem.Append(t.Context(), audit.Record{
		PrincipalID:   "static:api-token",
		PrincipalType: "static_token",
		Surface:       "http",
		Action:        "auth:manage",
		Resource:      "/v1/auth/keys",
		Decision:      audit.DecisionAllow,
	}); err != nil {
		t.Fatal(err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("expected UDP syslog frame: %v", err)
	}
	if !strings.HasPrefix(string(buf[:n]), "<134>1 ") {
		t.Fatalf("unexpected RFC 5424 prefix: %q", string(buf[:n]))
	}
	if err := mem.Close(); err != nil {
		t.Fatal(err)
	}
	if webhookHits.Load() == 0 || gotAuth != "Bearer siem-tok" {
		t.Fatalf("webhook forwarding failed hits=%d auth=%q", webhookHits.Load(), gotAuth)
	}
}
