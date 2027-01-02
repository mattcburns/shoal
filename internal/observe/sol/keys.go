// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

const (
	TerminalVT100  = "vt100"
	TerminalVT100P = "vt100+"
	TerminalVTUTF8 = "vt-utf8"
	TerminalXTerm  = "xterm"
)

var baseKeySequences = map[string][]byte{
	"ENTER":        []byte("\r"),
	"RETURN":       []byte("\r"),
	"ESC":          []byte("\x1b"),
	"ESCAPE":       []byte("\x1b"),
	"TAB":          []byte("\t"),
	"SHIFT_TAB":    []byte("\x1b[Z"),
	"SPACE":        []byte(" "),
	"BACKSPACE":    []byte("\x7f"),
	"DEL":          []byte("\x1b[3~"),
	"DELETE":       []byte("\x1b[3~"),
	"INS":          []byte("\x1b[2~"),
	"INSERT":       []byte("\x1b[2~"),
	"HOME":         []byte("\x1b[H"),
	"END":          []byte("\x1b[F"),
	"PGUP":         []byte("\x1b[5~"),
	"PAGE_UP":      []byte("\x1b[5~"),
	"PGDN":         []byte("\x1b[6~"),
	"PAGE_DOWN":    []byte("\x1b[6~"),
	"UP":           []byte("\x1b[A"),
	"DOWN":         []byte("\x1b[B"),
	"RIGHT":        []byte("\x1b[C"),
	"LEFT":         []byte("\x1b[D"),
	"PLUS":         []byte("+"),
	"MINUS":        []byte("-"),
	"CTRL_ALT_DEL": []byte("\x1b[3~"),
}

var vt100FKeys = map[string][]byte{
	"F1":  []byte("\x1bOP"),
	"F2":  []byte("\x1bOQ"),
	"F3":  []byte("\x1bOR"),
	"F4":  []byte("\x1bOS"),
	"F5":  []byte("\x1b[15~"),
	"F6":  []byte("\x1b[17~"),
	"F7":  []byte("\x1b[18~"),
	"F8":  []byte("\x1b[19~"),
	"F9":  []byte("\x1b[20~"),
	"F10": []byte("\x1b[21~"),
	"F11": []byte("\x1b[23~"),
	"F12": []byte("\x1b[24~"),
}

var vt100PlusFKeys = map[string][]byte{
	"F1":  []byte("\x1b1"),
	"F2":  []byte("\x1b2"),
	"F3":  []byte("\x1b3"),
	"F4":  []byte("\x1b4"),
	"F5":  []byte("\x1b5"),
	"F6":  []byte("\x1b6"),
	"F7":  []byte("\x1b7"),
	"F8":  []byte("\x1b8"),
	"F9":  []byte("\x1b9"),
	"F10": []byte("\x1b0"),
	"F11": []byte("\x1b!"),
	"F12": []byte("\x1b@"),
}

func NormalizeTerminalMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", TerminalVT100:
		return TerminalVT100, nil
	case TerminalVT100P:
		return TerminalVT100P, nil
	case TerminalVTUTF8:
		return TerminalVTUTF8, nil
	case TerminalXTerm:
		return TerminalXTerm, nil
	default:
		return "", fmt.Errorf("sol: unknown terminal_mode %q (supported: vt100, vt100+, vt-utf8, xterm)", mode)
	}
}

func DecodeKeyOverrideHex(raw string) ([]byte, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil, fmt.Errorf("sol: empty key override hex")
	}
	b, err := hex.DecodeString(clean)
	if err != nil {
		return nil, fmt.Errorf("sol: invalid key override hex %q: %w", raw, err)
	}
	if len(b) == 0 || len(b) > 32 {
		return nil, fmt.Errorf("sol: key override hex %q must decode to 1..32 bytes", raw)
	}
	return b, nil
}

func EncodeKey(key, mode string, overrides map[string]string) (seq []byte, normMode string, err error) {
	normMode, err = NormalizeTerminalMode(mode)
	if err != nil {
		return nil, "", err
	}
	normKey := strings.ToUpper(strings.TrimSpace(key))
	if normKey == "" {
		return nil, normMode, fmt.Errorf("sol: key name is required")
	}
	for k, v := range overrides {
		if strings.EqualFold(strings.TrimSpace(k), normKey) {
			b, herr := DecodeKeyOverrideHex(v)
			if herr != nil {
				return nil, normMode, herr
			}
			return b, normMode, nil
		}
	}
	if normMode == TerminalVT100P {
		if seq, ok := vt100PlusFKeys[normKey]; ok {
			return slices.Clone(seq), normMode, nil
		}
		switch normKey {
		case "HOME":
			return []byte("\x1bh"), normMode, nil
		case "END":
			return []byte("\x1bk"), normMode, nil
		case "INS", "INSERT":
			return []byte("\x1b+"), normMode, nil
		case "DEL", "DELETE":
			return []byte("\x1b-"), normMode, nil
		case "PGUP", "PAGE_UP":
			return []byte("\x1b?"), normMode, nil
		case "PGDN", "PAGE_DOWN":
			return []byte("\x1b/"), normMode, nil
		}
	}
	if seq, ok := vt100FKeys[normKey]; ok {
		return slices.Clone(seq), normMode, nil
	}
	if seq, ok := baseKeySequences[normKey]; ok {
		return slices.Clone(seq), normMode, nil
	}
	if strings.HasPrefix(normKey, "CTRL_") && len(normKey) == 6 {
		ch := normKey[5]
		if ch >= 'A' && ch <= 'Z' {
			return []byte{ch - 'A' + 1}, normMode, nil
		}
	}
	return nil, normMode, fmt.Errorf("sol: unknown key %q", key)
}

func SupportedKeys() []string {
	keys := make([]string, 0, len(baseKeySequences)+len(vt100FKeys)+26)
	for k := range baseKeySequences {
		keys = append(keys, k)
	}
	for k := range vt100FKeys {
		keys = append(keys, k)
	}
	for ch := byte('A'); ch <= 'Z'; ch++ {
		keys = append(keys, "CTRL_"+string(ch))
	}
	slices.Sort(keys)
	return keys
}
