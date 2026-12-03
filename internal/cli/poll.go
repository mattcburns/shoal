// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"fmt"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/observe/poll"
)

type devicePoll struct {
	p   *poll.Poller
	cfg config.Config
}

func (d devicePoll) Poll(ctx context.Context, deviceID string, req api.DevicePollRequest) (api.DevicePollResult, error) {
	if d.p == nil {
		return api.DevicePollResult{}, fmt.Errorf("poller not configured")
	}
	t := poll.Target{
		DeviceID: deviceID,
		SystemID: req.SystemID,
		BMC: redfish.Config{
			BaseURL:  req.BMCEndpoint,
			AuthMode: d.cfg.RedfishAuthMode,
			TLSMode:  d.cfg.RedfishTLSMode,
			CAFile:   d.cfg.RedfishCAFile,
		},
	}
	for _, ex := range d.p.Targets() {
		if ex.DeviceID == deviceID && ex.CredentialRef != "" {
			t.CredentialRef = ex.CredentialRef
			t.Secrets = ex.Secrets
			break
		}
	}
	// A one-shot username/password is used only for this call when the
	// device has no credential ref. SetTarget drops both fields.
	if t.CredentialRef == "" {
		t.BMC.Username = req.BMCUsername
		t.BMC.Password = req.BMCPassword
	}
	stored := t
	stored.BMC.Username = ""
	stored.BMC.Password = ""
	_ = d.p.SetTarget(stored)
	res, err := d.p.PollOnce(ctx, t)
	out := api.DevicePollResult{
		DeviceID:        deviceID,
		SELNew:          res.SELNew,
		SensorsWritten:  res.SensorsWritten,
		FirmwareWritten: res.FirmwareWritten,
		PowerState:      res.PowerState,
		Warnings:        res.Warnings,
	}
	if err != nil {
		return out, err
	}
	return out, nil
}

var _ api.DevicePoll = devicePoll{}
