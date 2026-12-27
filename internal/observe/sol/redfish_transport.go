// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

type RedfishTransport struct {
	NewBMC                redfish.Factory
	VendorProfiles        *profiles.Registry
	AuthMode              string
	TLSMode               string
	TLSPQCMode            string
	CAFile                string
	SSHHostKeyFingerprint string
	SSHStrictHostKey      bool
	SSHRequirePQKEX       bool
	VRF                   string
	SystemID              string

	Secrets       secrets.Backend
	CredentialRef string

	mu       sync.Mutex
	bmc      redfish.BMC
	stream   redfish.SOLStream
	cancel   context.CancelFunc
	activity chan struct{}
}

func (t *RedfishTransport) Activity() <-chan struct{} { return t.activity }

func (t *RedfishTransport) Open(ctx context.Context, target string) (<-chan string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if target == "" {
		return nil, fmt.Errorf("sol: empty redfish BMC target")
	}
	if t.NewBMC == nil {
		return nil, fmt.Errorf("sol: redfish transport missing NewBMC factory")
	}

	var cred secrets.Credential
	if t.CredentialRef != "" {
		if t.Secrets == nil {
			return nil, fmt.Errorf("sol: redfish transport has credential_ref but no secrets backend")
		}
		var err error
		cred, err = t.Secrets.Get(ctx, t.CredentialRef)
		if err != nil {
			return nil, fmt.Errorf("sol: redfish transport: resolve credential_ref: %w", err)
		}
	}

	bmc, err := t.NewBMC(redfish.Config{
		BaseURL:               target,
		Username:              cred.Username,
		Password:              cred.Password,
		AuthMode:              t.AuthMode,
		TLSMode:               t.TLSMode,
		TLSPQCMode:            t.TLSPQCMode,
		CAFile:                t.CAFile,
		SSHHostKeyFingerprint: t.SSHHostKeyFingerprint,
		SSHStrictHostKey:      t.SSHStrictHostKey,
		SSHRequirePQKEX:       t.SSHRequirePQKEX,
		VRF:                   t.VRF,
		VendorProfiles:        t.VendorProfiles,
	})
	if err != nil {
		return nil, fmt.Errorf("sol: redfish transport: new bmc: %w", err)
	}
	if err := bmc.Open(ctx); err != nil {
		return nil, fmt.Errorf("sol: redfish transport: open bmc: %w", err)
	}

	stream, err := bmc.OpenSOL(ctx, t.SystemID)
	if err != nil {
		_ = bmc.Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("sol: redfish transport: open sol: %w", err)
	}
	slog.Info("sol watch attached", "sol_kind", string(stream.Kind), "vendor", string(stream.Vendor))

	t.bmc = bmc
	t.stream = stream
	scanCtx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	t.activity = make(chan struct{}, 8)
	dbg := solDebugFile("redfish", target)

	ch := make(chan string, 32)
	go func() {
		defer close(ch)
		defer closeIfSet(dbg)
		sc := bufio.NewScanner(&activityReader{r: stream, activity: t.activity, tee: dbg})
		buf := make([]byte, 0, 64*1024)
		sc.Buffer(buf, 1024*1024)
		for sc.Scan() {
			select {
			case <-scanCtx.Done():
				return
			case ch <- sc.Text():
			}
		}
	}()
	return ch, nil
}

func (t *RedfishTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	var firstErr error
	if t.stream.ReadCloser != nil {
		if err := t.stream.Close(); err != nil {
			firstErr = err
		}
		t.stream = redfish.SOLStream{}
	}
	if t.bmc != nil {
		if err := t.bmc.Close(context.Background()); err != nil && firstErr == nil {
			firstErr = err
		}
		t.bmc = nil
	}
	return firstErr
}

func (t *RedfishTransport) Write(p []byte) (int, error) {
	t.mu.Lock()
	stream := t.stream
	t.mu.Unlock()
	if stream.ReadCloser == nil && stream.Writer == nil {
		return 0, fmt.Errorf("sol: redfish transport not connected")
	}
	return stream.Write(p)
}

var (
	_ Transport         = (*RedfishTransport)(nil)
	_ WritableTransport = (*RedfishTransport)(nil)
)
