// SPDX-License-Identifier: AGPL-3.0-or-later

// Package bundle implements Shoal's canonical unextracted .tar.gz content
// bundles (scripts + guidance), SemVer-ordered Layer 1 in-memory overlay index,
// strict SHA-256 + secret-leak validation, and peer HTTP / URL import & export.
package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
	"github.com/mattcburns/shoal/prompts"
)

const (
	SchemaURI      = "shoal://schemas/bundle_manifest.v1.json"
	SchemaVersion  = 1
	maxBundleBytes = 32 << 20 // 32 MiB cap for in-RAM text bundles
)

var (
	ErrNotFound     = errors.New("bundle not found")
	ErrValidation   = errors.New("bundle validation failed")
	ErrIncompatible = errors.New("bundle incompatible with this shoal version")

	bundleSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)
	semverRe     = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)(?:[-+].*)?$`)
)

// Manifest is the root manifest.json inside every Shoal .tar.gz bundle.
type Manifest struct {
	Schema          string          `json:"$schema,omitempty"`
	SchemaVersion   int             `json:"schema_version"`
	ID              string          `json:"id"`
	Version         string          `json:"version"`
	ShoalMinVersion string          `json:"shoal_min_version,omitempty"`
	ExportedAt      time.Time       `json:"exported_at"`
	Description     string          `json:"description,omitempty"`
	Entries         []ManifestEntry `json:"entries"`
}

// ManifestEntry records one script or guidance item and its SHA-256 digest.
type ManifestEntry struct {
	Kind    string `json:"kind"` // script | quirk | runbook
	ID      string `json:"id"`
	Version string `json:"version"`
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
}

// Info describes an installed unextracted bundle in $SHOAL_DATA_DIR/bundles/.
type Info struct {
	ID            string    `json:"id"`
	Version       string    `json:"version"`
	Ref           string    `json:"ref"`
	Filename      string    `json:"filename"`
	ArchiveSHA256 string    `json:"archive_sha256"`
	EntryCount    int       `json:"entry_count"`
	ExportedAt    time.Time `json:"exported_at"`
	Description   string    `json:"description,omitempty"`
}

// ExportOptions configures bundle export.
type ExportOptions struct {
	ID          string
	Version     string
	Description string
	Tags        []string
}

type loadedBundle struct {
	info     Info
	manifest Manifest
	scripts  map[string]scriptEntry
	guidance map[string]guidanceEntry
}

type scriptEntry struct {
	pkg     script.Package
	version string
}

type guidanceEntry struct {
	entry   guidance.Entry
	version string
}

// Store manages unextracted immutable *.tar.gz bundles under dir and serves a
// deterministic SemVer-ordered Layer 1 RAM overlay for scripts and guidance.
type Store struct {
	dir          string
	shoalVersion string
	scripts      *script.Store
	guidance     *guidance.Store
	httpClient   *http.Client

	mu      sync.RWMutex
	bundles map[string]*loadedBundle // ref ("<id>@<version>") -> loadedBundle
	// Precomputed Layer 1 overlays:
	scriptOverlay   map[string]script.Package
	guidanceOverlay map[string]guidance.Entry
}

// NewStore opens or creates an unextracted bundle store under dir and indexes
// all existing *.tar.gz archives into memory.
func NewStore(dir, shoalVersion string, scStore *script.Store, guidStore *guidance.Store) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("bundle store: mkdir %s: %w", dir, err)
		}
	}
	st := &Store{
		dir:             dir,
		shoalVersion:    strings.TrimSpace(shoalVersion),
		scripts:         scStore,
		guidance:        guidStore,
		httpClient:      &http.Client{Timeout: 60 * time.Second},
		bundles:         make(map[string]*loadedBundle),
		scriptOverlay:   make(map[string]script.Package),
		guidanceOverlay: make(map[string]guidance.Entry),
	}
	if dir != "" {
		st.loadAll()
	}
	if scStore != nil {
		scStore.SetOverlay(st.ScriptsOverlay)
	}
	if guidStore != nil {
		guidStore.SetOverlay(st.GuidanceOverlay)
	}
	return st, nil
}

// Schema returns the embedded Draft 2020-12 JSON Schema for bundle_manifest.v1.json.
func (s *Store) Schema() string {
	return prompts.BundleManifestSchema()
}

// ScriptsOverlay returns the merged Layer 1 script packages from all installed bundles.
func (s *Store) ScriptsOverlay() map[string]script.Package {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]script.Package, len(s.scriptOverlay))
	for k, v := range s.scriptOverlay {
		out[k] = v
	}
	return out
}

// GuidanceOverlay returns the merged Layer 1 guidance entries from all installed bundles.
func (s *Store) GuidanceOverlay() map[string]guidance.Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]guidance.Entry, len(s.guidanceOverlay))
	for k, v := range s.guidanceOverlay {
		out[k] = v
	}
	return out
}

// List returns metadata for all installed unextracted bundles.
func (s *Store) List() []Info {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Info, 0, len(s.bundles))
	for _, b := range s.bundles {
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

// Export builds a canonical .tar.gz bundle in memory from the current scripts and
// guidance stores (optionally filtered by tags) and validates no secrets leak.
func (s *Store) Export(opts ExportOptions) ([]byte, Manifest, error) {
	id := strings.TrimSpace(opts.ID)
	if id == "" {
		id = "local-sync"
	}
	if !bundleSlugRe.MatchString(id) {
		return nil, Manifest{}, fmt.Errorf("%w: bundle id %q must match %s", ErrValidation, id, bundleSlugRe.String())
	}
	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = "0.1.0+" + time.Now().UTC().Format("20060102150405")
	}
	if !semverRe.MatchString(ver) {
		return nil, Manifest{}, fmt.Errorf("%w: bundle version %q must be valid SemVer", ErrValidation, ver)
	}

	now := time.Now().UTC()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	var entries []ManifestEntry
	filePayload := make(map[string][]byte)

	if s.scripts != nil {
		for _, pkg := range s.scripts.ListPackages() {
			// Skip unmodified Layer 0 builtins on default export unless explicitly matched by tags.
			if pkg.Layer == script.LayerBuiltin && len(opts.Tags) == 0 {
				continue
			}
			if len(opts.Tags) > 0 && !matchesAnyTag(pkg.Script.Tags, opts.Tags) {
				continue
			}
			if errs := script.Validate(pkg); len(errs) > 0 {
				return nil, Manifest{}, fmt.Errorf("%w: script %s: %s", ErrValidation, pkg.Script.ID, strings.Join(errs, "; "))
			}
			raw, err := json.MarshalIndent(pkg.Script, "", "  ")
			if err != nil {
				return nil, Manifest{}, err
			}
			raw = append(raw, '\n')
			scriptPath := path.Join("scripts", pkg.Script.ID, "script.json")
			filePayload[scriptPath] = raw
			entries = append(entries, ManifestEntry{
				Kind:    "script",
				ID:      pkg.Script.ID,
				Version: pkg.Script.Version,
				Path:    scriptPath,
				SHA256:  sha256Hex(raw),
			})
			for rel, content := range pkg.Files {
				fp := path.Join("scripts", pkg.Script.ID, rel)
				filePayload[fp] = []byte(content)
			}
		}
	}

	if s.guidance != nil {
		for _, e := range s.guidance.ListAll() {
			if len(opts.Tags) > 0 && !matchesAnyTag(e.Tags, opts.Tags) {
				continue
			}
			md := guidance.FormatMarkdown(e)
			if guidance.ContainsSecretLeak(md) {
				return nil, Manifest{}, fmt.Errorf("%w: guidance %q contains potential unredacted secret", ErrValidation, e.ID)
			}
			sub := "quirks"
			if e.Kind == guidance.KindRunbook {
				sub = "runbooks"
			}
			gp := path.Join("knowledge", sub, e.ID+".md")
			raw := []byte(md)
			filePayload[gp] = raw
			entries = append(entries, ManifestEntry{
				Kind:    e.Kind,
				ID:      e.ID,
				Version: "1.0.0",
				Path:    gp,
				SHA256:  sha256Hex(raw),
			})
		}
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	manifest := Manifest{
		Schema:          SchemaURI,
		SchemaVersion:   SchemaVersion,
		ID:              id,
		Version:         ver,
		ShoalMinVersion: s.shoalVersion,
		ExportedAt:      now,
		Description:     strings.TrimSpace(opts.Description),
		Entries:         entries,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, Manifest{}, err
	}
	manifestBytes = append(manifestBytes, '\n')

	if err := writeTarEntry(tw, "manifest.json", manifestBytes, now); err != nil {
		return nil, Manifest{}, err
	}
	paths := make([]string, 0, len(filePayload))
	for p := range filePayload {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := writeTarEntry(tw, p, filePayload[p], now); err != nil {
			return nil, Manifest{}, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, Manifest{}, err
	}
	if err := gw.Close(); err != nil {
		return nil, Manifest{}, err
	}
	return buf.Bytes(), manifest, nil
}

// Import validates a .tar.gz bundle entirely in memory and atomically installs it
// unextracted into $SHOAL_DATA_DIR/bundles/<id>@<version>.tar.gz.
func (s *Store) Import(rawTarGz []byte) (Info, error) {
	if len(rawTarGz) == 0 {
		return Info{}, fmt.Errorf("%w: empty bundle payload", ErrValidation)
	}
	if len(rawTarGz) > maxBundleBytes {
		return Info{}, fmt.Errorf("%w: bundle exceeds %d byte limit", ErrValidation, maxBundleBytes)
	}
	loaded, err := s.parseAndValidate(rawTarGz)
	if err != nil {
		return Info{}, err
	}
	if s.dir != "" {
		dst := filepath.Join(s.dir, loaded.info.Filename)
		tmp, err := os.CreateTemp(s.dir, ".bundle-*.tmp")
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
	s.bundles[loaded.info.Ref] = loaded
	s.rebuildOverlayLocked()
	s.mu.Unlock()
	return loaded.info, nil
}

// ImportURL fetches a .tar.gz bundle over HTTP(S) (e.g. peer /v1/agent/bundles/export
// or an S3/GitHub Release URL) and imports it atomically.
func (s *Store) ImportURL(ctx context.Context, rawURL, bearerToken string) (Info, error) {
	rawURL = strings.TrimSpace(rawURL)
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return Info{}, fmt.Errorf("%w: bundle url must use http:// or https://", ErrValidation)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Info{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	if strings.TrimSpace(bearerToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearerToken))
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return Info{}, fmt.Errorf("bundle fetch %s: %w", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return Info{}, fmt.Errorf("bundle fetch %s returned HTTP %d: %s", rawURL, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBundleBytes+1))
	if err != nil {
		return Info{}, err
	}
	if len(data) > maxBundleBytes {
		return Info{}, fmt.Errorf("%w: remote bundle exceeds %d byte limit", ErrValidation, maxBundleBytes)
	}
	return s.Import(data)
}

// Remove deletes an installed bundle by exact ref ("<id>@<version>") or all versions of "<id>".
func (s *Store) Remove(ref string) ([]string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("%w: empty bundle ref", ErrNotFound)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var removed []string
	for k, b := range s.bundles {
		if k == ref || b.info.ID == ref {
			if s.dir != "" {
				_ = os.Remove(filepath.Join(s.dir, b.info.Filename))
			}
			delete(s.bundles, k)
			removed = append(removed, k)
		}
	}
	if len(removed) == 0 {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, ref)
	}
	sort.Strings(removed)
	s.rebuildOverlayLocked()
	return removed, nil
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
		loaded, err := s.parseAndValidate(raw)
		if err != nil {
			continue
		}
		s.bundles[loaded.info.Ref] = loaded
	}
	s.rebuildOverlayLocked()
}

func (s *Store) parseAndValidate(rawTarGz []byte) (*loadedBundle, error) {
	gr, err := gzip.NewReader(bytes.NewReader(rawTarGz))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid gzip: %v", ErrValidation, err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	files := make(map[string][]byte)
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: corrupt tar: %v", ErrValidation, err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
			return nil, fmt.Errorf("%w: unsafe tar entry path %q", ErrValidation, hdr.Name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBundleBytes))
		if err != nil {
			return nil, fmt.Errorf("%w: read %s: %v", ErrValidation, name, err)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBundleBytes {
			return nil, fmt.Errorf("%w: decompressed bundle exceeds %d bytes", ErrValidation, maxBundleBytes)
		}
		files[name] = data
	}

	manifestRaw, ok := files["manifest.json"]
	if !ok {
		return nil, fmt.Errorf("%w: missing manifest.json", ErrValidation)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(manifestRaw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%w: invalid manifest.json: %v", ErrValidation, err)
	}
	if m.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("%w: unsupported schema_version %d", ErrIncompatible, m.SchemaVersion)
	}
	if !bundleSlugRe.MatchString(m.ID) {
		return nil, fmt.Errorf("%w: invalid bundle id %q", ErrValidation, m.ID)
	}
	if !semverRe.MatchString(m.Version) {
		return nil, fmt.Errorf("%w: invalid bundle version %q", ErrValidation, m.Version)
	}
	if m.ShoalMinVersion != "" && s.shoalVersion != "" && compareSemVer(s.shoalVersion, m.ShoalMinVersion) < 0 {
		return nil, fmt.Errorf("%w: bundle requires shoal >= %s (running %s)", ErrIncompatible, m.ShoalMinVersion, s.shoalVersion)
	}

	scripts := make(map[string]scriptEntry)
	guidEntries := make(map[string]guidanceEntry)

	for _, ent := range m.Entries {
		raw, exists := files[ent.Path]
		if !exists {
			return nil, fmt.Errorf("%w: manifest entry %q not found in archive", ErrValidation, ent.Path)
		}
		if got := sha256Hex(raw); !strings.EqualFold(got, ent.SHA256) {
			return nil, fmt.Errorf("%w: sha256 mismatch for %s (got %s want %s)", ErrValidation, ent.Path, got, ent.SHA256)
		}
		switch ent.Kind {
		case "script":
			sc, err := script.ParseStrict(raw)
			if err != nil {
				return nil, fmt.Errorf("%w: %s: %v", ErrValidation, ent.Path, err)
			}
			prefix := path.Dir(ent.Path) + "/files/"
			compFiles := make(map[string]string)
			for fp, content := range files {
				if strings.HasPrefix(fp, prefix) {
					rel := "files/" + strings.TrimPrefix(fp, prefix)
					compFiles[rel] = string(content)
				}
			}
			pkg := script.Package{
				Script: sc,
				Files:  compFiles,
				Layer:  script.LayerBundle,
			}
			if errs := script.Validate(pkg); len(errs) > 0 {
				return nil, fmt.Errorf("%w: script %s: %s", ErrValidation, sc.ID, strings.Join(errs, "; "))
			}
			ver := ent.Version
			if ver == "" {
				ver = sc.Version
			}
			scripts[sc.ID] = scriptEntry{pkg: pkg, version: ver}

		case guidance.KindQuirk, guidance.KindRunbook:
			text := string(raw)
			if guidance.ContainsSecretLeak(text) {
				return nil, fmt.Errorf("%w: guidance %s contains potential unredacted secret", ErrValidation, ent.Path)
			}
			ge, err := guidance.ParseMarkdown(text)
			if err != nil {
				return nil, fmt.Errorf("%w: parse guidance %s: %v", ErrValidation, ent.Path, err)
			}
			if ge.ID == "" {
				ge.ID = ent.ID
			}
			if ge.Kind == "" {
				ge.Kind = ent.Kind
			}
			guidEntries[ge.ID] = guidanceEntry{entry: ge, version: ent.Version}

		default:
			return nil, fmt.Errorf("%w: unknown manifest entry kind %q", ErrValidation, ent.Kind)
		}
	}

	ref := m.ID + "@" + m.Version
	return &loadedBundle{
		info: Info{
			ID:            m.ID,
			Version:       m.Version,
			Ref:           ref,
			Filename:      ref + ".tar.gz",
			ArchiveSHA256: sha256Hex(rawTarGz),
			EntryCount:    len(m.Entries),
			ExportedAt:    m.ExportedAt,
			Description:   m.Description,
		},
		manifest: m,
		scripts:  scripts,
		guidance: guidEntries,
	}, nil
}

// rebuildOverlayLocked computes the deterministic Layer 1 RAM overlay across all
// installed bundles: for each bundle ID only its highest SemVer version is active;
// across distinct bundle IDs, highest entry SemVer wins (tie-break: exported_at, bundle.id).
func (s *Store) rebuildOverlayLocked() {
	latestByID := make(map[string]*loadedBundle)
	for _, b := range s.bundles {
		prev, ok := latestByID[b.info.ID]
		if !ok || compareSemVer(b.info.Version, prev.info.Version) > 0 ||
			(compareSemVer(b.info.Version, prev.info.Version) == 0 && b.info.ExportedAt.After(prev.info.ExportedAt)) {
			latestByID[b.info.ID] = b
		}
	}

	type scriptCand struct {
		pkg        script.Package
		version    string
		exportedAt time.Time
		bundleID   string
	}
	type guidCand struct {
		entry      guidance.Entry
		version    string
		exportedAt time.Time
		bundleID   string
	}

	bestScripts := make(map[string]scriptCand)
	bestGuid := make(map[string]guidCand)

	for _, b := range latestByID {
		for id, se := range b.scripts {
			c := scriptCand{pkg: se.pkg, version: se.version, exportedAt: b.info.ExportedAt, bundleID: b.info.ID}
			if cur, ok := bestScripts[id]; !ok || beats(c.version, c.exportedAt, c.bundleID, cur.version, cur.exportedAt, cur.bundleID) {
				bestScripts[id] = c
			}
		}
		for id, ge := range b.guidance {
			c := guidCand{entry: ge.entry, version: ge.version, exportedAt: b.info.ExportedAt, bundleID: b.info.ID}
			if cur, ok := bestGuid[id]; !ok || beats(c.version, c.exportedAt, c.bundleID, cur.version, cur.exportedAt, cur.bundleID) {
				bestGuid[id] = c
			}
		}
	}

	s.scriptOverlay = make(map[string]script.Package, len(bestScripts))
	for id, c := range bestScripts {
		s.scriptOverlay[id] = c.pkg
	}
	s.guidanceOverlay = make(map[string]guidance.Entry, len(bestGuid))
	for id, c := range bestGuid {
		s.guidanceOverlay[id] = c.entry
	}
}

func beats(verA string, expA time.Time, idA, verB string, expB time.Time, idB string) bool {
	if cmp := compareSemVer(verA, verB); cmp != 0 {
		return cmp > 0
	}
	if !expA.Equal(expB) {
		return expA.After(expB)
	}
	return idA < idB
}

func compareSemVer(a, b string) int {
	pa := parseSemVer(a)
	pb := parseSemVer(b)
	for i := 0; i < 3; i++ {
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
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	return [3]int{maj, min, pat}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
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

func matchesAnyTag(entryTags, filterTags []string) bool {
	for _, ft := range filterTags {
		ft = strings.ToLower(strings.TrimSpace(ft))
		if ft == "" {
			continue
		}
		for _, et := range entryTags {
			if strings.EqualFold(et, ft) || strings.Contains(strings.ToLower(et), ft) {
				return true
			}
		}
	}
	return false
}
