// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CA is the hub's client-certificate authority.
// An empty data directory keeps it in memory. A set directory stores ca.pem
// and ca.key. That directory is hub data, not the site state.db.
type CA struct {
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	certPEM []byte
	pool    *x509.CertPool
}

// NewCA generates an ephemeral authority.
func NewCA() (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "shoal-hub-ca",
			Organization: []string{"shoal"},
		},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return caFrom(leaf, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// LoadOrCreate reads ca.pem and ca.key from dir, or creates and saves them.
// An empty dir returns an in-memory CA and writes nothing.
func LoadOrCreate(dir string) (*CA, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return NewCA()
	}
	ca, err := Load(dir)
	if err == nil {
		return ca, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ca, err = NewCA()
	if err != nil {
		return nil, err
	}
	if err := ca.Save(dir); err != nil {
		return nil, err
	}
	return ca, nil
}

// Load reads a previously saved authority.
func Load(dir string) (*CA, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, "ca.key"))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return nil, fmt.Errorf("federation: ca.pem is not PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	kblock, _ := pem.Decode(keyPEM)
	if kblock == nil {
		return nil, fmt.Errorf("federation: ca.key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(kblock.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("federation: ca key is not ECDSA")
	}
	if !leaf.IsCA {
		return nil, fmt.Errorf("federation: ca.pem is not a CA")
	}
	return caFrom(leaf, key, certPEM)
}

func caFrom(leaf *x509.Certificate, key *ecdsa.PrivateKey, certPEM []byte) (*CA, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		return nil, fmt.Errorf("federation: ca pool")
	}
	return &CA{cert: leaf, key: key, certPEM: append([]byte(nil), certPEM...), pool: pool}, nil
}

// Save writes ca.pem and ca.key. The key file is mode 0600.
func (ca *CA) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(ca.key)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(filepath.Join(dir, "ca.key"), keyPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "ca.pem"), ca.certPEM, 0o644)
}

// CertPEM is the CA certificate the relay trusts.
func (ca *CA) CertPEM() []byte {
	return append([]byte(nil), ca.certPEM...)
}

// Pool is the trust pool for certificates this CA issued.
func (ca *CA) Pool() *x509.CertPool { return ca.pool }

// ServerCertificate issues a TLS certificate for the hub listener.
func (ca *CA) ServerCertificate(hosts []string) (tls.Certificate, error) {
	dns, ips := hostLists(hosts)
	now := time.Now().UTC()
	return ca.issue(pkix.Name{
		CommonName:   "shoal-hub",
		Organization: []string{"shoal"},
	}, dns, ips, nil, now.Add(-time.Minute), now.Add(365*24*time.Hour), []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
}

// IssueClient issues a short-lived site certificate.
// The URI SAN is shoal://site/<site_id>. CN is the site, OU is the region,
// and O is the tenant. An empty tenant becomes default.
func (ca *CA) IssueClient(siteID, regionID, tenant string, ttl time.Duration) (certPEM, keyPEM []byte, expires time.Time, err error) {
	tenant = strings.TrimSpace(tenant)
	if tenant == "" {
		tenant = TenantDefault
	}
	return ca.IssueClientTenants(siteID, regionID, []string{tenant}, ttl)
}

// IssueClientTenants issues a client certificate whose Organization values are
// the tenants this site may project. An empty list becomes default. At most
// 32 tenants are accepted.
func (ca *CA) IssueClientTenants(siteID, regionID string, tenants []string, ttl time.Duration) (certPEM, keyPEM []byte, expires time.Time, err error) {
	if !ValidSiteID(siteID) {
		return nil, nil, time.Time{}, fmt.Errorf("federation: invalid site_id")
	}
	orgs, err := normalizeTenants(tenants)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	if ttl <= 0 {
		ttl = DefaultCertTTL
	}
	now := time.Now().UTC()
	expires = now.Add(ttl)
	uri, err := url.Parse("shoal://site/" + siteID)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	pair, err := ca.issue(pkix.Name{
		CommonName:         siteID,
		OrganizationalUnit: []string{regionID},
		Organization:       orgs,
	}, nil, nil, []*url.URL{uri}, now.Add(-time.Minute), expires, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	der, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return certPEM, keyPEM, expires, nil
}

func normalizeTenants(in []string) ([]string, error) {
	if len(in) > 32 {
		return nil, fmt.Errorf("federation: too many tenants")
	}
	seen := map[string]struct{}{}
	var out []string
	for _, t := range in {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if !ValidSiteID(t) {
			return nil, fmt.Errorf("federation: invalid tenant")
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	if len(out) == 0 {
		return []string{TenantDefault}, nil
	}
	return out, nil
}

func (ca *CA) issue(subject pkix.Name, dns []string, ips []net.IP, uris []*url.URL, notBefore, notAfter time.Time, eku []x509.ExtKeyUsage) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := randomSerial()
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      subject,
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  eku,
		DNSNames:     dns,
		IPAddresses:  ips,
		URIs:         uris,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return tls.X509KeyPair(certPEM, keyPEM)
}

func hostLists(hosts []string) ([]string, []net.IP) {
	dns := []string{"localhost"}
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	seenD := map[string]struct{}{"localhost": {}}
	seenI := map[string]struct{}{"127.0.0.1": {}, "::1": {}}
	for _, h := range hosts {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if ip := net.ParseIP(h); ip != nil {
			key := ip.String()
			if _, ok := seenI[key]; ok {
				continue
			}
			seenI[key] = struct{}{}
			ips = append(ips, ip)
			continue
		}
		if _, ok := seenD[h]; ok {
			continue
		}
		seenD[h] = struct{}{}
		dns = append(dns, h)
	}
	return dns, ips
}

func randomSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}

// ValidSiteID is the site id charset used in certificate URIs.
func ValidSiteID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

// ShouldRenew reports whether remaining lifetime is under one third of the
// certificate's total lifetime.
func ShouldRenew(now, notBefore, notAfter time.Time) bool {
	if !notAfter.After(notBefore) {
		return true
	}
	total := notAfter.Sub(notBefore)
	remaining := notAfter.Sub(now)
	if remaining <= 0 {
		return true
	}
	return remaining*3 < total
}

// TokenEqual compares two tokens without leaking the length in the compare.
func TokenEqual(got, want string) bool {
	sum := func(s string) [32]byte { return sha256.Sum256([]byte(s)) }
	a, b := sum(got), sum(want)
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// SiteIDFromCert reads the shoal://site/<site_id> URI SAN.
func SiteIDFromCert(cert *x509.Certificate) (string, bool) {
	if cert == nil {
		return "", false
	}
	for _, u := range cert.URIs {
		if u == nil || !strings.EqualFold(u.Scheme, "shoal") || !strings.EqualFold(u.Host, "site") {
			continue
		}
		id := strings.TrimPrefix(u.Path, "/")
		if ValidSiteID(id) {
			return id, true
		}
	}
	return "", false
}
