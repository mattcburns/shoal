// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mattcburns/shoal/internal/agent/tpm"
)

type blockDeviceInfo struct {
	Path      string
	Name      string
	Model     string
	Serial    string
	WWN       string
	SizeBytes int64
	BusType   string
}

func runGuestSanitize(ctx context.Context, req SanitizeRequest) SanitizeResponse {
	level := normalizeSanitizeLevel(req.Level)
	sampleCount := req.SampleCount
	if sampleCount <= 0 {
		sampleCount = 8
	}
	sampleSize := req.SampleSizeBytes
	if sampleSize <= 0 {
		sampleSize = 4096
	}

	devs := discoverBlockDevices(req.Targets)
	if len(devs) == 0 {
		return SanitizeResponse{
			Passed: false,
			Level:  level,
			Error:  "no writable target block devices discovered",
		}
	}

	allOK := true
	results := make([]MediaSanitizeResult, 0, len(devs))
	for _, dev := range devs {
		res := sanitizeSingleDevice(ctx, dev, level, strings.TrimSpace(req.Method), req.PSIDSecret, sampleCount, sampleSize)
		if !res.Passed {
			allOK = false
		}
		results = append(results, res)
	}

	resp := SanitizeResponse{
		Passed: allOK,
		Level:  level,
		Media:  results,
	}
	if req.IncludePlatform {
		resp.Platform = runPlatformPurge(ctx)
	}
	return resp
}

func discoverBlockDevices(targets []string) []blockDeviceInfo {
	if len(targets) > 0 {
		out := make([]blockDeviceInfo, 0, len(targets))
		for _, t := range targets {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			name := filepath.Base(t)
			out = append(out, readBlockDeviceInfo(name, t))
		}
		return out
	}
	ents, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil
	}
	var out []blockDeviceInfo
	for _, ent := range ents {
		name := ent.Name()
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") ||
			strings.HasPrefix(name, "sr") || strings.HasPrefix(name, "dm-") ||
			strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "fd") {
			continue
		}
		ro := strings.TrimSpace(readTextFile("/sys/block/" + name + "/ro"))
		if ro == "1" {
			continue
		}
		info := readBlockDeviceInfo(name, "/dev/"+name)
		if info.SizeBytes <= 0 {
			continue
		}
		out = append(out, info)
	}
	return out
}

func readBlockDeviceInfo(name, devPath string) blockDeviceInfo {
	base := "/sys/block/" + name
	info := blockDeviceInfo{
		Path:   devPath,
		Name:   name,
		Model:  strings.TrimSpace(readTextFile(filepath.Join(base, "device", "model"))),
		Serial: strings.TrimSpace(readTextFile(filepath.Join(base, "device", "serial"))),
		WWN:    strings.TrimSpace(readTextFile(filepath.Join(base, "device", "wwid"))),
	}
	if sectorsStr := strings.TrimSpace(readTextFile(filepath.Join(base, "size"))); sectorsStr != "" {
		if sectors, err := strconv.ParseInt(sectorsStr, 10, 64); err == nil {
			info.SizeBytes = sectors * 512
		}
	}
	if info.SizeBytes <= 0 {
		if f, err := os.Open(devPath); err == nil {
			if sz, err := unix.IoctlGetInt(int(f.Fd()), unix.BLKGETSIZE64); err == nil && sz > 0 {
				info.SizeBytes = int64(sz)
			}
			_ = f.Close()
		}
	}
	switch {
	case strings.HasPrefix(name, "nvme"):
		info.BusType = "nvme"
	case strings.HasPrefix(name, "vd"):
		info.BusType = "virtio"
	default:
		if realDev, err := filepath.EvalSymlinks(filepath.Join(base, "device")); err == nil {
			lowerDev := strings.ToLower(realDev)
			switch {
			case strings.Contains(lowerDev, "sas"):
				info.BusType = "sas"
			case strings.Contains(lowerDev, "ata"):
				info.BusType = "sata"
			default:
				info.BusType = "scsi"
			}
		} else {
			info.BusType = "scsi"
		}
	}
	return info
}

func sanitizeSingleDevice(ctx context.Context, dev blockDeviceInfo, level, method, psid string, sampleCount, sampleSize int) MediaSanitizeResult {
	res := MediaSanitizeResult{
		Path:            dev.Path,
		Model:           dev.Model,
		Serial:          dev.Serial,
		WWN:             dev.WWN,
		SizeBytes:       dev.SizeBytes,
		BusType:         dev.BusType,
		Level:           level,
		Method:          method,
		SampleSizeBytes: sampleSize,
	}

	if level == "clear" {
		m, detail, err := clearBlockDevice(ctx, dev)
		res.Method = m
		res.HardwareStatusDetail = detail
		if err != nil {
			res.Error = err.Error()
			return res
		}
		res.HardwareStatusVerified = true
	} else {
		m, detail, err := purgeBlockDevice(ctx, dev, method, psid)
		res.Method = m
		res.HardwareStatusDetail = detail
		if err != nil {
			res.Error = err.Error()
			return res
		}
		res.HardwareStatusVerified = true
	}

	checked, nonZero, offsets, vErr := VerifyZeroSamples(dev.Path, dev.SizeBytes, sampleCount, sampleSize)
	res.SamplesChecked = checked
	res.NonZeroSamples = nonZero
	res.OffsetsHex = offsets
	if vErr != nil {
		res.Error = vErr.Error()
		return res
	}
	res.Passed = res.HardwareStatusVerified && nonZero == 0 && checked > 0
	if !res.Passed && res.Error == "" {
		res.Error = fmt.Sprintf("readback verification found %d non-zero sample(s)", nonZero)
	}
	return res
}

func clearBlockDevice(ctx context.Context, dev blockDeviceInfo) (method, detail string, err error) {
	if _, lookErr := exec.LookPath("wipefs"); lookErr == nil {
		_ = exec.CommandContext(ctx, "wipefs", "-a", "-f", dev.Path).Run()
	}
	if _, lookErr := exec.LookPath("blkdiscard"); lookErr == nil {
		if out, err := exec.CommandContext(ctx, "blkdiscard", "--zeroout", dev.Path).CombinedOutput(); err == nil {
			_ = zeroEdges(dev)
			return "blkdiscard-zeroout+wipefs", strings.TrimSpace(string(out)), nil
		}
		if out, err := exec.CommandContext(ctx, "blkdiscard", dev.Path).CombinedOutput(); err == nil {
			_ = zeroEdges(dev)
			return "blkdiscard+wipefs", strings.TrimSpace(string(out)), nil
		}
	}
	f, err := os.OpenFile(dev.Path, os.O_WRONLY, 0)
	if err != nil {
		return "zero-overwrite", "", fmt.Errorf("open %s: %w", dev.Path, err)
	}
	defer func() { _ = f.Close() }()
	if err := zeroFileRegions(f, dev.SizeBytes, true); err != nil {
		return "zero-overwrite", "", err
	}
	return "zero-overwrite", "full device zeroed and synced", nil
}

func zeroEdges(dev blockDeviceInfo) error {
	f, err := os.OpenFile(dev.Path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return zeroFileRegions(f, dev.SizeBytes, false)
}

func purgeBlockDevice(ctx context.Context, dev blockDeviceInfo, method, psid string) (usedMethod, detail string, err error) {
	if method == "" {
		switch dev.BusType {
		case "nvme":
			method = "nvme-crypto-erase"
		case "sata":
			method = "hdparm-security-erase"
		case "sas", "scsi":
			method = "sg-sanitize-crypto"
		default:
			if psid != "" {
				method = "opal-psid"
			} else {
				return clearBlockDevice(ctx, dev)
			}
		}
	}
	switch method {
	case "nvme-crypto-erase", "nvme-block-erase":
		sanact := "crypto-erase"
		if method == "nvme-block-erase" {
			sanact = "block-erase"
		}
		if out, err := exec.CommandContext(ctx, "nvme", "sanitize", "--sanact="+sanact, dev.Path).CombinedOutput(); err == nil {
			logDetail := pollNVMeSanitizeLog(ctx, dev.Path)
			return method, strings.TrimSpace(string(out) + " " + logDetail), nil
		}
		ses := "2"
		if method == "nvme-block-erase" {
			ses = "1"
		}
		out, err := exec.CommandContext(ctx, "nvme", "format", "--ses="+ses, "--force", dev.Path).CombinedOutput()
		if err != nil {
			return method, strings.TrimSpace(string(out)), fmt.Errorf("nvme sanitize/format failed: %w", err)
		}
		return "nvme-format-ses-" + ses, strings.TrimSpace(string(out)), nil

	case "hdparm-security-erase":
		infoOut, _ := exec.CommandContext(ctx, "hdparm", "-I", dev.Path).CombinedOutput()
		infoLower := strings.ToLower(string(infoOut))
		if strings.Contains(infoLower, "frozen") && !strings.Contains(infoLower, "not\tfrozen") && !strings.Contains(infoLower, "not frozen") {
			return method, "drive security state is frozen", errors.New("drive is security-frozen; suspend/thaw or power-cycle SATA drive before ATA secure erase")
		}
		var passBuf [12]byte
		_, _ = rand.Read(passBuf[:])
		tmpPass := hex.EncodeToString(passBuf[:])
		if out, err := exec.CommandContext(ctx, "hdparm", "--user-master", "u", "--security-set-pass", tmpPass, dev.Path).CombinedOutput(); err != nil {
			return method, strings.TrimSpace(string(out)), fmt.Errorf("hdparm security-set-pass: %w", err)
		}
		out, err := exec.CommandContext(ctx, "hdparm", "--user-master", "u", "--security-erase-enhanced", tmpPass, dev.Path).CombinedOutput()
		if err != nil {
			out, err = exec.CommandContext(ctx, "hdparm", "--user-master", "u", "--security-erase", tmpPass, dev.Path).CombinedOutput()
			if err != nil {
				return method, strings.TrimSpace(string(out)), fmt.Errorf("hdparm security-erase: %w", err)
			}
		}
		return method, strings.TrimSpace(string(out)), nil

	case "sg-sanitize-crypto", "sg-sanitize-block":
		flag := "--crypto"
		if method == "sg-sanitize-block" {
			flag = "--block"
		}
		out, err := exec.CommandContext(ctx, "sg_sanitize", flag, "--wait", dev.Path).CombinedOutput()
		if err != nil {
			return method, strings.TrimSpace(string(out)), fmt.Errorf("sg_sanitize %s: %w", flag, err)
		}
		return method, strings.TrimSpace(string(out)), nil

	case "opal-psid":
		if strings.TrimSpace(psid) == "" {
			return method, "", errors.New("opal-psid requires a RAM-only psid secret")
		}
		out, err := exec.CommandContext(ctx, "sedutil-cli", "--yesIreallywanttoERASEALLmydatausingthePSID", psid, dev.Path).CombinedOutput()
		if err != nil {
			return method, strings.TrimSpace(string(out)), fmt.Errorf("sedutil-cli psid revert: %w", err)
		}
		return method, "PSID revert completed", nil

	case "zero-overwrite":
		return clearBlockDevice(ctx, dev)

	default:
		return method, "", fmt.Errorf("unsupported sanitize method %q", method)
	}
}

func pollNVMeSanitizeLog(ctx context.Context, devPath string) string {
	deadline := time.Now().Add(2 * time.Minute)
	var last string
	for time.Now().Before(deadline) {
		out, err := exec.CommandContext(ctx, "nvme", "sanitize-log", devPath).CombinedOutput()
		last = strings.TrimSpace(string(out))
		if err == nil && (strings.Contains(strings.ToLower(last), "most recent sanitize operation completed successfully") ||
			strings.Contains(strings.ToLower(last), "0x1")) {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(2 * time.Second):
		}
	}
	return last
}

func runPlatformPurge(ctx context.Context) PlatformPurgeResult {
	res := PlatformPurgeResult{Requested: true}
	c, err := tpm.OpenDefault()
	if err != nil {
		res.TPMDetail = "tpm unavailable: " + err.Error()
	} else {
		defer func() { _ = c.Close() }()
		if cErr := c.Clear(); cErr != nil {
			res.TPMDetail = "TPM2_Clear failed: " + cErr.Error()
		} else {
			res.TPMCleared = true
			res.TPMDetail = "TPM2_Clear completed"
		}
	}
	if _, err := os.Stat("/sys/firmware/efi/efivars"); err == nil {
		if _, lpErr := exec.LookPath("efibootmgr"); lpErr == nil {
			out, eErr := exec.CommandContext(ctx, "efibootmgr", "-v").CombinedOutput()
			if eErr != nil {
				res.UEFIDetail = "efibootmgr list failed: " + eErr.Error()
			} else {
				removed := 0
				var errs []string
				for ln := range strings.SplitSeq(string(out), "\n") {
					t := strings.TrimSpace(ln)
					if len(t) < 8 || !strings.HasPrefix(t, "Boot") || !strings.Contains(t, "HD(") {
						continue
					}
					num := t[4:8]
					if _, dErr := exec.CommandContext(ctx, "efibootmgr", "-b", num, "-B").CombinedOutput(); dErr != nil {
						errs = append(errs, num+":"+dErr.Error())
					} else {
						removed++
					}
				}
				if len(errs) == 0 {
					res.UEFIReset = true
					res.UEFIDetail = fmt.Sprintf("removed %d local-disk UEFI boot entr(y/ies)", removed)
				} else {
					res.UEFIDetail = fmt.Sprintf("removed %d boot entr(y/ies); errors=%s", removed, strings.Join(errs, ","))
				}
			}
			return res
		}
	}
	res.UEFIDetail = "uefi reset delegated to BMC/Redfish platform purge when configured"
	return res
}

func readTextFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}
