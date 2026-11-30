// SPDX-License-Identifier: AGPL-3.0-or-later

package route

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRouterMergesReadsAndForwardsWrites(t *testing.T) {
	var eastHits []string
	east := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eastHits = append(eastHits, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/v1/devices":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"devices":[{"id":"d1","tenant_id":"acme"}]}`)
		case r.URL.Path == "/v1/agent/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jobs":[{"id":"j1"}]}`)
		case r.URL.Path == "/v1/devices/d1/power":
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer east.Close()
	west := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/iso/x" {
			t.Errorf("iso was forwarded")
		}
		switch r.URL.Path {
		case "/v1/devices":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"devices":[{"id":"d2","tenant_id":"acme"}]}`)
		case "/v1/agent/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jobs":[{"ID":"j2"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer west.Close()

	rt, err := New(Config{Upstreams: []Upstream{
		{Region: "us-east", URL: east.URL},
		{Region: "eu-central", URL: west.URL},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(rt.Handler())
	defer ts.Close()

	res, err := http.Get(ts.URL + "/v1/devices")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "d1") || !strings.Contains(string(body), "d2") {
		t.Fatalf("merge %d %s", res.StatusCode, body)
	}

	res, err = http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("health %d", res.StatusCode)
	}

	res, err = http.Get(ts.URL + "/iso/x")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("iso %d", res.StatusCode)
	}
	for _, hit := range eastHits {
		if strings.Contains(hit, "/iso") {
			t.Fatalf("east saw %s", hit)
		}
	}

	res, err = http.Post(ts.URL+"/v1/devices/d1/power", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("forward %d", res.StatusCode)
	}
	saw := false
	for _, hit := range eastHits {
		if hit == "POST /v1/devices/d1/power" {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("east hits %v", eastHits)
	}
}
