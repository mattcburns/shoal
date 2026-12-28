// SPDX-License-Identifier: AGPL-3.0-or-later

package seediso

import (
	"bytes"
	"io"
	"testing"
)

func FuzzIndexReaderAt(f *testing.F) {
	viso, err := ComposeVirtualISO(ComposeOptions{
		VolumeID: "FUZZISO",
		Overlays: []OverlayFile{{ISOPath: "meta-data", Data: []byte("instance-id: fuzz\n")}},
	})
	if err == nil {
		if raw, rerr := io.ReadAll(viso.NewReader()); rerr == nil {
			f.Add(raw)
		}
		_ = viso.Close()
	}
	f.Add(make([]byte, 17*sectorSize))
	f.Add([]byte("CD001"))
	f.Add([]byte{})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = IndexReaderAt(bytes.NewReader(data), int64(len(data)), "fuzz.iso")
	})
}
