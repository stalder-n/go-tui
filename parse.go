package tui

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/grindlemire/go-tui/internal/debug"
)

const (
	maxPartial    = 64
	maxPasteBytes = 4 << 20
	pasteStartSeq = "\x1b[200~"
	pasteEndSeq   = "\x1b[201~"
)

// normalizePasteText converts CRLF and bare CR line endings to LF.
func normalizePasteText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func normalizePasteBytes(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return normalizePasteText(string(b))
}

// inputParser is a stateful byte-stream parser that preserves incomplete
// escape sequences, UTF-8 prefixes, and bracketed paste payloads across read
// boundaries.
type inputParser struct {
	inPaste    bool
	pasteBuf   []byte
	pasteMatch int
	partial    []byte
}

func (p *inputParser) hasLoneEsc() bool {
	return !p.inPaste && len(p.partial) == 1 && p.partial[0] == 0x1b
}

func (p *inputParser) stashPartial(b []byte) {
	p.partial = append(p.partial[:0], b...)
}

// Feed parses a chunk of terminal bytes, returning any complete events and
// buffering trailing incomplete sequences or active paste payloads for later chunks.
func (p *inputParser) Feed(data []byte) []Event {
	debug.Topic("keys", "parseInput: raw bytes (%d): %v", len(data), formatBytes(data))
	if len(data) == 0 {
		return nil
	}

	if len(p.partial) > 0 {
		combined := make([]byte, 0, len(p.partial)+len(data))
		combined = append(combined, p.partial...)
		combined = append(combined, data...)
		p.partial = p.partial[:0]
		data = combined
	}

	var events []Event
	i := 0
	for i < len(data) {
		if p.inPaste {
			n, ev := p.feedPaste(data[i:])
			if ev != nil {
				events = append(events, ev)
			}
			i += n
			continue
		}

		b := data[i]
		if b == 0x1b {
			ev, n, incomplete := p.feedEscape(data[i:])
			if incomplete {
				p.stashPartial(data[i:])
				break
			}
			if ev != nil {
				events = append(events, ev)
			}
			i += n
			continue
		}

		if b < 0x20 {
			key, r, mod := controlToKey(b)
			events = append(events, KeyEvent{Key: key, Rune: r, Mod: mod})
			i++
			continue
		}

		if b == 0x7f {
			events = append(events, KeyEvent{Key: KeyBackspace})
			i++
			continue
		}

		if !utf8.FullRune(data[i:]) {
			p.stashPartial(data[i:])
			break
		}
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		events = append(events, KeyEvent{Key: KeyRune, Rune: r})
		i += size
	}

	logParsedEvents(events)
	return events
}

// Flush resolves any carried incomplete sequence when no further bytes will arrive.
func (p *inputParser) Flush() []Event {
	if len(p.partial) == 0 {
		return nil
	}
	frag := append([]byte(nil), p.partial...)
	p.partial = p.partial[:0]
	if len(frag) == 1 && frag[0] == 0x1b {
		return []Event{KeyEvent{Key: KeyEscape}}
	}
	if frag[0] == 0x1b {
		events := []Event{KeyEvent{Key: KeyEscape}}
		return append(events, parseInput(frag[1:])...)
	}
	return nil
}

func (p *inputParser) appendPasteBytes(b []byte) {
	if len(p.pasteBuf) >= maxPasteBytes {
		return
	}
	rem := maxPasteBytes - len(p.pasteBuf)
	if len(b) > rem {
		b = b[:rem]
	}
	p.pasteBuf = append(p.pasteBuf, b...)
}

func (p *inputParser) appendPasteByte(b byte) {
	if len(p.pasteBuf) < maxPasteBytes {
		p.pasteBuf = append(p.pasteBuf, b)
	}
}

func (p *inputParser) feedPaste(data []byte) (int, Event) {
	for i, b := range data {
		if b == pasteEndSeq[p.pasteMatch] {
			p.pasteMatch++
			if p.pasteMatch == len(pasteEndSeq) {
				ev := PasteEvent{Text: normalizePasteBytes(p.pasteBuf)}
				p.inPaste = false
				p.pasteMatch = 0
				p.pasteBuf = p.pasteBuf[:0]
				return i + 1, ev
			}
			continue
		}
		if p.pasteMatch > 0 {
			p.appendPasteBytes([]byte(pasteEndSeq[:p.pasteMatch]))
			p.pasteMatch = 0
			if b == pasteEndSeq[0] {
				p.pasteMatch = 1
				continue
			}
		}
		p.appendPasteByte(b)
	}
	return len(data), nil
}

func (p *inputParser) feedEscape(rem []byte) (Event, int, bool) {
	if len(rem) == 1 {
		return nil, 0, true
	}

	switch rem[1] {
	case '[':
		if len(rem) == 2 {
			return nil, 0, true
		}
		if rem[2] == '<' {
			j := 3
			for j < len(rem) && ((rem[j] >= '0' && rem[j] <= '9') || rem[j] == ';') {
				j++
			}
			if j == len(rem) {
				if len(rem) <= maxPartial {
					return nil, 0, true
				}
				return KeyEvent{Key: KeyEscape}, 1, false
			}
			if rem[j] == 'M' || rem[j] == 'm' {
				if mouseEvent, consumed := parseMouseSGR(rem[:j+1]); consumed > 0 {
					return mouseEvent, consumed, false
				}
			}
			return KeyEvent{Key: KeyEscape}, 1, false
		}

		j := 2
		for j < len(rem) && rem[j] >= 0x30 && rem[j] <= 0x3f {
			j++
		}
		for j < len(rem) && rem[j] >= 0x20 && rem[j] <= 0x2f {
			j++
		}
		if j == len(rem) {
			if len(rem) <= maxPartial {
				return nil, 0, true
			}
			return KeyEvent{Key: KeyEscape}, 1, false
		}
		if rem[j] >= 0x40 && rem[j] <= 0x7e {
			seqLen := j + 1
			seq := rem[:seqLen]
			if bytes.Equal(seq, []byte(pasteStartSeq)) {
				p.inPaste = true
				p.pasteMatch = 0
				p.pasteBuf = p.pasteBuf[:0]
				return nil, seqLen, false
			}
			if bytes.Equal(seq, []byte(pasteEndSeq)) {
				return nil, seqLen, false
			}
			if rem[2] == '?' {
				return nil, seqLen, false
			}
			key, mod, r, consumed := parseCSISequence(seq)
			if consumed > 0 {
				if key != KeyNone {
					return KeyEvent{Key: key, Rune: r, Mod: mod}, consumed, false
				}
				return nil, consumed, false
			}
		}
		return KeyEvent{Key: KeyEscape}, 1, false

	case 'O':
		if len(rem) < 3 {
			return nil, 0, true
		}
		if key := parseSS3(rem[2]); key != KeyNone {
			return KeyEvent{Key: key}, 3, false
		}
		return KeyEvent{Key: KeyEscape}, 1, false

	default:
		next := rem[1]
		switch {
		case next == '\r' || next == '\n':
			return KeyEvent{Key: KeyEnter, Mod: ModAlt}, 2, false
		case next == 0x7f || next == 0x08:
			return KeyEvent{Key: KeyBackspace, Mod: ModAlt}, 2, false
		case next == 0x09:
			return KeyEvent{Key: KeyTab, Mod: ModAlt}, 2, false
		case next >= 0x20 && next < 0x7f:
			return KeyEvent{Key: KeyRune, Rune: rune(next), Mod: ModAlt}, 2, false
		case next >= 0x01 && next <= 0x1a:
			return KeyEvent{Key: KeyRune, Rune: rune('a' + next - 1), Mod: ModAlt | ModCtrl}, 2, false
		default:
			return KeyEvent{Key: KeyEscape}, 1, false
		}
	}
}

func logParsedEvents(events []Event) {
	for _, ev := range events {
		switch e := ev.(type) {
		case KeyEvent:
			debug.Topic("keys", "parseInput: event Key=%s Rune=%q Mod=%s", e.Key, e.Rune, e.Mod)
		case MouseEvent:
			debug.Topic("keys", "parseInput: mouse Button=%d Action=%d X=%d Y=%d", e.Button, e.Action, e.X, e.Y)
		case PasteEvent:
			debug.Topic("keys", "parseInput: paste (%d bytes)", len(e.Text))
		}
	}
}

// parseInput parses buffered bytes into events.
// Handles:
// - Single printable characters -> KeyEvent{Key: KeyRune, Rune: r}
// - Control characters (0x00-0x1F) -> appropriate KeyEvent
// - CSI sequences (\x1b[...) -> Arrow keys, function keys with modifiers, bracketed paste
// - SS3 sequences (\x1bO...) -> Some function keys
// - Alt+key: \x1b + key -> KeyEvent with ModAlt
func parseInput(data []byte) []Event {
	var p inputParser
	events := p.Feed(data)
	if tail := p.Flush(); len(tail) > 0 {
		events = append(events, tail...)
	}
	return events
}

// formatBytes returns a human-readable hex dump of raw input bytes.
func formatBytes(data []byte) string {
	if len(data) == 0 {
		return "[]"
	}
	return fmt.Sprintf("%x", data)
}

// controlToKey converts a control character (0x00-0x1F) to a normalized key event.
// Ambiguous bytes (0x09, 0x0D, 0x1B) keep their semantic Key.
// All other Ctrl+letter bytes produce {KeyRune, letter, ModCtrl}.
//
// Why 0x08 is NOT mapped to KeyBackspace:
//
// Modern terminals send 0x7F for the Backspace key (handled separately in
// parseInput), so 0x08 only arrives as Ctrl+H. We let it fall through to
// the Ctrl+letter default: {KeyRune, 'h', ModCtrl}. Without this,
// On(KeyCtrlH, handler) would silently never fire in legacy mode because
// 0x08 would parse as KeyBackspace, which doesn't match the Ctrl+H pattern.
// In Kitty mode, Ctrl+H arrives as CSI 104;5u and Backspace as CSI 127;1u,
// so the distinction is handled by the CSI parser instead.
//
// The tradeoff: terminals configured with "stty erase ^H" send 0x08 for
// Backspace. On those (rare) setups, Backspace will fire KeyCtrlH handlers
// instead of KeyBackspace handlers. Users in that situation can reconfigure
// their terminal or bind both KeyBackspace and KeyCtrlH.
func controlToKey(b byte) (Key, rune, Modifier) {
	switch b {
	case 0x09:
		return KeyTab, 0, ModNone
	case 0x0d:
		return KeyEnter, 0, ModNone
	case 0x1b:
		return KeyEscape, 0, ModNone
	case 0x00:
		return KeyRune, ' ', ModCtrl // Ctrl+Space
	default:
		if b >= 0x01 && b <= 0x1a {
			return KeyRune, rune('a' + b - 1), ModCtrl
		}
		return KeyNone, 0, ModNone
	}
}

// parseCSISequence parses a CSI escape sequence starting at data[0].
// Returns the key, modifier, rune (for Kitty protocol), and number of bytes consumed.
// Returns (KeyNone, ModNone, 0, 0) if parsing fails.
func parseCSISequence(data []byte) (Key, Modifier, rune, int) {
	if len(data) < 3 || data[0] != 0x1b || data[1] != '[' {
		return KeyNone, ModNone, 0, 0
	}

	// Parse parameters (numbers separated by ;, ignoring colon sub-parameters)
	var params []int
	currentParam := 0
	hasParam := false
	inSubParam := false
	i := 2

	for i < len(data) {
		b := data[i]

		if b >= '0' && b <= '9' {
			if !inSubParam {
				currentParam = currentParam*10 + int(b-'0')
				hasParam = true
			}
			i++
			continue
		}

		if b == ':' {
			inSubParam = true
			i++
			continue
		}

		if b == ';' {
			params = append(params, currentParam)
			currentParam = 0
			hasParam = false
			inSubParam = false
			i++
			continue
		}

		// Final byte (determines the key)
		if b >= 0x40 && b <= 0x7e {
			if hasParam {
				params = append(params, currentParam)
			}
			if b == 'u' {
				// Kitty keyboard protocol: CSI code ; modifiers u
				key, r, mod := parseKittyKey(params)
				return key, mod, r, i + 1
			}
			key, mod := parseCSI(params, b)
			return key, mod, 0, i + 1
		}

		// Unexpected character
		return KeyNone, ModNone, 0, 0
	}

	// Incomplete sequence
	return KeyNone, ModNone, 0, 0
}

// parseCSI parses a complete CSI sequence given parameters and final byte.
// Returns (Key, Modifier).
func parseCSI(params []int, final byte) (Key, Modifier) {
	mod := ModNone

	// Extract modifier from params (xterm-style: CSI 1;mod X)
	if len(params) >= 2 {
		mod = decodeModifier(params[1])
	}

	switch final {
	case 'A':
		return KeyUp, mod
	case 'B':
		return KeyDown, mod
	case 'C':
		return KeyRight, mod
	case 'D':
		return KeyLeft, mod
	case 'H':
		return KeyHome, mod
	case 'F':
		return KeyEnd, mod
	case '~':
		// Extended keys: CSI n ~
		if len(params) == 0 {
			return KeyNone, ModNone
		}
		switch params[0] {
		case 1:
			return KeyHome, mod
		case 2:
			return KeyInsert, mod
		case 3:
			return KeyDelete, mod
		case 4:
			return KeyEnd, mod
		case 5:
			return KeyPageUp, mod
		case 6:
			return KeyPageDown, mod
		case 11:
			return KeyF1, mod
		case 12:
			return KeyF2, mod
		case 13:
			return KeyF3, mod
		case 14:
			return KeyF4, mod
		case 15:
			return KeyF5, mod
		case 17:
			return KeyF6, mod
		case 18:
			return KeyF7, mod
		case 19:
			return KeyF8, mod
		case 20:
			return KeyF9, mod
		case 21:
			return KeyF10, mod
		case 23:
			return KeyF11, mod
		case 24:
			return KeyF12, mod
		}
	case 'P':
		return KeyF1, mod
	case 'Q':
		return KeyF2, mod
	case 'R':
		return KeyF3, mod
	case 'S':
		return KeyF4, mod
	case 'Z':
		// Backtab (Shift+Tab) - CSI Z or CSI 1;mod Z
		return KeyTab, mod | ModShift
	}

	return KeyNone, ModNone
}

// kittySpecialKeys maps Kitty keyboard protocol code points to Key constants.
// These are Unicode code points assigned by the protocol for functional keys
// that don't have a natural Unicode representation.
//
// Only code points sent in flag-1 (disambiguate) mode are included here.
// Code points in the 57xxx range (F-keys, navigation, keypad alternatives)
// are only sent in flag-2+ "report all keys" mode. Under flag 1, F-keys
// arrive as standard sequences (CSI 11~, SS3 P, etc.) handled by
// parseCSI/parseSS3, and keypad keys use their legacy code points (9, 13, 127).
var kittySpecialKeys = map[int]Key{
	9:   KeyTab,
	13:  KeyEnter,
	27:  KeyEscape,
	127: KeyBackspace,
}

// parseKittyKey parses a Kitty keyboard protocol CSI u sequence.
// Format: CSI code ; modifiers u
// Returns (key, rune, modifier).
func parseKittyKey(params []int) (Key, rune, Modifier) {
	code := 0
	if len(params) > 0 {
		code = params[0]
	}

	mod := ModNone
	if len(params) > 1 {
		mod = decodeModifier(params[1])
	}

	// Map special Kitty code points to existing Key constants
	if key, ok := kittySpecialKeys[code]; ok {
		return key, 0, mod
	}

	// Regular Unicode code point (printable range)
	if code >= 32 {
		return KeyRune, rune(code), mod
	}

	// Code points 1-31 (excluding 9, 13, 27 handled above) are C0 control
	// codes. Kitty normally sends these with a modifier param (e.g. mod=5
	// for Ctrl), which maps them to printable code points instead. If a bare
	// C0 code somehow arrives here, we drop it rather than misinterpret it.
	return KeyNone, 0, ModNone
}

// parseSS3 parses an SS3 function key sequence.
// Returns the key constant for the given final byte.
func parseSS3(b byte) Key {
	switch b {
	case 'P':
		return KeyF1
	case 'Q':
		return KeyF2
	case 'R':
		return KeyF3
	case 'S':
		return KeyF4
	case 'A':
		return KeyUp
	case 'B':
		return KeyDown
	case 'C':
		return KeyRight
	case 'D':
		return KeyLeft
	case 'H':
		return KeyHome
	case 'F':
		return KeyEnd
	}
	return KeyNone
}

// decodeModifier decodes the xterm modifier parameter.
// The parameter is encoded as: 1 + (shift ? 1 : 0) + (alt ? 2 : 0) + (ctrl ? 4 : 0)
// So: 1=none, 2=shift, 3=alt, 4=shift+alt, 5=ctrl, 6=ctrl+shift, 7=ctrl+alt, 8=all
func decodeModifier(param int) Modifier {
	if param <= 1 {
		return ModNone
	}

	// Subtract 1 to get the raw flags
	flags := param - 1
	var mod Modifier
	if flags&1 != 0 {
		mod |= ModShift
	}
	if flags&2 != 0 {
		mod |= ModAlt
	}
	if flags&4 != 0 {
		mod |= ModCtrl
	}
	return mod
}

// parseMouseSGR parses an SGR-1006 mouse sequence.
// Format: ESC [ < button ; x ; y M (press) or ESC [ < button ; x ; y m (release)
// The button field encodes: button number + modifier bits
//
//	bits 0-1: button (0=left, 1=middle, 2=right, 3=release/none)
//	bit 2: shift
//	bit 3: meta/alt
//	bit 4: ctrl
//	bit 5: motion (drag)
//	bit 6: wheel (64=up, 65=down)
//
// Returns (MouseEvent, bytes consumed). Returns (MouseEvent{}, 0) on failure.
func parseMouseSGR(data []byte) (MouseEvent, int) {
	// Minimum: ESC [ < b ; x ; y M = 10 bytes for single digits
	if len(data) < 9 || data[0] != 0x1b || data[1] != '[' || data[2] != '<' {
		return MouseEvent{}, 0
	}

	// Parse: button ; x ; y
	i := 3
	button := 0
	x := 0
	y := 0
	stage := 0 // 0=button, 1=x, 2=y

	for i < len(data) {
		b := data[i]

		if b >= '0' && b <= '9' {
			switch stage {
			case 0:
				button = button*10 + int(b-'0')
			case 1:
				x = x*10 + int(b-'0')
			case 2:
				y = y*10 + int(b-'0')
			}
			i++
			continue
		}

		if b == ';' {
			stage++
			if stage > 2 {
				// Too many semicolons
				return MouseEvent{}, 0
			}
			i++
			continue
		}

		// Final byte: 'M' for press, 'm' for release
		if b == 'M' || b == 'm' {
			if stage != 2 {
				// Didn't get all three parameters
				return MouseEvent{}, 0
			}

			event := MouseEvent{
				X: x - 1, // Convert from 1-indexed to 0-indexed
				Y: y - 1,
			}

			// Decode button and modifiers
			if button&4 != 0 {
				event.Mod |= ModShift
			}
			if button&8 != 0 {
				event.Mod |= ModAlt
			}
			if button&16 != 0 {
				event.Mod |= ModCtrl
			}

			// Check for wheel events (bit 6 set)
			if button&64 != 0 {
				if button&1 != 0 {
					event.Button = MouseWheelDown
				} else {
					event.Button = MouseWheelUp
				}
				event.Action = MousePress // Wheel events are instantaneous
			} else {
				// Regular button event
				buttonNum := button & 3
				switch buttonNum {
				case 0:
					event.Button = MouseLeft
				case 1:
					event.Button = MouseMiddle
				case 2:
					event.Button = MouseRight
				case 3:
					event.Button = MouseNone // Release (legacy encoding)
				}

				// Determine action from final byte and motion bit
				if button&32 != 0 && buttonNum == 3 {
					event.Action = MouseMove
				} else if button&32 != 0 {
					event.Action = MouseDrag
				} else if b == 'M' {
					event.Action = MousePress
				} else {
					event.Action = MouseRelease
				}
			}

			return event, i + 1
		}

		// Unexpected character
		return MouseEvent{}, 0
	}

	// Incomplete sequence
	return MouseEvent{}, 0
}
