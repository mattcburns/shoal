// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package agent

import "context"

func runGuestSanitize(_ context.Context, req SanitizeRequest) SanitizeResponse {
	return SanitizeResponse{
		Passed: false,
		Level:  normalizeSanitizeLevel(req.Level),
		Error:  "guest sanitize requires linux runtime",
	}
}
