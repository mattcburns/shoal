// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package cc

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func Probe(ctx context.Context) ProbeReport {
	flags := readCPUFlags()
	amd := probeAMDSEVSNP(flags)
	tdx := probeIntelTDX(flags)
	tdisp, nvCount := probePCIeAndGPU()
	nv := probeNVIDIACC(ctx, nvCount)
	summary := fmt.Sprintf("sev_snp=%v tdx=%v pcie_tdisp=%v (doe=%d ide=%d) nvidia_gpus=%d cc_avail=%v",
		amd.Available, tdx.Available, tdisp.Available, tdisp.DOEDevices, tdisp.IDEDevices, nv.GPUCount, nv.Available)
	return ProbeReport{
		AMDSEVSNP:   amd,
		IntelTDX:    tdx,
		PCIeTDISP:   tdisp,
		NVIDIACC:    nv,
		HostSummary: summary,
	}
}

func probeAMDSEVSNP(cpuFlags map[string]bool) AMDSEVSNPProbe {
	p := AMDSEVSNPProbe{
		KVMSEVSNPParam:  readTrim("/sys/module/kvm_amd/parameters/sev_snp"),
		KVMSEVParam:     readTrim("/sys/module/kvm_amd/parameters/sev"),
		DevSEVPresent:   fileExists("/dev/sev"),
		DevGuestPresent: fileExists("/dev/sev-guest"),
	}
	for _, f := range []string{"sev", "sev_es", "sev_snp", "sme"} {
		if cpuFlags[f] {
			p.CPUFlags = append(p.CPUFlags, f)
		}
	}
	p.Available = p.DevGuestPresent || p.DevSEVPresent || isTruthyParam(p.KVMSEVSNPParam) || cpuFlags["sev_snp"]
	if !p.Available {
		p.Detail = "no AMD SEV-SNP device or CPU flag detected"
	} else {
		p.Detail = "AMD SEV-SNP capability detected"
	}
	return p
}

func probeIntelTDX(cpuFlags map[string]bool) IntelTDXProbe {
	p := IntelTDXProbe{
		KVMTDXParam:     readTrim("/sys/module/kvm_intel/parameters/tdx"),
		DevGuestPresent: fileExists("/dev/tdx_guest"),
	}
	for _, f := range []string{"tme", "tdx_guest"} {
		if cpuFlags[f] {
			p.CPUFlags = append(p.CPUFlags, f)
		}
	}
	p.Available = p.DevGuestPresent || isTruthyParam(p.KVMTDXParam) || cpuFlags["tdx_guest"] || fileExists("/sys/firmware/tdx")
	if !p.Available {
		p.Detail = "no Intel TDX device or CPU flag detected"
	} else {
		p.Detail = "Intel TDX capability detected"
	}
	return p
}

func probePCIeAndGPU() (probe PCIeTDISPProbe, gpuCount int) {
	p := PCIeTDISPProbe{}
	gpuCount = 0
	ents, err := os.ReadDir("/sys/bus/pci/devices")
	if err != nil {
		p.Detail = "pci sysfs unavailable: " + err.Error()
		return p, 0
	}
	for _, ent := range ents {
		dir := "/sys/bus/pci/devices/" + ent.Name()
		vendor := strings.ToLower(readTrim(filepath.Join(dir, "vendor")))
		device := strings.ToLower(readTrim(filepath.Join(dir, "device")))
		if vendor == "0x10de" {
			gpuCount++
		}
		capInfo := PCIeDeviceCap{
			Address:  ent.Name(),
			VendorID: vendor,
			DeviceID: device,
		}
		if grp, err := os.Readlink(filepath.Join(dir, "iommu_group")); err == nil {
			capInfo.IOMMUGroup = filepath.Base(grp)
		}
		if fileExists(filepath.Join(dir, "cma")) || fileExists(filepath.Join(dir, "spdm")) {
			capInfo.HasCMASPDM = true
		}
		if cfg, err := os.ReadFile(filepath.Join(dir, "config")); err == nil && len(cfg) >= 4096 {
			capInfo.HasDOE, capInfo.HasIDE, capInfo.HasACS = scanPCIeExtCaps(cfg)
		}
		if capInfo.HasDOE || capInfo.HasIDE || capInfo.HasCMASPDM {
			p.Devices = append(p.Devices, capInfo)
			if capInfo.HasDOE {
				p.DOEDevices++
			}
			if capInfo.HasIDE {
				p.IDEDevices++
			}
		}
	}
	p.Available = p.DOEDevices > 0 || p.IDEDevices > 0
	if p.Available {
		p.Detail = fmt.Sprintf("detected %d DOE and %d IDE capable PCIe device(s)", p.DOEDevices, p.IDEDevices)
	} else {
		p.Detail = "no PCIe DOE/IDE capable devices detected"
	}
	return p, gpuCount
}

func scanPCIeExtCaps(cfg []byte) (hasDOE, hasIDE, hasACS bool) {
	offset := 0x100
	visited := 0
	for offset >= 0x100 && offset+4 <= len(cfg) && visited < 64 {
		visited++
		hdr := binary.LittleEndian.Uint32(cfg[offset : offset+4])
		if hdr == 0 || hdr == 0xffffffff {
			break
		}
		capID := uint16(hdr & 0xffff)
		switch capID {
		case 0x002e:
			hasDOE = true
		case 0x0030:
			hasIDE = true
		case 0x000d:
			hasACS = true
		}
		next := int((hdr >> 20) & 0xffc)
		if next == 0 || next == offset {
			break
		}
		offset = next
	}
	return hasDOE, hasIDE, hasACS
}

func probeNVIDIACC(ctx context.Context, gpuCount int) NVIDIACCProbe {
	p := NVIDIACCProbe{GPUCount: gpuCount}
	if gpuCount == 0 {
		p.Detail = "no NVIDIA PCI devices (0x10de) detected"
		return p
	}
	if _, err := exec.LookPath("nvidia-smi"); err != nil {
		p.Detail = fmt.Sprintf("%d NVIDIA device(s) detected; nvidia-smi not installed (use cached nvtrust OCI container)", gpuCount)
		return p
	}
	if out, err := exec.CommandContext(ctx, "nvidia-smi", "conf-compute", "-gcs").CombinedOutput(); err == nil {
		txt := strings.TrimSpace(string(out))
		p.CCMode = txt
		p.Available = strings.Contains(strings.ToUpper(txt), "ON")
	}
	if out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=driver_version,vbios_version", "--format=csv,noheader").CombinedOutput(); err == nil {
		line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
		parts := strings.Split(line, ",")
		if len(parts) >= 1 {
			p.DriverVersion = strings.TrimSpace(parts[0])
		}
		if len(parts) >= 2 {
			p.VBIOSVersion = strings.TrimSpace(parts[1])
		}
	}
	p.Detail = fmt.Sprintf("%d NVIDIA GPU(s), cc_mode=%q", gpuCount, p.CCMode)
	return p
}

func readCPUFlags() map[string]bool {
	out := make(map[string]bool)
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return out
	}
	for ln := range strings.SplitSeq(string(raw), "\n") {
		if strings.HasPrefix(ln, "flags") {
			if _, rhs, ok := strings.Cut(ln, ":"); ok {
				for tok := range strings.FieldsSeq(rhs) {
					out[tok] = true
				}
				break
			}
		}
	}
	return out
}

func isTruthyParam(v string) bool {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "Y", "1", "TRUE":
		return true
	default:
		return false
	}
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
