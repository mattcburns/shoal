// SPDX-License-Identifier: AGPL-3.0-or-later

// Package blobstore manages content-addressed artifacts on disk, ephemeral
// RAM-only secret blobs, singleflight remote URL pulls, ISO directory indexing,
// and capability-scoped HTTP exposures for BMC Virtual Media / SimpleUpdate.
package blobstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	// ErrBlobPinned is returned when attempting to evict a blob pinned by an active job.
	ErrBlobPinned = errors.New("blobstore: blob is pinned by an active job")
	// ErrNotEvictable is returned when attempting to evict an operator-managed local ISO.
	ErrNotEvictable = errors.New("blobstore: local SHOAL_ISO_DIR files cannot be evicted via API")
	// ErrHostNotAllowed is returned when a remote URL violates SHOAL_ARTIFACT_ALLOWED_HOSTS.
	ErrHostNotAllowed = errors.New("blobstore: remote host not in SHOAL_ARTIFACT_ALLOWED_HOSTS")
)

// Meta describes a stored or referenced blob (safe to serialize in JSON/events).
type Meta struct {
	ID           string            `json:"blob_id"`
	Filename     string            `json:"filename"`
	SHA256       string            `json:"sha256,omitempty"`
	SizeBytes    int64             `json:"size_bytes"`
	EphemeralRAM bool              `json:"ephemeral_ram,omitempty"`
	Source       string            `json:"source"` // "inline", "local_iso", "http", "oci"
	Labels       map[string]string `json:"labels,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	LastUsedAt   time.Time         `json:"last_used_at,omitempty"`
	JobID        string            `json:"job_id,omitempty"`
}

// PutRequest stores inline text/binary content in CAS or ephemeral RAM.
type PutRequest struct {
	JobID           string
	Filename        string
	Data            []byte
	Secret          bool              // forces EphemeralRAM=true (never written to disk)
	TemplateSecrets map[string]string // optional {{secret:key}} replacements applied server-side
}

// FetchRequest resolves a local SHOAL_ISO_DIR file or downloads an http(s):// URL.
type FetchRequest struct {
	JobID          string
	Source         string // filename in ISODir or http(s):// URL
	ExpectedSHA256 string
	Filename       string
}

// Exposure maps an unguessable HTTP token path (/iso/blobs/<token>/<filename>) to a blob.
type Exposure struct {
	Token     string    `json:"token"`
	RelPath   string    `json:"rel_path"` // "blobs/<token>/<filename>"
	BlobID    string    `json:"blob_id"`
	Filename  string    `json:"filename"`
	JobID     string    `json:"job_id"`
	CreatedAt time.Time `json:"created_at"`
}

// ResolvedSource describes how VirtualISO or HTTP handlers read a blob's bytes.
type ResolvedSource struct {
	Meta     Meta
	DiskPath string // non-empty for CAS or local_iso files (zero-copy File.ReadAt)
	RAMData  []byte // non-nil for EphemeralRAM secret blobs
}

type ramEntry struct {
	meta Meta
	data []byte
}

type localRef struct {
	meta     Meta
	diskPath string
}

type inflightPull struct {
	done chan struct{}
	meta Meta
	err  error
}

// Store manages durable CAS blobs, local ISO references, and ephemeral RAM secret blobs.
type Store struct {
	dir           string
	isoDir        string
	httpClient    *http.Client
	maxCacheBytes int64
	allowedHosts  []string
	authUser      string
	authPass      string
	bearerToken   string

	mu        sync.RWMutex
	casMeta   map[string]Meta                // "sha256:<hex>" -> Meta
	localRefs map[string]localRef            // "local:<name>" -> localRef
	ramBlobs  map[string]ramEntry            // "ram:<id>" -> ramEntry
	exposures map[string]Exposure            // token -> Exposure
	pins      map[string]map[string]struct{} // blobID -> set[jobID]
	inflight  map[string]*inflightPull
}

// Options configures Store.
type Options struct {
	Dir           string
	ISODir        string
	HTTPClient    *http.Client
	MaxCacheBytes int64
	AllowedHosts  []string
	Username      string
	Password      string
	BearerToken   string
	CAFile        string
}

// New opens or initializes a blob Store. When opts.Dir is empty, only RAM and local_iso work.
func New(opts Options) (*Store, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir != "" {
		if err := os.MkdirAll(filepath.Join(dir, "sha256"), 0o700); err != nil {
			return nil, fmt.Errorf("blobstore: mkdir: %w", err)
		}
	}
	hc := opts.HTTPClient
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if caFile := strings.TrimSpace(opts.CAFile); caFile != "" {
			pemBytes, err := os.ReadFile(caFile)
			if err != nil {
				return nil, fmt.Errorf("blobstore: read ca file: %w", err)
			}
			pool, _ := x509.SystemCertPool()
			if pool == nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pemBytes) {
				return nil, fmt.Errorf("blobstore: invalid PEM in %s", caFile)
			}
			tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		}
		hc = &http.Client{Transport: tr, Timeout: 30 * time.Minute}
	}
	var hosts []string
	for _, h := range opts.AllowedHosts {
		if sh := strings.ToLower(strings.TrimSpace(h)); sh != "" {
			hosts = append(hosts, sh)
		}
	}
	s := &Store{
		dir:           dir,
		isoDir:        strings.TrimSpace(opts.ISODir),
		httpClient:    hc,
		maxCacheBytes: opts.MaxCacheBytes,
		allowedHosts:  hosts,
		authUser:      opts.Username,
		authPass:      opts.Password,
		bearerToken:   opts.BearerToken,
		casMeta:       make(map[string]Meta),
		localRefs:     make(map[string]localRef),
		ramBlobs:      make(map[string]ramEntry),
		exposures:     make(map[string]Exposure),
		pins:          make(map[string]map[string]struct{}),
		inflight:      make(map[string]*inflightPull),
	}
	if dir != "" {
		s.sweepTempFiles()
		_ = s.loadCASMeta()
	}
	return s, nil
}

func (s *Store) sweepTempFiles() {
	shaDir := filepath.Join(s.dir, "sha256")
	entries, err := os.ReadDir(shaDir)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasPrefix(ent.Name(), ".pull-") && strings.HasSuffix(ent.Name(), ".tmp") {
			_ = os.Remove(filepath.Join(shaDir, ent.Name()))
		}
	}
}

func (s *Store) loadCASMeta() error {
	shaDir := filepath.Join(s.dir, "sha256")
	entries, err := os.ReadDir(shaDir)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".meta.json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(shaDir, ent.Name()))
		if err != nil {
			continue
		}
		var m Meta
		if json.Unmarshal(b, &m) == nil && m.ID != "" {
			// Verify backing payload file exists.
			hexHash := strings.TrimPrefix(m.ID, "sha256:")
			if st, err := os.Stat(filepath.Join(shaDir, hexHash)); err == nil && !st.IsDir() {
				m.SizeBytes = st.Size()
				s.casMeta[m.ID] = m
			}
		}
	}
	return nil
}

// Put stores inline bytes in CAS or (when Secret/TemplateSecrets is set) strictly in RAM.
func (s *Store) Put(_ context.Context, req PutRequest) (Meta, error) {
	name := cleanFilename(req.Filename)
	if name == "" {
		name = "blob.bin"
	}
	payload := append([]byte(nil), req.Data...)
	isSecret := req.Secret || len(req.TemplateSecrets) > 0 || s.dir == ""
	if len(req.TemplateSecrets) > 0 {
		rendered := string(payload)
		for k, v := range req.TemplateSecrets {
			rendered = strings.ReplaceAll(rendered, "{{secret:"+k+"}}", v)
		}
		payload = []byte(rendered)
	}
	if bytes.Contains(payload, []byte("{{secret:")) {
		return Meta{}, fmt.Errorf("blobstore: unresolved {{secret:...}} placeholder in content")
	}

	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])
	now := time.Now().UTC()

	if isSecret {
		id := "ram:" + randHex(12)
		meta := Meta{
			ID:           id,
			Filename:     name,
			SHA256:       hexSum,
			SizeBytes:    int64(len(payload)),
			EphemeralRAM: true,
			Source:       "inline",
			CreatedAt:    now,
			JobID:        strings.TrimSpace(req.JobID),
		}
		s.mu.Lock()
		s.ramBlobs[id] = ramEntry{meta: meta, data: payload}
		s.mu.Unlock()
		if meta.JobID != "" {
			s.Pin(meta.JobID, meta.ID)
		}
		return meta, nil
	}

	id := "sha256:" + hexSum
	dst := s.casFilePath(hexSum)
	if _, err := os.Stat(dst); os.IsNotExist(err) {
		if err := atomicWriteFile(dst, payload, 0o600); err != nil {
			return Meta{}, fmt.Errorf("blobstore: write cas: %w", err)
		}
	}
	meta := Meta{
		ID:        id,
		Filename:  name,
		SHA256:    hexSum,
		SizeBytes: int64(len(payload)),
		Source:    "inline",
		CreatedAt: now,
	}
	s.saveCASMeta(hexSum, meta)
	if strings.TrimSpace(req.JobID) != "" {
		s.Pin(req.JobID, meta.ID)
	}
	return meta, nil
}

// RegisterDiskFile registers an already-pulled local file (e.g. from ocipull) without copying it.
func (s *Store) RegisterDiskFile(diskPath, filename, source string) (Meta, error) {
	st, err := os.Stat(diskPath)
	if err != nil || st.IsDir() {
		return Meta{}, fmt.Errorf("blobstore: stat %s: %w", diskPath, err)
	}
	f, err := os.Open(diskPath)
	if err != nil {
		return Meta{}, err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	_ = f.Close()
	if copyErr != nil {
		return Meta{}, copyErr
	}
	hexSum := hex.EncodeToString(h.Sum(nil))
	name := cleanFilename(filename)
	if name == "" {
		name = filepath.Base(diskPath)
	}
	id := "local:" + hexSum[:16] + ":" + name
	meta := Meta{
		ID:        id,
		Filename:  name,
		SHA256:    hexSum,
		SizeBytes: st.Size(),
		Source:    source,
		CreatedAt: time.Now().UTC(),
	}
	s.mu.Lock()
	s.localRefs[id] = localRef{meta: meta, diskPath: diskPath}
	s.mu.Unlock()
	return meta, nil
}

// Fetch resolves a file inside ISODir (zero-copy) or pulls an http(s):// URL into CAS.
func (s *Store) Fetch(ctx context.Context, req FetchRequest) (Meta, error) {
	src := strings.TrimSpace(req.Source)
	if src == "" {
		return Meta{}, fmt.Errorf("blobstore: source is required")
	}
	wantSHA := strings.ToLower(strings.TrimSpace(req.ExpectedSHA256))

	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		m, err := s.fetchHTTP(ctx, src, wantSHA, req.Filename)
		if err == nil && req.JobID != "" {
			s.Pin(req.JobID, m.ID)
		}
		return m, err
	}

	// Local file inside ISODir (zero-copy reference, strict traversal containment).
	if s.isoDir == "" {
		return Meta{}, fmt.Errorf("blobstore: local source %q requires SHOAL_ISO_DIR (-iso-dir)", src)
	}
	cleanRel := filepath.Clean(filepath.FromSlash(src))
	if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
		return Meta{}, fmt.Errorf("blobstore: invalid local filename %q", src)
	}
	absBase, err := filepath.Abs(s.isoDir)
	if err != nil {
		return Meta{}, err
	}
	absTarget, err := filepath.Abs(filepath.Join(absBase, cleanRel))
	if err != nil {
		return Meta{}, err
	}
	if absTarget != absBase && !strings.HasPrefix(absTarget, absBase+string(filepath.Separator)) {
		return Meta{}, fmt.Errorf("blobstore: path %q escapes SHOAL_ISO_DIR", src)
	}
	st, err := os.Stat(absTarget)
	if err != nil || st.IsDir() {
		return Meta{}, fmt.Errorf("blobstore: local file %q not found in SHOAL_ISO_DIR", src)
	}

	// Avoid hashing multi-GB local ISOs unless caller explicitly requested SHA256 verification.
	hexSum := ""
	if wantSHA != "" {
		f, err := os.Open(absTarget)
		if err != nil {
			return Meta{}, err
		}
		h := sha256.New()
		_, cerr := io.Copy(h, f)
		_ = f.Close()
		if cerr != nil {
			return Meta{}, cerr
		}
		hexSum = hex.EncodeToString(h.Sum(nil))
		if hexSum != wantSHA {
			return Meta{}, fmt.Errorf("blobstore: sha256 mismatch for %s: got %s, want %s", src, hexSum, wantSHA)
		}
	}

	name := cleanFilename(req.Filename)
	if name == "" {
		name = filepath.Base(absTarget)
	}
	id := "local:" + strings.ReplaceAll(filepath.ToSlash(cleanRel), "/", "_")
	meta := Meta{
		ID:        id,
		Filename:  name,
		SHA256:    hexSum,
		SizeBytes: st.Size(),
		Source:    "local_iso",
		CreatedAt: st.ModTime().UTC(),
	}
	s.mu.Lock()
	s.localRefs[id] = localRef{meta: meta, diskPath: absTarget}
	s.mu.Unlock()
	if strings.TrimSpace(req.JobID) != "" {
		s.Pin(req.JobID, meta.ID)
	}
	return meta, nil
}

func (s *Store) checkAllowedHost(u *url.URL) error {
	if len(s.allowedHosts) == 0 {
		return nil
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	for _, pat := range s.allowedHosts {
		if host == pat || (strings.HasPrefix(pat, ".") && strings.HasSuffix(host, pat)) ||
			strings.HasSuffix(host, "."+pat) {
			return nil
		}
	}
	return fmt.Errorf("%w: %q", ErrHostNotAllowed, host)
}

func (s *Store) fetchHTTP(ctx context.Context, rawURL, wantSHA, filename string) (Meta, error) {
	if s.dir == "" {
		return Meta{}, fmt.Errorf("blobstore: HTTP fetch requires durable blob directory")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return Meta{}, fmt.Errorf("blobstore: invalid URL: %w", err)
	}
	if err := s.checkAllowedHost(u); err != nil {
		return Meta{}, err
	}
	name := cleanFilename(filename)
	if name == "" {
		name = cleanFilename(path.Base(u.Path))
		if name == "" || name == "." || name == "/" {
			name = "artifact.bin"
		}
	}

	// Fast hit when content-addressed SHA256 is already cached.
	if wantSHA != "" {
		s.mu.Lock()
		if existing, ok := s.casMeta["sha256:"+wantSHA]; ok {
			existing.LastUsedAt = time.Now().UTC()
			s.casMeta["sha256:"+wantSHA] = existing
			s.mu.Unlock()
			return existing, nil
		}
		s.mu.Unlock()
	}

	sfKey := wantSHA
	if sfKey == "" {
		norm := *u
		norm.RawQuery = ""
		norm.Fragment = ""
		sum := sha256.Sum256([]byte(norm.String()))
		sfKey = "url:" + hex.EncodeToString(sum[:])
	}

	s.mu.Lock()
	if flight, ok := s.inflight[sfKey]; ok {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return Meta{}, ctx.Err()
		case <-flight.done:
			return flight.meta, flight.err
		}
	}
	flight := &inflightPull{done: make(chan struct{})}
	s.inflight[sfKey] = flight
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.inflight, sfKey)
		close(flight.done)
		s.mu.Unlock()
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		flight.err = err
		return Meta{}, err
	}
	if s.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.bearerToken)
	} else if s.authUser != "" || s.authPass != "" {
		req.SetBasicAuth(s.authUser, s.authPass)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		flight.err = fmt.Errorf("blobstore: download: %w", err)
		return Meta{}, flight.err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		flight.err = fmt.Errorf("blobstore: download HTTP %d", resp.StatusCode)
		return Meta{}, flight.err
	}
	if s.maxCacheBytes > 0 {
		need := resp.ContentLength
		if need < 0 {
			need = 0
		}
		s.evictLRUFor(need)
	}

	shaDir := filepath.Join(s.dir, "sha256")
	tmp, err := os.CreateTemp(shaDir, ".pull-*.tmp")
	if err != nil {
		flight.err = err
		return Meta{}, err
	}
	tmpName := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, h), resp.Body)
	if err != nil {
		cleanupTmp()
		flight.err = fmt.Errorf("blobstore: stream download: %w", err)
		return Meta{}, flight.err
	}
	if err := tmp.Sync(); err != nil {
		cleanupTmp()
		flight.err = err
		return Meta{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		flight.err = err
		return Meta{}, err
	}

	hexSum := hex.EncodeToString(h.Sum(nil))
	if wantSHA != "" && hexSum != wantSHA {
		_ = os.Remove(tmpName)
		flight.err = fmt.Errorf("blobstore: sha256 mismatch: got %s, want %s", hexSum, wantSHA)
		return Meta{}, flight.err
	}

	dst := s.casFilePath(hexSum)
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		flight.err = err
		return Meta{}, err
	}
	now := time.Now().UTC()
	meta := Meta{
		ID:         "sha256:" + hexSum,
		Filename:   name,
		SHA256:     hexSum,
		SizeBytes:  written,
		Source:     "http",
		CreatedAt:  now,
		LastUsedAt: now,
	}
	s.saveCASMeta(hexSum, meta)
	if s.maxCacheBytes > 0 {
		s.evictLRUFor(0)
	}
	flight.meta = meta
	return meta, nil
}

// Pin associates blobID with an active jobID so LRU and manual eviction will not delete it.
func (s *Store) Pin(jobID, blobID string) {
	jobID = strings.TrimSpace(jobID)
	blobID = strings.TrimSpace(blobID)
	if jobID == "" || blobID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pins[blobID] == nil {
		s.pins[blobID] = make(map[string]struct{})
	}
	s.pins[blobID][jobID] = struct{}{}
	if m, ok := s.casMeta[blobID]; ok {
		m.LastUsedAt = time.Now().UTC()
		s.casMeta[blobID] = m
	}
}

// IsPinnedBy reports whether blobID is currently pinned by jobID.
func (s *Store) IsPinnedBy(jobID, blobID string) bool {
	jobID = strings.TrimSpace(jobID)
	blobID = strings.TrimSpace(blobID)
	if jobID == "" || blobID == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.pins[blobID][jobID]
	return ok
}

// SetLabels attaches metadata labels (e.g. org.shoal.action.*) to a registered blob.
func (s *Store) SetLabels(blobID string, labels map[string]string) Meta {
	s.mu.Lock()
	defer s.mu.Unlock()
	if loc, ok := s.localRefs[blobID]; ok {
		loc.meta.Labels = labels
		s.localRefs[blobID] = loc
		return loc.meta
	}
	if cas, ok := s.casMeta[blobID]; ok {
		cas.Labels = labels
		s.casMeta[blobID] = cas
		return cas
	}
	return Meta{}
}

// Evict removes a cached CAS blob from disk if it is not pinned by an active job.
// Operator-managed local SHOAL_ISO_DIR files are never deleted.
func (s *Store) Evict(blobID string) error {
	id := strings.TrimSpace(blobID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.localRefs[id]; ok {
		return fmt.Errorf("%w: %s", ErrNotEvictable, id)
	}
	if _, ok := s.casMeta[id]; !ok {
		return fmt.Errorf("blobstore: unknown blob %q", id)
	}
	if len(s.pins[id]) > 0 {
		return fmt.Errorf("%w: %s", ErrBlobPinned, id)
	}
	hexSum := strings.TrimPrefix(id, "sha256:")
	_ = os.Remove(s.casFilePath(hexSum))
	_ = os.Remove(s.casMetaPath(hexSum))
	delete(s.casMeta, id)
	delete(s.pins, id)
	return nil
}

// CacheBytes returns the total size of cached CAS blobs on disk.
func (s *Store) CacheBytes() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var total int64
	for _, m := range s.casMeta {
		total += m.SizeBytes
	}
	return total
}

func (s *Store) evictLRUFor(incomingBytes int64) {
	if s.maxCacheBytes <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var total int64
	type cand struct {
		id   string
		used time.Time
		size int64
	}
	var unpinned []cand
	for id, m := range s.casMeta {
		total += m.SizeBytes
		if len(s.pins[id]) == 0 {
			u := m.LastUsedAt
			if u.IsZero() {
				u = m.CreatedAt
			}
			unpinned = append(unpinned, cand{id: id, used: u, size: m.SizeBytes})
		}
	}
	if total+incomingBytes <= s.maxCacheBytes {
		return
	}
	sort.Slice(unpinned, func(i, j int) bool { return unpinned[i].used.Before(unpinned[j].used) })
	for _, c := range unpinned {
		if total+incomingBytes <= s.maxCacheBytes {
			break
		}
		hexSum := strings.TrimPrefix(c.id, "sha256:")
		_ = os.Remove(s.casFilePath(hexSum))
		_ = os.Remove(s.casMetaPath(hexSum))
		delete(s.casMeta, c.id)
		delete(s.pins, c.id)
		total -= c.size
	}
}

// Resolve returns the backing disk path or RAM slice for a blob ID.
func (s *Store) Resolve(blobID string) (ResolvedSource, error) {
	id := strings.TrimSpace(blobID)
	s.mu.RLock()
	if ram, ok := s.ramBlobs[id]; ok {
		s.mu.RUnlock()
		return ResolvedSource{Meta: ram.meta, RAMData: ram.data}, nil
	}
	if loc, ok := s.localRefs[id]; ok {
		s.mu.RUnlock()
		return ResolvedSource{Meta: loc.meta, DiskPath: loc.diskPath}, nil
	}
	if cas, ok := s.casMeta[id]; ok {
		s.mu.RUnlock()
		hexSum := strings.TrimPrefix(id, "sha256:")
		return ResolvedSource{Meta: cas, DiskPath: s.casFilePath(hexSum)}, nil
	}
	s.mu.RUnlock()
	return ResolvedSource{}, fmt.Errorf("blobstore: unknown blob %q", blobID)
}

// List returns metadata for all currently known blobs.
func (s *Store) List() []Meta {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Meta, 0, len(s.casMeta)+len(s.localRefs)+len(s.ramBlobs))
	for _, m := range s.casMeta {
		out = append(out, m)
	}
	for _, r := range s.localRefs {
		out = append(out, r.meta)
	}
	for _, r := range s.ramBlobs {
		out = append(out, r.meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Expose creates a capability-scoped HTTP path ("blobs/<token>/<filename>") bound to jobID.
func (s *Store) Expose(jobID, blobID, filename string) (Exposure, error) {
	res, err := s.Resolve(blobID)
	if err != nil {
		return Exposure{}, err
	}
	name := cleanFilename(filename)
	if name == "" {
		name = res.Meta.Filename
	}
	tok := "cap_" + randHex(16)
	exp := Exposure{
		Token:     tok,
		RelPath:   "blobs/" + tok + "/" + name,
		BlobID:    res.Meta.ID,
		Filename:  name,
		JobID:     strings.TrimSpace(jobID),
		CreatedAt: time.Now().UTC(),
	}
	s.mu.Lock()
	s.exposures[tok] = exp
	s.mu.Unlock()
	return exp, nil
}

// LookupExposure resolves a "/iso/blobs/<token>/<filename>" request to its backing source.
func (s *Store) LookupExposure(token, filename string) (ResolvedSource, Exposure, bool) {
	s.mu.RLock()
	exp, ok := s.exposures[token]
	s.mu.RUnlock()
	if !ok || (filename != "" && exp.Filename != filename) {
		return ResolvedSource{}, Exposure{}, false
	}
	res, err := s.Resolve(exp.BlobID)
	if err != nil {
		return ResolvedSource{}, Exposure{}, false
	}
	return res, exp, true
}

// ReleaseJob purges ephemeral RAM secret blobs and revokes HTTP exposures bound to jobID.
func (s *Store) ReleaseJob(jobID string) {
	if jobID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, r := range s.ramBlobs {
		if r.meta.JobID == jobID {
			// Zero secret bytes in memory before dropping reference.
			for i := range r.data {
				r.data[i] = 0
			}
			delete(s.ramBlobs, id)
		}
	}
	for tok, exp := range s.exposures {
		if exp.JobID == jobID {
			delete(s.exposures, tok)
		}
	}
	for blobID, jobs := range s.pins {
		delete(jobs, jobID)
		if len(jobs) == 0 {
			delete(s.pins, blobID)
		}
	}
}

func (s *Store) casFilePath(hexSum string) string {
	return filepath.Join(s.dir, "sha256", hexSum)
}

func (s *Store) casMetaPath(hexSum string) string {
	return filepath.Join(s.dir, "sha256", hexSum+".meta.json")
}

func (s *Store) saveCASMeta(hexSum string, m Meta) {
	s.mu.Lock()
	s.casMeta[m.ID] = m
	s.mu.Unlock()
	if raw, err := json.MarshalIndent(m, "", "  "); err == nil {
		_ = atomicWriteFile(filepath.Join(s.dir, "sha256", hexSum+".meta.json"), raw, 0o600)
	}
}

func atomicWriteFile(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, dst)
}

func cleanFilename(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
	s = path.Base(s)
	if s == "." || s == "/" || s == ".." {
		return ""
	}
	return s
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
