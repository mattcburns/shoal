// SPDX-License-Identifier: AGPL-3.0-or-later

package netvrf

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestValidateName(t *testing.T) {
	valid := []string{"", "mgmt", "vrf-ctrl", "vrf_0.1", "a12345678901234"}
	for _, name := range valid {
		if err := ValidateName(name); err != nil {
			t.Fatalf("expected %q valid, got %v", name, err)
		}
	}
	invalid := []string{
		"this-name-is-too-long",
		"mgmt;rm",
		"vrf/1",
		"vrf name",
		"mgmt$",
	}
	for _, name := range invalid {
		if err := ValidateName(name); err == nil {
			t.Fatalf("expected %q invalid", name)
		}
	}
}

func TestEmptyVRFNoOp(t *testing.T) {
	lc, err := ListenConfig("")
	if err != nil {
		t.Fatalf("ListenConfig empty: %v", err)
	}
	if lc.Control != nil {
		t.Fatalf("expected nil Control for empty VRF")
	}
	ln, err := Listen(context.Background(), "tcp4", "127.0.0.1:0", "")
	if err != nil {
		t.Fatalf("Listen empty: %v", err)
	}
	_ = ln.Close()

	d, err := Dialer("", 5*time.Second)
	if err != nil {
		t.Fatalf("Dialer empty: %v", err)
	}
	if d.Control != nil {
		t.Fatalf("expected nil Dialer Control for empty VRF")
	}

	tr := &http.Transport{}
	if err := ConfigureTransport(tr, ""); err != nil {
		t.Fatalf("ConfigureTransport empty: %v", err)
	}
	if tr.DialContext != nil {
		t.Fatalf("expected nil DialContext for empty VRF")
	}
}

func TestNonEmptyVRFPlatformBehavior(t *testing.T) {
	lc, err := ListenConfig("mgmt")
	d, derr := Dialer("mgmt", 3*time.Second)
	tr := &http.Transport{}
	terr := ConfigureTransport(tr, "mgmt")
	if runtime.GOOS == "linux" {
		if err != nil || lc.Control == nil {
			t.Fatalf("linux ListenConfig(mgmt): lc=%+v err=%v", lc, err)
		}
		if derr != nil || d.Control == nil {
			t.Fatalf("linux Dialer(mgmt): d=%+v err=%v", d, derr)
		}
		if terr != nil || tr.DialContext == nil {
			t.Fatalf("linux ConfigureTransport(mgmt): tr=%+v err=%v", tr, terr)
		}
		return
	}
	for _, e := range []error{err, derr, terr} {
		if e == nil || !strings.Contains(e.Error(), "only supported on Linux") {
			t.Fatalf("non-linux expected unsupported error, got %v", e)
		}
	}
}
