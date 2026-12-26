// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
)

const (
	defaultGuestBootstrapTTL     = 15 * time.Minute
	defaultGuestPollTimeout      = 30 * time.Second
	defaultGuestHeartbeatTimeout = 45 * time.Second
	defaultDualHTTPSGrace        = 15 * time.Second
	defaultGuestRPCMaxBytes      = int64(16 << 20)
	maxGuestUploadBytes          = int64(512 << 20)

	BootDeliveryVirtualMedia = "virtual-media"
	BootDeliveryIPXE         = "ipxe"
)

var (
	errHTTPSDisconnected = errors.New("guest HTTPS session disconnected")
	safeUploadIDRe       = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type GuestReadyResponse struct {
	SessionToken string `json:"session_token"`
	JobID        string `json:"job_id"`
	DeviceID     string `json:"device_id"`
	RPCMaxBytes  int64  `json:"rpc_max_bytes"`
}

type IPXEBootConfig struct {
	JobID          string
	DeviceID       string
	GuestBaseURL   string
	BootstrapToken string
	CASHA256       string
	Transport      string
	ReadOnlyDisks  bool
}

type guestBootstrapToken struct {
	id        string
	secret    string
	jobID     string
	deviceID  string
	transport string
	roDisks   bool
	expiresAt time.Time
}

type ipxeBootBinding struct {
	jobID          string
	deviceID       string
	uuid           string
	macs           []string
	bootstrapToken string
	transport      string
	roDisks        bool
	expiresAt      time.Time
}

type jobHTTPSession struct {
	id       string
	secret   string
	jobID    string
	deviceID string
	closeCh  chan struct{}
	readyCh  chan struct{}
	reqQueue chan agent.GuestRPCRequest

	mu              sync.Mutex
	closed          bool
	connected       bool
	activePollers   int
	lastPollAt      time.Time
	hello           agent.GuestHello
	fallbackEmitted bool
	pending         map[string]chan guestRPCOutcome
}

func newJobHTTPSession(id, secret, jobID, deviceID string, hello agent.GuestHello) *jobHTTPSession {
	now := time.Now().UTC()
	s := &jobHTTPSession{
		id:         id,
		secret:     secret,
		jobID:      jobID,
		deviceID:   deviceID,
		closeCh:    make(chan struct{}),
		readyCh:    make(chan struct{}),
		reqQueue:   make(chan agent.GuestRPCRequest, 16),
		connected:  true,
		lastPollAt: now,
		hello:      hello,
		pending:    make(map[string]chan guestRPCOutcome),
	}
	close(s.readyCh)
	return s
}

func (s *jobHTTPSession) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.connected = false
	close(s.closeCh)
	for id, ch := range s.pending {
		select {
		case ch <- guestRPCOutcome{err: errHTTPSDisconnected}:
		default:
		}
		delete(s.pending, id)
	}
	s.mu.Unlock()
}

func (s *jobHTTPSession) isHealthy(heartbeatTimeout time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if s.activePollers > 0 {
		return true
	}
	if !s.connected || s.lastPollAt.IsZero() {
		return false
	}
	return time.Since(s.lastPollAt) <= heartbeatTimeout
}

func parsePrefixedToken(raw, prefix string) (id, secret string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	rest, has := strings.CutPrefix(trimmed, prefix+"_")
	if !has {
		return "", "", false
	}
	id, secret, hasSep := strings.Cut(rest, "_")
	if !hasSep || id == "" || secret == "" {
		return "", "", false
	}
	return id, secret, true
}

func normalizeMAC(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", ":")
	if s == "" || s == "00:00:00:00:00:00" {
		return ""
	}
	return s
}

func normalizeUUID(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func parseGuestTransport(raw, fallback string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		v = strings.ToLower(strings.TrimSpace(fallback))
	}
	if v == "" {
		v = string(agent.TransportSOL)
	}
	switch v {
	case string(agent.TransportSOL), string(agent.TransportHTTPS), string(agent.TransportDual):
		return v, nil
	default:
		return "", fmt.Errorf("%w: invalid guest transport %q (want sol, dual, or https)", ErrValidation, raw)
	}
}

func parseBootDelivery(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return BootDeliveryVirtualMedia, nil
	}
	switch v {
	case BootDeliveryVirtualMedia, BootDeliveryIPXE:
		return v, nil
	default:
		return "", fmt.Errorf("%w: invalid boot_delivery %q (want virtual-media or ipxe)", ErrValidation, raw)
	}
}

func (k *Kernel) GuestBaseURL() string {
	if u := strings.TrimRight(strings.TrimSpace(k.guestBaseURL), "/"); u != "" {
		return u
	}
	if k.isoBaseURL != "" {
		if parsed, err := url.Parse(k.isoBaseURL); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			return parsed.Scheme + "://" + parsed.Host
		}
	}
	addr := k.httpAddr
	if addr == "" {
		addr = "localhost:8088"
	} else if strings.HasPrefix(addr, ":") {
		addr = "localhost" + addr
	}
	return "http://" + addr
}

func (k *Kernel) GuestRPCMaxBytes() int64 {
	if k.guestRPCMaxBytes > 0 {
		return k.guestRPCMaxBytes
	}
	return defaultGuestRPCMaxBytes
}

func (k *Kernel) GuestUploadMaxBytes() int64 {
	return max(k.GuestRPCMaxBytes(), maxGuestUploadBytes)
}

func (k *Kernel) GuestPollTimeout() time.Duration {
	if k.guestPollTimeout > 0 {
		return k.guestPollTimeout
	}
	return defaultGuestPollTimeout
}

func (k *Kernel) guestHeartbeatTimeout() time.Duration {
	if k.guestHeartbeatTimeoutVal > 0 {
		return k.guestHeartbeatTimeoutVal
	}
	return defaultGuestHeartbeatTimeout
}

func (k *Kernel) dualHTTPSGraceDuration() time.Duration {
	if k.dualHTTPSGrace > 0 {
		return k.dualHTTPSGrace
	}
	return defaultDualHTTPSGrace
}

func (k *Kernel) TLSCertSHA256() string {
	return k.tlsCertSHA256
}

func (k *Kernel) mintGuestBootstrapTokenLocked(jobID, deviceID, transport string, roDisks bool) string {
	if k.guestTokens == nil {
		k.guestTokens = make(map[string]*guestBootstrapToken)
	}
	for id, tok := range k.guestTokens {
		if tok.jobID == jobID {
			delete(k.guestTokens, id)
		}
	}
	id := randToken(8)
	secret := randToken(16)
	k.guestTokens[id] = &guestBootstrapToken{
		id:        id,
		secret:    secret,
		jobID:     jobID,
		deviceID:  deviceID,
		transport: transport,
		roDisks:   roDisks,
		expiresAt: time.Now().UTC().Add(defaultGuestBootstrapTTL),
	}
	return "gtok_" + id + "_" + secret
}

func (k *Kernel) teardownGuestHTTPSLocked(jobID string) {
	for id, tok := range k.guestTokens {
		if tok.jobID == jobID {
			delete(k.guestTokens, id)
		}
	}
	delete(k.ipxeBindings, jobID)
	if sess, ok := k.httpSessions[jobID]; ok {
		delete(k.httpSessions, jobID)
		delete(k.httpSessionByID, sess.id)
		sess.close()
	}
}

func (k *Kernel) activeGuestTransportsLocked(jobID string) []string {
	var out []string
	if solSess := k.solSessions[jobID]; solSess != nil {
		solSess.mu.Lock()
		solReady := solSess.connected && solSess.guestReady
		solSess.mu.Unlock()
		if solReady {
			out = append(out, string(agent.TransportSOL))
		}
	}
	if httpSess := k.httpSessions[jobID]; httpSess != nil && httpSess.isHealthy(k.guestHeartbeatTimeout()) {
		out = append(out, string(agent.TransportHTTPS))
	}
	return out
}

func (k *Kernel) activeGuestTransports(jobID string) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.activeGuestTransportsLocked(jobID)
}

func (k *Kernel) authenticateGuestSession(rawToken string) (*jobHTTPSession, error) {
	id, secret, ok := parsePrefixedToken(rawToken, "gsess")
	if !ok {
		return nil, fmt.Errorf("%w: invalid guest session token", ErrUnauthorized)
	}
	k.mu.Lock()
	sess, exists := k.httpSessionByID[id]
	if !exists || subtle.ConstantTimeCompare([]byte(sess.secret), []byte(secret)) != 1 {
		k.mu.Unlock()
		return nil, fmt.Errorf("%w: unknown guest session token", ErrUnauthorized)
	}
	j := k.jobs[sess.jobID]
	if j == nil || !isLeaseHoldingState(j.State) {
		delete(k.httpSessions, sess.jobID)
		delete(k.httpSessionByID, sess.id)
		sess.close()
		k.mu.Unlock()
		return nil, fmt.Errorf("%w: guest session expired or job ended", ErrUnauthorized)
	}
	k.mu.Unlock()
	sess.mu.Lock()
	closed := sess.closed
	sess.mu.Unlock()
	if closed {
		return nil, fmt.Errorf("%w: guest session closed", ErrUnauthorized)
	}
	return sess, nil
}

func (k *Kernel) GuestSessionReady(ctx context.Context, rawToken string, hello agent.GuestHello) (GuestReadyResponse, error) {
	id, secret, ok := parsePrefixedToken(rawToken, "gtok")
	if !ok {
		return GuestReadyResponse{}, fmt.Errorf("%w: invalid guest bootstrap token", ErrUnauthorized)
	}

	k.mu.Lock()
	tok, exists := k.guestTokens[id]
	if !exists || subtle.ConstantTimeCompare([]byte(tok.secret), []byte(secret)) != 1 {
		k.mu.Unlock()
		return GuestReadyResponse{}, fmt.Errorf("%w: unknown or already used bootstrap token", ErrUnauthorized)
	}
	delete(k.guestTokens, id)
	if time.Now().UTC().After(tok.expiresAt) {
		delete(k.ipxeBindings, tok.jobID)
		k.mu.Unlock()
		return GuestReadyResponse{}, fmt.Errorf("%w: bootstrap token expired", ErrUnauthorized)
	}
	j := k.jobs[tok.jobID]
	if j == nil || !isLeaseHoldingState(j.State) {
		delete(k.ipxeBindings, tok.jobID)
		k.mu.Unlock()
		return GuestReadyResponse{}, fmt.Errorf("%w: job is no longer active", ErrUnauthorized)
	}
	delete(k.ipxeBindings, tok.jobID)

	if prev := k.httpSessions[tok.jobID]; prev != nil {
		delete(k.httpSessionByID, prev.id)
		prev.close()
	}
	sessID := randToken(8)
	sessSecret := randToken(16)
	sess := newJobHTTPSession(sessID, sessSecret, tok.jobID, tok.deviceID, hello)
	if k.httpSessions == nil {
		k.httpSessions = make(map[string]*jobHTTPSession)
	}
	if k.httpSessionByID == nil {
		k.httpSessionByID = make(map[string]*jobHTTPSession)
	}
	k.httpSessions[tok.jobID] = sess
	k.httpSessionByID[sessID] = sess
	k.mergeHardwareTagsLocked(j, hello.HardwareTags)
	transports := k.activeGuestTransportsLocked(tok.jobID)
	k.broadcastHTTPSReadyLocked(tok.jobID)
	k.mu.Unlock()

	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: tok.deviceID,
		JobID:    tok.jobID,
		Source:   "guest",
		Type:     "guest.ready",
		Summary:  fmt.Sprintf("shoal-guestd ready over https (%s/%s, ro_disks=%v)", hello.OS, hello.Arch, hello.ReadOnlyDisks),
		Data: map[string]any{
			"transport":       string(agent.TransportHTTPS),
			"transports":      transports,
			"hostname":        hello.Hostname,
			"os":              hello.OS,
			"arch":            hello.Arch,
			"cdrom_mount":     hello.CDROMMount,
			"cdrom_files":     hello.CDROMFiles,
			"read_only_disks": hello.ReadOnlyDisks,
		},
	})
	return GuestReadyResponse{
		SessionToken: "gsess_" + sessID + "_" + sessSecret,
		JobID:        tok.jobID,
		DeviceID:     tok.deviceID,
		RPCMaxBytes:  k.GuestRPCMaxBytes(),
	}, nil
}

func (k *Kernel) broadcastHTTPSReadyLocked(jobID string) {
	if ch, ok := k.httpsWaiters[jobID]; ok {
		close(ch)
		delete(k.httpsWaiters, jobID)
	}
}

func (k *Kernel) httpsReadyWaitChan(jobID string) <-chan struct{} {
	k.mu.Lock()
	defer k.mu.Unlock()
	if sess := k.httpSessions[jobID]; sess != nil && sess.isHealthy(k.guestHeartbeatTimeout()) {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	if k.httpsWaiters == nil {
		k.httpsWaiters = make(map[string]chan struct{})
	}
	ch, ok := k.httpsWaiters[jobID]
	if !ok {
		ch = make(chan struct{})
		k.httpsWaiters[jobID] = ch
	}
	return ch
}

func (k *Kernel) mergeHardwareTagsLocked(j *AgentJob, hwTags []string) {
	if j == nil || len(hwTags) == 0 {
		return
	}
	existing := make(map[string]bool, len(j.FingerprintTags))
	for _, t := range j.FingerprintTags {
		existing[strings.ToLower(t)] = true
	}
	added := false
	for _, t := range hwTags {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt != "" && !existing[lt] {
			j.FingerprintTags = append(j.FingerprintTags, lt)
			existing[lt] = true
			added = true
		}
	}
	if added {
		j.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(j)
	}
}

func (k *Kernel) PollGuestRPC(ctx context.Context, rawSessionToken string, timeout time.Duration) (agent.GuestRPCRequest, bool, error) {
	sess, err := k.authenticateGuestSession(rawSessionToken)
	if err != nil {
		return agent.GuestRPCRequest{}, false, err
	}
	if timeout <= 0 {
		timeout = k.GuestPollTimeout()
	}

	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		return agent.GuestRPCRequest{}, false, fmt.Errorf("%w: guest session closed", ErrUnauthorized)
	}
	sess.activePollers++
	sess.connected = true
	sess.lastPollAt = time.Now().UTC()
	sess.fallbackEmitted = false
	sess.mu.Unlock()

	defer func() {
		sess.mu.Lock()
		if sess.activePollers > 0 {
			sess.activePollers--
		}
		if ctx.Err() != nil && sess.activePollers == 0 {
			sess.connected = false
		}
		sess.mu.Unlock()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case req := <-sess.reqQueue:
		sess.mu.Lock()
		sess.lastPollAt = time.Now().UTC()
		sess.mu.Unlock()
		return req, true, nil
	case <-timer.C:
		sess.mu.Lock()
		sess.lastPollAt = time.Now().UTC()
		sess.mu.Unlock()
		return agent.GuestRPCRequest{}, false, nil
	case <-sess.closeCh:
		return agent.GuestRPCRequest{}, false, fmt.Errorf("%w: guest session closed", ErrUnauthorized)
	case <-ctx.Done():
		return agent.GuestRPCRequest{}, false, nil
	}
}

func (k *Kernel) SubmitGuestRPCResult(_ context.Context, rawSessionToken, rpcID string, resp agent.GuestRPCResponse) error {
	sess, err := k.authenticateGuestSession(rawSessionToken)
	if err != nil {
		return err
	}
	id := strings.TrimSpace(rpcID)
	if id == "" {
		id = strings.TrimSpace(resp.ID)
	}
	if id == "" {
		return fmt.Errorf("%w: rpc id is required", ErrValidation)
	}
	resp.ID = id

	sess.mu.Lock()
	sess.lastPollAt = time.Now().UTC()
	sess.connected = true
	ch, ok := sess.pending[id]
	if ok {
		delete(sess.pending, id)
	}
	sess.mu.Unlock()

	if !ok {
		return fmt.Errorf("%w: unknown pending rpc %q", ErrNotFound, id)
	}
	select {
	case ch <- guestRPCOutcome{resp: resp}:
	default:
	}
	return nil
}

func (k *Kernel) ResolveGuestBlob(rawSessionToken, blobID string) (blobstore.ResolvedSource, error) {
	sess, err := k.authenticateGuestSession(rawSessionToken)
	if err != nil {
		return blobstore.ResolvedSource{}, err
	}
	res, err := k.blobs.Resolve(blobID)
	if err != nil {
		return blobstore.ResolvedSource{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	if res.Meta.EphemeralRAM && res.Meta.JobID != "" && res.Meta.JobID != sess.jobID {
		return blobstore.ResolvedSource{}, fmt.Errorf("%w: blob %q belongs to another job", ErrPolicyBlocked, blobID)
	}
	return res, nil
}

func (k *Kernel) UploadGuestBlob(ctx context.Context, rawSessionToken, uploadID, filename string, r io.Reader, maxBytes int64) (blobstore.Meta, error) {
	sess, err := k.authenticateGuestSession(rawSessionToken)
	if err != nil {
		return blobstore.Meta{}, err
	}
	id := strings.TrimSpace(uploadID)
	if id == "" || strings.Contains(id, "..") || !safeUploadIDRe.MatchString(id) {
		return blobstore.Meta{}, fmt.Errorf("%w: invalid upload_id %q", ErrValidation, uploadID)
	}
	if maxBytes <= 0 {
		maxBytes = k.GuestUploadMaxBytes()
	}
	meta, err := k.blobs.PutReader(ctx, blobstore.PutReaderRequest{
		JobID:    sess.jobID,
		Filename: filename,
		Reader:   r,
		MaxBytes: maxBytes,
		Source:   "guest_upload",
		Labels: map[string]string{
			"upload_id": id,
			"job_id":    sess.jobID,
		},
	})
	if err != nil {
		if errors.Is(err, blobstore.ErrBlobTooLarge) {
			return blobstore.Meta{}, err
		}
		return blobstore.Meta{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: sess.deviceID,
		JobID:    sess.jobID,
		Source:   "blob",
		Type:     "blob.uploaded",
		Summary:  fmt.Sprintf("guest uploaded %s (%d bytes)", meta.Filename, meta.SizeBytes),
		Data: map[string]any{
			"blob_id":    meta.ID,
			"upload_id":  id,
			"filename":   meta.Filename,
			"size_bytes": meta.SizeBytes,
			"sha256":     meta.SHA256,
		},
	})
	return meta, nil
}

func (k *Kernel) LookupIPXEBoot(mac, uuid string) (IPXEBootConfig, bool) {
	normMAC := normalizeMAC(mac)
	normUUID := normalizeUUID(uuid)
	if normMAC == "" && normUUID == "" {
		return IPXEBootConfig{}, false
	}
	now := time.Now().UTC()
	k.mu.Lock()
	defer k.mu.Unlock()
	for jobID, b := range k.ipxeBindings {
		if now.After(b.expiresAt) {
			delete(k.ipxeBindings, jobID)
			continue
		}
		j := k.jobs[jobID]
		if j == nil || !isLeaseHoldingState(j.State) {
			delete(k.ipxeBindings, jobID)
			continue
		}
		matched := false
		if normUUID != "" && b.uuid != "" && normUUID == b.uuid {
			matched = true
		}
		if !matched && normMAC != "" && slices.Contains(b.macs, normMAC) {
			matched = true
		}
		if matched {
			return IPXEBootConfig{
				JobID:          b.jobID,
				DeviceID:       b.deviceID,
				GuestBaseURL:   k.GuestBaseURL(),
				BootstrapToken: b.bootstrapToken,
				CASHA256:       k.tlsCertSHA256,
				Transport:      b.transport,
				ReadOnlyDisks:  b.roDisks,
			}, true
		}
	}
	return IPXEBootConfig{}, false
}

func (k *Kernel) sendGuestRPCOnHTTPS(ctx context.Context, sess *jobHTTPSession, req agent.GuestRPCRequest) (agent.GuestRPCResponse, error) {
	if req.ID == "" {
		req.ID = "rpc_" + randToken(5)
	}
	outCh := make(chan guestRPCOutcome, 1)
	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		return agent.GuestRPCResponse{}, errHTTPSDisconnected
	}
	sess.pending[req.ID] = outCh
	sess.mu.Unlock()

	defer func() {
		sess.mu.Lock()
		delete(sess.pending, req.ID)
		sess.mu.Unlock()
	}()

	select {
	case sess.reqQueue <- req:
	case <-sess.closeCh:
		return agent.GuestRPCResponse{}, errHTTPSDisconnected
	case <-ctx.Done():
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: enqueue guest.%s RPC over HTTPS: %w", ErrTimeout, req.Method, ctx.Err())
	}

	select {
	case out := <-outCh:
		if out.err != nil {
			return agent.GuestRPCResponse{}, out.err
		}
		return out.resp, nil
	case <-sess.closeCh:
		return agent.GuestRPCResponse{}, errHTTPSDisconnected
	case <-ctx.Done():
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: waiting for guest.%s RPC reply over HTTPS: %w", ErrTimeout, req.Method, ctx.Err())
	}
}
