// SPDX-License-Identifier: AGPL-3.0-or-later

package cc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type AMDSEVSNPProbe struct {
	Available       bool     `json:"available"`
	KVMSEVSNPParam  string   `json:"kvm_sev_snp_param,omitempty"`
	KVMSEVParam     string   `json:"kvm_sev_param,omitempty"`
	DevSEVPresent   bool     `json:"dev_sev_present"`
	DevGuestPresent bool     `json:"dev_guest_present"`
	APIMajor        uint8    `json:"api_major,omitempty"`
	APIMinor        uint8    `json:"api_minor,omitempty"`
	PlatformState   uint8    `json:"platform_state,omitempty"`
	Build           uint8    `json:"build,omitempty"`
	GuestCount      uint32   `json:"guest_count,omitempty"`
	MaxASID         uint32   `json:"max_asid,omitempty"`
	RMPInitialized  bool     `json:"rmp_initialized,omitempty"`
	CPUFlags        []string `json:"cpu_flags,omitempty"`
	Detail          string   `json:"detail,omitempty"`
}

type IntelTDXProbe struct {
	Available        bool     `json:"available"`
	KVMTDXParam      string   `json:"kvm_tdx_param,omitempty"`
	DevGuestPresent  bool     `json:"dev_guest_present"`
	ModuleVersion    string   `json:"module_version,omitempty"`
	TMEMKEnabled     bool     `json:"tme_mk_enabled,omitempty"`
	SEAMRRConfigured bool     `json:"seamrr_configured,omitempty"`
	CPUFlags         []string `json:"cpu_flags,omitempty"`
	Detail           string   `json:"detail,omitempty"`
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
	PPCIEMode     string `json:"ppcie_mode,omitempty"`
	IDELinkState  string `json:"ide_link_state,omitempty"`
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

type SEVSNPEvidenceData struct {
	ReportBase64     string   `json:"report_base64"`
	VCEKPEM          string   `json:"vcek_pem"`
	IntermediatesPEM []string `json:"intermediates_pem,omitempty"`
	ExpectedNonceHex string   `json:"expected_nonce_hex,omitempty"`
}

type TDXEvidenceData struct {
	QuoteBase64      string   `json:"quote_base64"`
	PCKCertPEM       string   `json:"pck_cert_pem"`
	IntermediatesPEM []string `json:"intermediates_pem,omitempty"`
	ExpectedNonceHex string   `json:"expected_nonce_hex,omitempty"`
	QEMRSignerHex    string   `json:"qe_mrsigner_hex,omitempty"`
	QEISVProdID      *uint16  `json:"qe_isv_prod_id,omitempty"`
	QEISVSVN         *uint16  `json:"qe_isv_svn,omitempty"`
}

type TDISPEvidenceData struct {
	DeviceAddress    string   `json:"device_address"`
	DeviceCertPEM    string   `json:"device_cert_pem"`
	IntermediatesPEM []string `json:"intermediates_pem,omitempty"`
	TranscriptBase64 string   `json:"transcript_base64"`
	SignatureBase64  string   `json:"signature_base64"`
	IDELinkActive    bool     `json:"ide_link_active"`
	ExpectedNonceHex string   `json:"expected_nonce_hex,omitempty"`
}

type NVIDIACCEvidenceData struct {
	DeviceID         string   `json:"device_id"`
	DeviceCertPEM    string   `json:"device_cert_pem"`
	IntermediatesPEM []string `json:"intermediates_pem,omitempty"`
	TranscriptBase64 string   `json:"transcript_base64"`
	SignatureBase64  string   `json:"signature_base64"`
	DriverVersion    string   `json:"driver_version,omitempty"`
	VBIOSVersion     string   `json:"vbios_version,omitempty"`
	RIMDigestHex     string   `json:"rim_digest_hex,omitempty"`
	ExpectedNonceHex string   `json:"expected_nonce_hex,omitempty"`
}

type AttestRequest struct {
	NonceHex     string `json:"nonce_hex,omitempty"`
	Technology   string `json:"technology,omitempty"`
	ContainerTar string `json:"container_tar,omitempty"`
	EvidenceDir  string `json:"evidence_dir,omitempty"`
}

type AttestEvidence struct {
	SEVSNP   *SEVSNPEvidenceData    `json:"amd_sev_snp,omitempty"`
	TDX      *TDXEvidenceData       `json:"intel_tdx,omitempty"`
	TDISP    []TDISPEvidenceData    `json:"pcie_tdisp,omitempty"`
	NVIDIACC []NVIDIACCEvidenceData `json:"nvidia_cc,omitempty"`
}

func (e AttestEvidence) HasAny() bool {
	return e.SEVSNP != nil || e.TDX != nil || len(e.TDISP) > 0 || len(e.NVIDIACC) > 0
}

func normalizeTech(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.ReplaceAll(s, "-", "_")
}

func wantTech(reqTech, name string) bool {
	t := normalizeTech(reqTech)
	return t == "" || t == name
}

func candidateEvidenceDirs(explicit string) []string {
	var dirs []string
	if d := strings.TrimSpace(explicit); d != "" {
		dirs = append(dirs, d)
	}
	dirs = append(dirs, "/run/shoal/cc", "/etc/shoal/cc")
	return dirs
}

func loadStagedEvidence(dirs []string, tech string, out *AttestEvidence) {
	for _, dir := range dirs {
		if wantTech(tech, "amd_sev_snp") && out.SEVSNP == nil {
			if raw, err := os.ReadFile(filepath.Join(dir, "sev_snp.json")); err == nil {
				var ev SEVSNPEvidenceData
				if json.Unmarshal(raw, &ev) == nil && ev.ReportBase64 != "" {
					out.SEVSNP = &ev
				}
			}
		}
		if wantTech(tech, "intel_tdx") && out.TDX == nil {
			if raw, err := os.ReadFile(filepath.Join(dir, "tdx.json")); err == nil {
				var ev TDXEvidenceData
				if json.Unmarshal(raw, &ev) == nil && ev.QuoteBase64 != "" {
					out.TDX = &ev
				}
			}
		}
		if wantTech(tech, "pcie_tdisp") && len(out.TDISP) == 0 {
			if ents, err := os.ReadDir(filepath.Join(dir, "tdisp")); err == nil {
				for _, ent := range ents {
					if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
						continue
					}
					if raw, rerr := os.ReadFile(filepath.Join(dir, "tdisp", ent.Name())); rerr == nil {
						var ev TDISPEvidenceData
						if json.Unmarshal(raw, &ev) == nil && ev.DeviceAddress != "" {
							out.TDISP = append(out.TDISP, ev)
						}
					}
				}
			}
		}
		if wantTech(tech, "nvidia_cc") && len(out.NVIDIACC) == 0 {
			if ents, err := os.ReadDir(filepath.Join(dir, "nvidia_cc")); err == nil {
				for _, ent := range ents {
					if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
						continue
					}
					if raw, rerr := os.ReadFile(filepath.Join(dir, "nvidia_cc", ent.Name())); rerr == nil {
						var ev NVIDIACCEvidenceData
						if json.Unmarshal(raw, &ev) == nil && ev.DeviceID != "" {
							out.NVIDIACC = append(out.NVIDIACC, ev)
						}
					}
				}
			}
		}
	}
}

func loadCertChainFromDirs(dirs []string, leafName string) (leafPEM string, intermediates []string) {
	for _, dir := range dirs {
		if leafPEM == "" {
			if raw, err := os.ReadFile(filepath.Join(dir, leafName)); err == nil && len(raw) > 0 {
				leafPEM = string(raw)
			}
		}
		if len(intermediates) == 0 {
			if raw, err := os.ReadFile(filepath.Join(dir, "intermediates.pem")); err == nil && len(raw) > 0 {
				intermediates = append(intermediates, string(raw))
			}
		}
	}
	return leafPEM, intermediates
}
