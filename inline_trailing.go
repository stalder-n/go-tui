package tui

import (
	"strings"
)

type inlineTrailingState struct {
	maxRows        int
	liveRows       int
	cursorRow      int
	lastWidth      int
	pendingCommits []string
	partialCommit  string
	replayClear    bool
	replayClearSB  bool
}

func (a *App) isInlineMode() bool {
	return a.inlineHeight > 0 || a.inlineTrailing
}

func (a *App) isSavedInlineMode() bool {
	return a.savedInlineHeight > 0 || a.savedInlineTrailing
}

func (a *App) trailingMaxRows(termHeight int) int {
	capRows := max(termHeight-1, 1)
	if a.trailing.maxRows > 0 && a.trailing.maxRows < capRows {
		capRows = a.trailing.maxRows
	}
	return capRows
}

func (a *App) queueTrailingText(content string, styled bool) {
	if content == "" {
		return
	}
	width, _ := a.terminal.Size()
	combined := a.trailing.partialCommit + content
	a.trailing.partialCommit = ""

	parts := strings.Split(combined, "\n")
	a.trailing.partialCommit = parts[len(parts)-1]
	for _, seg := range parts[:len(parts)-1] {
		a.appendTrailingSegment(seg, width, styled)
	}
	a.MarkDirty()
}

func (a *App) flushTrailingPartial(width int, styled bool) {
	if a.trailing.partialCommit == "" {
		return
	}
	seg := a.trailing.partialCommit
	a.trailing.partialCommit = ""
	a.appendTrailingSegment(seg, width, styled)
	a.MarkDirty()
}

func (a *App) appendTrailingSegment(seg string, width int, styled bool) {
	var rows []string
	if styled {
		rows = wrapInlineStyledRows(sanitizeStyledText(seg), width)
	} else {
		rows = wrapInlineVisualRows(sanitizeInlineText(seg), width)
	}
	for _, row := range rows {
		if styled && strings.Contains(row, "\x1b") && !strings.HasSuffix(row, "\x1b[0m") {
			row += "\x1b[0m"
		}
		a.trailing.pendingCommits = append(a.trailing.pendingCommits, row)
	}
}

func (a *App) printAboveElementTrailing(el *Element) {
	width, _ := a.terminal.Size()
	a.flushTrailingPartial(width, true)

	caps := a.terminal.Caps()
	buf, height := renderElementToBuffer(el, width, caps)
	if height == 0 {
		return
	}

	esc := newEscBuilder(256)
	for row := range height {
		line := bufferRowToANSI(buf, row, esc, caps)
		a.trailing.pendingCommits = append(a.trailing.pendingCommits, line)
	}
	a.MarkDirty()
}

// ResetInlineForReplay clears pending history commits and schedules a full
// viewport reset on the next rendered frame so retained transcript entries can
// be replayed via PrintAbove* / PrintAboveElement. When clearScrollback is
// true, CSI 3 J is emitted before replaying.
func (a *App) ResetInlineForReplay(clearScrollback bool) {
	if !a.isInlineMode() && !a.isSavedInlineMode() {
		return
	}
	if a.inlineTrailing || a.savedInlineTrailing {
		a.trailing.pendingCommits = a.trailing.pendingCommits[:0]
		a.trailing.partialCommit = ""
		a.trailing.replayClear = true
		a.trailing.replayClearSB = a.trailing.replayClearSB || clearScrollback
		a.needsFullRedraw = true
		a.MarkDirty()
		return
	}

	// Legacy fixed-height inline mode fallback.
	if clearScrollback {
		esc := newEscBuilder(16)
		esc.ResetStyle()
		esc.MoveTo(0, 0)
		esc.ClearScreen()
		esc.ClearScrollback()
		esc.MoveTo(0, 0)
		_, _ = a.terminal.WriteDirect(esc.Bytes())
		a.terminal.ResetStyle()
	} else {
		a.terminal.Clear()
	}
	if a.inlineLayout.valid || !a.inlineLayout.isZeroValue() {
		a.inlineLayout.resetEmpty(a.inlineStartRow)
	}
	a.needsFullRedraw = true
	a.MarkDirty()
}

func (a *App) renderTrailingInline(width, height int) {
	t := &a.trailing
	caps := a.terminal.Caps()
	esc := newEscBuilder(4096)

	if t.replayClear || len(t.pendingCommits) > 0 || a.needsFullRedraw || height < t.liveRows || t.liveRows == 0 {
		if t.replayClear {
			esc.ResetStyle()
			esc.MoveTo(0, 0)
			esc.ClearScreen()
			if t.replayClearSB {
				esc.ClearScrollback()
			}
			esc.MoveTo(0, 0)
			a.terminal.ResetStyle()
			t.replayClear = false
			t.replayClearSB = false
			t.liveRows = 0
			t.cursorRow = 0
		} else if t.liveRows > 0 {
			esc.WriteBytes([]byte{'\r'})
			if t.cursorRow > 0 {
				esc.MoveUp(t.cursorRow)
			}
			esc.ResetStyle()
			esc.ClearToEndOfScreen()
			t.liveRows = 0
			t.cursorRow = 0
		} else {
			esc.WriteBytes([]byte{'\r'})
			esc.ResetStyle()
			esc.ClearToEndOfScreen()
		}

		for _, line := range t.pendingCommits {
			esc.WriteString(line)
			esc.WriteString("\r\n")
		}
		t.pendingCommits = t.pendingCommits[:0]

		if height > 0 {
			rowEsc := newEscBuilder(256)
			for y := range height {
				if y > 0 {
					esc.WriteString("\r\n")
				}
				esc.WriteString(bufferRowToANSI(a.buffer, y, rowEsc, caps))
			}
			esc.WriteBytes([]byte{'\r'})
			t.liveRows = height
			t.cursorRow = height - 1
		} else {
			t.liveRows = 0
			t.cursorRow = 0
		}

		if esc.Len() > 0 {
			_, _ = a.terminal.WriteDirect(esc.Bytes())
		}
		a.buffer.Swap()
		a.needsFullRedraw = false
		return
	}

	curRow := t.cursorRow
	if height > t.liveRows {
		grow := height - t.liveRows
		esc.WriteBytes([]byte{'\r'})
		if down := (t.liveRows - 1) - curRow; down > 0 {
			esc.MoveDown(down)
		}
		esc.WriteString("\r\n")
		esc.ResetStyle()
		esc.ClearToEndOfScreen()
		for i := 1; i < grow; i++ {
			esc.WriteString("\r\n")
		}
		t.liveRows = height
		curRow = height - 1
		t.cursorRow = curRow
	}

	diff := a.buffer.Diff()
	if len(diff) > 0 {
		curRow = emitTrailingDiff(esc, diff, width, caps, curRow)
		t.cursorRow = curRow
	}

	if esc.Len() > 0 {
		_, _ = a.terminal.WriteDirect(esc.Bytes())
	}
	a.buffer.Swap()
}

func emitTrailingDiff(esc *escBuilder, diff []CellChange, width int, caps Capabilities, curRow int) int {
	lastX, lastY := -1, -1
	openLink := ""
	var lastStyle Style
	styleSet := false

	moveToRow := func(y int) {
		if y < curRow {
			esc.MoveUp(curRow - y)
		} else if y > curRow {
			esc.MoveDown(y - curRow)
		}
		curRow = y
	}

	for _, ch := range diff {
		if ch.EraseToEOL {
			if caps.Hyperlinks {
				openLink = linkTransition(esc, openLink, "")
			}
			moveToRow(ch.Y)
			esc.MoveToCol(ch.X)
			if !styleSet || !lastStyle.Equal(NewStyle()) {
				esc.ResetStyle()
				lastStyle = NewStyle()
				styleSet = true
			}
			esc.EraseToEndOfLine()
			lastX, lastY = -1, -1
			continue
		}

		if ch.Cell.IsContinuation() {
			continue
		}

		if ch.Y != lastY || ch.X != lastX+1 {
			if caps.Hyperlinks {
				openLink = linkTransition(esc, openLink, "")
			}
			moveToRow(ch.Y)
			esc.MoveToCol(ch.X)
		}

		if caps.Hyperlinks {
			openLink = linkTransition(esc, openLink, ch.Cell.Link)
		}

		if !styleSet || !ch.Cell.Style.Equal(lastStyle) {
			if ch.Cell.Style.Equal(NewStyle()) {
				esc.ResetStyle()
			} else {
				esc.SetStyle(ch.Cell.Style, caps)
			}
			lastStyle = ch.Cell.Style
			styleSet = true
		}

		if ch.Cell.Rune != 0 {
			esc.WriteRune(ch.Cell.Rune)
			if ch.Cell.Combining != "" {
				esc.WriteString(ch.Cell.Combining)
			}
		} else {
			esc.WriteRune(' ')
		}

		endX := ch.X
		if ch.Cell.Width > 1 {
			endX = ch.X + int(ch.Cell.Width) - 1
		}
		if width > 0 && endX >= width-1 {
			esc.WriteBytes([]byte{'\r'})
			lastX, lastY = -1, -1
		} else {
			lastX, lastY = endX, ch.Y
		}
	}

	if caps.Hyperlinks {
		linkTransition(esc, openLink, "")
	}
	if styleSet && !lastStyle.Equal(NewStyle()) {
		esc.ResetStyle()
	}
	esc.WriteBytes([]byte{'\r'})
	return curRow
}

func (a *App) placeCursorTrailing(width int) {
	t := &a.trailing
	if t.liveRows <= 0 || width <= 0 {
		a.terminal.HideCursor()
		return
	}
	reporter, ok := a.focus.Focused().(CursorReporter)
	if !ok {
		a.terminal.HideCursor()
		return
	}
	x, y, vis := reporter.ReportCursor()
	if !vis || y < 0 || y >= t.liveRows {
		a.terminal.HideCursor()
		return
	}
	x = min(max(x, 0), width-1)

	esc := newEscBuilder(32)
	if y < t.cursorRow {
		esc.MoveUp(t.cursorRow - y)
	} else if y > t.cursorRow {
		esc.MoveDown(y - t.cursorRow)
	}
	esc.MoveToCol(x)
	_, _ = a.terminal.WriteDirect(esc.Bytes())
	t.cursorRow = y
	a.terminal.ShowCursor()
}

func (a *App) eraseTrailingLiveBlock() {
	t := &a.trailing
	if t.liveRows <= 0 {
		return
	}
	esc := newEscBuilder(32)
	esc.WriteBytes([]byte{'\r'})
	if t.cursorRow > 0 {
		esc.MoveUp(t.cursorRow)
	}
	esc.ResetStyle()
	esc.ClearToEndOfScreen()
	_, _ = a.terminal.WriteDirect(esc.Bytes())
	t.liveRows = 0
	t.cursorRow = 0
}

func (a *App) renderFrameTrailing(width, termHeight int) {
	if a.trailing.lastWidth > 0 && width != a.trailing.lastWidth {
		a.trailing.lastWidth = width
		a.needsFullRedraw = true
		if a.root != nil {
			a.root.MarkDirty()
		}
		if a.onInlineWidthResize != nil {
			a.onInlineWidthResize(width, termHeight)
		}
	} else if a.trailing.lastWidth == 0 {
		a.trailing.lastWidth = width
	}

	runPass := func() int {
		a.clearOverlays()
		if a.preRenderHook != nil {
			a.preRenderHook()
		}
		a.rerenderComponent()
		a.resetFocusedCursor()

		naturalH := 0
		if a.root != nil {
			naturalH = a.root.HeightForWidth(width)
		}
		renderHeight := min(max(naturalH, 0), a.trailingMaxRows(termHeight))
		if a.buffer == nil {
			a.buffer = NewBuffer(width, renderHeight)
		} else {
			a.buffer.Resize(width, renderHeight)
		}
		a.buffer.Clear()
		if a.root != nil && renderHeight > 0 {
			a.root.RenderTo(a.buffer, width, renderHeight)
		}
		return renderHeight
	}

	renderHeight := runPass()
	if a.rootComponent != nil && a.checkAndClearDirty() {
		renderHeight = runPass()
	}

	if a.mounts != nil {
		a.mounts.sweep()
		a.startPendingWatchers()
	}

	if !a.componentWatchersStarted {
		if a.root != nil {
			a.componentWatchers = collectComponentWatchers(a.rootComponent)
			for _, w := range a.componentWatchers {
				w.Start(a.watcherQueue, a.rootWatcherCh)
			}
		}
		a.componentWatchersStarted = true
	}

	a.beginSyncUpdate()
	defer a.endSyncUpdate()
	a.renderTrailingInline(width, renderHeight)
	if a.postRenderHook != nil {
		a.postRenderHook()
	}
	a.placeCursor()
}

func (a *App) teardownTrailingInline() {
	a.beginSyncUpdate()
	defer a.endSyncUpdate()

	a.eraseTrailingLiveBlock()
	width, _ := a.terminal.Size()
	a.flushTrailingPartial(width, true)
	if len(a.trailing.pendingCommits) > 0 {
		esc := newEscBuilder(1024)
		for _, line := range a.trailing.pendingCommits {
			esc.WriteString(line)
			esc.WriteString("\r\n")
		}
		a.trailing.pendingCommits = a.trailing.pendingCommits[:0]
		_, _ = a.terminal.WriteDirect(esc.Bytes())
	}
}
