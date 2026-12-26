// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package cc

import "context"

func Probe(_ context.Context) ProbeReport {
	return ProbeReport{
		AMDSEVSNP:   AMDSEVSNPProbe{Detail: "requires linux runtime"},
		IntelTDX:    IntelTDXProbe{Detail: "requires linux runtime"},
		PCIeTDISP:   PCIeTDISPProbe{Detail: "requires linux runtime"},
		NVIDIACC:    NVIDIACCProbe{Detail: "requires linux runtime"},
		HostSummary: "cc probe unavailable on non-linux platform",
	}
}
