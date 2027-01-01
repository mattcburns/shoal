// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"fmt"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

type RedfishSOLConfig struct {
	NewBMC                redfish.Factory
	Secrets               secrets.Backend
	VendorProfiles        *profiles.Registry
	AuthMode              string
	InsecureSkipVerify    bool
	TLSPQCMode            string
	CAFile                string
	CADir                 string
	SSHHostKeyFingerprint string
	SSHStrictHostKey      bool
	SSHRequirePQKEX       bool
	VRF                   string
}

func NewTransportFactory(rfCfg RedfishSOLConfig) func(models.WatchSession) Transport {
	return func(session models.WatchSession) Transport {
		switch session.Transport {
		case "redfish_sol", "":
			return &RedfishTransport{
				NewBMC:                rfCfg.NewBMC,
				VendorProfiles:        rfCfg.VendorProfiles,
				AuthMode:              rfCfg.AuthMode,
				InsecureSkipVerify:    rfCfg.InsecureSkipVerify,
				TLSPQCMode:            rfCfg.TLSPQCMode,
				CAFile:                rfCfg.CAFile,
				CADir:                 rfCfg.CADir,
				SSHHostKeyFingerprint: rfCfg.SSHHostKeyFingerprint,
				SSHStrictHostKey:      rfCfg.SSHStrictHostKey,
				SSHRequirePQKEX:       rfCfg.SSHRequirePQKEX,
				VRF:                   rfCfg.VRF,
				SystemID:              session.RedfishSystemID,
				Secrets:               rfCfg.Secrets,
				CredentialRef:         session.CredentialRef,
			}
		case "tcp_sol":
			return &TCPTransport{VRF: rfCfg.VRF}
		default:
			return &errorTransport{err: fmt.Errorf("sol: unsupported serial transport %q", session.Transport)}
		}
	}
}
