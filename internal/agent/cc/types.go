// SPDX-License-Identifier: AGPL-3.0-or-later

package cc

type AMDSEVSNPProbe struct {
	Available       bool     `json:"available"`
	KVMSEVSNPParam  string   `json:"kvm_sev_snp_param,omitempty"`
	KVMSEVParam     string   `json:"kvm_sev_param,omitempty"`
	DevSEVPresent   bool     `json:"dev_sev_present"`
	DevGuestPresent bool     `json:"dev_guest_present"`
	CPUFlags        []string `json:"cpu_flags,omitempty"`
	Detail          string   `json:"detail,omitempty"`
}

type IntelTDXProbe struct {
	Available       bool     `json:"available"`
	KVMTDXParam     string   `json:"kvm_tdx_param,omitempty"`
	DevGuestPresent bool     `json:"dev_guest_present"`
	CPUFlags        []string `json:"cpu_flags,omitempty"`
	Detail          string   `json:"detail,omitempty"`
}

type PCIeDeviceCap struct {
	Address    string `json:"address"`
	VendorID   string `json:"vendor_id,omitempty"`
	DeviceID   string `json:"device_id,omitempty"`
	IOMMUGroup string `json:"iommu_group,omitempty"`
	HasDOE     bool   `json:"has_doe"`
	HasIDE     bool   `json:"has_ide"`
	HasACS     bool   `json:"has_acs"`
	HasCMASPDM bool   `json:"has_cma_spdm"`
}

type PCIeTDISPProbe struct {
	Available  bool            `json:"available"`
	Devices    []PCIeDeviceCap `json:"devices,omitempty"`
	DOEDevices int             `json:"doe_devices"`
	IDEDevices int             `json:"ide_devices"`
	Detail     string          `json:"detail,omitempty"`
}

type NVIDIACCProbe struct {
	Available     bool   `json:"available"`
	GPUCount      int    `json:"gpu_count"`
	CCMode        string `json:"cc_mode,omitempty"`
	DriverVersion string `json:"driver_version,omitempty"`
	VBIOSVersion  string `json:"vbios_version,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

type ProbeReport struct {
	AMDSEVSNP   AMDSEVSNPProbe `json:"amd_sev_snp"`
	IntelTDX    IntelTDXProbe  `json:"intel_tdx"`
	PCIeTDISP   PCIeTDISPProbe `json:"pcie_tdisp"`
	NVIDIACC    NVIDIACCProbe  `json:"nvidia_cc"`
	HostSummary string         `json:"host_summary"`
}
