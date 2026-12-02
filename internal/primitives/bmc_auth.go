// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

// openBMCWith resolves credRef, opens a BMC, and retries that Open once
// after a Redfish 401. The returned client retries one later unauthorized
// getJSON call the same way. BlobPut does not use this path.
func (k *Kernel) openBMCWith(ctx context.Context, bmcURL, credRef string) (redfish.BMC, error) {
	bmc, err := k.dialBMC(ctx, bmcURL, credRef)
	if err != nil {
		return nil, err
	}
	return &authRetryBMC{k: k, url: bmcURL, ref: credRef, inner: bmc}, nil
}

// dialBMC opens a raw BMC client. On IsUnauthorized it invalidates credRef
// when the backend implements secrets.Invalidator, re-resolves, and retries
// Open once. A second 401 is returned. The client is not wrapped.
func (k *Kernel) dialBMC(ctx context.Context, bmcURL, credRef string) (redfish.BMC, error) {
	bmc, err := k.dialBMCOnce(ctx, bmcURL, credRef)
	if err == nil || !redfish.IsUnauthorized(err) {
		return bmc, err
	}
	k.invalidateSecret(credRef)
	return k.dialBMCOnce(ctx, bmcURL, credRef)
}

func (k *Kernel) dialBMCOnce(ctx context.Context, bmcURL, credRef string) (redfish.BMC, error) {
	user, pass := k.resolveBMCCred(ctx, credRef)
	bmc, err := k.newBMC(redfish.Config{
		BaseURL:       bmcURL,
		Username:      user,
		Password:      pass,
		AuthMode:      k.authMode,
		TLSMode:       k.tlsMode,
		CAFile:        k.caFile,
		MaxConcurrent: 1,
	})
	if err != nil {
		return nil, err
	}
	if err := bmc.Open(ctx); err != nil {
		_ = bmc.Close(context.Background())
		return nil, err
	}
	return bmc, nil
}

func (k *Kernel) resolveBMCCred(ctx context.Context, credRef string) (string, string) {
	user, pass := k.defBMCUser, k.defBMCPass
	if credRef != "" && k.secrets != nil {
		if c, err := k.secrets.Get(ctx, credRef); err == nil {
			user, pass = c.Username, c.Password
		}
	}
	return user, pass
}

func (k *Kernel) invalidateSecret(ref string) {
	if ref == "" || k.secrets == nil {
		return
	}
	inv, ok := k.secrets.(secrets.Invalidator)
	if !ok {
		return
	}
	inv.Invalidate(ref)
}

// rawWithAuthRetry runs one RawRequest. HTTP 401 is a status code with a nil
// error, so IsUnauthorized does not see it. A 401 invalidates, reopens, and
// retries the call once. The second 401 is returned as a status code.
func (k *Kernel) rawWithAuthRetry(ctx context.Context, bmcURL, credRef string, req redfish.RawHTTPRequest) (redfish.RawHTTPResponse, error) {
	call := func() (redfish.BMC, redfish.RawHTTPResponse, error) {
		bmc, err := k.openBMCWith(ctx, bmcURL, credRef)
		if err != nil {
			return nil, redfish.RawHTTPResponse{}, err
		}
		rc, ok := bmc.(redfish.RawClient)
		if !ok {
			_ = bmc.Close(context.Background())
			return nil, redfish.RawHTTPResponse{}, fmt.Errorf("BMC client does not implement RawClient")
		}
		resp, err := rc.RawRequest(ctx, req)
		return bmc, resp, err
	}
	bmc, resp, err := call()
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		if bmc != nil {
			_ = bmc.Close(context.Background())
		}
		return resp, err
	}
	if bmc != nil {
		_ = bmc.Close(context.Background())
	}
	k.invalidateSecret(credRef)
	bmc, resp, err = call()
	if bmc != nil {
		_ = bmc.Close(context.Background())
	}
	return resp, err
}

// authRetryBMC retries one unauthorized getJSON call. reopen uses dialBMC,
// which returns the raw client, so the second attempt cannot retry again.
// RawRequest's HTTP 401 is not an error and is left to rawWithAuthRetry.
type authRetryBMC struct {
	k     *Kernel
	url   string
	ref   string
	mu    sync.Mutex
	inner redfish.BMC
}

func retryAuth[T any](a *authRetryBMC, ctx context.Context, fn func(redfish.BMC) (T, error)) (T, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inner == nil {
		var zero T
		return zero, fmt.Errorf("redfish: not open")
	}
	v, err := fn(a.inner)
	if err == nil || !redfish.IsUnauthorized(err) {
		return v, err
	}
	if rerr := a.reopenLocked(ctx); rerr != nil {
		var zero T
		return zero, rerr
	}
	return fn(a.inner)
}

func (a *authRetryBMC) retryErr(ctx context.Context, fn func(redfish.BMC) error) error {
	_, err := retryAuth(a, ctx, func(b redfish.BMC) (struct{}, error) {
		return struct{}{}, fn(b)
	})
	return err
}

// reopenLocked drops the cached credential and dials a new raw client.
// The caller holds a.mu.
func (a *authRetryBMC) reopenLocked(ctx context.Context) error {
	if a.inner != nil {
		_ = a.inner.Close(context.Background())
		a.inner = nil
	}
	a.k.invalidateSecret(a.ref)
	bmc, err := a.k.dialBMC(ctx, a.url, a.ref)
	if err != nil {
		return err
	}
	a.inner = bmc
	return nil
}

func (a *authRetryBMC) Open(ctx context.Context) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.Open(ctx) })
}

func (a *authRetryBMC) Close(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inner == nil {
		return nil
	}
	err := a.inner.Close(ctx)
	a.inner = nil
	return err
}

func (a *authRetryBMC) ServiceRoot(ctx context.Context) (redfish.ServiceRoot, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) (redfish.ServiceRoot, error) {
		return b.ServiceRoot(ctx)
	})
}

func (a *authRetryBMC) ListSystems(ctx context.Context) ([]redfish.SystemInfo, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) ([]redfish.SystemInfo, error) {
		return b.ListSystems(ctx)
	})
}

func (a *authRetryBMC) GetSystem(ctx context.Context, systemID string) (redfish.SystemInfo, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) (redfish.SystemInfo, error) {
		return b.GetSystem(ctx, systemID)
	})
}

func (a *authRetryBMC) GetBoot(ctx context.Context, systemID string) (redfish.BootInfo, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) (redfish.BootInfo, error) {
		return b.GetBoot(ctx, systemID)
	})
}

func (a *authRetryBMC) SetBootOverrideOnceCD(ctx context.Context, systemID string) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.SetBootOverrideOnceCD(ctx, systemID) })
}

func (a *authRetryBMC) SetBootOverrideOncePXE(ctx context.Context, systemID string) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.SetBootOverrideOncePXE(ctx, systemID) })
}

func (a *authRetryBMC) ClearBootOverride(ctx context.Context, systemID string) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.ClearBootOverride(ctx, systemID) })
}

func (a *authRetryBMC) ListVirtualMedia(ctx context.Context, systemID string) ([]redfish.VirtualMedia, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) ([]redfish.VirtualMedia, error) {
		return b.ListVirtualMedia(ctx, systemID)
	})
}

func (a *authRetryBMC) InsertVirtualMedia(ctx context.Context, mediaURI, imageURL string) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.InsertVirtualMedia(ctx, mediaURI, imageURL) })
}

func (a *authRetryBMC) EjectVirtualMedia(ctx context.Context, mediaURI string) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.EjectVirtualMedia(ctx, mediaURI) })
}

func (a *authRetryBMC) Power(ctx context.Context, systemID, resetType string) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.Power(ctx, systemID, resetType) })
}

func (a *authRetryBMC) Reset(ctx context.Context, systemID, resetType string) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.Reset(ctx, systemID, resetType) })
}

func (a *authRetryBMC) CleanupMediaAndBoot(ctx context.Context, systemID string) error {
	return a.retryErr(ctx, func(b redfish.BMC) error { return b.CleanupMediaAndBoot(ctx, systemID) })
}

func (a *authRetryBMC) ListSEL(ctx context.Context, systemID string, opts redfish.SELOptions) ([]redfish.SELEntry, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) ([]redfish.SELEntry, error) {
		return b.ListSEL(ctx, systemID, opts)
	})
}

func (a *authRetryBMC) ListSensors(ctx context.Context, systemID string) ([]redfish.SensorSample, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) ([]redfish.SensorSample, error) {
		return b.ListSensors(ctx, systemID)
	})
}

func (a *authRetryBMC) ListFirmware(ctx context.Context) ([]redfish.FirmwareComponent, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) ([]redfish.FirmwareComponent, error) {
		return b.ListFirmware(ctx)
	})
}

func (a *authRetryBMC) CaptureScreenshot(ctx context.Context, systemID string, kind redfish.ScreenshotKind) (redfish.Screenshot, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) (redfish.Screenshot, error) {
		return b.CaptureScreenshot(ctx, systemID, kind)
	})
}

func (a *authRetryBMC) OpenSOL(ctx context.Context, systemID string) (redfish.SOLStream, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) (redfish.SOLStream, error) {
		return b.OpenSOL(ctx, systemID)
	})
}

// RawRequest does not retry. A 401 is RawHTTPResponse.StatusCode with a nil
// error, and rawWithAuthRetry is the one place that retries it.
func (a *authRetryBMC) RawRequest(ctx context.Context, req redfish.RawHTTPRequest) (redfish.RawHTTPResponse, error) {
	a.mu.Lock()
	inner := a.inner
	a.mu.Unlock()
	if inner == nil {
		return redfish.RawHTTPResponse{}, fmt.Errorf("redfish: not open")
	}
	rc, ok := inner.(redfish.RawClient)
	if !ok {
		return redfish.RawHTTPResponse{}, fmt.Errorf("BMC client does not implement RawClient")
	}
	return rc.RawRequest(ctx, req)
}

func (a *authRetryBMC) DiscoverMap(ctx context.Context) (redfish.ResourceMap, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) (redfish.ResourceMap, error) {
		rc, ok := b.(redfish.RawClient)
		if !ok {
			return redfish.ResourceMap{}, fmt.Errorf("BMC client does not implement RawClient")
		}
		return rc.DiscoverMap(ctx)
	})
}

func (a *authRetryBMC) FindAccount(ctx context.Context, username string) (redfish.Account, error) {
	return retryAuth(a, ctx, func(b redfish.BMC) (redfish.Account, error) {
		ac, ok := b.(redfish.AccountClient)
		if !ok {
			return redfish.Account{}, fmt.Errorf("BMC client does not implement AccountClient")
		}
		return ac.FindAccount(ctx, username)
	})
}

// SetAccountPassword does not auto-retry so RotatePassword owns its exact login-attempt budget.
func (a *authRetryBMC) SetAccountPassword(ctx context.Context, uri, etag, password string) error {
	a.mu.Lock()
	inner := a.inner
	a.mu.Unlock()
	if inner == nil {
		return fmt.Errorf("redfish: not open")
	}
	ac, ok := inner.(redfish.AccountClient)
	if !ok {
		return fmt.Errorf("BMC client does not implement AccountClient")
	}
	return ac.SetAccountPassword(ctx, uri, etag, password)
}

var (
	_ redfish.BMC           = (*authRetryBMC)(nil)
	_ redfish.RawClient     = (*authRetryBMC)(nil)
	_ redfish.AccountClient = (*authRetryBMC)(nil)
)
