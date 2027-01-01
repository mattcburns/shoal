// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/netvrf"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

var (
	ErrBlobPinned        = errors.New("blobstore: blob is pinned by an active job")
	ErrNotEvictable      = errors.New("blobstore: local SHOAL_ISO_DIR files cannot be evicted via API")
	ErrHostNotAllowed    = errors.New("blobstore: remote host not in SHOAL_ARTIFACT_ALLOWED_HOSTS")
	ErrBlobTooLarge      = errors.New("blobstore: upload exceeds maximum size")
	ErrInsufficientSpace = errors.New("blobstore: insufficient free disk space")
)

type Meta struct {
	ID           string            `json:"blob_id"`
	Filename     string            `json:"filename"`
	SHA256       string            `json:"sha256,omitempty"`
	SizeBytes    int64             `json:"size_bytes"`
	EphemeralRAM bool              `json:"ephemeral_ram,omitempty"`
	Passthrough  bool              `json:"passthrough,omitempty"`
	ETag         string            `json:"etag,omitempty"`
	Source       string            `json:"source"`
	Labels       map[string]string `json:"labels,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	LastUsedAt   time.Time         `json:"last_used_at,omitzero"`
	JobID        string            `json:"job_id,omitempty"`
}

type PutRequest struct {
	JobID           string
	Filename        string
	Data            []byte
	Secret          bool
	TemplateSecrets map[string]string
}

type PutReaderRequest struct {
	JobID    string
	Filename string
	Reader   io.Reader
	MaxBytes int64
	Source   string
	Labels   map[string]string
}

type FetchRequest struct {
	JobID          string
	Source         string
	ExpectedSHA256 string
	Filename       string
	Passthrough    bool
}

type Exposure struct {
	Token     string    `json:"token"`
	RelPath   string    `json:"rel_path"`
	BlobID    string    `json:"blob_id"`
	Filename  string    `json:"filename"`
	JobID     string    `json:"job_id"`
	CreatedAt time.Time `json:"created_at"`
}

type ResolvedSource struct {
	Meta     Meta
	DiskPath string
	RAMData  []byte
	ReaderAt io.ReaderAt
}

type ramEntry struct {
	meta Meta
	data []byte
}

type localRef struct {
	meta     Meta
	diskPath string
}

type passthroughRef struct {
	meta   Meta
	reader *RangeReader
}

type inflightPull struct {
	done chan struct{}
	meta Meta
	err  error
}

type Store struct {
	dir                 string
	isoDir              string
	storageProfile      string
	ephemeralDir        string
	passthroughBufBytes int
	httpClient          *http.Client
	maxCacheBytes       int64
	minFreeBytes        int64
	allowedHosts        []string
	authUser            string
	authPass            string
	bearerToken         string

	mu              sync.RWMutex
	casMeta         map[string]Meta
	localRefs       map[string]localRef
	ramBlobs        map[string]ramEntry
	passthroughRefs map[string]passthroughRef
	exposures       map[string]Exposure
	pins            map[string]map[string]struct{}
	inflight        map[string]*inflightPull
}

type Options struct {
	Dir                 string
	ISODir              string
	StorageProfile      string
	EphemeralDir        string
	PassthroughBufferMB int
	ArtifactVRF         string
	HTTPClient          *http.Client
	MaxCacheBytes       int64
	MinFreeBytes        int64
	AllowedHosts        []string
	Username            string
	Password            string
	BearerToken         string
	CAFile              string
	TLSPQCMode          tlsutil.PQCMode
}

func New(opts Options) (*Store, error) {
	profile := strings.ToLower(strings.TrimSpace(opts.StorageProfile))
	if profile == "" {
		profile = "standard"
	}
	dir := strings.TrimSpace(opts.Dir)
	if profile == "switch" {
		dir = ""
	}
	if dir != "" {
		if err := os.MkdirAll(filepath.Join(dir, "sha256"), 0o700); err != nil {
			return nil, fmt.Errorf("blobstore: mkdir: %w", err)
		}
	}
	hc := opts.HTTPClient
	if hc == nil {
		baseTr, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			return nil, fmt.Errorf("blobstore: unexpected default transport type %T", http.DefaultTransport)
		}
		tr := baseTr.Clone()
		tlsCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface:            "artifact",
			Mode:               opts.TLSPQCMode,
			CAFile:             opts.CAFile,
			IncludeSystemRoots: true,
		})
		if err != nil {
			return nil, err
		}
		tr.TLSClientConfig = tlsCfg
		if err := netvrf.ConfigureTransport(tr, opts.ArtifactVRF); err != nil {
			return nil, fmt.Errorf("blobstore: %w", err)
		}
		hc = &http.Client{Transport: tr, Timeout: 30 * time.Minute}
	}
	var hosts []string
	for _, h := range opts.AllowedHosts {
		if sh := strings.ToLower(strings.TrimSpace(h)); sh != "" {
			hosts = append(hosts, sh)
		}
	}
	bufBytes := defaultPassthroughBufBytes
	if opts.PassthroughBufferMB > 0 {
		bufBytes = clampPassthroughBuffer(opts.PassthroughBufferMB << 20)
	}
	minFree := opts.MinFreeBytes
	if minFree == 0 {
		minFree = 512 << 20
	} else if minFree < 0 {
		minFree = 0
	}
	s := &Store{
		dir:                 dir,
		isoDir:              strings.TrimSpace(opts.ISODir),
		storageProfile:      profile,
		ephemeralDir:        strings.TrimSpace(opts.EphemeralDir),
		passthroughBufBytes: bufBytes,
		httpClient:          hc,
		maxCacheBytes:       opts.MaxCacheBytes,
		minFreeBytes:        minFree,
		allowedHosts:        hosts,
		authUser:            opts.Username,
		authPass:            opts.Password,
		bearerToken:         opts.BearerToken,
		casMeta:             make(map[string]Meta),
		localRefs:           make(map[string]localRef),
		ramBlobs:            make(map[string]ramEntry),
		passthroughRefs:     make(map[string]passthroughRef),
		exposures:           make(map[string]Exposure),
		pins:                make(map[string]map[string]struct{}),
		inflight:            make(map[string]*inflightPull),
	}
	if dir != "" {
		s.sweepTempFiles()
		_ = s.loadCASMeta()
	}
	return s, nil
}

func (s *Store) isSwitch() bool {
	return s.storageProfile == "switch"
}

func (s *Store) checkFreeSpace(contentBytes int64) error {
	if s.dir == "" || s.minFreeBytes <= 0 {
		return nil
	}
	need := contentBytes + s.minFreeBytes
	free := freeDiskBytes(s.dir)
	if free == 0 || free >= need {
		return nil
	}
	s.evictLRUFor(need - free)
	free = freeDiskBytes(s.dir)
	if free > 0 && free < need {
		return fmt.Errorf("%w: need %d bytes (including %d reserve), %d free in %s", ErrInsufficientSpace, need, s.minFreeBytes, free, s.dir)
	}
	return nil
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
			hexHash := strings.TrimPrefix(m.ID, "sha256:")
			if st, err := os.Stat(filepath.Join(shaDir, hexHash)); err == nil && !st.IsDir() {
				m.SizeBytes = st.Size()
				s.casMeta[m.ID] = m
			}
		}
	}
	return nil
}

func (s *Store) Put(_ context.Context, req PutRequest) (Meta, error) {
	name := cleanFilename(req.Filename)
	if name == "" {
		name = "blob.bin"
	}
	payload := append([]byte(nil), req.Data...)
	if s.isSwitch() && len(payload) > defaultPassthroughBufBytes {
		return Meta{}, fmt.Errorf("%w: inline blob exceeds %d bytes", ErrSwitchStorageForbidden, defaultPassthroughBufBytes)
	}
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

	hexSum := blobContentSHA256(req.Data)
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
	return meta, nil
}

func (s *Store) PutReader(_ context.Context, req PutReaderRequest) (Meta, error) {
	if req.Reader == nil {
		return Meta{}, fmt.Errorf("blobstore: reader is required")
	}
	name := cleanFilename(req.Filename)
	if name == "" {
		name = "blob.bin"
	}
	src := strings.TrimSpace(req.Source)
	if src == "" {
		src = "guest_upload"
	}
	var labels map[string]string
	if len(req.Labels) > 0 {
		labels = make(map[string]string, len(req.Labels))
		maps.Copy(labels, req.Labels)
	}
	r := req.Reader
	maxBytes := req.MaxBytes
	if s.isSwitch() && maxBytes <= 0 {
		maxBytes = 16 << 20
	}
	if maxBytes > 0 {
		r = io.LimitReader(req.Reader, maxBytes+1)
	}
	now := time.Now().UTC()

	if s.dir == "" {
		var buf bytes.Buffer
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(&buf, h), r)
		if err != nil {
			return Meta{}, fmt.Errorf("blobstore: read upload: %w", err)
		}
		if maxBytes > 0 && n > maxBytes {
			return Meta{}, fmt.Errorf("%w: max %d bytes", ErrBlobTooLarge, maxBytes)
		}
		hexSum := hex.EncodeToString(h.Sum(nil))
		id := "ram:" + randHex(12)
		meta := Meta{
			ID:           id,
			Filename:     name,
			SHA256:       hexSum,
			SizeBytes:    n,
			EphemeralRAM: true,
			Source:       src,
			Labels:       labels,
			CreatedAt:    now,
			JobID:        strings.TrimSpace(req.JobID),
		}
		s.mu.Lock()
		s.ramBlobs[id] = ramEntry{meta: meta, data: buf.Bytes()}
		s.mu.Unlock()
		return meta, nil
	}

	if s.maxCacheBytes > 0 {
		s.evictLRUFor(0)
	}
	shaDir := filepath.Join(s.dir, "sha256")
	tmp, err := os.CreateTemp(shaDir, ".pull-*.tmp")
	if err != nil {
		return Meta{}, err
	}
	tmpName := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		cleanupTmp()
		return Meta{}, fmt.Errorf("blobstore: stream upload: %w", err)
	}
	if req.MaxBytes > 0 && written > req.MaxBytes {
		cleanupTmp()
		return Meta{}, fmt.Errorf("%w: max %d bytes", ErrBlobTooLarge, req.MaxBytes)
	}
	if err := tmp.Sync(); err != nil {
		cleanupTmp()
		return Meta{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return Meta{}, err
	}
	hexSum := hex.EncodeToString(h.Sum(nil))
	dst := s.casFilePath(hexSum)
	if _, statErr := os.Stat(dst); os.IsNotExist(statErr) {
		if err := os.Rename(tmpName, dst); err != nil {
			_ = os.Remove(tmpName)
			return Meta{}, err
		}
	} else {
		_ = os.Remove(tmpName)
	}
	meta := Meta{
		ID:         "sha256:" + hexSum,
		Filename:   name,
		SHA256:     hexSum,
		SizeBytes:  written,
		Source:     src,
		Labels:     labels,
		CreatedAt:  now,
		LastUsedAt: now,
		JobID:      strings.TrimSpace(req.JobID),
	}
	s.saveCASMeta(hexSum, meta)
	if req.JobID != "" {
		s.Pin(req.JobID, meta.ID)
	}
	if s.maxCacheBytes > 0 {
		s.evictLRUFor(0)
	}
	return meta, nil
}

func (s *Store) RegisterDiskFile(diskPath, filename, source string) (Meta, error) {
	if s.isSwitch() {
		return Meta{}, fmt.Errorf("%w: %s", ErrSwitchStorageForbidden, filename)
	}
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

func (s *Store) Fetch(ctx context.Context, req FetchRequest) (Meta, error) {
	src := strings.TrimSpace(req.Source)
	if src == "" {
		return Meta{}, fmt.Errorf("blobstore: source is required")
	}
	wantSHA := strings.ToLower(strings.TrimSpace(req.ExpectedSHA256))

	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		var m Meta
		var err error
		if s.isSwitch() || req.Passthrough {
			m, err = s.fetchHTTPPassthrough(ctx, src, wantSHA, req.Filename, req.JobID)
		} else {
			m, err = s.fetchHTTP(ctx, src, wantSHA, req.Filename)
		}
		if err == nil && req.JobID != "" {
			s.Pin(req.JobID, m.ID)
		}
		return m, err
	}

	if s.isSwitch() {
		return Meta{}, fmt.Errorf("%w: local source %q", ErrSwitchStorageForbidden, src)
	}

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
	isoRoot, err := os.OpenRoot(s.isoDir)
	if err != nil {
		return Meta{}, fmt.Errorf("blobstore: open SHOAL_ISO_DIR: %w", err)
	}
	defer func() { _ = isoRoot.Close() }()
	relSlash := filepath.ToSlash(cleanRel)
	st, err := isoRoot.Stat(relSlash)
	if err != nil || st.IsDir() {
		return Meta{}, fmt.Errorf("blobstore: local file %q not found in SHOAL_ISO_DIR", src)
	}

	hexSum := ""
	if wantSHA != "" {
		f, err := isoRoot.Open(relSlash)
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

func (s *Store) fetchHTTPPassthrough(ctx context.Context, rawURL, wantSHA, filename, jobID string) (Meta, error) {
	if wantSHA != "" {
		return Meta{}, fmt.Errorf("%w: expected_sha256 verification requires full download", ErrSwitchStorageForbidden)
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
	rr, err := NewRangeReader(ctx, RangeReaderOptions{
		Client:      s.httpClient,
		URL:         rawURL,
		Username:    s.authUser,
		Password:    s.authPass,
		BearerToken: s.bearerToken,
		BufferBytes: s.passthroughBufBytes,
	})
	if err != nil {
		return Meta{}, err
	}
	sum := sha256.Sum256([]byte(rawURL + "|" + rr.ETag()))
	id := "pt:" + hex.EncodeToString(sum[:8])
	trimmedJob := strings.TrimSpace(jobID)
	meta := Meta{
		ID:          id,
		Filename:    name,
		SizeBytes:   rr.Size(),
		Passthrough: true,
		ETag:        rr.ETag(),
		Source:      "http_passthrough",
		CreatedAt:   rr.ModTime(),
		LastUsedAt:  time.Now().UTC(),
		JobID:       trimmedJob,
	}
	s.mu.Lock()
	if existing, ok := s.passthroughRefs[id]; ok && existing.reader != nil && existing.reader.URL() == rawURL && existing.reader.ETag() == rr.ETag() {
		existing.meta.LastUsedAt = meta.LastUsedAt
		s.passthroughRefs[id] = existing
		meta = existing.meta
	} else {
		s.passthroughRefs[id] = passthroughRef{meta: meta, reader: rr}
	}
	if trimmedJob != "" {
		if s.pins[id] == nil {
			s.pins[id] = make(map[string]struct{})
		}
		s.pins[id][trimmedJob] = struct{}{}
	}
	s.mu.Unlock()
	return meta, nil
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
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
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		flight.err = fmt.Errorf("blobstore: download HTTP %d", resp.StatusCode)
		return Meta{}, flight.err
	}
	if s.maxCacheBytes > 0 {
		need := max(resp.ContentLength, 0)
		s.evictLRUFor(need)
	}
	if err := s.checkFreeSpace(max(resp.ContentLength, 0)); err != nil {
		flight.err = err
		return Meta{}, err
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

func (s *Store) SetLabels(blobID string, labels map[string]string) Meta {
	s.mu.Lock()
	defer s.mu.Unlock()
	if loc, ok := s.localRefs[blobID]; ok {
		loc.meta.Labels = labels
		s.localRefs[blobID] = loc
		return loc.meta
	}
	if pt, ok := s.passthroughRefs[blobID]; ok {
		pt.meta.Labels = labels
		s.passthroughRefs[blobID] = pt
		return pt.meta
	}
	if cas, ok := s.casMeta[blobID]; ok {
		cas.Labels = labels
		s.casMeta[blobID] = cas
		return cas
	}
	return Meta{}
}

func (s *Store) Evict(blobID string) error {
	id := strings.TrimSpace(blobID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.localRefs[id]; ok {
		return fmt.Errorf("%w: %s", ErrNotEvictable, id)
	}
	if _, ok := s.passthroughRefs[id]; ok {
		if len(s.pins[id]) > 0 {
			return fmt.Errorf("%w: %s", ErrBlobPinned, id)
		}
		delete(s.passthroughRefs, id)
		delete(s.pins, id)
		return nil
	}
	meta, ok := s.casMeta[id]
	if !ok {
		return fmt.Errorf("blobstore: unknown blob %q", id)
	}
	if len(s.pins[id]) > 0 {
		return fmt.Errorf("%w: %s", ErrBlobPinned, id)
	}
	hexSum := meta.SHA256
	if hexSum == "" {
		hexSum = strings.TrimPrefix(meta.ID, "sha256:")
	}
	s.removeCASFilesLocked(hexSum)
	delete(s.casMeta, id)
	delete(s.pins, id)
	return nil
}

func (s *Store) removeCASFilesLocked(hexSum string) {
	safeHex, ok := safeHexDigest(hexSum)
	if !ok || s.dir == "" {
		return
	}
	casRoot, err := os.OpenRoot(s.dir)
	if err != nil {
		return
	}
	defer func() { _ = casRoot.Close() }()
	_ = casRoot.Remove("sha256/" + safeHex)
	_ = casRoot.Remove("sha256/" + safeHex + ".meta.json")
}

func safeHexDigest(raw string) (string, bool) {
	clean := strings.ToLower(strings.TrimSpace(raw))
	decoded, err := hex.DecodeString(clean)
	if err != nil || len(decoded) != sha256.Size {
		return "", false
	}
	return hex.EncodeToString(decoded), true
}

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
		meta := s.casMeta[c.id]
		hexSum := meta.SHA256
		if hexSum == "" {
			hexSum = strings.TrimPrefix(meta.ID, "sha256:")
		}
		s.removeCASFilesLocked(hexSum)
		delete(s.casMeta, c.id)
		delete(s.pins, c.id)
		total -= c.size
	}
}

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
	if pt, ok := s.passthroughRefs[id]; ok {
		s.mu.RUnlock()
		return ResolvedSource{Meta: pt.meta, ReaderAt: pt.reader}, nil
	}
	if cas, ok := s.casMeta[id]; ok {
		s.mu.RUnlock()
		hexSum := cas.SHA256
		if hexSum == "" {
			hexSum = strings.TrimPrefix(cas.ID, "sha256:")
		}
		safeHex, valid := safeHexDigest(hexSum)
		if !valid {
			return ResolvedSource{}, fmt.Errorf("blobstore: invalid digest for blob %q", blobID)
		}
		return ResolvedSource{Meta: cas, DiskPath: s.casFilePath(safeHex)}, nil
	}
	s.mu.RUnlock()
	return ResolvedSource{}, fmt.Errorf("blobstore: unknown blob %q", blobID)
}

func (s *Store) List() []Meta {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Meta, 0, len(s.casMeta)+len(s.localRefs)+len(s.ramBlobs)+len(s.passthroughRefs))
	for _, m := range s.casMeta {
		out = append(out, m)
	}
	for _, r := range s.localRefs {
		out = append(out, r.meta)
	}
	for _, r := range s.ramBlobs {
		out = append(out, r.meta)
	}
	for _, r := range s.passthroughRefs {
		out = append(out, r.meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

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

func (s *Store) ReleaseJob(jobID string) {
	if jobID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, r := range s.ramBlobs {
		if r.meta.JobID == jobID {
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
	var unpinned []string
	for blobID, jobs := range s.pins {
		if _, had := jobs[jobID]; !had {
			continue
		}
		delete(jobs, jobID)
		if len(jobs) == 0 {
			delete(s.pins, blobID)
			unpinned = append(unpinned, blobID)
		}
	}
	for _, id := range unpinned {
		delete(s.passthroughRefs, id)
	}
}

func (s *Store) casFilePath(hexSum string) string {
	return filepath.Join(s.dir, "sha256", hexSum)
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

func blobContentSHA256(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
