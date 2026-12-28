// SPDX-License-Identifier: AGPL-3.0-or-later

package blobstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ErrUpstreamMutated        = errors.New("blobstore: upstream artifact changed during pass-through stream")
	ErrRangeUnsupported       = errors.New("blobstore: upstream server does not support HTTP Range requests")
	ErrSwitchStorageForbidden = errors.New("blobstore: local disk caching of OS/ISO artifacts is disabled under SHOAL_STORAGE_PROFILE=switch")
)

const (
	defaultPassthroughBufBytes = 4 << 20
	minPassthroughBufBytes     = 64 << 10
	maxPassthroughBufBytes     = 64 << 20
	defaultRangeBlockBytes     = 1 << 20
	maxRangeSlots              = 8
	rangeRequestTimeout        = 60 * time.Second
)

type RangeReaderOptions struct {
	Client      *http.Client
	URL         string
	Username    string
	Password    string
	BearerToken string
	BufferBytes int
}

type rangeSlot struct {
	index    int64
	data     []byte
	lastUsed uint64
}

type rangeFetch struct {
	done chan struct{}
	data []byte
	err  error
}

type RangeReader struct {
	client       *http.Client
	rawURL       string
	authUser     string
	authPass     string
	bearerToken  string
	bufSize      int
	blockSize    int
	slotCount    int
	size         int64
	etag         string
	lastModified string
	modTime      time.Time

	mu       sync.Mutex
	slots    []rangeSlot
	inflight map[int64]*rangeFetch
	clock    uint64
}

func NewRangeReader(ctx context.Context, opts RangeReaderOptions) (*RangeReader, error) {
	if strings.TrimSpace(opts.URL) == "" {
		return nil, fmt.Errorf("blobstore: range reader URL required")
	}
	hc := opts.Client
	if hc == nil {
		hc = &http.Client{Timeout: rangeRequestTimeout}
	}
	bufSize := clampPassthroughBuffer(opts.BufferBytes)
	blockSize, slotCount := rangeCacheLayout(bufSize)
	rr := &RangeReader{
		client:      hc,
		rawURL:      strings.TrimSpace(opts.URL),
		authUser:    opts.Username,
		authPass:    opts.Password,
		bearerToken: opts.BearerToken,
		bufSize:     bufSize,
		blockSize:   blockSize,
		slotCount:   slotCount,
		slots:       make([]rangeSlot, slotCount),
		inflight:    make(map[int64]*rangeFetch),
	}
	for i := range rr.slots {
		rr.slots[i].index = -1
	}

	req, err := rr.newRequest(ctx, http.MethodHead)
	if err != nil {
		return nil, err
	}
	resp, err := rr.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("blobstore: pass-through HEAD: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("blobstore: pass-through HEAD HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength <= 0 {
		return nil, fmt.Errorf("%w: upstream Content-Length missing or zero", ErrRangeUnsupported)
	}

	rr.size = resp.ContentLength
	rr.etag = strings.TrimSpace(resp.Header.Get("ETag"))
	rr.lastModified = strings.TrimSpace(resp.Header.Get("Last-Modified"))
	if rr.lastModified != "" {
		if t, perr := http.ParseTime(rr.lastModified); perr == nil {
			rr.modTime = t.UTC()
		}
	}
	if rr.modTime.IsZero() {
		rr.modTime = time.Now().UTC()
	}

	acceptRanges := strings.ToLower(resp.Header.Get("Accept-Ranges"))
	if !strings.Contains(acceptRanges, "bytes") {
		if err := rr.probeRange(ctx); err != nil {
			return nil, err
		}
	}
	return rr, nil
}

func clampPassthroughBuffer(n int) int {
	if n <= 0 {
		return defaultPassthroughBufBytes
	}
	if n < minPassthroughBufBytes {
		return minPassthroughBufBytes
	}
	if n > maxPassthroughBufBytes {
		return maxPassthroughBufBytes
	}
	return n
}

func rangeCacheLayout(bufSize int) (blockSize, slotCount int) {
	blockSize = min(defaultRangeBlockBytes, bufSize)
	if blockSize <= 0 {
		blockSize = minPassthroughBufBytes
	}
	slotCount = bufSize / blockSize
	slotCount = max(slotCount, 1)
	slotCount = min(slotCount, maxRangeSlots)
	return blockSize, slotCount
}

func (r *RangeReader) Size() int64        { return r.size }
func (r *RangeReader) ETag() string       { return r.etag }
func (r *RangeReader) ModTime() time.Time { return r.modTime }
func (r *RangeReader) URL() string        { return r.rawURL }

func (r *RangeReader) newRequest(ctx context.Context, method string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.rawURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	if r.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearerToken)
	} else if r.authUser != "" || r.authPass != "" {
		req.SetBasicAuth(r.authUser, r.authPass)
	}
	return req, nil
}

func (r *RangeReader) probeRange(ctx context.Context) error {
	req, err := r.newRequest(ctx, http.MethodGet)
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("blobstore: pass-through range probe: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("%w: probe HTTP %d", ErrRangeUnsupported, resp.StatusCode)
	}
	total, ok := parseContentRangeTotal(resp.Header.Get("Content-Range"))
	if !ok || total != r.size {
		return fmt.Errorf("%w: invalid probe Content-Range %q", ErrRangeUnsupported, resp.Header.Get("Content-Range"))
	}
	return r.checkConsistency(resp.Header)
}

func (r *RangeReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("blobstore: negative ReadAt offset %d", off)
	}
	if off >= r.size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}

	totalRead := 0
	for totalRead < len(p) {
		cur := off + int64(totalRead)
		if cur >= r.size {
			return totalRead, io.EOF
		}
		blockIdx := cur / int64(r.blockSize)
		data, err := r.block(blockIdx)
		if err != nil {
			if totalRead > 0 {
				return totalRead, nil
			}
			return 0, err
		}
		rel := int(cur - blockIdx*int64(r.blockSize))
		if rel >= len(data) {
			if totalRead > 0 {
				return totalRead, io.EOF
			}
			return 0, io.EOF
		}
		n := copy(p[totalRead:], data[rel:])
		totalRead += n
	}
	return totalRead, nil
}

func (r *RangeReader) block(index int64) ([]byte, error) {
	r.mu.Lock()
	if data, ok := r.lookupLocked(index); ok {
		r.mu.Unlock()
		return data, nil
	}
	if fetch, ok := r.inflight[index]; ok {
		r.mu.Unlock()
		<-fetch.done
		return fetch.data, fetch.err
	}
	fetch := &rangeFetch{done: make(chan struct{})}
	r.inflight[index] = fetch
	r.mu.Unlock()

	data, err := r.fetchBlock(index)

	r.mu.Lock()
	fetch.data = data
	fetch.err = err
	delete(r.inflight, index)
	if err == nil {
		r.storeLocked(index, data)
	}
	close(fetch.done)
	r.mu.Unlock()
	return data, err
}

func (r *RangeReader) lookupLocked(index int64) ([]byte, bool) {
	for i := range r.slots {
		if r.slots[i].index == index && len(r.slots[i].data) > 0 {
			r.clock++
			r.slots[i].lastUsed = r.clock
			return r.slots[i].data, true
		}
	}
	return nil, false
}

func (r *RangeReader) storeLocked(index int64, data []byte) {
	r.clock++
	victim := 0
	for i := range r.slots {
		if r.slots[i].index == index || r.slots[i].index < 0 {
			victim = i
			break
		}
		if r.slots[i].lastUsed < r.slots[victim].lastUsed {
			victim = i
		}
	}
	r.slots[victim] = rangeSlot{index: index, data: data, lastUsed: r.clock}
}

func (r *RangeReader) fetchBlock(index int64) ([]byte, error) {
	start := index * int64(r.blockSize)
	if start >= r.size {
		return nil, io.EOF
	}
	wantLen := min(int64(r.blockSize), r.size-start)
	end := start + wantLen - 1

	ctx, cancel := context.WithTimeout(context.Background(), rangeRequestTimeout)
	defer cancel()

	req, err := r.newRequest(ctx, http.MethodGet)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	if r.etag != "" {
		req.Header.Set("If-Match", r.etag)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("blobstore: pass-through GET range %d-%d: %w", start, end, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusPreconditionFailed {
		return nil, fmt.Errorf("%w: HTTP 412", ErrUpstreamMutated)
	}
	if resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("blobstore: pass-through GET range HTTP %d", resp.StatusCode)
	}
	if err := r.checkConsistency(resp.Header); err != nil {
		return nil, err
	}
	crStart, crEnd, crTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
	if !ok || crTotal != r.size {
		return nil, fmt.Errorf("%w: Content-Range %q does not match size %d", ErrUpstreamMutated, resp.Header.Get("Content-Range"), r.size)
	}
	if crStart != start || crEnd < start || crEnd > end {
		return nil, fmt.Errorf("blobstore: unexpected Content-Range %q for request %d-%d", resp.Header.Get("Content-Range"), start, end)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxPassthroughBufBytes)+1))
	if err != nil {
		return nil, fmt.Errorf("blobstore: read pass-through range: %w", err)
	}
	expected := crEnd - crStart + 1
	if int64(len(data)) != expected || int64(len(data)) > int64(r.blockSize) {
		return nil, fmt.Errorf("%w: range body length %d != expected %d", ErrUpstreamMutated, len(data), expected)
	}
	return data, nil
}

func (r *RangeReader) checkConsistency(h http.Header) error {
	if r.etag != "" {
		got := strings.TrimSpace(h.Get("ETag"))
		if got != r.etag {
			return fmt.Errorf("%w: ETag changed from %q to %q", ErrUpstreamMutated, r.etag, got)
		}
		return nil
	}
	if r.lastModified != "" {
		got := strings.TrimSpace(h.Get("Last-Modified"))
		if got != r.lastModified {
			return fmt.Errorf("%w: Last-Modified changed from %q to %q", ErrUpstreamMutated, r.lastModified, got)
		}
	}
	return nil
}

func parseContentRangeTotal(hdr string) (int64, bool) {
	_, _, total, ok := parseContentRange(hdr)
	return total, ok
}

func parseContentRange(hdr string) (start, end, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(hdr), "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	span, totalStr, found := strings.Cut(rest, "/")
	if !found || totalStr == "*" {
		return 0, 0, 0, false
	}
	startStr, endStr, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	s, err1 := strconv.ParseInt(startStr, 10, 64)
	e, err2 := strconv.ParseInt(endStr, 10, 64)
	tot, err3 := strconv.ParseInt(totalStr, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || s < 0 || e < s || tot <= 0 {
		return 0, 0, 0, false
	}
	return s, e, tot, true
}
