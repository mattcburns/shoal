// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"bytes"
	"strings"
	"testing"
)

func TestScrubberPassThroughAndChunkBoundaries(t *testing.T) {
	sc := NewScrubber()
	defer sc.Close()

	raw := []byte("plain output line\r\n")
	if got := sc.Scrub(raw); !bytes.Equal(got, raw) {
		t.Fatalf("expected pass-through, got %q", got)
	}
	if err := sc.Register([]byte("abc")); err == nil {
		t.Fatal("expected error for secret shorter than 4 bytes")
	}
	if err := sc.Register([]byte("SuperSecret99!")); err != nil {
		t.Fatalf("Register 1: %v", err)
	}
	if err := sc.Register([]byte("OtherPass42")); err != nil {
		t.Fatalf("Register 2: %v", err)
	}

	input := "echo SuperSecret99! and OtherPass42 done\r\n"
	var out strings.Builder
	for i := range len(input) {
		out.Write(sc.Scrub([]byte{input[i]}))
	}
	out.Write(sc.Flush())

	got := out.String()
	if strings.Contains(got, "SuperSecret99!") || strings.Contains(got, "OtherPass42") {
		t.Fatalf("secret leaked in scrubbed output: %q", got)
	}
	if got != "echo [REDACTED] and [REDACTED] done\r\n" {
		t.Fatalf("unexpected scrubbed output: %q", got)
	}

	partial := "prefix SuperSec"
	var out2 strings.Builder
	out2.Write(sc.Scrub([]byte(partial)))
	out2.Write(sc.Flush())
	if out2.String() != partial {
		t.Fatalf("expected non-matching partial prefix flushed unchanged, got %q", out2.String())
	}

	sc.Close()
	if got := sc.Scrub([]byte("SuperSecret99!")); string(got) != "SuperSecret99!" {
		t.Fatalf("expected scrubber cleared after Close, got %q", got)
	}
}
