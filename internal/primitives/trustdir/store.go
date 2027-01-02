// SPDX-License-Identifier: AGPL-3.0-or-later

package trustdir

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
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

var certSubdirs = []string{
	"tpm-cas",
	"secure-boot",
	"amd-sev",
	"intel-tdx",
	"nvidia-cc",
	"tdisp",
	"bmc-cas",
}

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

type trustSnapshot struct {
	material Material
	policies map[string]Policy
	certN    int
	policyN  int
	sig      string
}

type Store struct {
	dir  string
	mu   sync.RWMutex
	snap trustSnapshot
}

type tcbFile struct {
	AMDMinTCB        json.RawMessage `json:"amd_min_tcb,omitempty"`
	IntelTCBInfo     json.RawMessage `json:"intel_tcb_info,omitempty"`
	IntelQEIdentity  json.RawMessage `json:"intel_qe_identity,omitempty"`
	NVIDIAGolden     json.RawMessage `json:"nvidia_golden,omitempty"`
	SecureBootGolden json.RawMessage `json:"secure_boot_golden,omitempty"`
}

func emptyMaterial() Material {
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

func emptySnapshot() trustSnapshot {
	return trustSnapshot{
		material: emptyMaterial(),
		policies: make(map[string]Policy),
	}
}

func clonePolicy(p Policy) Policy {
	p.ExpectedPCRs = maps.Clone(p.ExpectedPCRs)
	p.AllowedEKVendors = slices.Clone(p.AllowedEKVendors)
	return p
}

func Load(dir string) (*Store, error) {
	trimmed := strings.TrimSpace(dir)
	st := &Store{
		dir:  trimmed,
		snap: emptySnapshot(),
	}
	if trimmed == "" {
		return st, nil
	}
	if err := os.MkdirAll(trimmed, 0o750); err != nil {
		return nil, fmt.Errorf("trust dir: mkdir %s: %w", trimmed, err)
	}
	snap, err := loadSnapshot(trimmed)
	if err != nil {
		return nil, err
	}
	st.snap = snap
	return st, nil
}

func (s *Store) Reload() error {
	if s == nil || s.dir == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, err := loadSnapshot(s.dir)
	if err != nil {
		return err
	}
	s.snap = snap
	return nil
}

func (s *Store) refreshIfChanged() {
	if s == nil || s.dir == "" {
		return
	}
	sig, err := dirFingerprint(s.dir)
	if err != nil {
		return
	}
	s.mu.RLock()
	unchanged := sig == s.snap.sig
	s.mu.RUnlock()
	if unchanged {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sig == s.snap.sig {
		return
	}
	snap, err := loadSnapshot(s.dir)
	if err != nil {
		return
	}
	s.snap = snap
}

func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

func (s *Store) Material() Material {
	if s == nil {
		return emptyMaterial()
	}
	s.refreshIfChanged()
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap.material
}

func (s *Store) CertCount() int {
	if s == nil {
		return 0
	}
	s.refreshIfChanged()
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap.certN
}

func (s *Store) PolicyCount() int {
	if s == nil {
		return 0
	}
	s.refreshIfChanged()
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap.policyN
}

func (s *Store) GetPolicy(id string) (Policy, error) {
	if s == nil {
		return Policy{}, fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	s.refreshIfChanged()
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.snap.policies[strings.TrimSpace(id)]
	if !ok {
		return Policy{}, fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	return clonePolicy(p), nil
}

func (s *Store) ListPolicies() []Policy {
	if s == nil {
		return nil
	}
	s.refreshIfChanged()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Policy, 0, len(s.snap.policies))
	for _, p := range s.snap.policies {
		out = append(out, clonePolicy(p))
	}
	return out
}

func loadSnapshot(dir string) (trustSnapshot, error) {
	sig, err := dirFingerprint(dir)
	if err != nil {
		return trustSnapshot{}, fmt.Errorf("trust dir: fingerprint %s: %w", dir, err)
	}
	snap := emptySnapshot()
	snap.sig = sig
	if err := snap.loadCerts(dir, "tpm-cas", snap.material.TPMCAs); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadCerts(dir, "secure-boot", snap.material.SecureBoot); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadCerts(dir, "amd-sev", snap.material.AMDSEV); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadCerts(dir, "intel-tdx", snap.material.IntelTDX); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadCRLs(dir, "intel-tdx"); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadCerts(dir, "nvidia-cc", snap.material.NVIDIACC); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadCerts(dir, "tdisp", snap.material.TDISP); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadCerts(dir, "bmc-cas", snap.material.BMCCAs); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadPolicies(dir); err != nil {
		return trustSnapshot{}, err
	}
	if err := snap.loadTCB(dir); err != nil {
		return trustSnapshot{}, err
	}
	return snap, nil
}

func dirFingerprint(dir string) (string, error) {
	h := sha256.New()
	hashFile := func(rel, full string) error {
		raw, err := os.ReadFile(full)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", rel, len(raw))
		_, _ = h.Write(raw)
		_, _ = h.Write([]byte{0})
		return nil
	}
	subdirs := append(slices.Clone(certSubdirs), "policies")
	for _, sub := range subdirs {
		subDir := filepath.Join(dir, sub)
		ents, err := os.ReadDir(subDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", err
		}
		names := make([]string, 0, len(ents))
		for _, ent := range ents {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			lower := strings.ToLower(name)
			switch sub {
			case "policies":
				if !strings.HasSuffix(lower, ".json") {
					continue
				}
			case "intel-tdx":
				if !strings.HasSuffix(lower, ".pem") && !strings.HasSuffix(lower, ".crt") && !strings.HasSuffix(lower, ".crl") {
					continue
				}
			default:
				if !strings.HasSuffix(lower, ".pem") && !strings.HasSuffix(lower, ".crt") {
					continue
				}
			}
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if err := hashFile(sub+"/"+name, filepath.Join(subDir, name)); err != nil {
				return "", err
			}
		}
	}
	if err := hashFile("tcb.json", filepath.Join(dir, "tcb.json")); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *trustSnapshot) loadCerts(root, sub string, pool *x509.CertPool) error {
	dir := filepath.Join(root, sub)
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

func (s *trustSnapshot) loadCRLs(root, sub string) error {
	dir := filepath.Join(root, sub)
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

func (s *trustSnapshot) loadPolicies(root string) error {
	dir := filepath.Join(root, "policies")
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

func (s *trustSnapshot) loadTCB(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, "tcb.json"))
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
