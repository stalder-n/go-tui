//go:build !windows

package tui

import (
	"os"
	"testing"
	"time"
)

func TestMockEventReader_ReturnsEventsInOrder(t *testing.T) {
	type tc struct {
		events   []Event
		expected []Event
	}

	tests := map[string]tc{
		"single key event": {
			events: []Event{
				KeyEvent{Key: KeyEnter},
			},
			expected: []Event{
				KeyEvent{Key: KeyEnter},
			},
		},
		"multiple key events": {
			events: []Event{
				KeyEvent{Key: KeyUp},
				KeyEvent{Key: KeyDown},
				KeyEvent{Key: KeyLeft},
			},
			expected: []Event{
				KeyEvent{Key: KeyUp},
				KeyEvent{Key: KeyDown},
				KeyEvent{Key: KeyLeft},
			},
		},
		"mixed event types": {
			events: []Event{
				KeyEvent{Key: KeyRune, Rune: 'a'},
				ResizeEvent{Width: 80, Height: 24},
				KeyEvent{Key: KeyEscape},
			},
			expected: []Event{
				KeyEvent{Key: KeyRune, Rune: 'a'},
				ResizeEvent{Width: 80, Height: 24},
				KeyEvent{Key: KeyEscape},
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			reader := NewMockEventReader(tt.events...)

			for i, expected := range tt.expected {
				event, ok := reader.PollEvent(time.Millisecond)
				if !ok {
					t.Errorf("PollEvent() returned false at index %d, expected event", i)
					continue
				}

				// Type-switch to compare events
				switch exp := expected.(type) {
				case KeyEvent:
					ke, isKey := event.(KeyEvent)
					if !isKey {
						t.Errorf("Event %d: expected KeyEvent, got %T", i, event)
						continue
					}
					if ke.Key != exp.Key || ke.Rune != exp.Rune || ke.Mod != exp.Mod {
						t.Errorf("Event %d: got %+v, want %+v", i, ke, exp)
					}
				case ResizeEvent:
					re, isResize := event.(ResizeEvent)
					if !isResize {
						t.Errorf("Event %d: expected ResizeEvent, got %T", i, event)
						continue
					}
					if re.Width != exp.Width || re.Height != exp.Height {
						t.Errorf("Event %d: got %+v, want %+v", i, re, exp)
					}
				}
			}
		})
	}
}

func TestMockEventReader_ReturnsFalseWhenExhausted(t *testing.T) {
	type tc struct {
		events []Event
	}

	tests := map[string]tc{
		"empty reader": {
			events: []Event{},
		},
		"after consuming all events": {
			events: []Event{
				KeyEvent{Key: KeyEnter},
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			reader := NewMockEventReader(tt.events...)

			// Consume all events
			for range tt.events {
				reader.PollEvent(time.Millisecond)
			}

			// Next call should return false
			event, ok := reader.PollEvent(time.Millisecond)
			if ok {
				t.Errorf("PollEvent() returned true, want false")
			}
			if event != nil {
				t.Errorf("PollEvent() returned event %v, want nil", event)
			}
		})
	}
}

func TestMockEventReader_Reset(t *testing.T) {
	events := []Event{
		KeyEvent{Key: KeyEnter},
		KeyEvent{Key: KeyEscape},
	}
	reader := NewMockEventReader(events...)

	// Consume first event
	reader.PollEvent(time.Millisecond)

	// Reset
	reader.Reset()

	// Should return first event again
	event, ok := reader.PollEvent(time.Millisecond)
	if !ok {
		t.Error("PollEvent() returned false after Reset")
	}
	ke, isKey := event.(KeyEvent)
	if !isKey || ke.Key != KeyEnter {
		t.Errorf("After Reset: got %+v, want KeyEvent{Key: KeyEnter}", event)
	}
}

func TestMockEventReader_AddEvents(t *testing.T) {
	reader := NewMockEventReader(KeyEvent{Key: KeyEnter})

	// Add more events
	reader.AddEvents(KeyEvent{Key: KeyEscape})

	// Consume first
	reader.PollEvent(time.Millisecond)

	// Should get the added event
	event, ok := reader.PollEvent(time.Millisecond)
	if !ok {
		t.Error("PollEvent() returned false after AddEvents")
	}
	ke, isKey := event.(KeyEvent)
	if !isKey || ke.Key != KeyEscape {
		t.Errorf("After AddEvents: got %+v, want KeyEvent{Key: KeyEscape}", event)
	}
}

func TestMockEventReader_Remaining(t *testing.T) {
	type tc struct {
		events         []Event
		consumeCount   int
		expectedRemain int
	}

	tests := map[string]tc{
		"all remaining": {
			events:         []Event{KeyEvent{Key: KeyUp}, KeyEvent{Key: KeyDown}},
			consumeCount:   0,
			expectedRemain: 2,
		},
		"some consumed": {
			events:         []Event{KeyEvent{Key: KeyUp}, KeyEvent{Key: KeyDown}},
			consumeCount:   1,
			expectedRemain: 1,
		},
		"all consumed": {
			events:         []Event{KeyEvent{Key: KeyUp}, KeyEvent{Key: KeyDown}},
			consumeCount:   2,
			expectedRemain: 0,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			reader := NewMockEventReader(tt.events...)

			for i := 0; i < tt.consumeCount; i++ {
				reader.PollEvent(time.Millisecond)
			}

			if got := reader.Remaining(); got != tt.expectedRemain {
				t.Errorf("Remaining() = %d, want %d", got, tt.expectedRemain)
			}
		})
	}
}

func TestMockEventReader_Close(t *testing.T) {
	reader := NewMockEventReader(KeyEvent{Key: KeyEnter})

	err := reader.Close()
	if err != nil {
		t.Errorf("Close() error = %v, want nil", err)
	}
}

func TestStdinReader_NewEventReader(t *testing.T) {
	// Create a pipe to simulate stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	defer r.Close()
	defer w.Close()

	reader, err := NewEventReader(r)
	if err != nil {
		t.Fatalf("NewEventReader() error = %v", err)
	}
	defer reader.Close()

	// Verify reader was created
	if reader == nil {
		t.Error("NewEventReader() returned nil reader")
	}
}

func TestStdinReader_PollEventTimeout(t *testing.T) {
	// Create a pipe with no data to simulate timeout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	defer r.Close()
	defer w.Close()

	reader, err := NewEventReader(r)
	if err != nil {
		t.Fatalf("NewEventReader() error = %v", err)
	}
	defer reader.Close()

	// Poll with very short timeout - should return false
	start := time.Now()
	event, ok := reader.PollEvent(10 * time.Millisecond)
	elapsed := time.Since(start)

	if ok {
		t.Errorf("PollEvent() returned true with no data, got event: %v", event)
	}
	if event != nil {
		t.Errorf("PollEvent() returned non-nil event: %v", event)
	}

	// Should have respected roughly the timeout duration
	if elapsed < 5*time.Millisecond {
		t.Errorf("PollEvent() returned too quickly: %v", elapsed)
	}
	if elapsed > 100*time.Millisecond {
		t.Errorf("PollEvent() took too long: %v", elapsed)
	}
}

func TestStdinReader_PollEventWithData(t *testing.T) {
	// Create a pipe and write data
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	defer r.Close()
	defer w.Close()

	reader, err := NewEventReader(r)
	if err != nil {
		t.Fatalf("NewEventReader() error = %v", err)
	}
	defer reader.Close()

	// Write a simple key to the pipe
	_, err = w.Write([]byte{'a'})
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	// Poll for the event
	event, ok := reader.PollEvent(100 * time.Millisecond)
	if !ok {
		t.Error("PollEvent() returned false, expected event")
	}

	ke, isKey := event.(KeyEvent)
	if !isKey {
		t.Errorf("PollEvent() returned %T, expected KeyEvent", event)
	} else if ke.Key != KeyRune || ke.Rune != 'a' {
		t.Errorf("PollEvent() = %+v, want KeyEvent{Key: KeyRune, Rune: 'a'}", ke)
	}
}

func TestStdinReader_PollEventEscapeSequence(t *testing.T) {
	// Create a pipe and write an escape sequence (arrow up)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	defer r.Close()
	defer w.Close()

	reader, err := NewEventReader(r)
	if err != nil {
		t.Fatalf("NewEventReader() error = %v", err)
	}
	defer reader.Close()

	// Write arrow up escape sequence
	_, err = w.Write([]byte("\x1b[A"))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	// Poll for the event
	event, ok := reader.PollEvent(100 * time.Millisecond)
	if !ok {
		t.Error("PollEvent() returned false, expected event")
	}

	ke, isKey := event.(KeyEvent)
	if !isKey {
		t.Errorf("PollEvent() returned %T, expected KeyEvent", event)
	} else if ke.Key != KeyUp {
		t.Errorf("PollEvent() = %+v, want KeyEvent{Key: KeyUp}", ke)
	}
}

func TestInputParser_SplitBoundaries(t *testing.T) {
	type tc struct {
		chunks [][]byte
		want   []Event
	}

	tests := map[string]tc{
		"split CSI arrow across reads": {
			chunks: [][]byte{[]byte("\x1b["), []byte("A")},
			want:   []Event{KeyEvent{Key: KeyUp}},
		},
		"split ESC then [A": {
			chunks: [][]byte{{0x1b}, []byte("[A")},
			want:   []Event{KeyEvent{Key: KeyUp}},
		},
		"split SGR mouse sequence": {
			chunks: [][]byte{[]byte("\x1b[<65;1"), []byte("2;34M")},
			want:   []Event{MouseEvent{Button: MouseWheelDown, Action: MousePress, X: 11, Y: 33}},
		},
		"split SS3 sequence": {
			chunks: [][]byte{[]byte("\x1bO"), []byte("P")},
			want:   []Event{KeyEvent{Key: KeyF1}},
		},
		"split UTF-8 2-byte rune": {
			chunks: [][]byte{{'a', 0xc3}, {0xa9}},
			want:   []Event{KeyEvent{Key: KeyRune, Rune: 'a'}, KeyEvent{Key: KeyRune, Rune: 'é'}},
		},
		"split UTF-8 4-byte emoji": {
			chunks: [][]byte{{0xf0, 0x9f}, {0x98, 0x80}},
			want:   []Event{KeyEvent{Key: KeyRune, Rune: '😀'}},
		},
		"alt+enter split after ESC": {
			chunks: [][]byte{{0x1b}, {'\r'}},
			want:   []Event{KeyEvent{Key: KeyEnter, Mod: ModAlt}},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var p inputParser
			var got []Event
			for _, chunk := range tt.chunks {
				got = append(got, p.Feed(chunk)...)
			}
			got = append(got, p.Flush()...)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d events %+v, want %d %+v", len(got), got, len(tt.want), tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("event[%d] = %#v, want %#v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestStdinReader_SplitCSIAndLoneEscTimeout(t *testing.T) {
	reader, w := newPipeStdinReader(t)

	// Standalone partial CSI arrives first, followed shortly by its final byte.
	if _, err := w.Write([]byte("\x1b[")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	go func() {
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write([]byte("C"))
	}()

	ev, ok := reader.PollEvent(200 * time.Millisecond)
	if !ok {
		t.Fatal("PollEvent() returned false for split CSI")
	}
	if ke, isKey := ev.(KeyEvent); !isKey || ke.Key != KeyRight {
		t.Fatalf("got %#v, want KeyEvent{Key: KeyRight}", ev)
	}

	// Lone ESC flushes as KeyEscape after follow-up timeout even with blocking poll.
	if _, err := w.Write([]byte{0x1b}); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	ev, ok = reader.PollEvent(-1)
	if !ok {
		t.Fatal("PollEvent(-1) returned false for lone ESC")
	}
	if ke, isKey := ev.(KeyEvent); !isKey || ke.Key != KeyEscape {
		t.Fatalf("got %#v, want KeyEvent{Key: KeyEscape}", ev)
	}
}

func TestStdinReader_SplitBracketedPaste(t *testing.T) {
	reader, w := newPipeStdinReader(t)

	payload := "\x1b[200~line1\r\nline2\rline3\x1b[201~"
	go func() {
		for off := 0; off < len(payload); off += 7 {
			end := min(off+7, len(payload))
			_, _ = w.Write([]byte(payload[off:end]))
			time.Sleep(time.Millisecond)
		}
	}()

	ev, ok := reader.PollEvent(500 * time.Millisecond)
	if !ok {
		t.Fatal("PollEvent() returned false for split bracketed paste")
	}
	pe, isPaste := ev.(PasteEvent)
	if !isPaste {
		t.Fatalf("got %T (%#v), want PasteEvent", ev, ev)
	}
	want := "line1\nline2\nline3"
	if pe.Text != want {
		t.Errorf("PasteEvent.Text = %q, want %q", pe.Text, want)
	}
}
