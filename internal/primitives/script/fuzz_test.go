// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import "testing"

func FuzzParseAndValidateScript(f *testing.F) {
	f.Add([]byte(`{"schema_version":1,"id":"fuzz-test","version":"1.0.0","title":"Fuzz","steps":[{"id":"s1","title":"Map","primitive":"redfish.map"}]}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`not json`))
	f.Add([]byte{})
	f.Fuzz(func(_ *testing.T, data []byte) {
		sc, err := ParseStrict(data)
		if err == nil {
			_ = Validate(Package{Script: sc})
		}
	})
}
