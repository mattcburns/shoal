// SPDX-License-Identifier: AGPL-3.0-or-later

package trustbundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/prompts"
)

var (
	slugRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)
	semverRe = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:[-+].*)?$`)

	validCategories = map[string]bool{
		CategoryTPMCAs:     true,
		CategoryAMDSEV:     true,
		CategoryIntelTDX:   true,
		CategoryNVIDIACC:   true,
		CategoryTDISP:      true,
		CategorySecureBoot: true,
	}
)

type parsedBundle struct {
	info     Info
	manifest Manifest
	files    map[string][]byte
	raw      []byte
}

type Store struct {
	dir     string
	mu      sync.RWMutex
	bundles map[string]*parsedBundle
	overlay func() map[string][]byte
}

func NewStore(dir string) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("trustbundle store: mkdir %s: %w", dir, err)
		}
	}
	st := &Store{
		dir:     dir,
		bundles: make(map[string]*parsedBundle),
	}
	if dir != "" {
		st.loadAll()
	}
	return st, nil
}

func (s *Store) Schema() string {
	return prompts.TrustBundleSchema()
}

func (s *Store) List() []Info {
	effective := s.effectiveBundles()
	out := make([]Info, 0, len(effective))
	for _, b := range effective {
		out = append(out, b.info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return compareSemVer(out[i].Version, out[j].Version) > 0
	})
	return out
}

func (s *Store) Get(idOrRef string) (BundleRecord, error) {
	b, err := s.lookup(idOrRef)
	if err != nil {
		return BundleRecord{}, err
	}
	return BundleRecord{
		Info:     b.info,
		Manifest: b.manifest,
	}, nil
}

func (s *Store) ExportTarGz(idOrRef string) ([]byte, Info, error) {
	b, err := s.lookup(idOrRef)
	if err != nil {
		return nil, Info{}, err
	}
	out := make([]byte, len(b.raw))
	copy(out, b.raw)
	return out, b.info, nil
}

func (s *Store) ImportTarGz(rawTarGz []byte) (Info, error) {
	if len(rawTarGz) == 0 {
		return Info{}, fmt.Errorf("%w: empty trust bundle payload", ErrValidation)
	}
	if len(rawTarGz) > maxBundleBytes {
		return Info{}, fmt.Errorf("%w: trust bundle exceeds %d byte limit", ErrValidation, maxBundleBytes)
	}
	parsed, _, _, err := parseAndValidate(rawTarGz, LayerLocal)
	if err != nil {
		return Info{}, err
	}
	if s.dir != "" {
		dst := filepath.Join(s.dir, parsed.info.Filename)
		tmp, err := os.CreateTemp(s.dir, ".trustbundle-*.tmp")
		if err != nil {
			return Info{}, err
		}
		tmpName := tmp.Name()
		if _, err := tmp.Write(rawTarGz); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return Info{}, err
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return Info{}, err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpName)
			return Info{}, err
		}
		if err := os.Rename(tmpName, dst); err != nil {
			_ = os.Remove(tmpName)
			return Info{}, err
		}
	}
	s.mu.Lock()
	s.bundles[parsed.info.Ref] = parsed
	s.mu.Unlock()
	return parsed.info, nil
}

func (s *Store) PutJSON(input PutInput) (Info, error) {
	raw, err := BuildTarGz(input)
	if err != nil {
		return Info{}, err
	}
	return s.ImportTarGz(raw)
}

func BuildTarGz(input PutInput) ([]byte, error) {
	id := strings.TrimSpace(input.ID)
	if !slugRe.MatchString(id) {
		return nil, fmt.Errorf("%w: id %q must match %s", ErrValidation, id, slugRe.String())
	}
	ver := strings.TrimSpace(input.Version)
	if ver == "" {
		ver = "1.0.0"
	}
	if !semverRe.MatchString(ver) {
		return nil, fmt.Errorf("%w: version %q must be valid SemVer", ErrValidation, ver)
	}
	now := time.Now().UTC()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	var entries []ManifestEntry
	fileData := make(map[string][]byte, len(input.Files))
	for _, f := range input.Files {
		cat := strings.TrimSpace(f.Category)
		if !validCategories[cat] {
			return nil, fmt.Errorf("%w: invalid category %q", ErrValidation, cat)
		}
		cleanPath := path.Clean(strings.TrimPrefix(strings.TrimSpace(f.Path), "./"))
		if cleanPath == "." || strings.HasPrefix(cleanPath, "/") || strings.Contains(cleanPath, "..") {
			return nil, fmt.Errorf("%w: invalid file path %q", ErrValidation, f.Path)
		}
		if !strings.HasPrefix(cleanPath, cat+"/") {
			cleanPath = path.Join(cat, cleanPath)
		}
		var data []byte
		if f.ContentBase64 != "" {
			dec, err := base64.StdEncoding.DecodeString(f.ContentBase64)
			if err != nil {
				return nil, fmt.Errorf("%w: decode base64 for %s: %w", ErrValidation, cleanPath, err)
			}
			data = dec
		} else {
			data = []byte(f.Content)
		}
		fileData[cleanPath] = data
		entries = append(entries, ManifestEntry{
			Category: cat,
			Path:     cleanPath,
			SHA256:   sha256Hex(data),
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	manifest := Manifest{
		Schema:        SchemaURI,
		SchemaVersion: SchemaVersion,
		ID:            id,
		Version:       ver,
		Description:   strings.TrimSpace(input.Description),
		ExportedAt:    now,
		Entries:       entries,
	}
	mRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	mRaw = append(mRaw, '\n')
	if err := writeTarEntry(tw, "manifest.json", mRaw, now); err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(fileData))
	for p := range fileData {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := writeTarEntry(tw, p, fileData[p], now); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Store) VerifyTarGz(rawTarGz []byte) VerifyResult {
	parsed, certs, jsons, err := parseAndValidate(rawTarGz, LayerLocal)
	if err != nil {
		return VerifyResult{
			Valid:  false,
			Errors: []string{err.Error()},
		}
	}
	return VerifyResult{
		Valid:         true,
		ID:            parsed.info.ID,
		Version:       parsed.info.Version,
		ArchiveSHA256: parsed.info.ArchiveSHA256,
		EntryCount:    parsed.info.EntryCount,
		CertCount:     certs,
		JSONCount:     jsons,
	}
}

func (s *Store) VerifyID(idOrRef string) (VerifyResult, error) {
	b, err := s.lookup(idOrRef)
	if err != nil {
		return VerifyResult{}, err
	}
	return s.VerifyTarGz(b.raw), nil
}

func (s *Store) Delete(idOrRef string) ([]string, error) {
	idOrRef = strings.TrimSpace(idOrRef)
	if idOrRef == "" {
		return nil, fmt.Errorf("%w: empty id", ErrNotFound)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var removed []string
	for k, b := range s.bundles {
		if k == idOrRef || b.info.ID == idOrRef {
			if s.dir != "" {
				_ = os.Remove(filepath.Join(s.dir, b.info.Filename))
			}
			delete(s.bundles, k)
			removed = append(removed, k)
		}
	}
	if len(removed) == 0 {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, idOrRef)
	}
	sort.Strings(removed)
	return removed, nil
}

func (s *Store) ActiveTrustMaterial(bundleID string) (TrustMaterial, error) {
	mat := TrustMaterial{
		TPMCAs:     x509.NewCertPool(),
		AMDSEV:     x509.NewCertPool(),
		IntelTDX:   x509.NewCertPool(),
		NVIDIACC:   x509.NewCertPool(),
		TDISP:      x509.NewCertPool(),
		SecureBoot: x509.NewCertPool(),
	}
	var targets []*parsedBundle
	if strings.TrimSpace(bundleID) != "" {
		b, err := s.lookup(bundleID)
		if err != nil {
			return TrustMaterial{}, err
		}
		targets = []*parsedBundle{b}
	} else {
		targets = s.effectiveBundles()
	}
	sort.Slice(targets, func(i, j int) bool {
		return targets[i].info.ID < targets[j].info.ID
	})
	for _, b := range targets {
		mat.BundleIDs = append(mat.BundleIDs, b.info.Ref)
		for _, ent := range b.manifest.Entries {
			data := b.files[ent.Path]
			if len(data) == 0 {
				continue
			}
			switch ent.Category {
			case CategoryTPMCAs:
				appendPEMCerts(mat.TPMCAs, data)
			case CategoryAMDSEV:
				if strings.HasSuffix(strings.ToLower(ent.Path), ".json") {
					mat.AMDMinTCB = append(json.RawMessage(nil), data...)
				} else {
					appendPEMCerts(mat.AMDSEV, data)
				}
			case CategoryIntelTDX:
				lower := strings.ToLower(path.Base(ent.Path))
				switch {
				case strings.Contains(lower, "tcb") && strings.HasSuffix(lower, ".json"):
					mat.IntelTCBInfo = append(json.RawMessage(nil), data...)
				case strings.Contains(lower, "qe") && strings.HasSuffix(lower, ".json"):
					mat.IntelQEIdentity = append(json.RawMessage(nil), data...)
				case strings.HasSuffix(lower, ".crl") || strings.Contains(lower, "crl"):
					mat.IntelPCKCRLs = append(mat.IntelPCKCRLs, parsePEMOrDERCRLs(data)...)
				default:
					appendPEMCerts(mat.IntelTDX, data)
					mat.IntelPCKCRLs = append(mat.IntelPCKCRLs, parsePEMCRLs(data)...)
				}
			case CategoryNVIDIACC:
				if strings.HasSuffix(strings.ToLower(ent.Path), ".json") {
					mat.NVIDIAGolden = append(json.RawMessage(nil), data...)
				} else {
					appendPEMCerts(mat.NVIDIACC, data)
				}
			case CategoryTDISP:
				appendPEMCerts(mat.TDISP, data)
			case CategorySecureBoot:
				if strings.HasSuffix(strings.ToLower(ent.Path), ".json") {
					mat.SecureBootGolden = append(json.RawMessage(nil), data...)
				} else {
					appendPEMCerts(mat.SecureBoot, data)
				}
			}
		}
	}
	return mat, nil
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
	return out
}

func parsePEMOrDERCRLs(data []byte) []*x509.RevocationList {
	out := parsePEMCRLs(data)
	if len(out) == 0 {
		if crl, err := x509.ParseRevocationList(data); err == nil {
			out = append(out, crl)
		}
	}
	return out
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
	if added == 0 {
		if cert, err := x509.ParseCertificate(data); err == nil {
			pool.AddCert(cert)
			added++
		}
	}
	return added
}

func (s *Store) loadAll() {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".tar.gz") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, ent.Name()))
		if err != nil {
			continue
		}
		parsed, _, _, err := parseAndValidate(raw, LayerLocal)
		if err != nil {
			continue
		}
		s.bundles[parsed.info.Ref] = parsed
	}
}

func (s *Store) effectiveBundles() []*parsedBundle {
	s.mu.RLock()
	overlayFn := s.overlay
	localCopy := make(map[string]*parsedBundle, len(s.bundles))
	maps.Copy(localCopy, s.bundles)
	s.mu.RUnlock()

	latestByID := make(map[string]*parsedBundle)
	if overlayFn != nil {
		for _, raw := range overlayFn() {
			if parsed, _, _, err := parseAndValidate(raw, LayerBundle); err == nil {
				prev, ok := latestByID[parsed.info.ID]
				if !ok || compareSemVer(parsed.info.Version, prev.info.Version) > 0 {
					latestByID[parsed.info.ID] = parsed
				}
			}
		}
	}
	for _, b := range localCopy {
		prev, ok := latestByID[b.info.ID]
		if !ok || prev.info.Layer != LayerLocal || compareSemVer(b.info.Version, prev.info.Version) > 0 ||
			(compareSemVer(b.info.Version, prev.info.Version) == 0 && b.info.ExportedAt.After(prev.info.ExportedAt)) {
			latestByID[b.info.ID] = b
		}
	}
	out := make([]*parsedBundle, 0, len(latestByID))
	for _, b := range latestByID {
		out = append(out, b)
	}
	return out
}

func (s *Store) lookup(idOrRef string) (*parsedBundle, error) {
	idOrRef = strings.TrimSpace(idOrRef)
	if idOrRef == "" {
		return nil, fmt.Errorf("%w: empty id", ErrNotFound)
	}
	s.mu.RLock()
	if b, ok := s.bundles[idOrRef]; ok {
		s.mu.RUnlock()
		return b, nil
	}
	s.mu.RUnlock()
	for _, b := range s.effectiveBundles() {
		if b.info.Ref == idOrRef || b.info.ID == idOrRef {
			return b, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrNotFound, idOrRef)
}

func parseAndValidate(rawTarGz []byte, layer string) (bundle *parsedBundle, certCount, jsonCount int, err error) {
	gr, err := gzip.NewReader(bytes.NewReader(rawTarGz))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: invalid gzip: %w", ErrValidation, err)
	}
	defer func() { _ = gr.Close() }()

	tr := tar.NewReader(gr)
	files := make(map[string][]byte)
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, 0, fmt.Errorf("%w: corrupt tar: %w", ErrValidation, err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
			return nil, 0, 0, fmt.Errorf("%w: unsafe tar entry path %q", ErrValidation, hdr.Name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBundleBytes))
		if err != nil {
			return nil, 0, 0, fmt.Errorf("%w: read %s: %w", ErrValidation, name, err)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBundleBytes {
			return nil, 0, 0, fmt.Errorf("%w: decompressed trust bundle exceeds %d bytes", ErrValidation, maxBundleBytes)
		}
		files[name] = data
	}
	if _, err := io.Copy(io.Discard, io.LimitReader(gr, 4096)); err != nil {
		return nil, 0, 0, fmt.Errorf("%w: corrupt gzip trailer: %w", ErrValidation, err)
	}

	mRaw, ok := files["manifest.json"]
	if !ok {
		return nil, 0, 0, fmt.Errorf("%w: missing manifest.json", ErrValidation)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(mRaw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, 0, 0, fmt.Errorf("%w: invalid manifest.json: %w", ErrValidation, err)
	}
	if m.Schema != "" && m.Schema != SchemaURI {
		return nil, 0, 0, fmt.Errorf("%w: $schema must be %q", ErrValidation, SchemaURI)
	}
	if m.SchemaVersion != SchemaVersion {
		return nil, 0, 0, fmt.Errorf("%w: unsupported schema_version %d", ErrValidation, m.SchemaVersion)
	}
	if !slugRe.MatchString(m.ID) {
		return nil, 0, 0, fmt.Errorf("%w: invalid id %q", ErrValidation, m.ID)
	}
	if !semverRe.MatchString(m.Version) {
		return nil, 0, 0, fmt.Errorf("%w: invalid version %q", ErrValidation, m.Version)
	}

	catSet := make(map[string]bool)
	certCount = 0
	jsonCount = 0
	for _, ent := range m.Entries {
		if !validCategories[ent.Category] {
			return nil, 0, 0, fmt.Errorf("%w: invalid category %q", ErrValidation, ent.Category)
		}
		if strings.HasPrefix(ent.Path, "/") || strings.Contains(ent.Path, "..") {
			return nil, 0, 0, fmt.Errorf("%w: unsafe entry path %q", ErrValidation, ent.Path)
		}
		data, exists := files[ent.Path]
		if !exists {
			return nil, 0, 0, fmt.Errorf("%w: manifest entry %q missing from archive", ErrValidation, ent.Path)
		}
		if got := sha256Hex(data); !strings.EqualFold(got, ent.SHA256) {
			return nil, 0, 0, fmt.Errorf("%w: sha256 mismatch for %s (got %s want %s)", ErrValidation, ent.Path, got, ent.SHA256)
		}
		catSet[ent.Category] = true
		lower := strings.ToLower(ent.Path)
		switch {
		case strings.HasSuffix(lower, ".json"):
			var v any
			if err := json.Unmarshal(data, &v); err != nil {
				return nil, 0, 0, fmt.Errorf("%w: invalid json %s: %w", ErrValidation, ent.Path, err)
			}
			jsonCount++
		case strings.HasSuffix(lower, ".crl"):
			if len(parsePEMOrDERCRLs(data)) == 0 {
				return nil, 0, 0, fmt.Errorf("%w: no valid X.509 CRL in %s", ErrValidation, ent.Path)
			}
			certCount++
		case strings.HasSuffix(lower, ".pem"), strings.HasSuffix(lower, ".crt"), strings.HasSuffix(lower, ".cer"), strings.HasSuffix(lower, ".der"):
			pool := x509.NewCertPool()
			if appendPEMCerts(pool, data) == 0 && len(parsePEMCRLs(data)) == 0 {
				return nil, 0, 0, fmt.Errorf("%w: no valid X.509 certificate in %s", ErrValidation, ent.Path)
			}
			certCount++
		}
	}

	cats := make([]string, 0, len(catSet))
	for c := range catSet {
		cats = append(cats, c)
	}
	slices.Sort(cats)
	ref := m.ID + "@" + m.Version
	rawCopy := make([]byte, len(rawTarGz))
	copy(rawCopy, rawTarGz)
	return &parsedBundle{
		info: Info{
			ID:            m.ID,
			Version:       m.Version,
			Ref:           ref,
			Filename:      ref + ".tar.gz",
			ArchiveSHA256: sha256Hex(rawTarGz),
			EntryCount:    len(m.Entries),
			Categories:    cats,
			ExportedAt:    m.ExportedAt,
			Description:   m.Description,
			Layer:         layer,
		},
		manifest: m,
		files:    files,
		raw:      rawCopy,
	}, certCount, jsonCount, nil
}

func writeTarEntry(tw *tar.Writer, name string, data []byte, modTime time.Time) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    0o644,
		Size:    int64(len(data)),
		ModTime: modTime,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func compareSemVer(a, b string) int {
	pa := parseSemVer(a)
	pb := parseSemVer(b)
	for i := range 3 {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func parseSemVer(v string) [3]int {
	m := semverRe.FindStringSubmatch(strings.TrimPrefix(strings.TrimSpace(v), "v"))
	if len(m) < 4 {
		return [3]int{}
	}
	maj, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	return [3]int{maj, minor, pat}
}
