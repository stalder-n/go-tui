package tui

import (
	"strings"
	"testing"
)

func TestOverflowHidden_OffsetParentKeepsChildPosition(t *testing.T) {
	type tc struct {
		padding int
		border  BorderStyle
		wantX   int
		wantY   int
	}

	tests := map[string]tc{
		"plain":   {wantX: 10, wantY: 2},
		"padding": {padding: 1, wantX: 11, wantY: 3},
		"border":  {border: BorderSingle, wantX: 11, wantY: 3},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			buf := NewBuffer(40, 10)
			root := New(WithDirection(Column), WithSize(40, 10))
			row := New(WithDisplay(DisplayFlex), WithDirection(Row), WithSize(40, 6), WithFlexShrink(0))
			box := New(WithDirection(Column), WithSize(20, 6), WithOverflow(OverflowHidden),
				WithPadding(tt.padding), WithBorder(tt.border))
			// The nested child covers the recursive step as well as direct children.
			inner := New(WithDirection(Column), WithHeight(1), WithFlexShrink(0))
			inner.AddChild(New(WithText("X"), WithHeight(1)))
			box.AddChild(inner)
			row.AddChild(New(WithSize(10, 6), WithFlexShrink(0)), box)
			root.AddChild(New(WithSize(40, 2), WithFlexShrink(0)), row)
			root.RenderTo(buf, 40, 10)

			gotX, gotY := -1, -1
			for y, line := range strings.Split(buf.String(), "\n") {
				if i := strings.Index(line, "X"); i >= 0 {
					gotX, gotY = len([]rune(line[:i])), y
				}
			}
			if gotX != tt.wantX || gotY != tt.wantY {
				t.Fatalf("X drawn at (%d,%d), want (%d,%d)", gotX, gotY, tt.wantX, tt.wantY)
			}
		})
	}
}
