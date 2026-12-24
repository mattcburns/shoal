// SPDX-License-Identifier: AGPL-3.0-or-later

package sol_test

import (
	"testing"

	"github.com/mattcburns/shoal/internal/observe/sol"
)

func FuzzParseLine(f *testing.F) {
	f.Add("SHOAL|1|1|2026-06-19T04:11:02Z|DONE|100|OK|completed")
	f.Add("SHOAL|1|2|2026-06-19T04:11:02Z|DATA|-|OK|r1|0/1|deadbeef|abc")
	f.Add("SHOAL|bad|line")
	f.Add("\x1b[2J\x1b[1;1HUEFI Booting...\r\n")
	f.Add("")
	f.Fuzz(func(_ *testing.T, s string) {
		_, _ = sol.ParseLine(s)
	})
}
