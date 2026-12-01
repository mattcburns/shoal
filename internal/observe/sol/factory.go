// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"fmt"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

// RedfishSOLConfig configures the native Redfish SOL transport shared across
// all watch sessions (per-job data — BMC URL, system id, credential ref —
// comes from the WatchSession itself).
type RedfishSOLConfig struct {
	NewBMC          redfish.Factory // e.g. redfish.NewBMC
	Secrets         secrets.Backend // resolves WatchSession.CredentialRef
	AuthMode        string          // mirrors Config.RedfishAuthMode
	TLSMode         string          // mirrors Config.RedfishTLSMode
	CAFile          string          // mirrors Config.RedfishCAFile
	DefaultUsername string          // SHOAL_BMC_USERNAME fallback when CredentialRef is empty
	DefaultPassword string          // SHOAL_BMC_PASSWORD fallback when CredentialRef is empty
}

// NewTransportFactory dispatches on session.Transport:
//   - "redfish_sol" or "": BMC.OpenSOL (line-oriented WS, then SSH attach, then
//     IPMI 2.0 SOL last resort inside OpenSOL).
//   - "tcp_sol": raw TCP serial console (for QEMU/KVM lab VMs with sushy-tools).
//   - anything else: a transport whose Open() always errors.
func NewTransportFactory(rfCfg RedfishSOLConfig) func(models.WatchSession) Transport {
	return func(session models.WatchSession) Transport {
		switch session.Transport {
		case "redfish_sol", "":
			return &RedfishTransport{
				NewBMC:          rfCfg.NewBMC,
				AuthMode:        rfCfg.AuthMode,
				TLSMode:         rfCfg.TLSMode,
				CAFile:          rfCfg.CAFile,
				SystemID:        session.RedfishSystemID,
				Secrets:         rfCfg.Secrets,
				CredentialRef:   session.CredentialRef,
				DefaultUsername: rfCfg.DefaultUsername,
				DefaultPassword: rfCfg.DefaultPassword,
			}
		case "tcp_sol":
			return &TCPTransport{}
		default:
			return &errorTransport{err: fmt.Errorf("sol: unsupported serial transport %q", session.Transport)}
		}
	}
}
