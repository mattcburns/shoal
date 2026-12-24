// SPDX-License-Identifier: AGPL-3.0-or-later

package ipmi

import "testing"

func FuzzParseRMCPPlus(f *testing.F) {
	keys := deriveKeys(suite3, "password", make([]byte, 16), make([]byte, 16), roleAdminNameOnly, 5, []byte("admin"))
	pkt, err := packRMCPPlus(payloadIPMI|payloadEnc|payloadAuth, 1, 1, []byte{0x20, 0x18, 0xc8, 0x81, 0x04, 0x38, 0x00, 0x43}, &keys)
	if err == nil {
		f.Add(pkt)
	}
	f.Add([]byte{0x06, 0x00, 0xff, 0x07, 0x06, 0x10, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseRMCPPlus(data, nil)
		_, _ = parseRMCPPlus(data, &keys)
	})
}

func FuzzParseSessionless(f *testing.F) {
	f.Add(packSessionless([]byte{0x20, 0x18, 0xc8, 0x81, 0x04, 0x38, 0x00, 0x43}))
	f.Add([]byte{0x06, 0x00, 0xff, 0x07, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseSessionless(data)
	})
}

func FuzzParseLANResponse(f *testing.F) {
	f.Add([]byte{0x81, 0x1c, 0x63, 0x20, 0x04, 0x38, 0x00, 0x01, 0x02, 0x03})
	f.Add([]byte{})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _, _ = parseLANResponse(data)
	})
}
