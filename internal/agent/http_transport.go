// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

var (
	ErrGuestSessionRevoked = errors.New("guestd: HTTPS session revoked or unauthorized")
	ErrGuestTokenRejected  = errors.New("guestd: bootstrap token rejected")
)

type GuestReadyResponse struct {
	SessionToken string `json:"session_token"`
	JobID        string `json:"job_id"`
	DeviceID     string `json:"device_id"`
	RPCMaxBytes  int64  `json:"rpc_max_bytes"`
}

type GuestHTTPClient struct {
	baseURL    string
	httpClient *http.Client

	mu           sync.RWMutex
	sessionToken string
	rpcMaxBytes  int64
}

func NewGuestHTTPClient(apiURL, caSHA256 string, override *http.Client) (*GuestHTTPClient, error) {
	base := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if base == "" {
		return nil, fmt.Errorf("guestd: api_url is required")
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("guestd: invalid api_url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("guestd: api_url scheme must be http or https")
	}
	pin := strings.TrimSpace(caSHA256)
	if pin != "" && scheme != "https" {
		return nil, fmt.Errorf("guestd: ca_sha256 pin requires https:// api_url")
	}
	hc := override
	if hc == nil {
		mode, _ := tlsutil.ParsePQCMode(os.Getenv("SHOAL_TLS_PQC_MODE"))
		tlsCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface:            "guest_https",
			Mode:               mode,
			PinnedCertSHA256:   pin,
			IncludeSystemRoots: pin == "",
		})
		if err != nil {
			return nil, err
		}
		baseTr, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			return nil, fmt.Errorf("guestd: unexpected default transport type %T", http.DefaultTransport)
		}
		tr := baseTr.Clone()
		tr.TLSClientConfig = tlsCfg
		hc = &http.Client{Transport: tr, Timeout: 0}
	}
	return &GuestHTTPClient{
		baseURL:    base,
		httpClient: hc,
	}, nil
}

func (c *GuestHTTPClient) SessionToken() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sessionToken
}

func (c *GuestHTTPClient) Ready(ctx context.Context, bootstrapToken string, hello GuestHello) (GuestReadyResponse, error) {
	body, err := json.Marshal(hello)
	if err != nil {
		return GuestReadyResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/guest/ready", bytes.NewReader(body))
	if err != nil {
		return GuestReadyResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bootstrapToken))
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return GuestReadyResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return GuestReadyResponse{}, fmt.Errorf("%w: HTTP %d", ErrGuestTokenRejected, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return GuestReadyResponse{}, fmt.Errorf("guestd: ready HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out GuestReadyResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return GuestReadyResponse{}, fmt.Errorf("guestd: decode ready response: %w", err)
	}
	if strings.TrimSpace(out.SessionToken) == "" {
		return GuestReadyResponse{}, fmt.Errorf("guestd: empty session_token in ready response")
	}
	c.mu.Lock()
	c.sessionToken = out.SessionToken
	c.rpcMaxBytes = out.RPCMaxBytes
	c.mu.Unlock()
	return out, nil
}

func (c *GuestHTTPClient) Poll(ctx context.Context) (GuestRPCRequest, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/guest/poll", http.NoBody)
	if err != nil {
		return GuestRPCRequest{}, false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.SessionToken())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return GuestRPCRequest{}, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return GuestRPCRequest{}, false, nil
	case http.StatusUnauthorized, http.StatusGone:
		return GuestRPCRequest{}, false, ErrGuestSessionRevoked
	case http.StatusOK:
		var rpcReq GuestRPCRequest
		if err := json.NewDecoder(resp.Body).Decode(&rpcReq); err != nil {
			return GuestRPCRequest{}, false, fmt.Errorf("guestd: decode poll request: %w", err)
		}
		return rpcReq, true, nil
	default:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return GuestRPCRequest{}, false, fmt.Errorf("guestd: poll HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
}

func (c *GuestHTTPClient) PostResult(ctx context.Context, rpcResp GuestRPCResponse) error {
	body, err := json.Marshal(rpcResp)
	if err != nil {
		return err
	}
	u := c.baseURL + "/v1/guest/rpc/" + url.PathEscape(rpcResp.ID) + "/result"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.SessionToken())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusGone {
		return ErrGuestSessionRevoked
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("guestd: post result HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func (c *GuestHTTPClient) DownloadBlob(ctx context.Context, blobID string) (rc io.ReadCloser, size int64, filename string, err error) {
	u := c.baseURL + "/v1/guest/blobs/" + url.PathEscape(blobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.SessionToken())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusGone {
		_ = resp.Body.Close()
		return nil, 0, "", ErrGuestSessionRevoked
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, 0, "", fmt.Errorf("guestd: download blob %s HTTP %d: %s", blobID, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp.Body, resp.ContentLength, resp.Header.Get("X-Shoal-Filename"), nil
}

func (c *GuestHTTPClient) UploadBlob(ctx context.Context, uploadID, filename string, r io.Reader) (sha256Hex string, sizeBytes int64, err error) {
	u := c.baseURL + "/v1/guest/blobs/" + url.PathEscape(uploadID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, r)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.SessionToken())
	req.Header.Set("Content-Type", "application/octet-stream")
	if strings.TrimSpace(filename) != "" {
		req.Header.Set("X-Shoal-Filename", strings.TrimSpace(filename))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusGone {
		return "", 0, ErrGuestSessionRevoked
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", 0, fmt.Errorf("guestd: upload blob %s HTTP %d: %s", uploadID, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Blob struct {
			ID        string `json:"blob_id"`
			SHA256    string `json:"sha256"`
			SizeBytes int64  `json:"size_bytes"`
		} `json:"blob"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", 0, fmt.Errorf("guestd: decode upload response: %w", err)
	}
	return out.Blob.SHA256, out.Blob.SizeBytes, nil
}

type HTTPSTransport struct {
	Client         *GuestHTTPClient
	BootstrapToken string
}

func (t *HTTPSTransport) Name() string {
	return string(TransportHTTPS)
}

func (t *HTTPSTransport) Start(ctx context.Context, hello GuestHello, handler func(context.Context, GuestRPCRequest) GuestRPCResponse) error {
	if t.Client == nil {
		return fmt.Errorf("guestd: HTTPS client is required")
	}
	if strings.TrimSpace(t.BootstrapToken) == "" && t.Client.SessionToken() == "" {
		return fmt.Errorf("guestd: bootstrap token is required")
	}

	if t.Client.SessionToken() == "" {
		backoff := 500 * time.Millisecond
		for {
			_, err := t.Client.Ready(ctx, t.BootstrapToken, hello)
			if err == nil {
				t.BootstrapToken = ""
				break
			}
			if errors.Is(err, ErrGuestTokenRejected) || isTLSPinError(err) || ctx.Err() != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 5*time.Second)
		}
	}

	backoff := 500 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rpcReq, ok, err := t.Client.Poll(ctx)
		if err != nil {
			if errors.Is(err, ErrGuestSessionRevoked) || ctx.Err() != nil {
				return ctx.Err()
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 5*time.Second)
			continue
		}
		backoff = 500 * time.Millisecond
		if !ok {
			continue
		}
		rpcResp := handler(ctx, rpcReq)
		if err := t.Client.PostResult(ctx, rpcResp); err != nil {
			if errors.Is(err, ErrGuestSessionRevoked) {
				return nil
			}
		}
	}
}

func isTLSPinError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "tlsutil: peer certificate sha256 mismatch") ||
		strings.Contains(s, "tlsutil: server presented no peer certificates")
}
