// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"testing"
	"time"
)

func TestCapabilitySignVerifyAndExpiry(t *testing.T) {
	k, err := NewCapabilityKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tok, err := k.SignCapability(Capability{
		Audience: "iad1",
		Subject:  "op",
		TenantID: "acme",
		DeviceID: "dev-1",
		Scope:    "operator",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyCapability(k.Public(), tok, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Audience != "iad1" || got.TenantID != "acme" || got.DeviceID != "dev-1" || got.Issuer != CapabilityIssuer {
		t.Fatalf("%+v", got)
	}
	expired, err := k.SignCapability(Capability{
		Audience: "iad1",
		TenantID: "acme",
		Expires:  now.Add(-2 * time.Minute).Unix(),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyCapability(k.Public(), expired, now); err == nil {
		t.Fatal("expired token was accepted")
	}
	if _, err := k.SignCapability(Capability{Audience: "iad1"}, now); err == nil {
		t.Fatal("missing tenant was signed")
	}
}

func TestBundleSignatureRoundTrip(t *testing.T) {
	k, err := NewCapabilityKey()
	if err != nil {
		t.Fatal(err)
	}
	sha := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sig, err := k.SignBundle("dell-pack", "1.0.0", sha, "https://example.com/dell-pack.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyBundle(k.Public(), "dell-pack", "1.0.0", sha, "https://example.com/dell-pack.tar.gz", sig); err != nil {
		t.Fatal(err)
	}
	if err := VerifyBundle(k.Public(), "dell-pack", "1.0.0", sha, "https://example.com/other.tar.gz", sig); err == nil {
		t.Fatal("url mismatch was accepted")
	}
	dir := t.TempDir()
	if err := k.Save(dir); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadCapability(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyBundle(loaded.Public(), "dell-pack", "1.0.0", sha, "https://example.com/dell-pack.tar.gz", sig); err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicPEM(k.PublicPEM())
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyBundle(pub, "dell-pack", "1.0.0", sha, "https://example.com/dell-pack.tar.gz", sig); err != nil {
		t.Fatal(err)
	}
}
