// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"crypto/x509"
	"encoding/pem"
	"path/filepath"
	"testing"
	"time"
)

func TestIssueClientSANAndPersist(t *testing.T) {
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	certPEM, keyPEM, exp, err := ca.IssueClient("iad1", "us-east", TenantDefault, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if exp.Before(time.Now().Add(30 * time.Minute)) {
		t.Fatalf("expires %s", exp)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("cert pem")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	id, ok := SiteIDFromCert(leaf)
	if !ok || id != "iad1" {
		t.Fatalf("san %q ok=%v", id, ok)
	}
	if leaf.Subject.CommonName != "iad1" {
		t.Fatalf("cn %s", leaf.Subject.CommonName)
	}
	if len(leaf.Subject.OrganizationalUnit) != 1 || leaf.Subject.OrganizationalUnit[0] != "us-east" {
		t.Fatalf("ou %+v", leaf.Subject.OrganizationalUnit)
	}
	if len(leaf.Subject.Organization) != 1 || leaf.Subject.Organization[0] != TenantDefault {
		t.Fatalf("o %+v", leaf.Subject.Organization)
	}
	if _, err := x509.ParsePKCS8PrivateKey(mustPEM(t, keyPEM)); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if err := ca.Save(filepath.Join(dir, "nested")); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(filepath.Join(dir, "nested"))
	if err != nil {
		t.Fatal(err)
	}
	again, _, _, err := loaded.IssueClient("site-b", "eu-central", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	block, _ = pem.Decode(again)
	leaf, err = x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if leaf.Subject.Organization[0] != TenantDefault {
		t.Fatalf("default tenant %+v", leaf.Subject.Organization)
	}
}

func mustPEM(t *testing.T, in []byte) []byte {
	t.Helper()
	block, _ := pem.Decode(in)
	if block == nil {
		t.Fatal("pem")
	}
	return block.Bytes
}
