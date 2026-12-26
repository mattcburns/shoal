// SPDX-License-Identifier: AGPL-3.0-or-later

package tlsutil_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

func generateTestCert(t *testing.T, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, isCA bool) (certPEM, keyPEM []byte, cert *x509.Certificate, key *ecdsa.PrivateKey) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "shoal-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	if isCA {
		tmpl.IsCA = true
		tmpl.BasicConstraintsValid = true
		tmpl.KeyUsage |= x509.KeyUsageCertSign
	} else {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
	}
	signerCert := tmpl
	signerKey := priv
	if parent != nil && parentKey != nil {
		signerCert = parent
		signerKey = parentKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signerCert, &priv.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		parsed,
		priv
}

func TestParsePQCMode(t *testing.T) {
	cases := []struct {
		in      string
		want    tlsutil.PQCMode
		wantErr bool
	}{
		{"", tlsutil.PQCModeHybrid, false},
		{"hybrid", tlsutil.PQCModeHybrid, false},
		{"HYBRID", tlsutil.PQCModeHybrid, false},
		{"strict_pq", tlsutil.PQCModeStrict, false},
		{"bogus", "", true},
	}
	for _, tc := range cases {
		got, err := tlsutil.ParsePQCMode(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParsePQCMode(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("ParsePQCMode(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
}

func TestClientConfigModes(t *testing.T) {
	hybrid, err := tlsutil.ClientConfig(tlsutil.ClientOptions{Surface: "test_hybrid", Mode: tlsutil.PQCModeHybrid})
	if err != nil {
		t.Fatal(err)
	}
	if hybrid.MinVersion != tls.VersionTLS12 {
		t.Fatalf("hybrid MinVersion=%x want TLS1.2", hybrid.MinVersion)
	}
	if len(hybrid.CurvePreferences) != 0 {
		t.Fatalf("hybrid should rely on Go default PQ curves, got %v", hybrid.CurvePreferences)
	}

	strict, err := tlsutil.ClientConfig(tlsutil.ClientOptions{Surface: "test_strict", Mode: tlsutil.PQCModeStrict})
	if err != nil {
		t.Fatal(err)
	}
	if strict.MinVersion != tls.VersionTLS13 {
		t.Fatalf("strict MinVersion=%x want TLS1.3", strict.MinVersion)
	}
	if !slices.Contains(strict.CurvePreferences, tls.X25519MLKEM768) {
		t.Fatalf("strict CurvePreferences missing X25519MLKEM768: %v", strict.CurvePreferences)
	}
}

func TestStrictPQHandshakeAndTelemetryAndMTLS(t *testing.T) {
	dir := t.TempDir()
	caPEM, _, caCert, caKey := generateTestCert(t, nil, nil, true)
	srvPEM, srvKeyPEM, _, _ := generateTestCert(t, caCert, caKey, false)
	cliPEM, cliKeyPEM, _, _ := generateTestCert(t, caCert, caKey, false)

	caPath := filepath.Join(dir, "ca.pem")
	srvCertPath := filepath.Join(dir, "srv.pem")
	srvKeyPath := filepath.Join(dir, "srv.key")
	_ = os.WriteFile(caPath, caPEM, 0o600)
	_ = os.WriteFile(srvCertPath, srvPEM, 0o600)
	_ = os.WriteFile(srvKeyPath, srvKeyPEM, 0o600)

	srvCfg, err := tlsutil.ServerConfig(tlsutil.ServerOptions{
		CertFile:     srvCertPath,
		KeyFile:      srvKeyPath,
		ClientCAFile: caPath,
		Mode:         tlsutil.PQCModeStrict,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", srvCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			_ = c.(*tls.Conn).HandshakeContext(t.Context())
			_ = c.Close()
		}
	}()

	noCertCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
		Surface: "tlsutil_test_no_cert",
		Mode:    tlsutil.PQCModeStrict,
		CAFile:  caPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	noCertCfg.ServerName = "localhost"
	noCertDialer := &tls.Dialer{Config: noCertCfg}
	if c, derr := noCertDialer.DialContext(t.Context(), "tcp", ln.Addr().String()); derr == nil {
		buf := make([]byte, 1)
		_, rerr := c.Read(buf)
		_ = c.Close()
		if rerr == nil {
			t.Fatal("expected mTLS server to reject client without certificate")
		}
	}

	cliCert, err := tls.X509KeyPair(cliPEM, cliKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	cliCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
		Surface: "tlsutil_test_mtls",
		Mode:    tlsutil.PQCModeStrict,
		CAFile:  caPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	cliCfg.ServerName = "localhost"
	cliCfg.Certificates = []tls.Certificate{cliCert}
	cliDialer := &tls.Dialer{Config: cliCfg}
	conn, err := cliDialer.DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("strict PQ mTLS dial failed: %v", err)
	}
	tlsConn := conn.(*tls.Conn)
	st := tlsConn.ConnectionState()
	_ = tlsConn.Close()
	_ = ln.Close()
	<-done

	if st.Version != tls.VersionTLS13 {
		t.Fatalf("negotiated version %x want TLS1.3", st.Version)
	}
	if st.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("negotiated CurveID %s want X25519MLKEM768", st.CurveID)
	}
	stats := tlsutil.SnapshotHandshakes()
	found := false
	for _, s := range stats {
		if s.Surface == "tlsutil_test_mtls" && s.TLSVersion == "TLS1.3" && s.CurveID == "X25519MLKEM768" && s.Count >= 1 {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected handshake telemetry for tlsutil_test_mtls X25519MLKEM768, got %+v", stats)
	}
}

func TestPinnedCertSHA256Verification(t *testing.T) {
	dir := t.TempDir()
	caPEM, _, caCert, caKey := generateTestCert(t, nil, nil, true)
	srvPEM, srvKeyPEM, srvCert, _ := generateTestCert(t, caCert, caKey, false)
	otherPEM, otherKeyPEM, _, _ := generateTestCert(t, nil, nil, false)

	srvCertPath := filepath.Join(dir, "srv.pem")
	if err := os.WriteFile(srvCertPath, srvPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	caSum := sha256.Sum256(caCert.Raw)
	caPin := hex.EncodeToString(caSum[:])
	leafSum := sha256.Sum256(srvCert.Raw)
	leafPin, err := tlsutil.CertFileSHA256(srvCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if leafPin != hex.EncodeToString(leafSum[:]) {
		t.Fatalf("CertFileSHA256=%q want %q", leafPin, hex.EncodeToString(leafSum[:]))
	}

	srvCertPair, err := tls.X509KeyPair(append(append([]byte(nil), srvPEM...), caPEM...), srvKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	forgedPair, err := tls.X509KeyPair(append(append([]byte(nil), otherPEM...), caPEM...), otherKeyPEM)
	if err != nil {
		t.Fatal(err)
	}

	runServer := func(pair tls.Certificate) (addr string, closeFn func()) {
		ln, lerr := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}})
		if lerr != nil {
			t.Fatal(lerr)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				c, aerr := ln.Accept()
				if aerr != nil {
					return
				}
				_ = c.(*tls.Conn).HandshakeContext(t.Context())
				_ = c.Close()
			}
		}()
		return ln.Addr().String(), func() {
			_ = ln.Close()
			<-done
		}
	}

	goodAddr, stopGood := runServer(srvCertPair)
	defer stopGood()
	forgedAddr, stopForged := runServer(forgedPair)
	defer stopForged()

	dial := func(addr, pin string) error {
		cfg, cerr := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface:          "pin_test",
			PinnedCertSHA256: pin,
		})
		if cerr != nil {
			return cerr
		}
		cfg.ServerName = "localhost"
		c, derr := (&tls.Dialer{Config: cfg}).DialContext(t.Context(), "tcp", addr)
		if derr != nil {
			return derr
		}
		_ = c.Close()
		return nil
	}

	if err := dial(goodAddr, "sha256:"+leafPin); err != nil {
		t.Fatalf("expected leaf pin match to succeed: %v", err)
	}
	if err := dial(goodAddr, caPin); err != nil {
		t.Fatalf("expected CA pin match to succeed: %v", err)
	}
	if err := dial(forgedAddr, caPin); err == nil {
		t.Fatal("expected forged leaf with appended pinned CA to be rejected")
	}
	if err := dial(goodAddr, hex.EncodeToString(make([]byte, sha256.Size))); err == nil {
		t.Fatal("expected mismatched pin to be rejected")
	}
}
