// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

func selfSignedCertPEM(t *testing.T, cn string, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

type fakeCertRawClient struct {
	handler func(req RawHTTPRequest) (RawHTTPResponse, error)
}

func (f *fakeCertRawClient) RawRequest(_ context.Context, req RawHTTPRequest) (RawHTTPResponse, error) {
	return f.handler(req)
}

func (f *fakeCertRawClient) DiscoverMap(_ context.Context) (ResourceMap, error) {
	return ResourceMap{}, nil
}

func TestBuiltinProfilesCertificateConfigValid(t *testing.T) {
	reg, err := profiles.NewRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"generic-redfish", "dell-idrac", "hpe-ilo", "supermicro", "openbmc"} {
		rec, err := reg.Get(id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if len(rec.Profile.Certificate.CertificateServicePaths) == 0 || len(rec.Profile.Certificate.HTTPSCertCollectionPaths) == 0 {
			t.Fatalf("profile %s missing certificate config: %+v", id, rec.Profile.Certificate)
		}
	}
}

func TestInspectLiveTLSAndPEM(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	res, err := InspectLiveTLS(t.Context(), ts.URL, ts.Client().Transport.(*http.Transport).TLSClientConfig, 5*time.Second, time.Now())
	if err != nil {
		t.Fatalf("InspectLiveTLS: %v", err)
	}
	if !res.ChainValid || res.SHA256Fingerprint == "" || res.DaysRemaining < 0 {
		t.Fatalf("unexpected inspect result: %+v", res)
	}

	untrusted, err := InspectLiveTLS(t.Context(), ts.URL, &tls.Config{}, 5*time.Second, time.Now())
	if err != nil {
		t.Fatalf("InspectLiveTLS untrusted self-signed: %v", err)
	}
	if untrusted.ChainValid {
		t.Fatalf("expected ChainValid=false for untrusted cert, got %+v", untrusted)
	}
	if untrusted.Subject == "" || untrusted.SHA256Fingerprint == "" || untrusted.NotAfter.IsZero() || untrusted.PublicKeyAlgorithm == "" {
		t.Fatalf("expected full cert metadata on untrusted self-signed BMC, got %+v", untrusted)
	}

	caDir := t.TempDir()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(caDir, "lab-bmc.pem"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	dirTLS, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
		Surface: "bmc_cert_inspect",
		CADir:   caDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	trustedViaDir, err := InspectLiveTLS(t.Context(), ts.URL, dirTLS, 5*time.Second, time.Now())
	if err != nil {
		t.Fatalf("InspectLiveTLS via CADir: %v", err)
	}
	if !trustedViaDir.ChainValid {
		t.Fatalf("expected ChainValid=true when CA loaded from CADir, got %+v", trustedViaDir)
	}

	certPEM := selfSignedCertPEM(t, "bmc.local", time.Now().Add(90*24*time.Hour))
	pemRes, err := CertInspectFromPEM(certPEM, time.Now())
	if err != nil {
		t.Fatalf("CertInspectFromPEM: %v", err)
	}
	if !pemRes.SelfSigned || len(pemRes.SANs) != 1 || pemRes.SANs[0] != "bmc.local" {
		t.Fatalf("unexpected PEM inspect result: %+v", pemRes)
	}
}

func TestGenerateCSRAndInstallCert(t *testing.T) {
	certPEM := selfSignedCertPEM(t, "idrac-01.local", time.Now().Add(60*24*time.Hour))
	vars := profiles.TemplateVars{Manager: "/redfish/v1/Managers/1", ManagerID: "1"}
	cfg := profiles.CertificateConfig{
		HTTPSCertCollectionPaths: []string{"{manager}/NetworkProtocol/HTTPS/Certificates"},
		GenerateCSRAction:        "/redfish/v1/CertificateService/Actions/CertificateService.GenerateCSR",
		ReplaceCertificateAction: "/redfish/v1/CertificateService/Actions/CertificateService.ReplaceCertificate",
		CertTypes:                []string{"PEM"},
	}

	rc := &fakeCertRawClient{handler: func(req RawHTTPRequest) (RawHTTPResponse, error) {
		switch {
		case req.Method == http.MethodGet && req.Path == "/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates":
			return RawHTTPResponse{StatusCode: 200, BodyText: `{"Members":[{"@odata.id":"/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1"}]}`}, nil
		case req.Method == http.MethodPost && req.Path == cfg.GenerateCSRAction:
			return RawHTTPResponse{StatusCode: 200, BodyText: `{"CSRString":"-----BEGIN CERTIFICATE REQUEST-----\nABC\n-----END CERTIFICATE REQUEST-----\n","CertificateCollection":{"@odata.id":"/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates"}}`}, nil
		case req.Method == http.MethodPost && req.Path == cfg.ReplaceCertificateAction:
			return RawHTTPResponse{StatusCode: 200, BodyText: `{}`}, nil
		default:
			return RawHTTPResponse{StatusCode: 404}, nil
		}
	}}

	csrRes, err := GenerateCSR(t.Context(), rc, cfg, vars, CertCSRRequest{CommonName: "idrac-01.local"})
	if err != nil {
		t.Fatalf("GenerateCSR: %v", err)
	}
	if !strings.Contains(csrRes.CSRPEM, "CERTIFICATE REQUEST") {
		t.Fatalf("unexpected CSR: %+v", csrRes)
	}

	instRes, err := InstallCert(t.Context(), rc, cfg, vars, CertInstallRequest{CertPEM: certPEM})
	if err != nil {
		t.Fatalf("InstallCert replace: %v", err)
	}
	if instRes.Method != "replace_certificate" || instRes.SHA256Fingerprint == "" {
		t.Fatalf("unexpected install result: %+v", instRes)
	}

	rcPost := &fakeCertRawClient{handler: func(req RawHTTPRequest) (RawHTTPResponse, error) {
		if req.Method == http.MethodGet {
			return RawHTTPResponse{StatusCode: 200, BodyText: `{"Members":[]}`}, nil
		}
		return RawHTTPResponse{StatusCode: 201, Headers: map[string]string{"Location": "/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/2"}}, nil
	}}
	postRes, err := InstallCert(t.Context(), rcPost, cfg, vars, CertInstallRequest{CertPEM: certPEM})
	if err != nil {
		t.Fatalf("InstallCert post fallback: %v", err)
	}
	if postRes.Method != "post_collection" || postRes.CertificateURI == "" {
		t.Fatalf("unexpected post fallback result: %+v", postRes)
	}
}
