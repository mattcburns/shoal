// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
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
	"path/filepath"
	"strings"
	"time"
)

// HTTPTransportConfig configures GuestDaemon.ServeHTTP.
type HTTPTransportConfig struct {
	URL          string        // Shoal base URL, e.g. "https://10.0.0.5:8080"
	Token        string        // single-use gtok_ bootstrap token; cleared after /ready
	CASHA256     string        // optional lowercase 64-hex SHA-256 certificate pin
	PollWait     time.Duration // optional ?wait= duration (default 25s)
	ReadyTimeout time.Duration // optional retry window for initial /ready (default 2m)
	HTTPClient   *http.Client  // optional custom client (used by unit tests)
}

var errGuestUnauthorized = errors.New("guestd: unauthorized (401)")

// NewPinnedHTTPClient constructs an *http.Client that enforces TLS 1.2+ and,
// when caSHA256 is non-empty, verifies in constant time that at least one
// certificate in the peer chain has a DER SHA-256 digest matching caSHA256.
// Works inside air-gapped initramfs/live images with no system CA bundle.
func NewPinnedHTTPClient(caSHA256 string) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSHandshakeTimeout = 15 * time.Second
	tr.ResponseHeaderTimeout = 0 // long-poll /v1/guest/poll blocks up to 30s

	pin := strings.ToLower(strings.TrimSpace(caSHA256))
	if pin != "" {
		if len(pin) != 64 {
			return nil, fmt.Errorf("guestd: ca_sha256 must be 64 hex characters, got %d", len(pin))
		}
		wantSum, err := hex.DecodeString(pin)
		if err != nil {
			return nil, fmt.Errorf("guestd: invalid ca_sha256 hex: %w", err)
		}
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// Verification is performed strictly via VerifyPeerCertificate against the SHA-256 pin.
			InsecureSkipVerify: true, //nolint:gosec
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				if len(rawCerts) == 0 {
					return fmt.Errorf("guestd: server presented no TLS certificates")
				}
				for _, raw := range rawCerts {
					sum := sha256.Sum256(raw)
					if subtle.ConstantTimeCompare(sum[:], wantSum) == 1 {
						return nil
					}
				}
				return fmt.Errorf("guestd: TLS certificate does not match pinned ca_sha256")
			},
		}
	} else {
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
		}
	}
	return &http.Client{Transport: tr}, nil
}

// ServeHTTP registers the guest with Shoal via POST /v1/guest/ready, swaps the
// single-use bootstrap token for an in-memory gsess_ session token, wires
// BlobOpener for blob:// streaming, and long-polls /v1/guest/poll until the
// session is revoked (HTTP 401) or ctx is canceled.
func (d *GuestDaemon) ServeHTTP(ctx context.Context, cfg HTTPTransportConfig) error {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if baseURL == "" {
		return fmt.Errorf("guestd: http transport URL is required")
	}
	if _, err := url.ParseRequestURI(baseURL); err != nil {
		return fmt.Errorf("guestd: invalid http transport URL: %w", err)
	}
	bootstrapTok := strings.TrimSpace(cfg.Token)
	cfg.Token = "" // immediately clear caller copy
	if bootstrapTok == "" {
		return fmt.Errorf("guestd: http transport bootstrap token is required")
	}

	client := cfg.HTTPClient
	if client == nil {
		var err error
		client, err = NewPinnedHTTPClient(cfg.CASHA256)
		if err != nil {
			return err
		}
	}

	if d.WorkDir != "" {
		_ = os.MkdirAll(d.WorkDir, 0o755)
	}
	if d.ReadOnlyDisks {
		applyLinuxReadOnlyBlockGuard(ctx)
	}

	readyTimeout := cfg.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = 2 * time.Minute
	}
	pollWait := cfg.PollWait
	if pollWait <= 0 {
		pollWait = 25 * time.Second
	}

	hello := d.collectHello()
	sessionToken, err := exchangeReadyWithRetry(ctx, client, baseURL, bootstrapTok, hello, readyTimeout)
	bootstrapTok = ""
	if err != nil {
		return err
	}

	d.BlobOpener = func(bctx context.Context, blobID string) (io.ReadCloser, error) {
		return openGuestBlob(bctx, client, baseURL, sessionToken, blobID)
	}
	defer func() {
		d.BlobOpener = nil
	}()

	backoff := 250 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return nil
		}
		req, hasWork, err := pollGuestRPC(ctx, client, baseURL, sessionToken, pollWait)
		if err != nil {
			if errors.Is(err, errGuestUnauthorized) || ctx.Err() != nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			if backoff < 5*time.Second {
				backoff *= 2
				if backoff > 5*time.Second {
					backoff = 5 * time.Second
				}
			}
			continue
		}
		backoff = 250 * time.Millisecond
		if !hasWork || req == nil {
			continue
		}

		resp := d.dispatch(ctx, *req)
		if err := submitGuestRPCResult(ctx, client, baseURL, sessionToken, resp); err != nil {
			if errors.Is(err, errGuestUnauthorized) || ctx.Err() != nil {
				return nil
			}
		}
	}
}

func exchangeReadyWithRetry(ctx context.Context, client *http.Client, baseURL, bootstrapTok string, hello GuestHello, window time.Duration) (string, error) {
	payload, err := json.Marshal(hello)
	if err != nil {
		return "", fmt.Errorf("guestd: marshal hello: %w", err)
	}
	deadline := time.Now().Add(window)
	backoff := 200 * time.Millisecond
	var lastErr error
	for {
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+"/v1/guest/ready", bytes.NewReader(payload))
		if err != nil {
			cancel()
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+bootstrapTok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			cancel()
			if resp.StatusCode == http.StatusOK {
				var out struct {
					SessionToken string `json:"session_token"`
				}
				if jerr := json.Unmarshal(body, &out); jerr != nil || strings.TrimSpace(out.SessionToken) == "" {
					return "", fmt.Errorf("guestd: invalid ready response from server")
				}
				return strings.TrimSpace(out.SessionToken), nil
			}
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden {
				return "", fmt.Errorf("guestd: /v1/guest/ready rejected (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		} else {
			cancel()
			lastErr = err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("guestd: /v1/guest/ready failed after %s: %w", window, lastErr)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 2*time.Second {
			backoff *= 2
			if backoff > 2*time.Second {
				backoff = 2 * time.Second
			}
		}
	}
}

func pollGuestRPC(ctx context.Context, client *http.Client, baseURL, sessionTok string, wait time.Duration) (*GuestRPCRequest, bool, error) {
	pollURL := fmt.Sprintf("%s/v1/guest/poll?wait=%s", baseURL, url.QueryEscape(wait.String()))
	reqCtx, cancel := context.WithTimeout(ctx, wait+15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, pollURL, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+sessionTok)
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil, false, nil
	case http.StatusUnauthorized:
		return nil, false, errGuestUnauthorized
	case http.StatusOK:
		var rpcReq GuestRPCRequest
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rpcReq); err != nil {
			return nil, false, fmt.Errorf("guestd: decode polled rpc: %w", err)
		}
		return &rpcReq, true, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, false, fmt.Errorf("guestd: poll HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

func submitGuestRPCResult(ctx context.Context, client *http.Client, baseURL, sessionTok string, resp GuestRPCResponse) error {
	payload, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/v1/guest/rpc/%s/result", baseURL, url.PathEscape(resp.ID))
	backoff := 200 * time.Millisecond
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			cancel()
			return err
		}
		req.Header.Set("Authorization", "Bearer "+sessionTok)
		req.Header.Set("Content-Type", "application/json")
		httpResp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(httpResp.Body, 4096))
			_ = httpResp.Body.Close()
			cancel()
			if httpResp.StatusCode == http.StatusOK {
				return nil
			}
			if httpResp.StatusCode == http.StatusUnauthorized {
				return errGuestUnauthorized
			}
			if httpResp.StatusCode == http.StatusBadRequest || httpResp.StatusCode == http.StatusNotFound {
				return fmt.Errorf("guestd: submit result HTTP %d", httpResp.StatusCode)
			}
			lastErr = fmt.Errorf("guestd: submit result HTTP %d", httpResp.StatusCode)
		} else {
			cancel()
			lastErr = err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
	}
	return lastErr
}

func openGuestBlob(ctx context.Context, client *http.Client, baseURL, sessionTok, blobID string) (io.ReadCloser, error) {
	endpoint := fmt.Sprintf("%s/v1/guest/blobs/%s", baseURL, url.PathEscape(blobID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+sessionTok)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("guestd: fetch blob %q HTTP %d: %s", blobID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.Body, nil
}

// FetchFilePinned downloads rawURL using NewPinnedHTTPClient(caSHA256) and
// writes it atomically to destPath (used by initramfs -mode fetch-rootfs).
func FetchFilePinned(ctx context.Context, rawURL, caSHA256, destPath string) error {
	if strings.TrimSpace(rawURL) == "" {
		return fmt.Errorf("guestd: fetch url is required")
	}
	if strings.TrimSpace(destPath) == "" {
		return fmt.Errorf("guestd: destination path is required")
	}
	client, err := NewPinnedHTTPClient(caSHA256)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("guestd: fetch %s: %w", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("guestd: fetch %s: HTTP %d", rawURL, resp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("guestd: write %s: %w", destPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
