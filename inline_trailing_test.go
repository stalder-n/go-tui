package tui

import (
	"fmt"
	"strings"
	"testing"
)

func newTrailingTestApp(width, height, maxRows int, opts ...AppOption) (*App, *EmulatorTerminal) {
	emu := NewEmulatorTerminal(width, height)
	app := &App{
		terminal:     emu,
		buffer:       NewBuffer(width, 1),
		focus:        newFocusManager(),
		reader:       NewMockEventReader(),
		inputEvents:  make(chan Event, 256),
		updates:      make(chan Event, 256),
		merged:       make(chan Event, 256),
		watcherQueue: make(chan func(), 256),
		stopCh:       make(chan struct{}),
		mounts:       newMountState(),
	}
	app.resetRootSession()
	_ = WithInlineAutoHeight(maxRows)(app)
	for _, opt := range opts {
		_ = opt(app)
	}
	app.mouseEnabled = !app.isInlineMode()
	app.setupInitialScreen(width, height)
	app.enableInputReporting()
	emu.HideCursor()
	return app, emu
}

func fullChronology(emu *EmulatorTerminal) []string {
	var out []string
	out = append(out, emu.Scrollback()...)
	_, h := emu.Size()
	for r := range h {
		out = append(out, emu.ScreenRow(r))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func TestWithInlineAutoHeight_Validation(t *testing.T) {
	type tc struct {
		opts    []AppOption
		wantErr bool
	}

	tests := map[string]tc{
		"zero maxRows allowed":           {opts: []AppOption{WithInlineAutoHeight(0)}, wantErr: false},
		"positive maxRows allowed":       {opts: []AppOption{WithInlineAutoHeight(10)}, wantErr: false},
		"negative maxRows rejected":      {opts: []AppOption{WithInlineAutoHeight(-1)}, wantErr: true},
		"auto after fixed rejected":      {opts: []AppOption{WithInlineHeight(5), WithInlineAutoHeight(0)}, wantErr: true},
		"fixed after auto rejected":      {opts: []AppOption{WithInlineAutoHeight(5), WithInlineHeight(3)}, wantErr: true},
		"auto sets default mouse to off": {opts: []AppOption{WithInlineAutoHeight(0)}, wantErr: false},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			app := &App{}
			var err error
			for _, opt := range tt.opts {
				if e := opt(app); e != nil {
					err = e
					break
				}
			}
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tt.wantErr)
			}
		})
	}
}

func TestTrailingInline_ZeroLossOverflowCommit(t *testing.T) {
	app, emu := newTrailingTestApp(80, 24, 0)
	defer close(app.stopCh)

	// Render a 23-row live block (full termHeight - 1).
	liveRoot := New(WithDirection(Column))
	for i := 1; i <= 23; i++ {
		liveRoot.AddChild(New(WithText(fmt.Sprintf("live-%02d", i))))
	}
	app.SetRoot(liveRoot)
	app.Render()

	if app.InlineHeight() != 23 {
		t.Fatalf("InlineHeight() = %d, want 23", app.InlineHeight())
	}

	// Commit a 100-line element block above the 23-row live widget.
	commitRoot := New(WithDirection(Column))
	for i := 1; i <= 100; i++ {
		commitRoot.AddChild(New(WithText(fmt.Sprintf("%03d", i))))
	}
	app.PrintAboveElement(commitRoot)

	// Shrink live tail to a 1-row prompt.
	prompt := New(WithText("> prompt"))
	app.SetRoot(prompt)
	app.Render()

	chron := fullChronology(emu)
	if len(chron) != 101 {
		t.Fatalf("chronology len = %d, want 101 (100 committed + 1 live)\n%s", len(chron), emu.DumpState())
	}
	for i := 1; i <= 100; i++ {
		want := fmt.Sprintf("%03d", i)
		if chron[i-1] != want {
			t.Fatalf("line %d = %q, want %q", i-1, chron[i-1], want)
		}
	}
	if chron[100] != "> prompt" {
		t.Fatalf("last line = %q, want %q", chron[100], "> prompt")
	}
	if emu.WritesOutsideSync() != 0 {
		t.Errorf("WritesOutsideSync() = %d, want 0", emu.WritesOutsideSync())
	}
	begins, ends := emu.SyncUpdateCounts()
	if begins == 0 || begins != ends {
		t.Errorf("sync update counts = (%d, %d), want equal non-zero", begins, ends)
	}
}

func TestTrailingInline_HuggingShrinkAndDiscardRollback(t *testing.T) {
	app, emu := newTrailingTestApp(80, 24, 0)
	defer close(app.stopCh)

	makeRows := func(prefix string, n int) *Element {
		col := New(WithDirection(Column))
		for i := 1; i <= n; i++ {
			col.AddChild(New(WithText(fmt.Sprintf("%s-%02d", prefix, i))))
		}
		return col
	}

	// Commit 2 settled lines.
	app.PrintAboveln("committed-1")
	app.PrintAboveln("committed-2")

	// Start with 4 live rows.
	app.SetRoot(makeRows("tail", 4))
	app.Render()

	// Grow live tail to 20 rows (unsettled streaming content).
	app.SetRoot(makeRows("ghost", 20))
	app.Render()

	// Discard unsettled content and shrink back to 4 rows.
	app.SetRoot(makeRows("prompt", 4))
	app.Render()

	if len(emu.Scrollback()) != 0 {
		t.Fatalf("scrollback = %v, want 0 ghost lines", emu.Scrollback())
	}
	wantRows := []string{
		"committed-1",
		"committed-2",
		"prompt-01",
		"prompt-02",
		"prompt-03",
		"prompt-04",
	}
	for r, want := range wantRows {
		if got := emu.ScreenRow(r); got != want {
			t.Fatalf("row %d = %q, want %q (no blank gap allowed)\n%s", r, got, want, emu.DumpState())
		}
	}
	for r := len(wantRows); r < 24; r++ {
		if got := emu.ScreenRow(r); got != "" {
			t.Fatalf("stale row %d = %q, want blank", r, got)
		}
	}
}

func TestTrailingInline_SteadyStateDiffAndFullWidthEdge(t *testing.T) {
	app, emu := newTrailingTestApp(10, 12, 0)
	defer close(app.stopCh)

	text := NewState("1234567890")
	comp := &trailingTextComponent{text: text}
	app.SetRootComponent(comp)
	app.Render()

	if got := emu.ScreenRow(0); got != "1234567890" {
		t.Fatalf("row 0 = %q, want %q", got, "1234567890")
	}
	if got := emu.ScreenRow(1); got != "footer" {
		t.Fatalf("row 1 = %q, want %q", got, "footer")
	}

	// Steady-state diff update at exact terminal width must not double-wrap.
	text.Set("abcdefghij")
	app.Render()
	if got := emu.ScreenRow(0); got != "abcdefghij" {
		t.Fatalf("after diff row 0 = %q, want %q\n%s", got, "abcdefghij", emu.DumpState())
	}
	if got := emu.ScreenRow(1); got != "footer" {
		t.Fatalf("after diff row 1 = %q, want %q\n%s", got, "footer", emu.DumpState())
	}
}

type trailingTextComponent struct {
	text *State[string]
}

func (c *trailingTextComponent) BindApp(app *App) {
	c.text.BindApp(app)
}

func (c *trailingTextComponent) Render(app *App) *Element {
	root := New(WithDirection(Column))
	root.AddChild(New(WithText(c.text.Get()), WithWrap(false)))
	root.AddChild(New(WithText("footer"), WithWrap(false)))
	return root
}

func TestTrailingInline_WidthVsHeightResizeReplay(t *testing.T) {
	var app *App
	widthCallbacks := 0
	app, emu := newTrailingTestApp(80, 24, 0, WithOnInlineWidthResize(func(w, h int) {
		widthCallbacks++
		app.ResetInlineForReplay(true)
		app.PrintAboveln("%s", strings.Repeat("x", 96))
	}))
	defer close(app.stopCh)

	app.SetRoot(New(WithText("prompt")))
	app.Render()

	// Width change: 80x24 -> 50x24 triggers callback once and emits CSI 3 J once.
	emu.Resize(50, 24)
	app.Dispatch(ResizeEvent{Width: 50, Height: 24})
	app.Render()

	if widthCallbacks != 1 {
		t.Fatalf("widthCallbacks = %d, want 1", widthCallbacks)
	}
	if emu.ClearScrollbackCount() != 1 {
		t.Fatalf("ClearScrollbackCount() = %d, want 1", emu.ClearScrollbackCount())
	}
	if got := emu.ScreenRow(0); got != strings.Repeat("x", 50) {
		t.Fatalf("replayed row 0 = %q (len %d), want 50 x's", got, len(got))
	}
	if got := emu.ScreenRow(1); got != strings.Repeat("x", 46) {
		t.Fatalf("replayed row 1 = %q (len %d), want 46 x's", got, len(got))
	}
	if got := emu.ScreenRow(2); got != "prompt" {
		t.Fatalf("row 2 = %q, want %q", got, "prompt")
	}

	// Height-only change: 50x24 -> 50x16 must NOT invoke callback or emit CSI 3 J.
	emu.Resize(50, 16)
	app.Dispatch(ResizeEvent{Width: 50, Height: 16})
	app.Render()

	if widthCallbacks != 1 {
		t.Fatalf("height-only resize changed widthCallbacks to %d, want 1", widthCallbacks)
	}
	if emu.ClearScrollbackCount() != 1 {
		t.Fatalf("height-only resize changed ClearScrollbackCount to %d, want 1", emu.ClearScrollbackCount())
	}
}

func TestTrailingInline_AltScreenAndCloseTeardown(t *testing.T) {
	app, emu := newTrailingTestApp(80, 24, 0)

	app.PrintAboveln("history-line")
	app.SetRoot(New(WithDirection(Column), WithBorder(BorderSingle)))
	app.Render()

	if err := app.EnterAlternateScreen(); err != nil {
		t.Fatalf("EnterAlternateScreen() error = %v", err)
	}
	if !app.IsInAlternateScreen() {
		t.Fatal("expected IsInAlternateScreen() == true")
	}
	if err := app.ExitAlternateScreen(); err != nil {
		t.Fatalf("ExitAlternateScreen() error = %v", err)
	}
	app.Render()

	if got := emu.ScreenRow(0); got != "history-line" {
		t.Fatalf("after alt-screen round-trip row 0 = %q, want %q", got, "history-line")
	}

	if err := app.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if emu.IsBracketedPasteEnabled() {
		t.Error("bracketed paste still enabled after Close()")
	}
	if emu.IsCursorHidden() {
		t.Error("cursor still hidden after Close()")
	}
	// Committed history stays, live trailing block was erased cleanly.
	if got := emu.ScreenRow(0); got != "history-line" {
		t.Fatalf("after Close() row 0 = %q, want %q", got, "history-line")
	}
	if got := emu.ScreenRow(1); got != "" {
		t.Fatalf("after Close() live row 1 = %q, want erased", got)
	}
}

func TestTrailingInline_PartialCommitsAndStreamAbove(t *testing.T) {
	app, emu := newTrailingTestApp(80, 24, 0)
	defer close(app.stopCh)

	app.PrintAbove("part1-")
	app.PrintAboveln("part2")
	sw := app.StreamAbove()
	_, _ = sw.Write([]byte("stream1\npart"))
	_ = sw.Close()
	runQueuedUpdates(app)

	app.SetRoot(New(WithText("tail")))
	app.Render()

	if got := emu.ScreenRow(0); got != "part1-part2" {
		t.Fatalf("row 0 = %q, want %q", got, "part1-part2")
	}
	if got := emu.ScreenRow(1); got != "stream1" {
		t.Fatalf("row 1 = %q, want %q", got, "stream1")
	}
	if got := emu.ScreenRow(2); got != "part" {
		t.Fatalf("row 2 = %q, want %q", got, "part")
	}
	if got := emu.ScreenRow(3); got != "tail" {
		t.Fatalf("row 3 = %q, want %q", got, "tail")
	}
}

func TestTrailingInline_CursorPlacementAndFocusTracking(t *testing.T) {
	app, emu := newTrailingTestApp(40, 12, 0)
	defer close(app.stopCh)

	app.PrintAboveln("header")
	cursorX, cursorY := 3, 0
	row1 := New(WithText("row-0"))
	row2 := New(
		WithText("row-1"),
		WithFocusable(true),
		WithAutoFocus(true),
		WithCursorSource(func() (int, int, bool) {
			return cursorX, cursorY, true
		}),
	)
	root := New(WithDirection(Column))
	root.AddChild(row1, row2)
	app.SetRoot(root)
	app.focus.refreshFromTree(root)
	app.Render()

	if emu.IsCursorHidden() {
		t.Fatal("expected cursor to be visible")
	}
	cx, cy := emu.Cursor()
	// row 0 = "header", live row 0 = "row-0" (screen row 1), live row 1 = "row-1" (screen row 2)
	if cx != 3 || cy != 2 {
		t.Fatalf("cursor = (%d, %d), want (3, 2)\n%s", cx, cy, emu.DumpState())
	}

	// Steady-state cursor movement on next render after row1 updates.
	cursorX = 4
	row1.SetText("row-0-updated")
	app.Render()
	cx, cy = emu.Cursor()
	if cx != 4 || cy != 2 {
		t.Fatalf("after update cursor = (%d, %d), want (4, 2)\n%s", cx, cy, emu.DumpState())
	}
}
