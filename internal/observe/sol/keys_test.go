// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"bytes"
	"testing"
)

func TestEncodeKeyAllSupportedAndDialects(t *testing.T) {
	keys := []string{
		"ENTER", "RETURN", "ESC", "ESCAPE", "TAB", "SHIFT_TAB", "SPACE", "BACKSPACE",
		"DEL", "DELETE", "INS", "INSERT", "HOME", "END", "PGUP", "PAGE_UP", "PGDN", "PAGE_DOWN",
		"UP", "DOWN", "LEFT", "RIGHT", "PLUS", "MINUS",
		"F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8", "F9", "F10", "F11", "F12",
		"CTRL_A", "CTRL_C", "CTRL_D", "CTRL_H", "CTRL_I", "CTRL_R", "CTRL_Z", "CTRL_ALT_DEL",
	}
	modes := []string{"", "vt100", "vt100+", "vt-utf8", "xterm"}
	for _, mode := range modes {
		for _, k := range keys {
			b, normMode, err := EncodeKey(k, mode, nil)
			if err != nil {
				t.Fatalf("EncodeKey(%q, %q): %v", k, mode, err)
			}
			if len(b) == 0 {
				t.Fatalf("EncodeKey(%q, %q) returned empty bytes", k, mode)
			}
			if normMode == "" {
				t.Fatalf("EncodeKey(%q, %q) returned empty mode", k, mode)
			}
		}
	}

	bVT100, _, _ := EncodeKey("F2", "vt100", nil)
	bVT100P, _, _ := EncodeKey("F2", "vt100+", nil)
	if !bytes.Equal(bVT100, []byte("\x1bOQ")) {
		t.Fatalf("vt100 F2 mismatch: %x", bVT100)
	}
	if !bytes.Equal(bVT100P, []byte("\x1b2")) {
		t.Fatalf("vt100+ F2 mismatch: %x", bVT100P)
	}
	bF11P, _, _ := EncodeKey("F11", "vt100+", nil)
	bF12P, _, _ := EncodeKey("F12", "vt100+", nil)
	if !bytes.Equal(bF11P, []byte("\x1b!")) || !bytes.Equal(bF12P, []byte("\x1b@")) {
		t.Fatalf("vt100+ F11/F12 mismatch: %x / %x", bF11P, bF12P)
	}
	bCtrlR, _, _ := EncodeKey("CTRL_R", "vt100", nil)
	if !bytes.Equal(bCtrlR, []byte{0x12}) {
		t.Fatalf("CTRL_R mismatch: %x", bCtrlR)
	}
	bShiftTab, _, _ := EncodeKey("SHIFT_TAB", "xterm", nil)
	if !bytes.Equal(bShiftTab, []byte("\x1b[Z")) {
		t.Fatalf("xterm SHIFT_TAB mismatch: %x", bShiftTab)
	}
}

func TestEncodeKeyOverridesAndValidation(t *testing.T) {
	overrides := map[string]string{"f2": "1b5b31327e"}
	b, _, err := EncodeKey("F2", "vt100", overrides)
	if err != nil || !bytes.Equal(b, []byte("\x1b[12~")) {
		t.Fatalf("expected override bytes, got %x err=%v", b, err)
	}
	if _, _, err := EncodeKey("NO_SUCH_KEY", "vt100", nil); err == nil {
		t.Fatal("expected error for unknown key")
	}
	if _, _, err := EncodeKey("F2", "bogus", nil); err == nil {
		t.Fatal("expected error for unknown terminal mode")
	}
	if _, _, err := EncodeKey("F2", "vt100", map[string]string{"F2": "zz"}); err == nil {
		t.Fatal("expected error for invalid hex override")
	}
	if len(SupportedKeys()) < 40 {
		t.Fatalf("expected rich SupportedKeys list, got %d", len(SupportedKeys()))
	}
}
