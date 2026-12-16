package tui

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	winVKEscape = 0x1B
	winVKReturn = 0x0D
	winVKTab    = 0x09
	winVKBack   = 0x08
)

type winKeyRecord struct {
	repeatCount uint16
	virtualKey  uint16
	unicodeChar uint16
	mod         Modifier
	mappedKey   Key
	hasMapped   bool
}

// winKeyDecoder normalizes streams of Win32 KEY_EVENT_RECORDs: pairing UTF-16
// surrogates, decoding ConPTY bracketed paste (\x1b[200~...\x1b[201~),
// coalescing adjacent ESC+Return/Backspace into Alt chords, and coalescing
// multi-line burst pastes on legacy ConHost.
type winKeyDecoder struct {
	highSurrogate   rune
	inPaste         bool
	pasteBuf        []byte
	pasteEndMatch   int
	pasteStartMatch int
	stashed         []Event
	batch           []Event
}

func (d *winKeyDecoder) HasPendingPrefix() bool {
	return !d.inPaste && len(d.stashed) > 0
}

func (d *winKeyDecoder) FlushPrefix() []Event {
	d.flushStartPrefix()
	return d.FinishBatch()
}

func (d *winKeyDecoder) FeedNonKey(ev Event) {
	d.flushStartPrefix()
	d.batch = append(d.batch, ev)
}

func (d *winKeyDecoder) FeedKey(rec winKeyRecord) {
	repeats := max(1, int(rec.repeatCount))

	if rec.unicodeChar >= 0xD800 && rec.unicodeChar <= 0xDBFF {
		d.highSurrogate = rune(rec.unicodeChar)
		return
	}
	if rec.unicodeChar >= 0xDC00 && rec.unicodeChar <= 0xDFFF {
		if d.highSurrogate == 0 {
			return
		}
		r := utf16.DecodeRune(d.highSurrogate, rune(rec.unicodeChar))
		d.highSurrogate = 0
		if r == utf8.RuneError {
			return
		}
		var buf [utf8.UTFMax]byte
		n := utf8.EncodeRune(buf[:], r)
		for range repeats {
			if d.inPaste {
				for _, b := range buf[:n] {
					d.feedPasteByte(b)
				}
				continue
			}
			d.flushStartPrefix()
			d.batch = append(d.batch, KeyEvent{Key: KeyRune, Rune: r, Mod: rec.mod &^ ModShift})
		}
		return
	}
	d.highSurrogate = 0

	ke, ok := translateWinKeyRecord(rec)
	for range repeats {
		if d.inPaste {
			d.feedPasteRecord(rec)
			continue
		}
		if !ok {
			return
		}
		d.processNormalKey(ke, rec)
	}
}

func (d *winKeyDecoder) FinishBatch() []Event {
	if len(d.batch) == 0 {
		return nil
	}
	out := coalesceBurstPaste(d.batch)
	d.batch = d.batch[:0]
	return out
}

func (d *winKeyDecoder) flushStartPrefix() {
	if len(d.stashed) > 0 {
		d.batch = append(d.batch, d.stashed...)
		d.stashed = d.stashed[:0]
	}
	d.pasteStartMatch = 0
}

func (d *winKeyDecoder) processNormalKey(ke KeyEvent, rec winKeyRecord) {
	b, hasByte := asciiByteForPasteStart(ke)

	switch d.pasteStartMatch {
	case 0:
		if hasByte && b == 0x1b {
			d.pasteStartMatch = 1
			d.stashed = append(d.stashed, ke)
			return
		}
		d.batch = append(d.batch, ke)
		return

	case 1:
		if rec.mod == ModNone && (rec.virtualKey == winVKReturn || rec.unicodeChar == '\r' || rec.unicodeChar == '\n') {
			d.stashed = d.stashed[:0]
			d.pasteStartMatch = 0
			d.batch = append(d.batch, KeyEvent{Key: KeyEnter, Mod: ModAlt})
			return
		}
		if rec.mod == ModNone && (rec.virtualKey == winVKBack || rec.unicodeChar == 0x08 || rec.unicodeChar == 0x7f) {
			d.stashed = d.stashed[:0]
			d.pasteStartMatch = 0
			d.batch = append(d.batch, KeyEvent{Key: KeyBackspace, Mod: ModAlt})
			return
		}
		if hasByte && b == pasteStartSeq[1] {
			d.pasteStartMatch = 2
			d.stashed = append(d.stashed, ke)
			return
		}

	default:
		if hasByte && b == pasteStartSeq[d.pasteStartMatch] {
			d.pasteStartMatch++
			d.stashed = append(d.stashed, ke)
			if d.pasteStartMatch == len(pasteStartSeq) {
				d.stashed = d.stashed[:0]
				d.pasteStartMatch = 0
				d.inPaste = true
				d.pasteEndMatch = 0
				d.pasteBuf = d.pasteBuf[:0]
			}
			return
		}
	}

	d.flushStartPrefix()
	if hasByte && b == 0x1b {
		d.pasteStartMatch = 1
		d.stashed = append(d.stashed, ke)
		return
	}
	d.batch = append(d.batch, ke)
}

func (d *winKeyDecoder) feedPasteRecord(rec winKeyRecord) {
	if rec.unicodeChar != 0 {
		var buf [utf8.UTFMax]byte
		n := utf8.EncodeRune(buf[:], rune(rec.unicodeChar))
		for _, b := range buf[:n] {
			d.feedPasteByte(b)
		}
		return
	}
	if !rec.hasMapped {
		return
	}
	switch rec.mappedKey {
	case KeyEscape:
		d.feedPasteByte(0x1b)
	case KeyEnter:
		d.feedPasteByte('\r')
	case KeyTab:
		d.feedPasteByte('\t')
	}
}

func (d *winKeyDecoder) feedPasteByte(b byte) {
	if b == pasteEndSeq[d.pasteEndMatch] {
		d.pasteEndMatch++
		if d.pasteEndMatch == len(pasteEndSeq) {
			d.batch = append(d.batch, PasteEvent{Text: normalizePasteBytes(d.pasteBuf)})
			d.inPaste = false
			d.pasteEndMatch = 0
			d.pasteBuf = d.pasteBuf[:0]
		}
		return
	}
	if d.pasteEndMatch > 0 {
		d.appendPasteBytes([]byte(pasteEndSeq[:d.pasteEndMatch]))
		d.pasteEndMatch = 0
		if b == pasteEndSeq[0] {
			d.pasteEndMatch = 1
			return
		}
	}
	if len(d.pasteBuf) < maxPasteBytes {
		d.pasteBuf = append(d.pasteBuf, b)
	}
}

func (d *winKeyDecoder) appendPasteBytes(b []byte) {
	if len(d.pasteBuf) >= maxPasteBytes {
		return
	}
	rem := maxPasteBytes - len(d.pasteBuf)
	if len(b) > rem {
		b = b[:rem]
	}
	d.pasteBuf = append(d.pasteBuf, b...)
}

func asciiByteForPasteStart(ke KeyEvent) (byte, bool) {
	if ke.Mod != ModNone {
		return 0, false
	}
	if ke.Key == KeyEscape {
		return 0x1b, true
	}
	if ke.Key == KeyRune && ke.Rune >= 0 && ke.Rune < 0x80 {
		return byte(ke.Rune), true
	}
	return 0, false
}

func translateWinKeyRecord(rec winKeyRecord) (KeyEvent, bool) {
	if rec.hasMapped {
		return KeyEvent{Key: rec.mappedKey, Mod: rec.mod}, true
	}

	r := rune(rec.unicodeChar)
	if r == 0 {
		return KeyEvent{}, false
	}

	if r > 0 && r < 0x20 {
		switch r {
		case 0x08:
			return KeyEvent{Key: KeyBackspace, Mod: rec.mod &^ ModCtrl}, true
		case 0x09:
			return KeyEvent{Key: KeyTab, Mod: rec.mod &^ ModCtrl}, true
		case 0x0d:
			return KeyEvent{Key: KeyEnter, Mod: rec.mod &^ ModCtrl}, true
		case 0x1b:
			return KeyEvent{Key: KeyEscape, Mod: rec.mod &^ ModCtrl}, true
		}
		return KeyEvent{Key: KeyRune, Rune: rune('a' + r - 1), Mod: rec.mod | ModCtrl}, true
	}
	if r == 0x7f {
		return KeyEvent{Key: KeyBackspace, Mod: rec.mod}, true
	}
	return KeyEvent{Key: KeyRune, Rune: r, Mod: rec.mod &^ ModShift}, true
}

func isBurstPasteCandidate(ev Event) (rune, bool, bool) {
	ke, ok := ev.(KeyEvent)
	if !ok || ke.Mod != ModNone {
		return 0, false, false
	}
	switch ke.Key {
	case KeyRune:
		return ke.Rune, false, true
	case KeyTab:
		return '\t', false, true
	case KeyEnter:
		return '\n', true, true
	default:
		return 0, false, false
	}
}

func coalesceBurstPaste(events []Event) []Event {
	out := make([]Event, 0, len(events))
	i := 0
	for i < len(events) {
		_, isEnter, ok := isBurstPasteCandidate(events[i])
		if !ok {
			out = append(out, events[i])
			i++
			continue
		}
		hasEnter := isEnter
		j := i + 1
		for j < len(events) {
			_, ent, ok2 := isBurstPasteCandidate(events[j])
			if !ok2 {
				break
			}
			if ent {
				hasEnter = true
			}
			j++
		}
		if hasEnter && j-i >= 3 {
			var sb strings.Builder
			for k := i; k < j; k++ {
				r, _, _ := isBurstPasteCandidate(events[k])
				sb.WriteRune(r)
			}
			out = append(out, PasteEvent{Text: normalizePasteText(sb.String())})
		} else {
			out = append(out, events[i:j]...)
		}
		i = j
	}
	return out
}
