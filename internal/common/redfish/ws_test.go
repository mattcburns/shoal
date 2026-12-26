// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bufio"
	"bytes"
	"testing"
)

func TestWSFramerRejectsOversizedOutboundFrame(t *testing.T) {
	var out bytes.Buffer
	f := &wsFramer{w: &out, br: bufio.NewReader(&bytes.Buffer{}), mask: true}
	oversized := make([]byte, wsMaxFramePayload+1)
	if err := f.writeFrame(wsOpBinary, oversized); err == nil {
		t.Fatal("expected writeFrame to reject payload larger than wsMaxFramePayload")
	}
	if out.Len() != 0 {
		t.Fatalf("expected zero bytes written on error, got %d", out.Len())
	}
}

func TestWSFramerRoundTripAllHeaderSizes(t *testing.T) {
	sizes := []int{0, 12, 125, 126, 4096, 65535, 70000}
	for _, masked := range []bool{false, true} {
		for _, sz := range sizes {
			payload := bytes.Repeat([]byte{byte(sz%251 + 1)}, sz)
			var wire bytes.Buffer
			writer := &wsFramer{w: &wire, mask: masked}
			if err := writer.writeFrame(wsOpText, payload); err != nil {
				t.Fatalf("writeFrame(masked=%v, sz=%d): %v", masked, sz, err)
			}
			reader := &wsFramer{br: bufio.NewReader(&wire)}
			op, got, err := reader.ReadMessage()
			if err != nil {
				t.Fatalf("ReadMessage(masked=%v, sz=%d): %v", masked, sz, err)
			}
			if op != wsOpText {
				t.Fatalf("opcode=%d want %d", op, wsOpText)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("payload mismatch for masked=%v sz=%d", masked, sz)
			}
		}
	}
}
