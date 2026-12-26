// SPDX-License-Identifier: AGPL-3.0-or-later

package profiles

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/prompts"
)

//go:embed builtins/*.json
var builtinProfilesFS embed.FS

var defaultRegistryOnce = sync.OnceValue(func() *Registry {
	reg, err := NewRegistry("")
	if err != nil {
		panic(err)
	}
	return reg
})

func DefaultRegistry() *Registry {
	return defaultRegistryOnce()
}

type Registry struct {
	dir      string
	mu       sync.RWMutex
	builtins map[string]Record
	overlay  func() map[string]Profile
}

func NewRegistry(dir string) (*Registry, error) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("vendor profiles: mkdir %s: %w", dir, err)
		}
	}
	r := &Registry{
		dir:      dir,
		builtins: make(map[string]Record),
	}
	if err := r.loadBuiltins(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Registry) SetOverlay(fn func() map[string]Profile) {
	r.mu.Lock()
	r.overlay = fn
	r.mu.Unlock()
}

func (r *Registry) Schema() string {
	return prompts.VendorProfileSchema()
}

func (r *Registry) loadBuiltins() error {
	entries, err := fs.ReadDir(builtinProfilesFS, "builtins")
	if err != nil {
		return fmt.Errorf("vendor profiles: read builtins: %w", err)
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := fs.ReadFile(builtinProfilesFS, path.Join("builtins", ent.Name()))
		if err != nil {
			return fmt.Errorf("vendor profiles: read %s: %w", ent.Name(), err)
		}
		p, err := ParseStrict(raw)
		if err != nil {
			return fmt.Errorf("vendor profiles: parse builtin %s: %w", ent.Name(), err)
		}
		if errs := Validate(p); len(errs) > 0 {
			return fmt.Errorf("vendor profiles: invalid builtin %s: %s", ent.Name(), strings.Join(errs, "; "))
		}
		r.builtins[p.ID] = Record{
			Profile:  p,
			Layer:    LayerBuiltin,
			LayerNum: LayerNumBuiltin,
		}
	}
	return nil
}

func (r *Registry) mergedRecords() map[string]Record {
	r.mu.RLock()
	merged := make(map[string]Record, len(r.builtins))
	for id, rec := range r.builtins {
		merged[id] = cloneRecord(rec)
	}
	overlayFn := r.overlay
	r.mu.RUnlock()

	if overlayFn != nil {
		for id, p := range overlayFn() {
			if p.ID == "" {
				p.ID = id
			}
			merged[p.ID] = Record{
				Profile:  cloneProfile(p),
				Layer:    LayerBundle,
				LayerNum: LayerNumBundle,
			}
		}
	}

	if r.dir != "" {
		if root, err := os.OpenRoot(r.dir); err == nil {
			defer func() { _ = root.Close() }()
			if ents, err := fs.ReadDir(root.FS(), "."); err == nil {
				for _, ent := range ents {
					if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") || strings.HasPrefix(ent.Name(), ".") {
						continue
					}
					if rec, err := readLocalRecord(root, ent.Name()); err == nil {
						merged[rec.Profile.ID] = rec
					}
				}
			}
		}
	}
	return merged
}

func readLocalRecord(root *os.Root, filename string) (Record, error) {
	raw, err := root.ReadFile(filename)
	if err != nil {
		return Record{}, err
	}
	p, err := ParseStrict(raw)
	if err != nil {
		return Record{}, err
	}
	if errs := Validate(p); len(errs) > 0 {
		return Record{}, fmt.Errorf("%w: %s", ErrValidation, strings.Join(errs, "; "))
	}
	var updated time.Time
	if st, err := root.Stat(filename); err == nil {
		updated = st.ModTime().UTC()
	}
	return Record{
		Profile:   p,
		Layer:     LayerLocal,
		LayerNum:  LayerNumLocal,
		UpdatedAt: updated,
	}, nil
}

func parseLayerFilter(raw string) (layerNum int, ok bool, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return -1, false, nil
	case "0", LayerBuiltin:
		return LayerNumBuiltin, true, nil
	case "1", LayerBundle:
		return LayerNumBundle, true, nil
	case "2", LayerLocal:
		return LayerNumLocal, true, nil
	default:
		return -1, false, fmt.Errorf("%w: invalid layer filter %q (want 0, 1, 2, builtin, bundle, or local)", ErrValidation, raw)
	}
}

func (r *Registry) List(layerFilter string) ([]Summary, error) {
	wantLayer, filterActive, err := parseLayerFilter(layerFilter)
	if err != nil {
		return nil, err
	}
	merged := r.mergedRecords()
	out := make([]Summary, 0, len(merged))
	for _, rec := range merged {
		if filterActive && rec.LayerNum != wantLayer {
			continue
		}
		out = append(out, Summary{
			ID:          rec.Profile.ID,
			Version:     rec.Profile.Version,
			Priority:    rec.Profile.Priority,
			VendorHint:  rec.Profile.VendorHint,
			Description: rec.Profile.Description,
			Layer:       rec.Layer,
			LayerNum:    rec.LayerNum,
			UpdatedAt:   rec.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (r *Registry) ListExportable() []Record {
	merged := r.mergedRecords()
	var out []Record
	for _, rec := range merged {
		if rec.LayerNum == LayerNumBuiltin {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Profile.ID < out[j].Profile.ID })
	return out
}

func (r *Registry) Get(id string) (Record, error) {
	id = strings.TrimSpace(id)
	if !slugRe.MatchString(id) {
		return Record{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	if r.dir != "" {
		if root, err := os.OpenRoot(r.dir); err == nil {
			defer func() { _ = root.Close() }()
			if rec, err := readLocalRecord(root, id+".json"); err == nil {
				return rec, nil
			}
		}
	}
	r.mu.RLock()
	overlayFn := r.overlay
	builtinRec, isBuiltin := r.builtins[id]
	r.mu.RUnlock()

	if overlayFn != nil {
		if p, ok := overlayFn()[id]; ok {
			if p.ID == "" {
				p.ID = id
			}
			return Record{
				Profile:  cloneProfile(p),
				Layer:    LayerBundle,
				LayerNum: LayerNumBundle,
			}, nil
		}
	}
	if isBuiltin {
		return cloneRecord(builtinRec), nil
	}
	return Record{}, fmt.Errorf("%w: %q", ErrNotFound, id)
}

func (r *Registry) Save(p Profile) (Record, error) {
	if r.dir == "" {
		return Record{}, fmt.Errorf("%w: vendor profiles directory is not configured", ErrValidation)
	}
	if p.Schema == "" {
		p.Schema = SchemaURI
	}
	if p.SchemaVersion == 0 {
		p.SchemaVersion = SchemaVersion
	}
	if errs := Validate(p); len(errs) > 0 {
		return Record{}, fmt.Errorf("%w: %s", ErrValidation, strings.Join(errs, "; "))
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return Record{}, err
	}
	raw = append(raw, '\n')

	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = root.Close() }()

	tmpName := ".tmp-" + p.ID + ".json"
	dstName := p.ID + ".json"
	if err := writeAtomicRoot(root, tmpName, dstName, raw); err != nil {
		return Record{}, err
	}
	return Record{
		Profile:   cloneProfile(p),
		Layer:     LayerLocal,
		LayerNum:  LayerNumLocal,
		UpdatedAt: time.Now().UTC(),
	}, nil
}

func (r *Registry) Delete(id string) (DeleteResult, error) {
	id = strings.TrimSpace(id)
	if !slugRe.MatchString(id) {
		return DeleteResult{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	if r.dir != "" {
		if root, err := os.OpenRoot(r.dir); err == nil {
			defer func() { _ = root.Close() }()
			name := id + ".json"
			if _, statErr := root.Stat(name); statErr == nil {
				if err := root.Remove(name); err != nil {
					return DeleteResult{}, err
				}
				res := DeleteResult{Deleted: id}
				if fb, fbErr := r.Get(id); fbErr == nil {
					res.FallbackActive = true
					res.FallbackLayer = fb.Layer
				}
				return res, nil
			}
		}
	}
	r.mu.RLock()
	overlayFn := r.overlay
	_, isBuiltin := r.builtins[id]
	r.mu.RUnlock()

	if overlayFn != nil {
		if _, ok := overlayFn()[id]; ok {
			return DeleteResult{}, fmt.Errorf("%w: %q", ErrBundleReadOnly, id)
		}
	}
	if isBuiltin {
		return DeleteResult{}, fmt.Errorf("%w: %q", ErrBuiltinReadOnly, id)
	}
	return DeleteResult{}, fmt.Errorf("%w: %q", ErrNotFound, id)
}

func (r *Registry) Match(fp Fingerprint) MatchResult {
	merged := r.mergedRecords()
	records := make([]Record, 0, len(merged))
	for _, rec := range merged {
		records = append(records, rec)
	}
	return matchAll(records, fp)
}

func writeAtomicRoot(root *os.Root, tmpName, dstName string, data []byte) error {
	_ = root.Remove(tmpName)
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	if err := root.Rename(tmpName, dstName); err != nil {
		_ = root.Remove(tmpName)
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

func cloneRecord(rec Record) Record {
	return Record{
		Profile:   cloneProfile(rec.Profile),
		Layer:     rec.Layer,
		LayerNum:  rec.LayerNum,
		UpdatedAt: rec.UpdatedAt,
	}
}

func cloneProfile(p Profile) Profile {
	raw, err := json.Marshal(p)
	if err != nil {
		return p
	}
	var out Profile
	if err := json.Unmarshal(raw, &out); err != nil {
		return p
	}
	return out
}
