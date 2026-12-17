// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/prompts"
)

//go:embed seeds/*
var builtinSeedsFS embed.FS

var (
	// ErrNotFound is returned when a script ID does not exist in any layer.
	ErrNotFound = errors.New("script not found")
	// ErrBuiltinReadOnly is returned when attempting to delete a Layer 0 seed script.
	ErrBuiltinReadOnly = errors.New("cannot delete built-in seed script")
	// ErrValidation is returned when a script fails structural or semantic validation.
	ErrValidation = errors.New("script validation failed")
)

// Store manages Layer 0 (embedded built-in seed scripts), Layer 1 (optional
// read-only unextracted bundles), and Layer 2 (local writable $SHOAL_DATA_DIR/scripts/).
type Store struct {
	dir      string
	mu       sync.RWMutex
	builtins map[string]Package
	overlay  func() map[string]Package // Layer 1 read-only bundles
}

// SetOverlay attaches a Layer 1 read-only provider (e.g. unextracted bundle store).
func (s *Store) SetOverlay(fn func() map[string]Package) {
	s.mu.Lock()
	s.overlay = fn
	s.mu.Unlock()
}

// NewStore constructs a script Store. dir may be empty for read-only/in-memory tests.
func NewStore(dir string) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("script store: mkdir %s: %w", dir, err)
		}
	}
	s := &Store{
		dir:      dir,
		builtins: make(map[string]Package),
	}
	if err := s.loadBuiltins(); err != nil {
		return nil, err
	}
	return s, nil
}

// Schema returns the embedded Draft 2020-12 JSON Schema for script.v1.json.
func (s *Store) Schema() string {
	return prompts.ScriptSchema()
}

func (s *Store) loadBuiltins() error {
	entries, err := fs.ReadDir(builtinSeedsFS, "seeds")
	if err != nil {
		return fmt.Errorf("script store: read embedded seeds: %w", err)
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		seedRoot := path.Join("seeds", ent.Name())
		raw, err := fs.ReadFile(builtinSeedsFS, path.Join(seedRoot, "script.json"))
		if err != nil {
			return fmt.Errorf("script store: read builtin %s/script.json: %w", ent.Name(), err)
		}
		sc, err := ParseStrict(raw)
		if err != nil {
			return fmt.Errorf("script store: parse builtin %s: %w", ent.Name(), err)
		}
		files := make(map[string]string)
		filesRoot := path.Join(seedRoot, "files")
		if _, ferr := fs.Stat(builtinSeedsFS, filesRoot); ferr == nil {
			_ = fs.WalkDir(builtinSeedsFS, filesRoot, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil || d.IsDir() {
					return nil
				}
				b, rerr := fs.ReadFile(builtinSeedsFS, p)
				if rerr != nil {
					return rerr
				}
				rel := strings.TrimPrefix(p, seedRoot+"/")
				files[rel] = string(b)
				return nil
			})
		}
		pkg := Package{
			Script: sc,
			Files:  files,
			Layer:  LayerBuiltin,
		}
		if errs := Validate(pkg); len(errs) > 0 {
			return fmt.Errorf("script store: invalid builtin %s: %s", ent.Name(), strings.Join(errs, "; "))
		}
		s.builtins[sc.ID] = pkg
	}
	return nil
}

// List returns summaries of all scripts across Layer 2 (local), Layer 1 (bundle),
// and Layer 0 (builtin), with higher layers overriding lower layers for the same ID.
func (s *Store) List(tagFilter string) []Summary {
	merged := s.mergedPackages()
	tagFilter = strings.ToLower(strings.TrimSpace(tagFilter))
	out := make([]Summary, 0, len(merged))
	for _, pkg := range merged {
		if tagFilter != "" && !hasTag(pkg.Script.Tags, tagFilter) {
			continue
		}
		out = append(out, Summary{
			ID:           pkg.Script.ID,
			Version:      pkg.Script.Version,
			Title:        pkg.Script.Title,
			Description:  pkg.Script.Description,
			Tags:         append([]string(nil), pkg.Script.Tags...),
			Capabilities: pkg.Script.Capabilities,
			StepCount:    len(pkg.Script.Steps),
			FileCount:    len(pkg.Files),
			Layer:        pkg.Layer,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ListPackages returns full merged script packages (used by bundle export).
func (s *Store) ListPackages() []Package {
	merged := s.mergedPackages()
	out := make([]Package, 0, len(merged))
	for _, pkg := range merged {
		out = append(out, pkg)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Script.ID < out[j].Script.ID })
	return out
}

// Match ranks scripts matching a job's hardware fingerprint tags and intent.
func (s *Store) Match(fingerprintTags []string, intent string, limit int) []Summary {
	if limit <= 0 {
		limit = 10
	}
	merged := s.mergedPackages()
	intentWords := strings.Fields(strings.ToLower(intent))
	type scored struct {
		sum   Summary
		score int
	}
	var hits []scored
	for _, pkg := range merged {
		score := 0
		for _, fp := range fingerprintTags {
			if hasTag(pkg.Script.Tags, fp) {
				score += 10
			}
		}
		haystack := strings.ToLower(pkg.Script.ID + " " + pkg.Script.Title + " " + pkg.Script.Description + " " + strings.Join(pkg.Script.Tags, " "))
		for _, w := range intentWords {
			w = strings.Trim(w, ",.;:()[]\"'")
			if len(w) >= 3 && strings.Contains(haystack, w) {
				score += 5
			}
		}
		if score > 0 {
			hits = append(hits, scored{
				sum: Summary{
					ID:           pkg.Script.ID,
					Version:      pkg.Script.Version,
					Title:        pkg.Script.Title,
					Description:  pkg.Script.Description,
					Tags:         append([]string(nil), pkg.Script.Tags...),
					Capabilities: pkg.Script.Capabilities,
					StepCount:    len(pkg.Script.Steps),
					FileCount:    len(pkg.Files),
					Layer:        pkg.Layer,
				},
				score: score,
			})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].sum.ID < hits[j].sum.ID
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Summary, len(hits))
	for i, h := range hits {
		out[i] = h.sum
	}
	return out
}

func (s *Store) mergedPackages() map[string]Package {
	s.mu.RLock()
	merged := make(map[string]Package, len(s.builtins))
	for id, pkg := range s.builtins {
		merged[id] = clonePackage(pkg)
	}
	overlayFn := s.overlay
	s.mu.RUnlock()

	if overlayFn != nil {
		for id, pkg := range overlayFn() {
			pkg.Layer = LayerBundle
			merged[id] = clonePackage(pkg)
		}
	}

	if s.dir != "" {
		if ents, err := os.ReadDir(s.dir); err == nil {
			for _, ent := range ents {
				if !ent.IsDir() {
					continue
				}
				if pkg, err := s.loadLocal(ent.Name()); err == nil {
					merged[pkg.Script.ID] = pkg
				}
			}
		}
	}
	return merged
}

// Get resolves a script package by ID (Layer 2 local > Layer 1 bundle > Layer 0 builtin).
func (s *Store) Get(id string) (Package, error) {
	id = strings.TrimSpace(id)
	if !slugRe.MatchString(id) {
		return Package{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	if s.dir != "" {
		if pkg, err := s.loadLocal(id); err == nil {
			return pkg, nil
		}
	}
	s.mu.RLock()
	overlayFn := s.overlay
	builtinPkg, isBuiltin := s.builtins[id]
	s.mu.RUnlock()

	if overlayFn != nil {
		if pkg, ok := overlayFn()[id]; ok {
			pkg.Layer = LayerBundle
			return clonePackage(pkg), nil
		}
	}
	if isBuiltin {
		return clonePackage(builtinPkg), nil
	}
	return Package{}, fmt.Errorf("%w: %q", ErrNotFound, id)
}

// Save validates and persists a script package into Layer 2 ($SHOAL_DATA_DIR/scripts/<id>/).
func (s *Store) Save(pkg Package) (Package, error) {
	if s.dir == "" {
		return Package{}, fmt.Errorf("%w: script store directory is not configured", ErrValidation)
	}
	if pkg.Script.Schema == "" {
		pkg.Script.Schema = SchemaURI
	}
	if pkg.Script.SchemaVersion == 0 {
		pkg.Script.SchemaVersion = SchemaVersion
	}
	// Populate files_sha256 automatically when companion files are supplied.
	if len(pkg.Files) > 0 {
		if pkg.Script.FilesSHA256 == nil {
			pkg.Script.FilesSHA256 = make(map[string]string, len(pkg.Files))
		}
		for rel, content := range pkg.Files {
			if isSafeCompanionPath(rel) {
				sum := sha256.Sum256([]byte(content))
				pkg.Script.FilesSHA256[rel] = hex.EncodeToString(sum[:])
			}
		}
	}
	if errs := Validate(pkg); len(errs) > 0 {
		return Package{}, fmt.Errorf("%w: %s", ErrValidation, strings.Join(errs, "; "))
	}

	targetDir := filepath.Join(s.dir, pkg.Script.ID)
	tmpDir := filepath.Join(s.dir, ".tmp-"+pkg.Script.ID)
	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return Package{}, err
	}
	raw, err := json.MarshalIndent(pkg.Script, "", "  ")
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return Package{}, err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "script.json"), append(raw, '\n'), 0o644); err != nil {
		_ = os.RemoveAll(tmpDir)
		return Package{}, err
	}
	for rel, content := range pkg.Files {
		dst := filepath.Join(tmpDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			_ = os.RemoveAll(tmpDir)
			return Package{}, err
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			_ = os.RemoveAll(tmpDir)
			return Package{}, err
		}
	}
	_ = os.RemoveAll(targetDir)
	if err := os.Rename(tmpDir, targetDir); err != nil {
		_ = os.RemoveAll(tmpDir)
		return Package{}, err
	}
	pkg.Layer = LayerLocal
	pkg.UpdatedAt = time.Now().UTC()
	return pkg, nil
}

// Delete removes a Layer 2 local script override. Built-in Layer 0 scripts cannot be deleted.
func (s *Store) Delete(id string) error {
	id = strings.TrimSpace(id)
	if !slugRe.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	if s.dir != "" {
		targetDir := filepath.Join(s.dir, id)
		if _, err := os.Stat(targetDir); err == nil {
			return os.RemoveAll(targetDir)
		}
	}
	s.mu.RLock()
	_, isBuiltin := s.builtins[id]
	s.mu.RUnlock()
	if isBuiltin {
		return fmt.Errorf("%w: %q", ErrBuiltinReadOnly, id)
	}
	return fmt.Errorf("%w: %q", ErrNotFound, id)
}

func (s *Store) loadLocal(id string) (Package, error) {
	root := filepath.Join(s.dir, id)
	raw, err := os.ReadFile(filepath.Join(root, "script.json"))
	if err != nil {
		return Package{}, err
	}
	st, _ := os.Stat(filepath.Join(root, "script.json"))
	sc, err := ParseStrict(raw)
	if err != nil {
		return Package{}, err
	}
	files := make(map[string]string)
	filesDir := filepath.Join(root, "files")
	if _, ferr := os.Stat(filesDir); ferr == nil {
		_ = filepath.WalkDir(filesDir, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			files[filepath.ToSlash(rel)] = string(b)
			return nil
		})
	}
	var updated time.Time
	if st != nil {
		updated = st.ModTime().UTC()
	}
	return Package{
		Script:    sc,
		Files:     files,
		Layer:     LayerLocal,
		UpdatedAt: updated,
	}, nil
}

func clonePackage(p Package) Package {
	out := p
	if p.Files != nil {
		out.Files = make(map[string]string, len(p.Files))
		for k, v := range p.Files {
			out.Files[k] = v
		}
	}
	return out
}

func hasTag(tags []string, needle string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, needle) || strings.Contains(strings.ToLower(t), needle) {
			return true
		}
	}
	return false
}
