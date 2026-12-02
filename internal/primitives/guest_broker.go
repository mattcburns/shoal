// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
)

const (
	// DefaultGuestBootstrapTTL is how long a single-use gtok_ bootstrap token
	// stays valid while waiting for shoal-live to boot and dial /v1/guest/ready.
	DefaultGuestBootstrapTTL = 15 * time.Minute
	// DefaultGuestPollWait is the default long-poll timeout for GET /v1/guest/poll.
	DefaultGuestPollWait = 25 * time.Second
	// MaxGuestPollWait caps long-poll duration for GET /v1/guest/poll.
	MaxGuestPollWait = 30 * time.Second
)

const (
	guestBootstrapPrefix = "gtok_"
	guestSessionPrefix   = "gsess_"
)

// GuestBroker manages in-memory ephemeral bootstrap/session tokens and
// long-poll RPC queues for in-band HTTP shoal-guestd sessions.
// Tokens are strictly in-RAM, never persisted to disk, and never logged.
type GuestBroker struct {
	mu       sync.Mutex
	now      func() time.Time
	onReady  func(ctx context.Context, jobID, deviceID string, hello agent.GuestHello)
	sessions map[string]*httpGuestSession // jobID -> active session
}

type httpGuestSession struct {
	jobID              string
	deviceID           string
	bootstrapToken     string
	bootstrapExpiresAt time.Time
	sessionToken       string
	ready              bool
	hello              agent.GuestHello
	revoked            bool
	pxe                *PXEBootSpec

	readyCh    chan struct{}
	closedCh   chan struct{}
	pollNotify chan struct{}

	rpcMu      sync.Mutex // serializes CallRPC calls on this session
	pendingReq *agent.GuestRPCRequest
	inFlight   map[string]chan agent.GuestRPCResponse
}

// PXEBootSpec holds the pending BYO-iPXE boot parameters for an active job.
type PXEBootSpec struct {
	MACs          []string
	SMBIOSUUID    string
	ReadOnlyDisks bool
	Net           *agent.GuestNetConfig
}

// PXEBootMatch is returned by MatchPXEBoot for GET /v1/boot/ipxe.
type PXEBootMatch struct {
	JobID          string
	DeviceID       string
	BootstrapToken string
	ReadOnlyDisks  bool
	Net            *agent.GuestNetConfig
}

// NewGuestBroker constructs a GuestBroker with an optional ready callback.
func NewGuestBroker(onReady func(ctx context.Context, jobID, deviceID string, hello agent.GuestHello)) *GuestBroker {
	return &GuestBroker{
		now:      time.Now,
		onReady:  onReady,
		sessions: make(map[string]*httpGuestSession),
	}
}

// SetClock overrides the broker's clock (for deterministic unit tests).
func (b *GuestBroker) SetClock(fn func() time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if fn == nil {
		b.now = time.Now
		return
	}
	b.now = fn
}

func generateGuestToken(prefix string) (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("guest broker: generate token: %w", err)
	}
	return prefix + hex.EncodeToString(buf[:]), nil
}

// MintBootstrap creates a single-use gtok_ bootstrap token scoped to (jobID, deviceID).
// Any previous HTTP guest session for the same jobID is cleanly replaced and closed
// (supporting multi-boot jobs that call guest.boot-live more than once).
func (b *GuestBroker) MintBootstrap(jobID, deviceID string, ttl time.Duration) (string, error) {
	if strings.TrimSpace(jobID) == "" {
		return "", fmt.Errorf("%w: job_id is required", ErrValidation)
	}
	if ttl <= 0 {
		ttl = DefaultGuestBootstrapTTL
	}
	tok, err := generateGuestToken(guestBootstrapPrefix)
	if err != nil {
		return "", err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if old, ok := b.sessions[jobID]; ok {
		b.closeSessionLocked(old)
	}
	b.sessions[jobID] = &httpGuestSession{
		jobID:              jobID,
		deviceID:           deviceID,
		bootstrapToken:     tok,
		bootstrapExpiresAt: b.now().Add(ttl),
		readyCh:            make(chan struct{}),
		closedCh:           make(chan struct{}),
		pollNotify:         make(chan struct{}, 1),
		inFlight:           make(map[string]chan agent.GuestRPCResponse),
	}
	return tok, nil
}

// ExchangeReady validates a single-use gtok_ bootstrap token, immediately burns it
// to prevent replay, mints an in-memory gsess_ session token, records hello,
// unblocks WaitReady, and invokes the onReady callback.
func (b *GuestBroker) ExchangeReady(ctx context.Context, bootstrapToken string, hello agent.GuestHello) (jobID, deviceID, sessionToken string, err error) {
	if !strings.HasPrefix(bootstrapToken, guestBootstrapPrefix) {
		return "", "", "", fmt.Errorf("%w: invalid guest bootstrap token", ErrUnauthorized)
	}
	newSessionTok, err := generateGuestToken(guestSessionPrefix)
	if err != nil {
		return "", "", "", err
	}

	b.mu.Lock()
	var matched *httpGuestSession
	for _, s := range b.sessions {
		if s.revoked || s.bootstrapToken == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(bootstrapToken), []byte(s.bootstrapToken)) == 1 {
			matched = s
		}
	}
	if matched == nil {
		b.mu.Unlock()
		return "", "", "", fmt.Errorf("%w: unknown or already used guest bootstrap token", ErrUnauthorized)
	}
	if b.now().After(matched.bootstrapExpiresAt) {
		matched.bootstrapToken = ""
		b.mu.Unlock()
		return "", "", "", fmt.Errorf("%w: guest bootstrap token expired", ErrUnauthorized)
	}
	// Burn the single-use bootstrap token immediately and clear any pending PXE spec.
	matched.bootstrapToken = ""
	matched.pxe = nil
	matched.sessionToken = newSessionTok
	matched.hello = hello
	if !matched.ready {
		matched.ready = true
		close(matched.readyCh)
	}
	jobID = matched.jobID
	deviceID = matched.deviceID
	onReady := b.onReady
	b.mu.Unlock()

	if onReady != nil {
		onReady(ctx, jobID, deviceID, hello)
	}
	return jobID, deviceID, newSessionTok, nil
}

// ValidateSession verifies an active gsess_ session token in constant time.
func (b *GuestBroker) ValidateSession(sessionToken string) (jobID, deviceID string, ok bool) {
	if !strings.HasPrefix(sessionToken, guestSessionPrefix) {
		return "", "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.findSessionByTokenLocked(sessionToken)
	if s == nil {
		return "", "", false
	}
	return s.jobID, s.deviceID, true
}

func (b *GuestBroker) findSessionByTokenLocked(sessionToken string) *httpGuestSession {
	if !strings.HasPrefix(sessionToken, guestSessionPrefix) {
		return nil
	}
	var matched *httpGuestSession
	for _, s := range b.sessions {
		if s.revoked || s.sessionToken == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(sessionToken), []byte(s.sessionToken)) == 1 {
			matched = s
		}
	}
	return matched
}

// WaitReady blocks until the guest for jobID completes ExchangeReady, the session
// is revoked/replaced, or ctx expires.
func (b *GuestBroker) WaitReady(ctx context.Context, jobID string) (agent.GuestHello, error) {
	b.mu.Lock()
	s := b.sessions[jobID]
	if s == nil || s.revoked {
		b.mu.Unlock()
		return agent.GuestHello{}, fmt.Errorf("%w: no active HTTP guest session for job %q", ErrPolicyBlocked, jobID)
	}
	if s.ready {
		h := s.hello
		b.mu.Unlock()
		return h, nil
	}
	readyCh := s.readyCh
	closedCh := s.closedCh
	b.mu.Unlock()

	select {
	case <-readyCh:
		b.mu.Lock()
		h := s.hello
		b.mu.Unlock()
		return h, nil
	case <-closedCh:
		return agent.GuestHello{}, fmt.Errorf("%w: HTTP guest session for job %q was revoked", ErrPolicyBlocked, jobID)
	case <-ctx.Done():
		return agent.GuestHello{}, fmt.Errorf("%w: timed out waiting for shoal-guestd ready over HTTP", ErrTimeout)
	}
}

// CallRPC enqueues req for the active HTTP guest session of jobID and blocks
// until the guest posts its GuestRPCResponse via SubmitResult, the session is
// revoked, or ctx expires. Concurrent calls on the same job are serialized.
func (b *GuestBroker) CallRPC(ctx context.Context, jobID string, req agent.GuestRPCRequest) (agent.GuestRPCResponse, error) {
	if strings.TrimSpace(req.ID) == "" {
		req.ID = "rpc_" + randToken(5)
	}

	b.mu.Lock()
	s := b.sessions[jobID]
	if s == nil || s.revoked || !s.ready {
		b.mu.Unlock()
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: HTTP guest session not ready for job %q", ErrHardware, jobID)
	}
	b.mu.Unlock()

	s.rpcMu.Lock()
	defer s.rpcMu.Unlock()

	b.mu.Lock()
	if s.revoked || b.sessions[jobID] != s {
		b.mu.Unlock()
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: HTTP guest session for job %q was revoked", ErrPolicyBlocked, jobID)
	}
	respCh := make(chan agent.GuestRPCResponse, 1)
	s.inFlight[req.ID] = respCh
	reqCopy := req
	s.pendingReq = &reqCopy
	closedCh := s.closedCh
	select {
	case s.pollNotify <- struct{}{}:
	default:
	}
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		delete(s.inFlight, req.ID)
		if s.pendingReq != nil && s.pendingReq.ID == req.ID {
			s.pendingReq = nil
		}
		b.mu.Unlock()
	}()

	select {
	case resp := <-respCh:
		return resp, nil
	case <-closedCh:
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: HTTP guest session for job %q was revoked", ErrPolicyBlocked, jobID)
	case <-ctx.Done():
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: waiting for guest.%s RPC reply over HTTP: %v", ErrTimeout, req.Method, ctx.Err())
	}
}

// Poll long-polls for the next queued GuestRPCRequest for sessionToken.
// Returns (req, true, nil) when a request is dispatched, (nil, false, nil)
// when the poll wait elapses with no work (HTTP 204), or an error on
// invalid/revoked session (ErrUnauthorized) or canceled request context.
func (b *GuestBroker) Poll(ctx context.Context, sessionToken string, wait time.Duration) (*agent.GuestRPCRequest, bool, error) {
	if wait <= 0 {
		wait = DefaultGuestPollWait
	}
	if wait > MaxGuestPollWait {
		wait = MaxGuestPollWait
	}

	b.mu.Lock()
	s := b.findSessionByTokenLocked(sessionToken)
	if s == nil {
		b.mu.Unlock()
		return nil, false, fmt.Errorf("%w: invalid or revoked guest session token", ErrUnauthorized)
	}
	if s.pendingReq != nil {
		req := s.pendingReq
		s.pendingReq = nil
		b.mu.Unlock()
		return req, true, nil
	}
	pollNotify := s.pollNotify
	closedCh := s.closedCh
	b.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()

	for {
		select {
		case <-pollNotify:
			b.mu.Lock()
			if s.revoked {
				b.mu.Unlock()
				return nil, false, fmt.Errorf("%w: guest session revoked", ErrUnauthorized)
			}
			if s.pendingReq != nil {
				req := s.pendingReq
				s.pendingReq = nil
				b.mu.Unlock()
				return req, true, nil
			}
			b.mu.Unlock()
		case <-closedCh:
			return nil, false, fmt.Errorf("%w: guest session revoked", ErrUnauthorized)
		case <-timer.C:
			return nil, false, nil
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
}

// SubmitResult delivers a guest's GuestRPCResponse to the waiting CallRPC caller.
func (b *GuestBroker) SubmitResult(sessionToken string, resp agent.GuestRPCResponse) error {
	if strings.TrimSpace(resp.ID) == "" {
		return fmt.Errorf("%w: response id is required", ErrValidation)
	}
	b.mu.Lock()
	s := b.findSessionByTokenLocked(sessionToken)
	if s == nil {
		b.mu.Unlock()
		return fmt.Errorf("%w: invalid or revoked guest session token", ErrUnauthorized)
	}
	ch, ok := s.inFlight[resp.ID]
	if !ok {
		b.mu.Unlock()
		return fmt.Errorf("%w: unknown or already completed guest rpc %q", ErrNotFound, resp.ID)
	}
	delete(s.inFlight, resp.ID)
	b.mu.Unlock()

	ch <- resp
	return nil
}

// RevokeJob invalidates any bootstrap or session token for jobID and unblocks
// all waiting WaitReady, CallRPC, and Poll goroutines.
func (b *GuestBroker) RevokeJob(jobID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.sessions[jobID]; ok {
		b.closeSessionLocked(s)
		delete(b.sessions, jobID)
	}
}

func (b *GuestBroker) closeSessionLocked(s *httpGuestSession) {
	if s.revoked {
		return
	}
	s.revoked = true
	s.bootstrapToken = ""
	s.sessionToken = ""
	s.pxe = nil
	s.pendingReq = nil
	close(s.closedCh)
}

// ArmPXEBoot attaches pending BYO-iPXE identity matching criteria to an active
// job's bootstrap session. Cleared automatically on ExchangeReady or RevokeJob.
func (b *GuestBroker) ArmPXEBoot(jobID string, spec PXEBootSpec) error {
	normUUID := strings.ToLower(strings.TrimSpace(spec.SMBIOSUUID))
	var normMACs []string
	seen := map[string]struct{}{}
	for _, raw := range spec.MACs {
		if m, err := agent.NormalizeMAC(raw); err == nil {
			if _, dup := seen[m]; !dup {
				seen[m] = struct{}{}
				normMACs = append(normMACs, m)
			}
		}
	}
	if normUUID == "" && len(normMACs) == 0 {
		return fmt.Errorf("%w: at least one MAC address or SMBIOS UUID is required for iPXE boot", ErrValidation)
	}
	specCopy := &PXEBootSpec{
		MACs:          normMACs,
		SMBIOSUUID:    normUUID,
		ReadOnlyDisks: spec.ReadOnlyDisks,
		Net:           spec.Net,
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sessions[jobID]
	if s == nil || s.revoked || s.bootstrapToken == "" {
		return fmt.Errorf("%w: no active guest bootstrap session for job %q", ErrPolicyBlocked, jobID)
	}
	s.pxe = specCopy
	return nil
}

// MatchPXEBoot finds an active pending iPXE boot whose registered MACs or SMBIOS UUID
// match the incoming boot request. Returns (match, true) on hit or (zero, false) on miss.
func (b *GuestBroker) MatchPXEBoot(mac, uuid string) (PXEBootMatch, bool) {
	normMAC := ""
	if strings.TrimSpace(mac) != "" {
		if m, err := agent.NormalizeMAC(mac); err == nil {
			normMAC = m
		}
	}
	normUUID := strings.ToLower(strings.TrimSpace(uuid))
	if normMAC == "" && normUUID == "" {
		return PXEBootMatch{}, false
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for _, s := range b.sessions {
		if s.revoked || s.pxe == nil || s.bootstrapToken == "" || now.After(s.bootstrapExpiresAt) {
			continue
		}
		matched := false
		if normUUID != "" && s.pxe.SMBIOSUUID != "" && s.pxe.SMBIOSUUID == normUUID {
			matched = true
		}
		if !matched && normMAC != "" {
			for _, m := range s.pxe.MACs {
				if m == normMAC {
					matched = true
					break
				}
			}
		}
		if matched {
			return PXEBootMatch{
				JobID:          s.jobID,
				DeviceID:       s.deviceID,
				BootstrapToken: s.bootstrapToken,
				ReadOnlyDisks:  s.pxe.ReadOnlyDisks,
				Net:            s.pxe.Net,
			}, true
		}
	}
	return PXEBootMatch{}, false
}

// httpGuestTransport implements GuestTransport backed by GuestBroker.
type httpGuestTransport struct {
	broker *GuestBroker
	jobID  string
}

func (t *httpGuestTransport) Name() string { return GuestTransportHTTP }

func (t *httpGuestTransport) WaitReady(ctx context.Context) (agent.GuestHello, error) {
	return t.broker.WaitReady(ctx, t.jobID)
}

func (t *httpGuestTransport) CallRPC(ctx context.Context, req agent.GuestRPCRequest) (agent.GuestRPCResponse, error) {
	return t.broker.CallRPC(ctx, t.jobID, req)
}

func (t *httpGuestTransport) Close() error {
	t.broker.RevokeJob(t.jobID)
	return nil
}
