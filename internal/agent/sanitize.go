// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
)

type SanitizeRequest struct {
	Targets         []string `json:"targets,omitempty"`
	Level           string   `json:"level"`
	Method          string   `json:"method,omitempty"`
	PSIDSecret      string   `json:"psid_secret,omitempty"`
	IncludePlatform bool     `json:"include_platform,omitempty"`
	SampleCount     int      `json:"sample_count,omitempty"`
	SampleSizeBytes int      `json:"sample_size_bytes,omitempty"`
}

type MediaSanitizeResult struct {
	Path                   string   `json:"path"`
	Model                  string   `json:"model,omitempty"`
	Serial                 string   `json:"serial,omitempty"`
	WWN                    string   `json:"wwn,omitempty"`
	SizeBytes              int64    `json:"size_bytes"`
	BusType                string   `json:"bus_type,omitempty"`
	Level                  string   `json:"level"`
	Method                 string   `json:"method"`
	HardwareStatusVerified bool     `json:"hardware_status_verified"`
	HardwareStatusDetail   string   `json:"hardware_status_detail,omitempty"`
	SamplesChecked         int      `json:"samples_checked"`
	SampleSizeBytes        int      `json:"sample_size_bytes"`
	NonZeroSamples         int      `json:"non_zero_samples"`
	OffsetsHex             []string `json:"offsets_hex,omitempty"`
	Passed                 bool     `json:"passed"`
	Error                  string   `json:"error,omitempty"`
}

type PlatformPurgeResult struct {
	Requested  bool   `json:"requested"`
	TPMCleared bool   `json:"tpm_cleared"`
	TPMDetail  string `json:"tpm_detail,omitempty"`
	UEFIReset  bool   `json:"uefi_reset"`
	UEFIDetail string `json:"uefi_detail,omitempty"`
}

type SanitizeResponse struct {
	Passed   bool                  `json:"passed"`
	Level    string                `json:"level"`
	Media    []MediaSanitizeResult `json:"media"`
	Platform PlatformPurgeResult   `json:"platform"`
	Error    string                `json:"error,omitempty"`
}

func VerifyZeroSamples(path string, sizeBytes int64, sampleCount, sampleSize int) (checked, nonZero int, offsets []string, err error) {
	if sampleCount <= 0 {
		sampleCount = 8
	}
	if sampleSize <= 0 {
		sampleSize = 4096
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, nil, err
	}
	defer func() { _ = f.Close() }()

	if sizeBytes <= 0 {
		if st, sErr := f.Stat(); sErr == nil {
			sizeBytes = st.Size()
		}
	}
	if sizeBytes <= 0 {
		return 0, 0, nil, errors.New("sanitize: cannot determine target size for verification")
	}
	if int64(sampleSize) > sizeBytes {
		sampleSize = int(sizeBytes)
	}
	const sector int64 = 512
	maxOffset := max(sizeBytes-int64(sampleSize), 0)
	candOffsets := []int64{0}
	if maxOffset > 0 {
		candOffsets = append(candOffsets, (maxOffset/sector)*sector)
	}
	for len(candOffsets) < sampleCount && maxOffset > sector {
		var rb [8]byte
		_, _ = rand.Read(rb[:])
		v := binary.LittleEndian.Uint64(rb[:])
		blocks := uint64(maxOffset / sector)
		if blocks == 0 {
			break
		}
		rem := v % blocks
		if rem > math.MaxInt64/uint64(sector) {
			break
		}
		off := int64(rem) * sector
		candOffsets = append(candOffsets, off)
	}

	buf := make([]byte, sampleSize)
	for _, off := range candOffsets {
		n, rErr := f.ReadAt(buf, off)
		if rErr != nil && !errors.Is(rErr, io.EOF) {
			return checked, nonZero, offsets, fmt.Errorf("sanitize: readback at 0x%x: %w", off, rErr)
		}
		checked++
		offsets = append(offsets, fmt.Sprintf("0x%x", off))
		hasNonZero := false
		for _, b := range buf[:n] {
			if b != 0 {
				hasNonZero = true
				break
			}
		}
		if hasNonZero {
			nonZero++
		}
	}
	return checked, nonZero, offsets, nil
}

func zeroFileRegions(f *os.File, sizeBytes int64, full bool) error {
	const chunkSz = 1 << 20
	zeroBuf := make([]byte, chunkSz)
	if full {
		var written int64
		for written < sizeBytes {
			toWrite := min(int64(len(zeroBuf)), sizeBytes-written)
			n, err := f.WriteAt(zeroBuf[:toWrite], written)
			if err != nil {
				return err
			}
			written += int64(n)
		}
		return f.Sync()
	}
	edge := min(int64(4<<20), sizeBytes)
	for off := int64(0); off < edge; {
		n := min(int64(len(zeroBuf)), edge-off)
		if _, err := f.WriteAt(zeroBuf[:n], off); err != nil {
			return err
		}
		off += n
	}
	if sizeBytes > edge {
		start := max(sizeBytes-edge, 0)
		for off := start; off < sizeBytes; {
			n := min(int64(len(zeroBuf)), sizeBytes-off)
			if _, err := f.WriteAt(zeroBuf[:n], off); err != nil {
				return err
			}
			off += n
		}
	}
	return f.Sync()
}

func normalizeSanitizeLevel(lvl string) string {
	switch strings.ToLower(strings.TrimSpace(lvl)) {
	case "purge":
		return "purge"
	default:
		return "clear"
	}
}
