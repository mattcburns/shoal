// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	defaultScreenCols = 80
	defaultScreenRows = 25
	minScreenCols     = 40
	maxScreenCols     = 160
	minScreenRows     = 12
	maxScreenRows     = 60
)

type Cursor struct {
	Row int `json:"row"`
	Col int `json:"col"`
}

type HighlightedRegion struct {
	Row      int    `json:"row"`
	ColStart int    `json:"col_start"`
	ColEnd   int    `json:"col_end"`
	Text     string `json:"text"`
	Attr     string `json:"attr"`
}

type ScreenSnapshot struct {
	Cols        int                 `json:"cols"`
	Rows        int                 `json:"rows"`
	Cursor      Cursor              `json:"cursor"`
	Generation  uint64              `json:"generation"`
	ScreenHash  string              `json:"screen_hash"`
	Lines       []string            `json:"lines"`
	Text        string              `json:"text"`
	Highlighted []HighlightedRegion `json:"highlighted,omitempty"`
	NonEmpty    bool                `json:"non_empty"`
}

type screenAttr struct {
	bold    bool
	reverse bool
	fg      int
	bg      int
}

func (a screenAttr) isHighlighted() bool {
	if a.reverse {
		return true
	}
	return a.bg != 0 && a.bg != 40 && a.bg != 49
}

func (a screenAttr) label() string {
	switch {
	case a.reverse:
		return "reverse"
	case a.bg != 0 && a.bg != 40 && a.bg != 49:
		return fmt.Sprintf("bg:%d", a.bg)
	default:
		return ""
	}
}

type screenCell struct {
	r    rune
	attr screenAttr
}

type parseState int

const (
	parseGround parseState = iota
	parseESC
	parseCSI
	parseOSC
	parseOSCESC
	parseCharset
)

type Screen struct {
	mu           sync.Mutex
	cols         int
	rows         int
	cells        []screenCell
	row          int
	col          int
	savedRow     int
	savedCol     int
	savedAttr    screenAttr
	scrollTop    int
	scrollBottom int
	attr         screenAttr
	generation   uint64
	state        parseState
	csiParams    []byte
	utf8Buf      []byte
	cursorHidden bool
}

func clampColsRows(cols, rows int) (clampedCols, clampedRows int) {
	if cols <= 0 {
		cols = defaultScreenCols
	} else {
		cols = min(max(cols, minScreenCols), maxScreenCols)
	}
	if rows <= 0 {
		rows = defaultScreenRows
	} else {
		rows = min(max(rows, minScreenRows), maxScreenRows)
	}
	return cols, rows
}

func NewScreen(cols, rows int) *Screen {
	cols, rows = clampColsRows(cols, rows)
	s := &Screen{
		cols:         cols,
		rows:         rows,
		cells:        make([]screenCell, cols*rows),
		scrollTop:    0,
		scrollBottom: rows - 1,
	}
	s.clearAllLocked()
	return s
}

func (s *Screen) clearAllLocked() {
	for i := range s.cells {
		s.cells[i] = screenCell{r: ' '}
	}
}

func (s *Screen) Resize(cols, rows int) {
	cols, rows = clampColsRows(cols, rows)
	s.mu.Lock()
	defer s.mu.Unlock()
	if cols == s.cols && rows == s.rows {
		return
	}
	next := make([]screenCell, cols*rows)
	for i := range next {
		next[i] = screenCell{r: ' '}
	}
	copyRows := min(s.rows, rows)
	copyCols := min(s.cols, cols)
	for r := range copyRows {
		copy(next[r*cols:r*cols+copyCols], s.cells[r*s.cols:r*s.cols+copyCols])
	}
	s.cols = cols
	s.rows = rows
	s.cells = next
	s.scrollTop = 0
	s.scrollBottom = rows - 1
	s.row = min(s.row, rows-1)
	s.col = min(s.col, cols-1)
	s.generation++
}

func (s *Screen) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range p {
		s.feedByteLocked(b)
	}
}

func (s *Screen) feedByteLocked(b byte) {
	switch s.state {
	case parseESC:
		s.handleESCLocked(b)
	case parseCSI:
		s.handleCSILocked(b)
	case parseOSC:
		switch b {
		case 0x07:
			s.state = parseGround
		case 0x1b:
			s.state = parseOSCESC
		}
	case parseOSCESC:
		if b == '\\' {
			s.state = parseGround
		} else {
			s.state = parseOSC
		}
	case parseCharset:
		s.state = parseGround
	default:
		s.handleGroundLocked(b)
	}
}

func (s *Screen) handleGroundLocked(b byte) {
	if b == 0x1b {
		s.utf8Buf = s.utf8Buf[:0]
		s.state = parseESC
		return
	}
	switch b {
	case '\r':
		s.col = 0
		return
	case '\n':
		s.lineFeedLocked()
		return
	case '\b':
		if s.col > 0 {
			s.col--
		}
		return
	case '\t':
		next := ((s.col / 8) + 1) * 8
		if next >= s.cols {
			next = s.cols - 1
		}
		s.col = next
		return
	case 0x00, 0x07:
		return
	}
	if b < 0x20 || b == 0x7f {
		return
	}
	if b < 0x80 && len(s.utf8Buf) == 0 {
		s.putRuneLocked(rune(b))
		return
	}
	s.utf8Buf = append(s.utf8Buf, b)
	if !utf8.FullRune(s.utf8Buf) {
		if len(s.utf8Buf) >= utf8.UTFMax {
			s.utf8Buf = s.utf8Buf[:0]
		}
		return
	}
	r, _ := utf8.DecodeRune(s.utf8Buf)
	s.utf8Buf = s.utf8Buf[:0]
	if r != utf8.RuneError {
		s.putRuneLocked(r)
	}
}

func (s *Screen) handleESCLocked(b byte) {
	switch b {
	case '[':
		s.csiParams = s.csiParams[:0]
		s.state = parseCSI
	case ']':
		s.state = parseOSC
	case '(', ')', '*', '+':
		s.state = parseCharset
	case '7':
		s.savedRow = s.row
		s.savedCol = s.col
		s.savedAttr = s.attr
		s.state = parseGround
	case '8':
		s.row = clampIndex(s.savedRow, s.rows-1)
		s.col = clampIndex(s.savedCol, s.cols-1)
		s.attr = s.savedAttr
		s.state = parseGround
	case 'D':
		s.lineFeedLocked()
		s.state = parseGround
	case 'M':
		s.reverseIndexLocked()
		s.state = parseGround
	case 'c':
		s.clearAllLocked()
		s.row = 0
		s.col = 0
		s.attr = screenAttr{}
		s.scrollTop = 0
		s.scrollBottom = s.rows - 1
		s.generation++
		s.state = parseGround
	default:
		s.state = parseGround
	}
}

func (s *Screen) handleCSILocked(b byte) {
	if b >= 0x40 && b <= 0x7e {
		raw := string(s.csiParams)
		s.state = parseGround
		s.execCSILocked(b, raw)
		return
	}
	if len(s.csiParams) < 64 {
		s.csiParams = append(s.csiParams, b)
	}
}

func parseCSIParams(raw string) (params []int, private bool) {
	if strings.HasPrefix(raw, "?") {
		private = true
		raw = raw[1:]
	}
	if raw == "" {
		return nil, private
	}
	parts := strings.Split(raw, ";")
	params = make([]int, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			params = append(params, 0)
			continue
		}
		v, err := strconv.Atoi(p)
		if err != nil {
			v = 0
		}
		params = append(params, v)
	}
	return params, private
}

func paramAt(params []int, idx, def int) int {
	if idx >= len(params) || params[idx] <= 0 {
		return def
	}
	return params[idx]
}

func (s *Screen) execCSILocked(cmd byte, raw string) {
	params, private := parseCSIParams(raw)
	if private {
		if (cmd == 'h' || cmd == 'l') && paramAt(params, 0, 0) == 25 {
			s.cursorHidden = cmd == 'l'
		}
		return
	}
	switch cmd {
	case 'A':
		s.row = clampIndex(s.row-paramAt(params, 0, 1), s.rows-1)
	case 'B':
		s.row = clampIndex(s.row+paramAt(params, 0, 1), s.rows-1)
	case 'C':
		s.col = clampIndex(s.col+paramAt(params, 0, 1), s.cols-1)
	case 'D':
		s.col = clampIndex(s.col-paramAt(params, 0, 1), s.cols-1)
	case 'H', 'f':
		r := paramAt(params, 0, 1) - 1
		c := paramAt(params, 1, 1) - 1
		s.row = clampIndex(r, s.rows-1)
		s.col = clampIndex(c, s.cols-1)
	case 'J':
		mode := 0
		if len(params) > 0 {
			mode = params[0]
		}
		s.eraseDisplayLocked(mode)
	case 'K':
		mode := 0
		if len(params) > 0 {
			mode = params[0]
		}
		s.eraseLineLocked(mode)
	case 'm':
		s.applySGRLocked(params)
	case 'r':
		top := paramAt(params, 0, 1) - 1
		bot := paramAt(params, 1, s.rows) - 1
		top = clampIndex(top, s.rows-1)
		bot = clampIndex(bot, s.rows-1)
		if top < bot {
			s.scrollTop = top
			s.scrollBottom = bot
		} else {
			s.scrollTop = 0
			s.scrollBottom = s.rows - 1
		}
		s.row = 0
		s.col = 0
	case 's':
		s.savedRow = s.row
		s.savedCol = s.col
		s.savedAttr = s.attr
	case 'u':
		s.row = clampIndex(s.savedRow, s.rows-1)
		s.col = clampIndex(s.savedCol, s.cols-1)
		s.attr = s.savedAttr
	}
}

func (s *Screen) eraseDisplayLocked(mode int) {
	blank := screenCell{r: ' '}
	changed := false
	setCell := func(idx int) {
		if s.cells[idx] != blank {
			s.cells[idx] = blank
			changed = true
		}
	}
	cur := s.row*s.cols + s.col
	switch mode {
	case 0:
		for i := cur; i < len(s.cells); i++ {
			setCell(i)
		}
	case 1:
		for i := 0; i <= cur && i < len(s.cells); i++ {
			setCell(i)
		}
	case 2, 3:
		for i := range s.cells {
			setCell(i)
		}
	}
	if changed {
		s.generation++
	}
}

func (s *Screen) eraseLineLocked(mode int) {
	blank := screenCell{r: ' '}
	rowStart := s.row * s.cols
	changed := false
	setCell := func(idx int) {
		if s.cells[idx] != blank {
			s.cells[idx] = blank
			changed = true
		}
	}
	switch mode {
	case 0:
		for c := s.col; c < s.cols; c++ {
			setCell(rowStart + c)
		}
	case 1:
		for c := 0; c <= s.col && c < s.cols; c++ {
			setCell(rowStart + c)
		}
	case 2:
		for c := range s.cols {
			setCell(rowStart + c)
		}
	}
	if changed {
		s.generation++
	}
}

func (s *Screen) applySGRLocked(params []int) {
	if len(params) == 0 {
		s.attr = screenAttr{}
		return
	}
	for i := range params {
		code := params[i]
		switch {
		case code == 0:
			s.attr = screenAttr{}
		case code == 1:
			s.attr.bold = true
		case code == 22:
			s.attr.bold = false
		case code == 7:
			s.attr.reverse = true
		case code == 27:
			s.attr.reverse = false
		case code >= 30 && code <= 37:
			s.attr.fg = code
		case code == 39:
			s.attr.fg = 0
		case code >= 40 && code <= 47:
			s.attr.bg = code
		case code == 49:
			s.attr.bg = 0
		case code >= 90 && code <= 97:
			s.attr.fg = code
		case code >= 100 && code <= 107:
			s.attr.bg = code
		}
	}
}

func (s *Screen) putRuneLocked(r rune) {
	if s.col >= s.cols {
		s.col = 0
		s.lineFeedLocked()
	}
	idx := s.row*s.cols + s.col
	cell := screenCell{r: r, attr: s.attr}
	if s.cells[idx] != cell {
		s.cells[idx] = cell
		s.generation++
	}
	s.col++
}

func (s *Screen) lineFeedLocked() {
	if s.row == s.scrollBottom {
		s.scrollUpLocked(s.scrollTop, s.scrollBottom)
		return
	}
	if s.row < s.rows-1 {
		s.row++
	}
}

func (s *Screen) reverseIndexLocked() {
	if s.row == s.scrollTop {
		s.scrollDownLocked(s.scrollTop, s.scrollBottom)
		return
	}
	if s.row > 0 {
		s.row--
	}
}

func (s *Screen) scrollUpLocked(top, bot int) {
	if top < 0 || bot >= s.rows || top >= bot {
		return
	}
	for r := top; r < bot; r++ {
		copy(s.cells[r*s.cols:(r+1)*s.cols], s.cells[(r+1)*s.cols:(r+2)*s.cols])
	}
	for c := range s.cols {
		s.cells[bot*s.cols+c] = screenCell{r: ' '}
	}
	s.generation++
}

func (s *Screen) scrollDownLocked(top, bot int) {
	if top < 0 || bot >= s.rows || top >= bot {
		return
	}
	for r := bot; r > top; r-- {
		copy(s.cells[r*s.cols:(r+1)*s.cols], s.cells[(r-1)*s.cols:r*s.cols])
	}
	for c := range s.cols {
		s.cells[top*s.cols+c] = screenCell{r: ' '}
	}
	s.generation++
}

func (s *Screen) Snapshot() ScreenSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	lines := make([]string, s.rows)
	var highlighted []HighlightedRegion
	nonEmpty := false
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%dx%d\n", s.cols, s.rows)

	var rowBuf strings.Builder
	var maskBuf strings.Builder
	for r := range s.rows {
		rowBuf.Reset()
		maskBuf.Reset()
		base := r * s.cols
		inHL := false
		hlStart := 0
		hlAttr := ""
		var hlText strings.Builder
		flushHL := func(endCol int) {
			if !inHL {
				return
			}
			txt := strings.TrimSpace(hlText.String())
			if txt != "" {
				highlighted = append(highlighted, HighlightedRegion{
					Row:      r,
					ColStart: hlStart,
					ColEnd:   endCol,
					Text:     txt,
					Attr:     hlAttr,
				})
			}
			inHL = false
			hlAttr = ""
			hlText.Reset()
		}

		for c := range s.cols {
			cell := s.cells[base+c]
			ch := cell.r
			if ch == 0 {
				ch = ' '
			}
			rowBuf.WriteRune(ch)
			if cell.attr.isHighlighted() {
				maskBuf.WriteByte('H')
				al := cell.attr.label()
				if !inHL {
					inHL = true
					hlStart = c
					hlAttr = al
				} else if hlAttr != al {
					flushHL(c - 1)
					inHL = true
					hlStart = c
					hlAttr = al
				}
				hlText.WriteRune(ch)
			} else {
				maskBuf.WriteByte('.')
				flushHL(c - 1)
			}
		}
		flushHL(s.cols - 1)

		trimmed := strings.TrimRight(rowBuf.String(), " ")
		if trimmed != "" {
			nonEmpty = true
		}
		lines[r] = trimmed
		_, _ = h.Write([]byte(trimmed))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(maskBuf.String()))
		_, _ = h.Write([]byte{'\n'})
	}

	return ScreenSnapshot{
		Cols:        s.cols,
		Rows:        s.rows,
		Cursor:      Cursor{Row: s.row, Col: s.col},
		Generation:  s.generation,
		ScreenHash:  hex.EncodeToString(h.Sum(nil)),
		Lines:       lines,
		Text:        strings.Join(lines, "\n"),
		Highlighted: highlighted,
		NonEmpty:    nonEmpty,
	}
}

func clampIndex(v, hi int) int {
	return min(max(v, 0), hi)
}
