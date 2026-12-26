// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package agent

import "context"

func ConfigureGuestNetwork(_ context.Context, _ *GuestNetworkConfig) error {
	return nil
}
