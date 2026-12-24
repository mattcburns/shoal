// SPDX-License-Identifier: AGPL-3.0-or-later

package bundle

import (
	"bytes"
	"compress/gzip"
	"testing"
)

func FuzzParseAndValidateBundle(f *testing.F) {
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte("invalid-tar-payload"))
	_ = gw.Close()
	f.Add(gzBuf.Bytes())
	f.Add([]byte{0x1f, 0x8b, 0x08, 0x00})
	f.Add([]byte{})
	st := &Store{shoalVersion: "0.8.0"}
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = st.parseAndValidate(data)
	})
}
