// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

type CertInspectResult struct {
	Subject            string    `json:"subject,omitempty"`
	SANs               []string  `json:"sans,omitempty"`
	Issuer             string    `json:"issuer,omitempty"`
	SHA256Fingerprint  string    `json:"sha256_fingerprint,omitempty"`
	NotBefore          time.Time `json:"not_before,omitzero"`
	NotAfter           time.Time `json:"not_after,omitzero"`
	DaysRemaining      int       `json:"days_remaining"`
	ChainValid         bool      `json:"chain_valid"`
	SelfSigned         bool      `json:"self_signed,omitempty"`
	PublicKeyAlgorithm string    `json:"public_key_algorithm,omitempty"`
	SignatureAlgorithm string    `json:"signature_algorithm,omitempty"`
	TLSVersion         string    `json:"tls_version,omitempty"`
	TLSCurveID         string    `json:"tls_curve_id,omitempty"`
	CryptoWarnings     []string  `json:"crypto_warnings,omitempty"`
	CertificateURI     string    `json:"certificate_uri,omitempty"`
	CollectionURI      string    `json:"collection_uri,omitempty"`
	RedfishCertCount   int       `json:"redfish_cert_count,omitempty"`
}

type CertCSRRequest struct {
	CommonName         string   `json:"common_name"`
	AlternativeNames   []string `json:"alternative_names,omitempty"`
	Organization       string   `json:"organization,omitempty"`
	OrganizationalUnit string   `json:"organizational_unit,omitempty"`
	City               string   `json:"city,omitempty"`
	State              string   `json:"state,omitempty"`
	Country            string   `json:"country,omitempty"`
	KeyPairAlgorithm   string   `json:"key_pair_algorithm,omitempty"`
	KeyBitLength       int      `json:"key_bit_length,omitempty"`
	CollectionURI      string   `json:"collection_uri,omitempty"`
}

type CertCSRResult struct {
	CSRPEM                   string `json:"csr_pem"`
	CertificateCollectionURI string `json:"certificate_collection_uri,omitempty"`
	ActionURI                string `json:"action_uri,omitempty"`
	StatusCode               int    `json:"status_code"`
}

type CertInstallRequest struct {
	CertPEM         string `json:"cert_pem"`
	ChainPEM        string `json:"chain_pem,omitempty"`
	PrivateKeyPEM   string `json:"-"`
	CertificateURI  string `json:"certificate_uri,omitempty"`
	CollectionURI   string `json:"collection_uri,omitempty"`
	CertificateType string `json:"certificate_type,omitempty"`
}

type CertInstallResult struct {
	CertificateURI    string `json:"certificate_uri,omitempty"`
	CollectionURI     string `json:"collection_uri,omitempty"`
	ActionURI         string `json:"action_uri,omitempty"`
	Method            string `json:"method"`
	SHA256Fingerprint string `json:"sha256_fingerprint,omitempty"`
	StatusCode        int    `json:"status_code"`
	TaskURI           string `json:"task_uri,omitempty"`
}

func InspectLiveTLS(ctx context.Context, endpoint string, tlsCfg *tls.Config, timeout time.Duration, now time.Time) (CertInspectResult, error) {
	return InspectLiveTLSForMode(ctx, endpoint, tlsCfg, tlsutil.PQCModeHybrid, timeout, now)
}

func InspectLiveTLSForMode(ctx context.Context, endpoint string, tlsCfg *tls.Config, mode tlsutil.PQCMode, timeout time.Duration, now time.Time) (CertInspectResult, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if now.IsZero() {
		now = time.Now()
	}
	addr := hostPortFromEndpoint(endpoint)
	if addr == "" {
		return CertInspectResult{}, fmt.Errorf("redfish: invalid TLS endpoint %q", endpoint)
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		host = addr
	}
	var rootCAs *x509.CertPool
	var serverName string
	if tlsCfg != nil {
		rootCAs = tlsCfg.RootCAs
		serverName = tlsCfg.ServerName
	}
	dialCfg, cerr := tlsutil.InspectTLSConfig(tlsCfg, mode)
	if cerr != nil {
		return CertInspectResult{}, cerr
	}
	if serverName == "" {
		serverName = host
	}
	dialCfg.ServerName = serverName
	dialer := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: timeout},
		Config:    dialCfg,
	}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return CertInspectResult{}, fmt.Errorf("redfish: live TLS handshake %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	tc, ok := conn.(*tls.Conn)
	if !ok {
		return CertInspectResult{}, fmt.Errorf("redfish: unexpected non-TLS connection")
	}
	state := tc.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return CertInspectResult{}, fmt.Errorf("redfish: peer returned no TLS certificates")
	}
	leaf := state.PeerCertificates[0]
	res := certInspectFromX509Mode(leaf, mode, now)

	interPool := x509.NewCertPool()
	for _, ic := range state.PeerCertificates[1:] {
		interPool.AddCert(ic)
	}
	verifyOpts := x509.VerifyOptions{
		DNSName:       serverName,
		Roots:         rootCAs,
		Intermediates: interPool,
		CurrentTime:   now,
	}
	if _, verr := leaf.Verify(verifyOpts); verr == nil {
		res.ChainValid = true
	}

	tlsVer, curveName, hsWarnings := tlsutil.AssessHandshakeCryptoForMode(state.Version, state.CurveID, mode)
	res.TLSVersion = tlsVer
	res.TLSCurveID = curveName
	res.CryptoWarnings = append(res.CryptoWarnings, hsWarnings...)
	return res, nil
}

func CertInspectFromPEM(rawPEM string, now time.Time) (CertInspectResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	block, _ := pem.Decode([]byte(strings.TrimSpace(rawPEM)))
	if block == nil || block.Type != "CERTIFICATE" {
		return CertInspectResult{}, fmt.Errorf("redfish: missing CERTIFICATE PEM block")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return CertInspectResult{}, fmt.Errorf("redfish: parse certificate: %w", err)
	}
	return certInspectFromX509(cert, now), nil
}

func certInspectFromX509(cert *x509.Certificate, now time.Time) CertInspectResult {
	return certInspectFromX509Mode(cert, tlsutil.PQCModeHybrid, now)
}

func certInspectFromX509Mode(cert *x509.Certificate, mode tlsutil.PQCMode, now time.Time) CertInspectResult {
	sum := sha256.Sum256(cert.Raw)
	var sans []string
	sans = append(sans, cert.DNSNames...)
	for _, ip := range cert.IPAddresses {
		sans = append(sans, ip.String())
	}
	selfSigned := cert.CheckSignatureFrom(cert) == nil || (bytes.Equal(cert.RawIssuer, cert.RawSubject) && cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) == nil)
	cryptoInfo := tlsutil.AnalyzeCertCryptoForMode(cert, mode)
	return CertInspectResult{
		Subject:            cert.Subject.String(),
		SANs:               sans,
		Issuer:             cert.Issuer.String(),
		SHA256Fingerprint:  hex.EncodeToString(sum[:]),
		NotBefore:          cert.NotBefore.UTC(),
		NotAfter:           cert.NotAfter.UTC(),
		DaysRemaining:      int(cert.NotAfter.Sub(now).Hours() / 24),
		SelfSigned:         selfSigned,
		PublicKeyAlgorithm: cryptoInfo.PublicKeyAlgorithm,
		SignatureAlgorithm: cryptoInfo.SignatureAlgorithm,
		CryptoWarnings:     cryptoInfo.Warnings,
	}
}

func rawRespBytes(resp RawHTTPResponse) []byte {
	if resp.BodyText != "" {
		return []byte(resp.BodyText)
	}
	if resp.BodyJSON != nil {
		if b, err := json.Marshal(resp.BodyJSON); err == nil {
			return b
		}
	}
	return nil
}

func DiscoverCertEndpoints(ctx context.Context, rc RawClient, cfg profiles.CertificateConfig, vars profiles.TemplateVars) (collectionURI, certURI string, certCount int) {
	var candidates []string
	for _, tpl := range cfg.HTTPSCertCollectionPaths {
		if expanded, ok := profiles.ExpandPath(tpl, vars); ok && expanded != "" {
			candidates = append(candidates, expanded)
		}
	}
	if len(candidates) == 0 {
		mgr := vars.Manager
		if mgr == "" {
			mgr = "/redfish/v1/Managers/1"
		}
		candidates = append(candidates, strings.TrimRight(mgr, "/")+"/NetworkProtocol/HTTPS/Certificates")
	}
	for _, col := range candidates {
		resp, err := rc.RawRequest(ctx, RawHTTPRequest{Method: http.MethodGet, Path: col})
		if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
			continue
		}
		collectionURI = col
		var body struct {
			Members []struct {
				ODataID string `json:"@odata.id"`
			} `json:"Members"`
			Count int `json:"Members@odata.count"`
		}
		if json.Unmarshal(rawRespBytes(resp), &body) == nil {
			certCount = max(len(body.Members), body.Count)
			if len(body.Members) > 0 {
				certURI = strings.TrimSpace(body.Members[0].ODataID)
			}
		}
		break
	}
	return collectionURI, certURI, certCount
}

func GenerateCSR(ctx context.Context, rc RawClient, cfg profiles.CertificateConfig, vars profiles.TemplateVars, req CertCSRRequest) (CertCSRResult, error) {
	if strings.TrimSpace(req.CommonName) == "" {
		return CertCSRResult{}, fmt.Errorf("redfish: common_name is required for CSR generation")
	}
	collectionURI := strings.TrimSpace(req.CollectionURI)
	if collectionURI == "" {
		collectionURI, _, _ = DiscoverCertEndpoints(ctx, rc, cfg, vars)
	}
	if collectionURI == "" {
		return CertCSRResult{}, fmt.Errorf("redfish: unable to discover HTTPS certificate collection URI")
	}
	actionURI := strings.TrimSpace(cfg.GenerateCSRAction)
	if actionURI == "" {
		actionURI = "/redfish/v1/CertificateService/Actions/CertificateService.GenerateCSR"
	} else if expanded, ok := profiles.ExpandPath(actionURI, vars); ok {
		actionURI = expanded
	}
	payload := map[string]any{
		"CommonName": req.CommonName,
		"CertificateCollection": map[string]string{
			"@odata.id": collectionURI,
		},
	}
	if len(req.AlternativeNames) > 0 {
		payload["AlternativeNames"] = req.AlternativeNames
	}
	if req.Organization != "" {
		payload["Organization"] = req.Organization
	}
	if req.OrganizationalUnit != "" {
		payload["OrganizationalUnit"] = req.OrganizationalUnit
	}
	if req.City != "" {
		payload["City"] = req.City
	}
	if req.State != "" {
		payload["State"] = req.State
	}
	if req.Country != "" {
		payload["Country"] = req.Country
	}
	if req.KeyPairAlgorithm != "" {
		payload["KeyPairAlgorithm"] = req.KeyPairAlgorithm
	}
	if req.KeyBitLength > 0 {
		payload["KeyBitLength"] = req.KeyBitLength
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return CertCSRResult{}, fmt.Errorf("redfish: marshal GenerateCSR request: %w", err)
	}
	resp, err := rc.RawRequest(ctx, RawHTTPRequest{
		Method: http.MethodPost,
		Path:   actionURI,
		Body:   raw,
	})
	if err != nil {
		return CertCSRResult{}, fmt.Errorf("redfish: GenerateCSR %s: %w", actionURI, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CertCSRResult{}, newHTTPError(http.MethodPost, actionURI, resp.StatusCode, rawRespBytes(resp))
	}
	var out struct {
		CSRString string `json:"CSRString"`
		CSRPEM    string `json:"csr_pem"`
		Col       struct {
			ODataID string `json:"@odata.id"`
		} `json:"CertificateCollection"`
	}
	if err := json.Unmarshal(rawRespBytes(resp), &out); err != nil {
		return CertCSRResult{}, fmt.Errorf("redfish: decode GenerateCSR response: %w", err)
	}
	csr := strings.TrimSpace(out.CSRString)
	if csr == "" {
		csr = strings.TrimSpace(out.CSRPEM)
	}
	if csr == "" {
		return CertCSRResult{}, fmt.Errorf("redfish: GenerateCSR response missing CSRString")
	}
	col := collectionURI
	if strings.TrimSpace(out.Col.ODataID) != "" {
		col = strings.TrimSpace(out.Col.ODataID)
	}
	return CertCSRResult{
		CSRPEM:                   csr,
		CertificateCollectionURI: col,
		ActionURI:                actionURI,
		StatusCode:               resp.StatusCode,
	}, nil
}

func InstallCert(ctx context.Context, rc RawClient, cfg profiles.CertificateConfig, vars profiles.TemplateVars, req CertInstallRequest) (CertInstallResult, error) {
	if err := ValidateCertPEM(req.CertPEM); err != nil {
		return CertInstallResult{}, fmt.Errorf("redfish: invalid cert_pem: %w", err)
	}
	combined := strings.TrimSpace(req.CertPEM)
	if chain := strings.TrimSpace(req.ChainPEM); chain != "" {
		combined += "\n" + chain
	}
	if key := strings.TrimSpace(req.PrivateKeyPEM); key != "" {
		combined += "\n" + key
	}
	certType := strings.TrimSpace(req.CertificateType)
	if certType == "" {
		if len(cfg.CertTypes) > 0 {
			certType = cfg.CertTypes[0]
		} else {
			certType = "PEM"
		}
	}

	certURI := strings.TrimSpace(req.CertificateURI)
	colURI := strings.TrimSpace(req.CollectionURI)
	if certURI == "" || colURI == "" {
		discCol, discCert, _ := DiscoverCertEndpoints(ctx, rc, cfg, vars)
		if colURI == "" {
			colURI = discCol
		}
		if certURI == "" {
			certURI = discCert
		}
	}

	var fp string
	if info, err := CertInspectFromPEM(req.CertPEM, time.Now()); err == nil {
		fp = info.SHA256Fingerprint
	}

	if certURI != "" {
		actionURI := strings.TrimSpace(cfg.ReplaceCertificateAction)
		if actionURI == "" {
			actionURI = "/redfish/v1/CertificateService/Actions/CertificateService.ReplaceCertificate"
		} else if expanded, ok := profiles.ExpandPath(actionURI, vars); ok {
			actionURI = expanded
		}
		raw, err := json.Marshal(map[string]any{
			"CertificateString": combined,
			"CertificateType":   certType,
			"CertificateUri": map[string]string{
				"@odata.id": certURI,
			},
		})
		if err != nil {
			return CertInstallResult{}, fmt.Errorf("redfish: marshal ReplaceCertificate: %w", err)
		}
		resp, err := rc.RawRequest(ctx, RawHTTPRequest{
			Method: http.MethodPost,
			Path:   actionURI,
			Body:   raw,
		})
		if err != nil {
			return CertInstallResult{}, fmt.Errorf("redfish: ReplaceCertificate %s: %w", actionURI, err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return CertInstallResult{}, newHTTPError(http.MethodPost, actionURI, resp.StatusCode, rawRespBytes(resp))
		}
		return CertInstallResult{
			CertificateURI:    certURI,
			CollectionURI:     colURI,
			ActionURI:         actionURI,
			Method:            "replace_certificate",
			SHA256Fingerprint: fp,
			StatusCode:        resp.StatusCode,
			TaskURI:           resp.Headers["Location"],
		}, nil
	}

	if colURI == "" {
		return CertInstallResult{}, fmt.Errorf("redfish: unable to determine certificate URI or collection URI")
	}
	raw, err := json.Marshal(map[string]any{
		"CertificateString": combined,
		"CertificateType":   certType,
	})
	if err != nil {
		return CertInstallResult{}, fmt.Errorf("redfish: marshal certificate POST: %w", err)
	}
	resp, err := rc.RawRequest(ctx, RawHTTPRequest{
		Method: http.MethodPost,
		Path:   colURI,
		Body:   raw,
	})
	if err != nil {
		return CertInstallResult{}, fmt.Errorf("redfish: install certificate %s: %w", colURI, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CertInstallResult{}, newHTTPError(http.MethodPost, colURI, resp.StatusCode, rawRespBytes(resp))
	}
	return CertInstallResult{
		CertificateURI:    resp.Headers["Location"],
		CollectionURI:     colURI,
		ActionURI:         colURI,
		Method:            "post_collection",
		SHA256Fingerprint: fp,
		StatusCode:        resp.StatusCode,
		TaskURI:           resp.Headers["Location"],
	}, nil
}

func ValidateCertPEM(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("empty certificate PEM")
	}
	block, _ := pem.Decode([]byte(trimmed))
	if block == nil || block.Type != "CERTIFICATE" {
		return fmt.Errorf("missing CERTIFICATE PEM block")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return fmt.Errorf("parse X.509 certificate: %w", err)
	}
	return nil
}

func hostPortFromEndpoint(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return ""
		}
		s = u.Host
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	return net.JoinHostPort(s, "443")
}
