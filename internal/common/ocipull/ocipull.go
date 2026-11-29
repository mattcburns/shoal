// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ocipull implements a minimal, pure-Go (stdlib-only) OCI Registry v2
// image puller and local tarball cache. It downloads linux/amd64 container
// manifests and blobs over HTTP(S), packs them into a docker-archive tarball
// loadable offline by `podman load -i` inside Shoal's air-gapped live ISO, and
// caches them on disk so repeat jobs are instant.
package ocipull

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	mediaTypeOCIList      = "application/vnd.oci.image.index.v1+json"
	mediaTypeDockerList   = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaTypeOCIManifest  = "application/vnd.oci.image.manifest.v1+json"
	mediaTypeDockerV2     = "application/vnd.docker.distribution.manifest.v2+json"
	acceptManifestHeaders = mediaTypeOCIManifest + ", " + mediaTypeDockerV2 + ", " + mediaTypeOCIList + ", " + mediaTypeDockerList
)

// Config configures the OCI puller and local disk cache.
type Config struct {
	CacheDir string
	Username string
	Password string
	// Insecure skips TLS verification and allows http:// fallback for lab registries.
	Insecure bool
	// TargetOS / TargetArch default to "linux" / "amd64".
	TargetOS   string
	TargetArch string
	// HTTPClient overrides the default HTTP client (tests).
	HTTPClient *http.Client
}

// Client pulls OCI images from v2 registries and caches docker-archive tarballs locally.
type Client struct {
	cfg  Config
	http *http.Client
	mu   sync.Mutex // serializes pulls to the same cache dir cleanly
}

// New constructs an OCI puller Client.
func New(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.CacheDir) == "" {
		return nil, fmt.Errorf("ocipull: cache dir required")
	}
	if cfg.TargetOS == "" {
		cfg.TargetOS = "linux"
	}
	if cfg.TargetArch == "" {
		cfg.TargetArch = "amd64"
	}
	hc := cfg.HTTPClient
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if cfg.Insecure {
			tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicit opt-in for lab registries
		}
		hc = &http.Client{Transport: tr, Timeout: 10 * time.Minute}
	}
	return &Client{cfg: cfg, http: hc}, nil
}

// PullToCache returns the local path to a cached docker-archive .tar for imageRef,
// pulling it from its OCI v2 registry on demand if not already cached.
func (c *Client) PullToCache(ctx context.Context, imageRef string) (string, error) {
	imageRef = strings.TrimSpace(imageRef)
	if imageRef == "" {
		return "", fmt.Errorf("ocipull: empty image ref")
	}
	if err := os.MkdirAll(c.cfg.CacheDir, 0o755); err != nil {
		return "", fmt.Errorf("ocipull: mkdir cache: %w", err)
	}

	key := cacheKey(imageRef, c.cfg.TargetOS, c.cfg.TargetArch)
	dst := filepath.Join(c.cfg.CacheDir, key+".tar")

	c.mu.Lock()
	defer c.mu.Unlock()

	if st, err := os.Stat(dst); err == nil && st.Size() > 0 {
		return dst, nil
	}

	ref, err := ParseRef(imageRef)
	if err != nil {
		return "", err
	}

	if err := c.pullAndPack(ctx, ref, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// InspectActionLabels reads org.shoal.action.* labels from a cached docker-archive
// tarball without making any network requests. Returns nil when none are present.
func InspectActionLabels(tarPath string) map[string]string {
	f, err := os.Open(tarPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	entries := map[string][]byte{}
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "manifest.json" || strings.HasSuffix(name, ".json") {
			if hdr.Size > 0 && hdr.Size <= 2<<20 {
				if b, rerr := io.ReadAll(tr); rerr == nil {
					entries[name] = b
				}
			}
		}
	}
	manRaw, ok := entries["manifest.json"]
	if !ok {
		return nil
	}
	var manifest []struct {
		Config string `json:"Config"`
	}
	if json.Unmarshal(manRaw, &manifest) != nil || len(manifest) == 0 {
		return nil
	}
	cfgRaw, ok := entries[strings.TrimPrefix(manifest[0].Config, "./")]
	if !ok {
		return nil
	}
	var cfg struct {
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
	}
	if json.Unmarshal(cfgRaw, &cfg) != nil || len(cfg.Config.Labels) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range cfg.Config.Labels {
		if strings.HasPrefix(k, "org.shoal.action.") {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Ref is a parsed OCI image reference.
type Ref struct {
	Original  string
	Scheme    string // "https" or "http"
	Registry  string // host[:port]
	Repo      string // e.g. "library/alpine" or "shoal/perccli"
	Reference string // tag or digest
}

// ParseRef splits an image reference such as:
//   - "nexus.local:5000/shoal/perccli:1.2"
//   - "http://127.0.0.1:5000/shoal/tool:latest"
//   - "ghcr.io/org/tool@sha256:..."
//   - "alpine:3.20" -> registry-1.docker.io / library/alpine : 3.20
func ParseRef(raw string) (Ref, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Ref{}, fmt.Errorf("ocipull: empty image reference")
	}
	orig := raw
	scheme := "https"
	if strings.HasPrefix(raw, "http://") {
		scheme = "http"
		raw = strings.TrimPrefix(raw, "http://")
		orig = raw
	} else if strings.HasPrefix(raw, "https://") {
		raw = strings.TrimPrefix(raw, "https://")
		orig = raw
	}

	// Split digest or tag.
	var namePart, refPart string
	if idx := strings.Index(raw, "@"); idx >= 0 {
		namePart = raw[:idx]
		refPart = raw[idx+1:]
	} else {
		lastSlash := strings.LastIndex(raw, "/")
		lastColon := strings.LastIndex(raw, ":")
		if lastColon > lastSlash {
			namePart = raw[:lastColon]
			refPart = raw[lastColon+1:]
		} else {
			namePart = raw
			refPart = "latest"
		}
	}
	if namePart == "" || refPart == "" {
		return Ref{}, fmt.Errorf("ocipull: invalid image ref %q", orig)
	}

	registry := "registry-1.docker.io"
	repo := namePart
	if slash := strings.Index(namePart, "/"); slash >= 0 {
		first := namePart[:slash]
		if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
			registry = first
			repo = namePart[slash+1:]
		}
	}
	if registry == "docker.io" {
		registry = "registry-1.docker.io"
	}
	if registry == "registry-1.docker.io" && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	if repo == "" {
		return Ref{}, fmt.Errorf("ocipull: missing repository in %q", orig)
	}

	return Ref{
		Original:  orig,
		Scheme:    scheme,
		Registry:  registry,
		Repo:      repo,
		Reference: refPart,
	}, nil
}

type ociManifest struct {
	SchemaVersion int    `json:"schemaVersion"`
	MediaType     string `json:"mediaType"`
	Config        struct {
		MediaType string `json:"mediaType"`
		Size      int64  `json:"size"`
		Digest    string `json:"digest"`
	} `json:"config"`
	Layers []struct {
		MediaType string `json:"mediaType"`
		Size      int64  `json:"size"`
		Digest    string `json:"digest"`
	} `json:"layers"`
	Manifests []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Platform  struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"platform"`
	} `json:"manifests"`
}

type dockerSaveManifest struct {
	Config   string   `json:"Config"`
	RepoTags []string `json:"RepoTags"`
	Layers   []string `json:"Layers"`
}

func (c *Client) pullAndPack(ctx context.Context, ref Ref, dst string) error {
	manifest, err := c.fetchManifest(ctx, ref, ref.Reference)
	if err != nil {
		return err
	}

	// If this is a multi-arch manifest list / OCI index, select target os/arch.
	if len(manifest.Manifests) > 0 && manifest.Config.Digest == "" {
		var chosen string
		for _, m := range manifest.Manifests {
			if m.Platform.OS == c.cfg.TargetOS && m.Platform.Architecture == c.cfg.TargetArch {
				chosen = m.Digest
				break
			}
		}
		if chosen == "" {
			return fmt.Errorf("ocipull: no %s/%s manifest in index for %s", c.cfg.TargetOS, c.cfg.TargetArch, ref.Original)
		}
		manifest, err = c.fetchManifest(ctx, ref, chosen)
		if err != nil {
			return err
		}
	}
	if manifest.Config.Digest == "" || len(manifest.Layers) == 0 {
		return fmt.Errorf("ocipull: manifest for %s missing config or layers", ref.Original)
	}

	// Download config JSON.
	cfgBytes, err := c.fetchBlobBytes(ctx, ref, manifest.Config.Digest)
	if err != nil {
		return fmt.Errorf("ocipull: config blob %s: %w", manifest.Config.Digest, err)
	}
	cfgHex := trimDigestPrefix(manifest.Config.Digest)
	cfgName := cfgHex + ".json"

	tmp, err := os.CreateTemp(filepath.Dir(dst), "oci-*.tar.tmp")
	if err != nil {
		return fmt.Errorf("ocipull: temp tar: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	tw := tar.NewWriter(tmp)

	// 1. Write config JSON.
	if err := writeTarBytes(tw, cfgName, cfgBytes); err != nil {
		cleanup()
		return err
	}

	// 2. Stream each layer blob into <hex>/layer.tar.
	layerPaths := make([]string, 0, len(manifest.Layers))
	for _, layer := range manifest.Layers {
		lHex := trimDigestPrefix(layer.Digest)
		lPath := lHex + "/layer.tar"
		if err := c.streamBlobToTar(ctx, ref, layer.Digest, layer.Size, tw, lPath); err != nil {
			cleanup()
			return fmt.Errorf("ocipull: layer %s: %w", layer.Digest, err)
		}
		layerPaths = append(layerPaths, lPath)
	}

	// 3. Write docker-save manifest.json.
	repoTag := ref.Original
	if strings.Contains(repoTag, "@") {
		repoTag = strings.SplitN(repoTag, "@", 2)[0] + ":latest"
	} else if !strings.Contains(repoTag[strings.LastIndex(repoTag, "/")+1:], ":") {
		repoTag += ":latest"
	}
	meta, err := json.Marshal([]dockerSaveManifest{{
		Config:   cfgName,
		RepoTags: []string{repoTag},
		Layers:   layerPaths,
	}})
	if err != nil {
		cleanup()
		return err
	}
	if err := writeTarBytes(tw, "manifest.json", meta); err != nil {
		cleanup()
		return err
	}

	if err := tw.Close(); err != nil {
		cleanup()
		return fmt.Errorf("ocipull: close tar: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("ocipull: close file: %w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("ocipull: rename: %w", err)
	}
	return nil
}

func (c *Client) fetchManifest(ctx context.Context, ref Ref, reference string) (ociManifest, error) {
	u := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", ref.Scheme, ref.Registry, ref.Repo, reference)
	resp, err := c.doAuthGet(ctx, u, acceptManifestHeaders)
	if err != nil {
		return ociManifest{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ociManifest{}, fmt.Errorf("ocipull: GET %s: HTTP %d: %s", u, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var m ociManifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return ociManifest{}, fmt.Errorf("ocipull: decode manifest: %w", err)
	}
	return m, nil
}

func (c *Client) fetchBlobBytes(ctx context.Context, ref Ref, digest string) ([]byte, error) {
	u := fmt.Sprintf("%s://%s/v2/%s/blobs/%s", ref.Scheme, ref.Registry, ref.Repo, digest)
	resp, err := c.doAuthGet(ctx, u, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

func (c *Client) streamBlobToTar(ctx context.Context, ref Ref, digest string, expectedSize int64, tw *tar.Writer, tarPath string) error {
	u := fmt.Sprintf("%s://%s/v2/%s/blobs/%s", ref.Scheme, ref.Registry, ref.Repo, digest)
	resp, err := c.doAuthGet(ctx, u, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	sz := resp.ContentLength
	if sz < 0 {
		sz = expectedSize
	}
	// If size is still unknown, spool to a temp file first so tar.Header has exact size.
	var src io.Reader = resp.Body
	var spool *os.File
	if sz < 0 {
		spool, err = os.CreateTemp(c.cfg.CacheDir, "blob-*.tmp")
		if err != nil {
			return err
		}
		defer func() {
			name := spool.Name()
			_ = spool.Close()
			_ = os.Remove(name)
		}()
		n, err := io.Copy(spool, resp.Body)
		if err != nil {
			return err
		}
		if _, err := spool.Seek(0, io.SeekStart); err != nil {
			return err
		}
		sz = n
		src = spool
	}
	hdr := &tar.Header{
		Name:    tarPath,
		Mode:    0o644,
		Size:    sz,
		ModTime: time.Now().UTC(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(tw, src)
	return err
}

func (c *Client) doAuthGet(ctx context.Context, targetURL, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if c.cfg.Username != "" || c.cfg.Password != "" {
		req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	_ = resp.Body.Close()
	if !strings.HasPrefix(strings.ToLower(challenge), "bearer ") {
		return nil, fmt.Errorf("ocipull: unauthorized (%s)", targetURL)
	}
	token, err := c.fetchBearerToken(ctx, challenge)
	if err != nil {
		return nil, err
	}
	req2, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req2.Header.Set("Accept", accept)
	}
	req2.Header.Set("Authorization", "Bearer "+token)
	return c.http.Do(req2)
}

func (c *Client) fetchBearerToken(ctx context.Context, challenge string) (string, error) {
	params := parseAuthParams(challenge[len("Bearer "):])
	realm := params["realm"]
	if realm == "" {
		return "", fmt.Errorf("ocipull: bearer challenge missing realm")
	}
	u, err := url.Parse(realm)
	if err != nil {
		return "", err
	}
	q := u.Query()
	if svc := params["service"]; svc != "" {
		q.Set("service", svc)
	}
	if scope := params["scope"]; scope != "" {
		q.Set("scope", scope)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	if c.cfg.Username != "" || c.cfg.Password != "" {
		req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ocipull: token endpoint HTTP %d", resp.StatusCode)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return "", err
	}
	if tok.Token != "" {
		return tok.Token, nil
	}
	if tok.AccessToken != "" {
		return tok.AccessToken, nil
	}
	return "", fmt.Errorf("ocipull: empty token from %s", realm)
}

func parseAuthParams(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	return out
}

func writeTarBytes(tw *tar.Writer, name string, data []byte) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    0o644,
		Size:    int64(len(data)),
		ModTime: time.Now().UTC(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func trimDigestPrefix(d string) string {
	if _, hexPart, ok := strings.Cut(d, ":"); ok {
		return hexPart
	}
	return d
}

func cacheKey(ref, osName, arch string) string {
	sum := sha256.Sum256([]byte(ref + "|" + osName + "|" + arch))
	return hex.EncodeToString(sum[:12])
}
