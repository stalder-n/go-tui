package tui

import (
	"fmt"
	"strconv"
	"strings"
)

// EmulatorTerminal is a terminal emulator for testing that processes ANSI escape
// sequences and maintains both a visible screen and scrollback buffer.
// This allows tests to verify what SetInlineHeight, PrintAboveln, and other
// inline mode operations actually do to the terminal.
type EmulatorTerminal struct {
	width, height     int
	screen            [][]rune // visible screen: screen[row][col]
	cells             [][]Cell // styled cell mirror of screen
	scrollback        []string // lines that scrolled off the top
	cursorRow         int      // 0-indexed
	cursorCol         int      // 0-indexed
	pendingWrap       bool
	curStyle          Style
	cursorHidden      bool
	inRawMode         bool
	inAltScreen       bool
	mouseEnabled      bool
	altScroll         bool
	bracketedPaste    bool
	inSyncUpdate      bool
	syncBeginCount    int
	syncEndCount      int
	writesOutsideSync int
	scrollbackClears  int
	caps              Capabilities

	// Scroll region (0-indexed, inclusive). Defaults to full screen.
	scrollTop    int // top row of scroll region
	scrollBottom int // bottom row of scroll region
}

var (
	_ Terminal               = (*EmulatorTerminal)(nil)
	_ syncUpdater            = (*EmulatorTerminal)(nil)
	_ bracketedPasteTerminal = (*EmulatorTerminal)(nil)
)

// NewEmulatorTerminal creates a terminal emulator with the given dimensions.
// The screen is initialized with spaces.
func NewEmulatorTerminal(width, height int) *EmulatorTerminal {
	width = max(width, 0)
	height = max(height, 0)
	screen := make([][]rune, height)
	cells := make([][]Cell, height)
	blank := NewCell(' ', NewStyle())
	for i := range screen {
		screen[i] = make([]rune, width)
		cells[i] = make([]Cell, width)
		for j := range screen[i] {
			screen[i][j] = ' '
			cells[i][j] = blank
		}
	}
	return &EmulatorTerminal{
		width:        width,
		height:       height,
		screen:       screen,
		cells:        cells,
		scrollTop:    0,
		scrollBottom: max(height-1, 0),
		caps: Capabilities{
			Colors:    Color256,
			Unicode:   true,
			TrueColor: true,
			AltScreen: true,
		},
	}
}

func (e *EmulatorTerminal) Size() (int, int)             { return e.width, e.height }
func (e *EmulatorTerminal) Caps() Capabilities           { return e.caps }
func (e *EmulatorTerminal) EnterRawMode() error          { e.inRawMode = true; return nil }
func (e *EmulatorTerminal) ExitRawMode() error           { e.inRawMode = false; return nil }
func (e *EmulatorTerminal) EnterAltScreen()              { e.inAltScreen = true }
func (e *EmulatorTerminal) ExitAltScreen()               { e.inAltScreen = false }
func (e *EmulatorTerminal) EnableMouse()                 { e.mouseEnabled = true }
func (e *EmulatorTerminal) DisableMouse()                { e.mouseEnabled = false }
func (e *EmulatorTerminal) EnableAltScroll()             { e.altScroll = true }
func (e *EmulatorTerminal) DisableAltScroll()            { e.altScroll = false }
func (e *EmulatorTerminal) EnableBracketedPaste()        { e.bracketedPaste = true }
func (e *EmulatorTerminal) DisableBracketedPaste()       { e.bracketedPaste = false }
func (e *EmulatorTerminal) NegotiateKittyKeyboard() bool { return false }
func (e *EmulatorTerminal) EnableKittyKeyboard()         {}
func (e *EmulatorTerminal) DisableKittyKeyboard()        {}
func (e *EmulatorTerminal) ResetStyle()                  { e.curStyle = NewStyle() }
func (e *EmulatorTerminal) HideCursor()                  { e.cursorHidden = true }
func (e *EmulatorTerminal) ShowCursor()                  { e.cursorHidden = false }
func (e *EmulatorTerminal) SetCursor(x, y int) {
	e.cursorCol = x
	e.cursorRow = y
	e.pendingWrap = false
}

func (e *EmulatorTerminal) BeginSyncUpdate() {
	e.inSyncUpdate = true
	e.syncBeginCount++
}

func (e *EmulatorTerminal) EndSyncUpdate() {
	e.inSyncUpdate = false
	e.syncEndCount++
}

func (e *EmulatorTerminal) setCell(x, y int, c Cell) {
	if y < 0 || y >= e.height || x < 0 || x >= e.width {
		return
	}
	e.cells[y][x] = c
	switch {
	case c.IsContinuation():
		e.screen[y][x] = 0
	case c.Rune == 0:
		e.screen[y][x] = ' '
	default:
		e.screen[y][x] = c.Rune
	}
}

func (e *EmulatorTerminal) clearRowCells(r int, startCol, endCol int) {
	if r < 0 || r >= e.height {
		return
	}
	blank := NewCell(' ', NewStyle())
	startCol = max(startCol, 0)
	endCol = min(endCol, e.width)
	for c := startCol; c < endCol; c++ {
		e.screen[r][c] = ' '
		e.cells[r][c] = blank
	}
}

func (e *EmulatorTerminal) Clear() {
	for r := 0; r < e.height; r++ {
		e.clearRowCells(r, 0, e.width)
	}
	e.cursorRow = 0
	e.cursorCol = 0
	e.pendingWrap = false
}

func (e *EmulatorTerminal) ClearToEnd() {
	if e.cursorRow >= 0 && e.cursorRow < e.height {
		e.clearRowCells(e.cursorRow, e.cursorCol, e.width)
	}
	for r := max(e.cursorRow+1, 0); r < e.height; r++ {
		e.clearRowCells(r, 0, e.width)
	}
	e.pendingWrap = false
}

func (e *EmulatorTerminal) Flush(changes []CellChange) {
	blank := NewCell(' ', NewStyle())
	for _, ch := range changes {
		if ch.Y < 0 || ch.Y >= e.height {
			continue
		}
		if ch.EraseToEOL {
			e.clearRowCells(ch.Y, ch.X, e.width)
			continue
		}
		if ch.X >= 0 && ch.X < e.width {
			if ch.Cell.Rune == 0 && !ch.Cell.IsContinuation() {
				c := ch.Cell
				c.Rune = ' '
				e.setCell(ch.X, ch.Y, c)
			} else if ch.Cell == (Cell{}) {
				e.setCell(ch.X, ch.Y, blank)
			} else {
				e.setCell(ch.X, ch.Y, ch.Cell)
			}
		}
	}
}

// WriteDirect processes raw bytes containing ANSI escape sequences.
// This is the key method that makes EmulatorTerminal useful for testing —
// it actually interprets the escape sequences instead of discarding them.
func (e *EmulatorTerminal) WriteDirect(b []byte) (int, error) {
	if !e.inSyncUpdate {
		e.writesOutsideSync++
	}
	s := string(b)
	i := 0
	for i < len(s) {
		if s[i] == '\033' {
			if i+1 < len(s) {
				switch s[i+1] {
				case '[':
					consumed := e.parseCSI(s[i+2:])
					i += 2 + consumed
				case ']':
					i += 2 + skipOSC(s[i+2:])
				case 'M':
					e.reverseIndex()
					i += 2
				default:
					i += 2
				}
			} else {
				i++
			}
		} else if s[i] == '\n' {
			e.linefeed()
			i++
		} else if s[i] == '\r' {
			e.cursorCol = 0
			e.pendingWrap = false
			i++
		} else {
			cluster, cw, size := nextCluster(s[i:])
			if size == 0 {
				i++
				continue
			}
			if e.width > 0 && e.height > 0 {
				if e.pendingWrap {
					e.cursorCol = 0
					e.linefeed()
					e.pendingWrap = false
				}
				if cw == 2 && e.cursorCol == e.width-1 && e.width >= 2 {
					e.setCell(e.cursorCol, e.cursorRow, NewCell(' ', e.curStyle))
					e.cursorCol = 0
					e.linefeed()
				}
				if e.cursorRow >= 0 && e.cursorRow < e.height && e.cursorCol >= 0 && e.cursorCol < e.width {
					w := min(cw, 2)
					e.setCell(e.cursorCol, e.cursorRow, newClusterCell(cluster, uint8(w), e.curStyle, ""))
					if w == 2 && e.cursorCol+1 < e.width {
						e.setCell(e.cursorCol+1, e.cursorRow, NewCellWithWidth(0, e.curStyle, 0))
					}
					e.cursorCol += w
					if e.cursorCol >= e.width {
						e.cursorCol = e.width - 1
						e.pendingWrap = true
					}
				}
			}
			i += size
		}
	}
	return len(b), nil
}

func skipOSC(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\x07' {
			return i + 1
		}
		if s[i] == '\033' && i+1 < len(s) && s[i+1] == '\\' {
			return i + 2
		}
	}
	return len(s)
}

// parseCSI parses a CSI (Control Sequence Introducer) sequence starting after "\033[".
// Returns the number of bytes consumed from s.
func (e *EmulatorTerminal) parseCSI(s string) int {
	i := 0
	for i < len(s) {
		ch := s[i]
		if ch >= 0x40 && ch <= 0x7E {
			params := s[:i]
			if strings.HasPrefix(params, "?") {
				e.handleDECPrivateMode(params[1:], ch == 'h')
				return i + 1
			}
			switch ch {
			case 'A': // CUU - Cursor Up
				e.cursorUp(params)
			case 'B': // CUD - Cursor Down
				e.cursorDown(params)
			case 'C': // CUF - Cursor Forward
				e.cursorRight(params)
			case 'D': // CUB - Cursor Back
				e.cursorLeft(params)
			case 'G': // CHA - Cursor Horizontal Absolute
				e.cursorHorizontalAbs(params)
			case 'H': // CUP - Cursor Position
				e.cursorPosition(params)
			case 'r': // DECSTBM - Set Scrolling Region
				e.setScrollRegion(params)
			case 'K': // EL - Erase in Line
				e.eraseLine(params)
			case 'M': // DL - Delete Lines
				e.deleteLines(params)
			case 'J': // ED - Erase in Display
				e.eraseDisplay(params)
			case 'm': // SGR
				e.applySGR(params)
			}
			return i + 1
		}
		i++
	}
	return i
}

func (e *EmulatorTerminal) handleDECPrivateMode(param string, enable bool) {
	switch param {
	case "25":
		e.cursorHidden = !enable
	case "1049":
		e.inAltScreen = enable
	case "2004":
		e.bracketedPaste = enable
	case "2026":
		if enable {
			e.inSyncUpdate = true
			e.syncBeginCount++
		} else {
			e.inSyncUpdate = false
			e.syncEndCount++
		}
	}
}

func parseCSICount(params string) int {
	if params == "" {
		return 1
	}
	n, _ := strconv.Atoi(params)
	if n < 1 {
		return 1
	}
	return n
}

func (e *EmulatorTerminal) cursorUp(params string) {
	e.cursorRow = max(e.cursorRow-parseCSICount(params), 0)
	e.pendingWrap = false
}

func (e *EmulatorTerminal) cursorDown(params string) {
	e.cursorRow = min(e.cursorRow+parseCSICount(params), max(e.height-1, 0))
	e.pendingWrap = false
}

func (e *EmulatorTerminal) cursorRight(params string) {
	e.cursorCol = min(e.cursorCol+parseCSICount(params), max(e.width-1, 0))
	e.pendingWrap = false
}

func (e *EmulatorTerminal) cursorLeft(params string) {
	e.cursorCol = max(e.cursorCol-parseCSICount(params), 0)
	e.pendingWrap = false
}

func (e *EmulatorTerminal) cursorHorizontalAbs(params string) {
	col := parseCSICount(params) - 1
	e.cursorCol = min(max(col, 0), max(e.width-1, 0))
	e.pendingWrap = false
}

// cursorPosition handles ESC[row;colH (1-indexed)
func (e *EmulatorTerminal) cursorPosition(params string) {
	row, col := 1, 1
	if params != "" {
		parts := strings.Split(params, ";")
		if len(parts) >= 1 && parts[0] != "" {
			row, _ = strconv.Atoi(parts[0])
		}
		if len(parts) >= 2 && parts[1] != "" {
			col, _ = strconv.Atoi(parts[1])
		}
	}
	e.cursorRow = row - 1 // convert to 0-indexed
	e.cursorCol = col - 1
	e.pendingWrap = false
}

// setScrollRegion handles ESC[top;bottomr (1-indexed)
// Real terminals move cursor to home position (0,0) on any DECSTBM.
func (e *EmulatorTerminal) setScrollRegion(params string) {
	if params == "" {
		// Reset to full screen
		e.scrollTop = 0
		e.scrollBottom = e.height - 1
		e.cursorRow = 0
		e.cursorCol = 0
		e.pendingWrap = false
		return
	}
	parts := strings.Split(params, ";")
	top := 1
	bottom := e.height
	if len(parts) >= 1 && parts[0] != "" {
		top, _ = strconv.Atoi(parts[0])
	}
	if len(parts) >= 2 && parts[1] != "" {
		bottom, _ = strconv.Atoi(parts[1])
	}
	e.scrollTop = top - 1       // convert to 0-indexed
	e.scrollBottom = bottom - 1 // convert to 0-indexed
	e.cursorRow = 0
	e.cursorCol = 0
	e.pendingWrap = false
}

// eraseLine handles ESC[nK
func (e *EmulatorTerminal) eraseLine(params string) {
	n := 0
	if params != "" {
		n, _ = strconv.Atoi(params)
	}
	if e.cursorRow < 0 || e.cursorRow >= e.height {
		return
	}
	switch n {
	case 0: // clear from cursor to end of line
		e.clearRowCells(e.cursorRow, e.cursorCol, e.width)
	case 1: // clear from start of line to cursor
		e.clearRowCells(e.cursorRow, 0, min(e.cursorCol+1, e.width))
	case 2: // clear entire line
		e.clearRowCells(e.cursorRow, 0, e.width)
	}
}

// deleteLines handles ESC[nM (Delete n lines at cursor, shift below up)
// Matches real terminal behavior: when the cursor is at the top of a scroll
// region that starts at row 0 (screen top), deleted lines are pushed to
// scrollback — the same as normal scrolling. When the scroll region starts
// below row 0, or the cursor is not at the top of the region, lines are discarded.
func (e *EmulatorTerminal) deleteLines(params string) {
	n := 1
	if params != "" {
		n, _ = strconv.Atoi(params)
	}
	for count := 0; count < n; count++ {
		if e.cursorRow <= e.scrollBottom {
			// Real terminal behavior: if scroll region starts at screen top
			// and cursor is at top of region, push deleted line to scrollback
			if e.scrollTop == 0 && e.cursorRow == 0 {
				line := strings.TrimRight(string(e.screen[0]), " ")
				e.scrollback = append(e.scrollback, line)
			}
			// Shift lines up
			for r := e.cursorRow; r < e.scrollBottom; r++ {
				copy(e.screen[r], e.screen[r+1])
				copy(e.cells[r], e.cells[r+1])
			}
			// Blank the bottom line of scroll region
			e.clearRowCells(e.scrollBottom, 0, e.width)
		}
	}
}

// eraseDisplay handles ESC[nJ
func (e *EmulatorTerminal) eraseDisplay(params string) {
	n := 0
	if params != "" {
		n, _ = strconv.Atoi(params)
	}
	switch n {
	case 0: // clear from cursor to end of screen
		e.ClearToEnd()
	case 2: // clear entire screen
		e.Clear()
	case 3: // clear scrollback
		e.scrollback = nil
		e.scrollbackClears++
	}
}

func (e *EmulatorTerminal) applySGR(params string) {
	if params == "" {
		e.curStyle = NewStyle()
		return
	}
	parts := strings.Split(params, ";")
	vals := make([]int, len(parts))
	for i, part := range parts {
		vals[i], _ = strconv.Atoi(part)
	}
	for i := 0; i < len(vals); i++ {
		p := vals[i]
		switch {
		case p == 0:
			e.curStyle = NewStyle()
		case p == 1:
			e.curStyle.Attrs |= AttrBold
		case p == 2:
			e.curStyle.Attrs |= AttrDim
		case p == 3:
			e.curStyle.Attrs |= AttrItalic
		case p == 4:
			e.curStyle.Attrs |= AttrUnderline
		case p == 5:
			e.curStyle.Attrs |= AttrBlink
		case p == 7:
			e.curStyle.Attrs |= AttrReverse
		case p == 9:
			e.curStyle.Attrs |= AttrStrikethrough
		case p == 22:
			e.curStyle.Attrs &^= AttrBold | AttrDim
		case p == 23:
			e.curStyle.Attrs &^= AttrItalic
		case p == 24:
			e.curStyle.Attrs &^= AttrUnderline
		case p == 25:
			e.curStyle.Attrs &^= AttrBlink
		case p == 27:
			e.curStyle.Attrs &^= AttrReverse
		case p == 29:
			e.curStyle.Attrs &^= AttrStrikethrough
		case p >= 30 && p <= 37:
			e.curStyle.Fg = ANSIColor(uint8(p - 30))
		case p == 38 || p == 48:
			fg := p == 38
			if i+1 < len(vals) && vals[i+1] == 5 && i+2 < len(vals) {
				c := ANSIColor(uint8(vals[i+2]))
				if fg {
					e.curStyle.Fg = c
				} else {
					e.curStyle.Bg = c
				}
				i += 2
			} else if i+1 < len(vals) && vals[i+1] == 2 && i+4 < len(vals) {
				c := RGBColor(uint8(vals[i+2]), uint8(vals[i+3]), uint8(vals[i+4]))
				if fg {
					e.curStyle.Fg = c
				} else {
					e.curStyle.Bg = c
				}
				i += 4
			}
		case p == 39:
			e.curStyle.Fg = Color{}
		case p >= 40 && p <= 47:
			e.curStyle.Bg = ANSIColor(uint8(p - 40))
		case p == 49:
			e.curStyle.Bg = Color{}
		case p >= 90 && p <= 97:
			e.curStyle.Fg = ANSIColor(uint8(8 + p - 90))
		case p >= 100 && p <= 107:
			e.curStyle.Bg = ANSIColor(uint8(8 + p - 100))
		}
	}
}

// linefeed handles \n — if cursor is at the bottom of the scroll region,
// scrolls the region up (top line goes to scrollback). Otherwise moves cursor down.
func (e *EmulatorTerminal) linefeed() {
	e.pendingWrap = false
	if e.cursorRow == e.scrollBottom {
		// At bottom of scroll region: scroll up
		e.scrollRegionUp()
	} else if e.cursorRow < e.height-1 {
		e.cursorRow++
	}
}

// scrollRegionUp scrolls the scroll region up by one line.
// Matches real terminal behavior: the top line of the region goes to scrollback
// ONLY when the scroll region starts at the screen top (row 0). When the region
// starts below row 0, the top line is discarded.
func (e *EmulatorTerminal) scrollRegionUp() {
	// Real terminals only push to scrollback when scroll region starts at screen top
	line := strings.TrimRight(string(e.screen[e.scrollTop]), " ")
	if e.scrollTop == 0 {
		e.scrollback = append(e.scrollback, line)
	}

	// Shift lines up within the scroll region
	for r := e.scrollTop; r < e.scrollBottom; r++ {
		copy(e.screen[r], e.screen[r+1])
		copy(e.cells[r], e.cells[r+1])
	}

	// Blank the bottom line of the region
	e.clearRowCells(e.scrollBottom, 0, e.width)
}

// reverseIndex handles ESC M — if cursor is at the top of the scroll region,
// scrolls the region down (bottom line falls off). Otherwise moves cursor up.
func (e *EmulatorTerminal) reverseIndex() {
	e.pendingWrap = false
	if e.cursorRow == e.scrollTop {
		// At top of scroll region: scroll down (insert blank at top, bottom falls off)
		for r := e.scrollBottom; r > e.scrollTop; r-- {
			copy(e.screen[r], e.screen[r-1])
			copy(e.cells[r], e.cells[r-1])
		}
		// Blank the top line
		e.clearRowCells(e.scrollTop, 0, e.width)
	} else if e.cursorRow > 0 {
		e.cursorRow--
	}
}

// Resize changes the terminal dimensions, preserving visible screen content
// where possible and keeping existing scrollback intact.
func (e *EmulatorTerminal) Resize(width, height int) {
	width = max(width, 0)
	height = max(height, 0)
	newScreen := make([][]rune, height)
	newCells := make([][]Cell, height)
	blank := NewCell(' ', NewStyle())
	for r := range newScreen {
		newScreen[r] = make([]rune, width)
		newCells[r] = make([]Cell, width)
		for c := range newScreen[r] {
			newScreen[r][c] = ' '
			newCells[r][c] = blank
		}
	}
	copyH := min(height, e.height)
	copyW := min(width, e.width)
	for r := range copyH {
		copy(newScreen[r][:copyW], e.screen[r][:copyW])
		copy(newCells[r][:copyW], e.cells[r][:copyW])
	}
	e.width = width
	e.height = height
	e.screen = newScreen
	e.cells = newCells
	e.scrollTop = 0
	e.scrollBottom = max(height-1, 0)
	e.cursorRow = min(max(e.cursorRow, 0), max(height-1, 0))
	e.cursorCol = min(max(e.cursorCol, 0), max(width-1, 0))
	e.pendingWrap = false
}

// --- Test helper methods ---

// CellAt returns the cell at (x, y) on the visible screen, or zero Cell if out of bounds.
func (e *EmulatorTerminal) CellAt(x, y int) Cell {
	if x < 0 || x >= e.width || y < 0 || y >= e.height {
		return Cell{}
	}
	return e.cells[y][x]
}

// Cursor returns the current cursor position (x, y).
func (e *EmulatorTerminal) Cursor() (int, int) {
	return e.cursorCol, e.cursorRow
}

// IsCursorHidden returns whether the cursor is hidden.
func (e *EmulatorTerminal) IsCursorHidden() bool {
	return e.cursorHidden
}

// IsBracketedPasteEnabled returns whether bracketed paste mode is enabled.
func (e *EmulatorTerminal) IsBracketedPasteEnabled() bool {
	return e.bracketedPaste
}

// ClearScrollbackCount returns how many CSI 3 J clears were received.
func (e *EmulatorTerminal) ClearScrollbackCount() int {
	return e.scrollbackClears
}

// SyncUpdateCounts returns how many synchronized update begin and end calls were seen.
func (e *EmulatorTerminal) SyncUpdateCounts() (begins, ends int) {
	return e.syncBeginCount, e.syncEndCount
}

// WritesOutsideSync returns the number of WriteDirect calls made outside a synchronized update.
func (e *EmulatorTerminal) WritesOutsideSync() int {
	return e.writesOutsideSync
}

// Scrollback returns all lines that have been scrolled into scrollback.
func (e *EmulatorTerminal) Scrollback() []string {
	return e.scrollback
}

// ScrollbackString returns the scrollback buffer as a single string.
func (e *EmulatorTerminal) ScrollbackString() string {
	return strings.Join(e.scrollback, "\n")
}

// NonBlankScrollback returns only non-empty lines from scrollback.
func (e *EmulatorTerminal) NonBlankScrollback() []string {
	var result []string
	for _, line := range e.scrollback {
		if line != "" {
			result = append(result, line)
		}
	}
	return result
}

// BlankScrollbackCount returns the number of blank lines in scrollback.
func (e *EmulatorTerminal) BlankScrollbackCount() int {
	count := 0
	for _, line := range e.scrollback {
		if line == "" {
			count++
		}
	}
	return count
}

// ScreenRow returns the content of a screen row as a trimmed string.
func (e *EmulatorTerminal) ScreenRow(row int) string {
	if row < 0 || row >= e.height {
		return ""
	}
	return strings.TrimRight(string(e.screen[row]), " ")
}

// ScreenString returns the entire visible screen as a string (rows joined by \n).
func (e *EmulatorTerminal) ScreenString() string {
	var lines []string
	for r := 0; r < e.height; r++ {
		lines = append(lines, strings.TrimRight(string(e.screen[r]), " "))
	}
	return strings.Join(lines, "\n")
}

// SetScreenRow sets the content of a screen row (for test setup).
func (e *EmulatorTerminal) SetScreenRow(row int, text string) {
	if row < 0 || row >= e.height {
		return
	}
	for c := 0; c < e.width; c++ {
		if c < len(text) {
			e.setCell(c, row, NewCell(rune(text[c]), NewStyle()))
		} else {
			e.setCell(c, row, NewCell(' ', NewStyle()))
		}
	}
}

// DumpState returns a human-readable dump of the terminal state for debugging.
func (e *EmulatorTerminal) DumpState() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Terminal %dx%d, cursor=(%d,%d), scrollRegion=[%d,%d]\n",
		e.width, e.height, e.cursorRow, e.cursorCol, e.scrollTop, e.scrollBottom))
	sb.WriteString("--- Screen ---\n")
	for r := 0; r < e.height; r++ {
		sb.WriteString(fmt.Sprintf("  %2d: |%s|\n", r, string(e.screen[r])))
	}
	sb.WriteString(fmt.Sprintf("--- Scrollback (%d lines) ---\n", len(e.scrollback)))
	for i, line := range e.scrollback {
		if line == "" {
			sb.WriteString(fmt.Sprintf("  %2d: (blank)\n", i))
		} else {
			sb.WriteString(fmt.Sprintf("  %2d: |%s|\n", i, line))
		}
	}
	return sb.String()
}
