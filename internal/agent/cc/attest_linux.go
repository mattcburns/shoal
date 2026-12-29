// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package cc

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	snpGetReportIOCtl = 0xc0185300
	snpReportSize     = 1184
	tdxGetReportIOCtl = 0xc4405401
	tdxReportDataSize = 64
	tdxReportSize     = 1024
)

type snpGuestRequestIOCtl struct {
	msgVersion uint8
	pad        [7]byte
	reqData    uint64
	respData   uint64
	exitInfo2  uint64
}

type snpReportReq struct {
	userData [64]byte
	vmpl     uint32
	rsvd     [28]byte
}

type snpReportResp struct {
	data [4000]byte
}

type tdxReportReq struct {
	reportData [tdxReportDataSize]byte
	tdReport   [tdxReportSize]byte
}

func CollectEvidence(_ context.Context, req AttestRequest) (AttestEvidence, error) {
	var out AttestEvidence
	dirs := candidateEvidenceDirs(req.EvidenceDir)
	loadStagedEvidence(dirs, req.Technology, &out)

	var nonce [64]byte
	if req.NonceHex != "" {
		raw, err := hex.DecodeString(req.NonceHex)
		if err != nil {
			return AttestEvidence{}, fmt.Errorf("decode cc nonce_hex: %w", err)
		}
		copy(nonce[:], raw)
	}

	if wantTech(req.Technology, "amd_sev_snp") && out.SEVSNP == nil && fileExists("/dev/sev-guest") {
		if rep, err := collectSEVSNPReport(nonce); err == nil {
			vcek, inter := loadCertChainFromDirs(dirs, "vcek.pem")
			out.SEVSNP = &SEVSNPEvidenceData{
				ReportBase64:     base64.StdEncoding.EncodeToString(rep),
				VCEKPEM:          vcek,
				IntermediatesPEM: inter,
				ExpectedNonceHex: req.NonceHex,
			}
		}
	}

	if wantTech(req.Technology, "intel_tdx") && out.TDX == nil {
		var quote []byte
		var err error
		if fileExists("/sys/kernel/config/tsm/report") {
			quote, err = collectTDXConfigFSQuote(nonce)
		} else if fileExists("/dev/tdx_guest") {
			quote, err = collectTDXDeviceReport(nonce)
		}
		if err == nil && len(quote) > 0 {
			pck, inter := loadCertChainFromDirs(dirs, "pck.pem")
			out.TDX = &TDXEvidenceData{
				QuoteBase64:      base64.StdEncoding.EncodeToString(quote),
				PCKCertPEM:       pck,
				IntermediatesPEM: inter,
				ExpectedNonceHex: req.NonceHex,
			}
		}
	}

	if !out.HasAny() {
		return AttestEvidence{}, errors.New("no confidential computing evidence available from /dev/sev-guest, /dev/tdx_guest, configfs-tsm, or evidence_dir")
	}
	return out, nil
}

func collectSEVSNPReport(nonce [64]byte) ([]byte, error) {
	f, err := os.OpenFile("/dev/sev-guest", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var req snpReportReq
	req.userData = nonce
	var resp snpReportResp
	ioReq := snpGuestRequestIOCtl{
		msgVersion: 1,
		reqData:    uint64(uintptr(unsafe.Pointer(&req))),
		respData:   uint64(uintptr(unsafe.Pointer(&resp))),
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(snpGetReportIOCtl), uintptr(unsafe.Pointer(&ioReq)))
	runtime.KeepAlive(&req)
	runtime.KeepAlive(&resp)
	runtime.KeepAlive(&ioReq)
	if errno != 0 {
		return nil, errno
	}
	if len(resp.data) < 32+snpReportSize {
		return nil, errors.New("sev-guest response truncated")
	}
	report := make([]byte, snpReportSize)
	copy(report, resp.data[32:32+snpReportSize])
	return report, nil
}

func collectTDXConfigFSQuote(nonce [64]byte) ([]byte, error) {
	dir, err := os.MkdirTemp("/sys/kernel/config/tsm/report", "shoal-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(dir) }()
	if err := os.WriteFile(filepath.Join(dir, "inblob"), nonce[:], 0o600); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(dir, "outblob"))
}

func collectTDXDeviceReport(nonce [64]byte) ([]byte, error) {
	f, err := os.OpenFile("/dev/tdx_guest", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var req tdxReportReq
	req.reportData = nonce
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(tdxGetReportIOCtl), uintptr(unsafe.Pointer(&req)))
	runtime.KeepAlive(&req)
	if errno != 0 {
		return nil, errno
	}
	out := make([]byte, tdxReportSize)
	copy(out, req.tdReport[:])
	return out, nil
}
