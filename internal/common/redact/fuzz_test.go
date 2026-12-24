// SPDX-License-Identifier: AGPL-3.0-or-later

package redact

import (
	"encoding/json"
	"testing"
)

func FuzzRedact(f *testing.F) {
	f.Add("bmc_password", []byte(`{"bmc_password":"secret","nested":{"token":"abc"}}`))
	f.Add("api-key", []byte(`{"api-key":"xyz","host":"10.0.0.1"}`))
	f.Add("normal_field", []byte(`{"a":[1,2,3]}`))
	f.Add("", []byte{})
	f.Fuzz(func(t *testing.T, key string, rawJSON []byte) {
		_ = IsSensitiveKey(key)
		var m map[string]any
		if err := json.Unmarshal(rawJSON, &m); err != nil {
			return
		}
		out := Map(m)
		for k, v := range out {
			if IsSensitiveKey(k) && v != "[REDACTED]" {
				t.Fatalf("sensitive key %q was not redacted: %#v", k, v)
			}
		}
	})
}
