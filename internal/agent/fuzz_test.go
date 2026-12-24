// SPDX-License-Identifier: AGPL-3.0-or-later

package agent_test

import (
	"testing"

	"github.com/mattcburns/shoal/internal/agent"
)

func FuzzParseUplinkDataDetail(f *testing.F) {
	f.Add("r1|0/2|deadbeef|payload")
	f.Add("r1|2|0123456789abcdef")
	f.Add("r1|999999999/0|0|")
	f.Add("")
	f.Fuzz(func(_ *testing.T, s string) {
		_, _, _, _, _ = agent.ParseUplinkDataDetail(s)
		_, _, _, _ = agent.ParseUplinkRPCDoneDetail(s)
	})
}

func FuzzDecodeUplinkChunks(f *testing.F) {
	f.Add("H4sIAAAAAAAAAw==", "")
	f.Add("not-base64!!!", "deadbeef")
	f.Add("", "")
	f.Fuzz(func(_ *testing.T, chunk, shaHex string) {
		_, _ = agent.DecodeUplinkChunks([]string{chunk}, shaHex)
	})
}
