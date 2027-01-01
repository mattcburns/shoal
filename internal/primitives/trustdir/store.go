// SPDX-License-Identifier: AGPL-3.0-or-later

package trustdir

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Policy struct {
	ID                 string            `json:"id"`
	Description        string            `json:"description,omitempty"`
	PCRBank            string            `json:"pcr_bank,omitempty"`
	ExpectedPCRs       map[string]string `json:"expected_pcrs,omitempty"`
	RequireSecureBoot  bool              `json:"require_secure_boot,omitempty"`
	RequireEKCert      bool              `json:"require_ek_cert,omitempty"`
	MinFirmwareVersion string            `json:"min_firmware_version,omitempty"`
	AllowedEKVendors   []string          `json:"allowed_ek_vendors,omitempty"`
	UpdatedAt          time.Time         `json:"updated_at,omitzero"`
}

var (
	ErrNotFound   = errors.New("trust dir: not found")
	ErrValidation = errors.New("trust dir: validation failed")
)

type Material struct {
	TPMCAs           *x509.CertPool
	AMDSEV           *x509.CertPool
	IntelTDX         *x509.CertPool
	IntelPCKCRLs     []*x509.RevocationList
	NVIDIACC         *x509.CertPool
	TDISP            *x509.CertPool
	SecureBoot       *x509.CertPool
	BMCCAs           *x509.CertPool
	AMDMinTCB        json.RawMessage
	IntelTCBInfo     json.RawMessage
	IntelQEIdentity  json.RawMessage
	NVIDIAGolden     json.RawMessage
	SecureBootGolden json.RawMessage
}

type Store struct {
	dir      string
	material Material
	policies map[string]Policy
	certN    int
	policyN  int
}

type tcbFile struct {
	AMDMinTCB        json.RawMessage `json:"amd_min_tcb,omitempty"`
	IntelTCBInfo     json.RawMessage `json:"intel_tcb_info,omitempty"`
	IntelQEIdentity  json.RawMessage `json:"intel_qe_identity,omitempty"`
	NVIDIAGolden     json.RawMessage `json:"nvidia_golden,omitempty"`
	SecureBootGolden json.RawMessage `json:"secure_boot_golden,omitempty"`
}

func Load(dir string) (*Store, error) {
	st := &Store{
		dir: strings.TrimSpace(dir),
		material: Material{
			TPMCAs:     x509.NewCertPool(),
			AMDSEV:     x509.NewCertPool(),
			IntelTDX:   x509.NewCertPool(),
			NVIDIACC:   x509.NewCertPool(),
			TDISP:      x509.NewCertPool(),
			SecureBoot: x509.NewCertPool(),
			BMCCAs:     x509.NewCertPool(),
		},
		policies: make(map[string]Policy),
	}
	if st.dir == "" {
		return st, nil
	}
	if err := os.MkdirAll(st.dir, 0o750); err != nil {
		return nil, fmt.Errorf("trust dir: mkdir %s: %w", st.dir, err)
	}
	if err := st.loadCerts("tpm-cas", st.material.TPMCAs); err != nil {
		return nil, err
	}
	if err := st.loadCerts("secure-boot", st.material.SecureBoot); err != nil {
		return nil, err
	}
	if err := st.loadCerts("amd-sev", st.material.AMDSEV); err != nil {
		return nil, err
	}
	if err := st.loadCerts("intel-tdx", st.material.IntelTDX); err != nil {
		return nil, err
	}
	if err := st.loadCRLs("intel-tdx"); err != nil {
		return nil, err
	}
	if err := st.loadCerts("nvidia-cc", st.material.NVIDIACC); err != nil {
		return nil, err
	}
	if err := st.loadCerts("tdisp", st.material.TDISP); err != nil {
		return nil, err
	}
	if err := st.loadCerts("bmc-cas", st.material.BMCCAs); err != nil {
		return nil, err
	}
	if err := st.loadPolicies(); err != nil {
		return nil, err
	}
	if err := st.loadTCB(); err != nil {
		return nil, err
	}
	return st, nil
}

func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

func (s *Store) Material() Material {
	if s == nil {
		return Material{
			TPMCAs:     x509.NewCertPool(),
			AMDSEV:     x509.NewCertPool(),
			IntelTDX:   x509.NewCertPool(),
			NVIDIACC:   x509.NewCertPool(),
			TDISP:      x509.NewCertPool(),
			SecureBoot: x509.NewCertPool(),
			BMCCAs:     x509.NewCertPool(),
		}
	}
	return s.material
}

func (s *Store) CertCount() int {
	if s == nil {
		return 0
	}
	return s.certN
}

func (s *Store) PolicyCount() int {
	if s == nil {
		return 0
	}
	return s.policyN
}

func (s *Store) GetPolicy(id string) (Policy, error) {
	if s == nil {
		return Policy{}, fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	p, ok := s.policies[strings.TrimSpace(id)]
	if !ok {
		return Policy{}, fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	return p, nil
}

func (s *Store) ListPolicies() []Policy {
	if s == nil {
		return nil
	}
	out := make([]Policy, 0, len(s.policies))
	for _, p := range s.policies {
		out = append(out, p)
	}
	return out
}

func (s *Store) loadCerts(sub string, pool *x509.CertPool) error {
	dir := filepath.Join(s.dir, sub)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("trust dir: read %s: %w", dir, err)
	}
	for _, ent := range ents {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		lower := strings.ToLower(name)
		if !strings.HasSuffix(lower, ".pem") && !strings.HasSuffix(lower, ".crt") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("trust dir: read %s: %w", name, err)
		}
		s.certN += appendPEMCerts(pool, raw)
	}
	return nil
}

func (s *Store) loadCRLs(sub string) error {
	dir := filepath.Join(s.dir, sub)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("trust dir: read %s: %w", dir, err)
	}
	for _, ent := range ents {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		lower := strings.ToLower(name)
		if !strings.HasSuffix(lower, ".crl") && !strings.HasSuffix(lower, ".pem") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("trust dir: read %s: %w", name, err)
		}
		s.material.IntelPCKCRLs = append(s.material.IntelPCKCRLs, parsePEMCRLs(raw)...)
	}
	return nil
}

func (s *Store) loadPolicies() error {
	dir := filepath.Join(s.dir, "policies")
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("trust dir: read %s: %w", dir, err)
	}
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			return fmt.Errorf("trust dir: read policy %s: %w", ent.Name(), err)
		}
		var p Policy
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("%w: policy %s: %w", ErrValidation, ent.Name(), err)
		}
		if strings.TrimSpace(p.ID) == "" {
			p.ID = strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name()))
		}
		s.policies[p.ID] = p
		s.policyN++
	}
	return nil
}

func (s *Store) loadTCB() error {
	raw, err := os.ReadFile(filepath.Join(s.dir, "tcb.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("trust dir: read tcb.json: %w", err)
	}
	var tcb tcbFile
	if err := json.Unmarshal(raw, &tcb); err != nil {
		return fmt.Errorf("%w: tcb.json: %w", ErrValidation, err)
	}
	s.material.AMDMinTCB = append(json.RawMessage(nil), tcb.AMDMinTCB...)
	s.material.IntelTCBInfo = append(json.RawMessage(nil), tcb.IntelTCBInfo...)
	s.material.IntelQEIdentity = append(json.RawMessage(nil), tcb.IntelQEIdentity...)
	s.material.NVIDIAGolden = append(json.RawMessage(nil), tcb.NVIDIAGolden...)
	s.material.SecureBootGolden = append(json.RawMessage(nil), tcb.SecureBootGolden...)
	return nil
}

func appendPEMCerts(pool *x509.CertPool, data []byte) int {
	added := 0
	rest := data
	for {
		block, r := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = r
		if block.Type == "CERTIFICATE" {
			if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
				pool.AddCert(cert)
				added++
			}
		}
	}
	return added
}

func parsePEMCRLs(data []byte) []*x509.RevocationList {
	var out []*x509.RevocationList
	rest := data
	for {
		block, r := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = r
		if block.Type == "X509 CRL" {
			if crl, err := x509.ParseRevocationList(block.Bytes); err == nil {
				out = append(out, crl)
			}
		}
	}
	if len(out) == 0 {
		if crl, err := x509.ParseRevocationList(data); err == nil {
			out = append(out, crl)
		}
	}
	return out
}
