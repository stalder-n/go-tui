package tui

import (
	"testing"
)

func TestWinKeyDecoder_BracketedPasteAndSurrogates(t *testing.T) {
	t.Run("ConPTY bracketed paste across key records", func(t *testing.T) {
		var d winKeyDecoder
		seq := "\x1b[200~line1\r\nline2\x1b[201~"
		for _, r := range seq {
			var rec winKeyRecord
			switch r {
			case 0x1b:
				rec = winKeyRecord{virtualKey: winVKEscape, unicodeChar: 0x1b, mappedKey: KeyEscape, hasMapped: true}
			case '\r':
				rec = winKeyRecord{virtualKey: winVKReturn, unicodeChar: '\r', mappedKey: KeyEnter, hasMapped: true}
			default:
				rec = winKeyRecord{unicodeChar: uint16(r)}
			}
			d.FeedKey(rec)
		}
		events := d.FinishBatch()
		if len(events) != 1 {
			t.Fatalf("got %d events %+v, want 1 PasteEvent", len(events), events)
		}
		pe, ok := events[0].(PasteEvent)
		if !ok || pe.Text != "line1\nline2" {
			t.Fatalf("got %#v, want PasteEvent{Text: \"line1\\nline2\"}", events[0])
		}
	})

	t.Run("UTF-16 surrogate pair decodes single rune", func(t *testing.T) {
		var d winKeyDecoder
		// U+1F600 😀 -> 0xD83D, 0xDE00
		d.FeedKey(winKeyRecord{unicodeChar: 0xD83D})
		d.FeedKey(winKeyRecord{unicodeChar: 0xDE00})
		events := d.FinishBatch()
		if len(events) != 1 {
			t.Fatalf("got %d events %+v, want 1", len(events), events)
		}
		if ke, ok := events[0].(KeyEvent); !ok || ke.Key != KeyRune || ke.Rune != '😀' {
			t.Fatalf("got %#v, want KeyEvent{Key: KeyRune, Rune: '😀'}", events[0])
		}
	})

	t.Run("legacy ESC + Return coalesces to Alt+Enter", func(t *testing.T) {
		var d winKeyDecoder
		d.FeedKey(winKeyRecord{virtualKey: winVKEscape, unicodeChar: 0x1b, mappedKey: KeyEscape, hasMapped: true})
		if !d.HasPendingPrefix() {
			t.Fatal("expected HasPendingPrefix after standalone ESC")
		}
		d.FeedKey(winKeyRecord{virtualKey: winVKReturn, unicodeChar: '\r', mappedKey: KeyEnter, hasMapped: true})
		events := d.FinishBatch()
		if len(events) != 1 {
			t.Fatalf("got %d events %+v, want 1", len(events), events)
		}
		if ke, ok := events[0].(KeyEvent); !ok || ke.Key != KeyEnter || ke.Mod != ModAlt {
			t.Fatalf("got %#v, want KeyEvent{Key: KeyEnter, Mod: ModAlt}", events[0])
		}
	})

	t.Run("legacy ConHost multi-line burst coalesces to PasteEvent", func(t *testing.T) {
		var d winKeyDecoder
		for _, r := range "ab\rcd" {
			if r == '\r' {
				d.FeedKey(winKeyRecord{virtualKey: winVKReturn, unicodeChar: '\r', mappedKey: KeyEnter, hasMapped: true})
			} else {
				d.FeedKey(winKeyRecord{unicodeChar: uint16(r)})
			}
		}
		events := d.FinishBatch()
		if len(events) != 1 {
			t.Fatalf("got %d events %+v, want 1 PasteEvent", len(events), events)
		}
		if pe, ok := events[0].(PasteEvent); !ok || pe.Text != "ab\ncd" {
			t.Fatalf("got %#v, want PasteEvent{Text: \"ab\\ncd\"}", events[0])
		}
	})

	t.Run("short batch without Enter stays normal keys", func(t *testing.T) {
		var d winKeyDecoder
		for _, r := range "abc" {
			d.FeedKey(winKeyRecord{unicodeChar: uint16(r)})
		}
		events := d.FinishBatch()
		if len(events) != 3 {
			t.Fatalf("got %d events %+v, want 3 KeyEvents", len(events), events)
		}
	})

	t.Run("FlushPrefix emits stashed ESC after timeout", func(t *testing.T) {
		var d winKeyDecoder
		d.FeedKey(winKeyRecord{virtualKey: winVKEscape, unicodeChar: 0x1b, mappedKey: KeyEscape, hasMapped: true})
		if got := d.FinishBatch(); len(got) != 0 {
			t.Fatalf("FinishBatch returned %+v while waiting for follow-up", got)
		}
		events := d.FlushPrefix()
		if len(events) != 1 {
			t.Fatalf("FlushPrefix returned %+v, want [KeyEscape]", events)
		}
		if ke, ok := events[0].(KeyEvent); !ok || ke.Key != KeyEscape {
			t.Fatalf("got %#v, want KeyEscape", events[0])
		}
	})
}
