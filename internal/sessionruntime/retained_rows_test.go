package sessionruntime

import (
	"bytes"
	"strings"
	"testing"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
)

func TestRetainedRowsReplayMixedForms(t *testing.T) {
	style := emulator.Style{
		Foreground:     emulator.Color{Kind: emulator.ColorPalette, Palette: 7},
		Background:     emulator.Color{Kind: emulator.ColorRGB, RGB: emulator.RGB{R: 51, G: 80, B: 255}},
		UnderlineColor: emulator.Color{Kind: emulator.ColorPalette, Palette: 0},
		Attributes:     emulator.AttrBold | emulator.AttrItalic,
		Underline:      emulator.UnderlineCurly,
	}
	cell := func(text string, width emulator.Width, s emulator.Style) emulator.Cell {
		return emulator.Cell{Grapheme: text, HasText: text != "", Width: width, Style: s}
	}
	// Distinct styles on a wide head and tail, combining text, an explicit
	// space, a styled trailing blank that must survive and a default one
	// that must not. The next packed row uses different runs in the scratch.
	first := emulator.Row{Wrap: true, Cells: make([]emulator.Cell, 0, 80)}
	first.Cells = append(first.Cells,
		cell("<", emulator.WidthNarrow, emulator.Style{}), cell("&", emulator.WidthNarrow, emulator.Style{}),
		cell("界", emulator.WidthWide, style), cell("", emulator.WidthSpacerTail, emulator.Style{}),
		cell("e\u0301", emulator.WidthNarrow, style), cell(" ", emulator.WidthNarrow, emulator.Style{}),
		cell("", emulator.WidthNarrow, style), cell("", emulator.WidthNarrow, emulator.Style{}))
	middle := emulator.Row{Wrap: true, Continuation: true, Cells: make([]emulator.Cell, 120)}
	for i := range middle.Cells {
		s := style
		color := emulator.Color{Kind: emulator.ColorRGB, RGB: emulator.RGB{R: 255, G: 255, B: byte(i % 2)}}
		s.Foreground, s.Background, s.UnderlineColor = color, color, color
		middle.Cells[i] = cell("e\u0301", emulator.WidthNarrow, s)
	}
	last := emulator.Row{Continuation: true, Cells: make([]emulator.Cell, 80)}
	for i := range last.Cells {
		last.Cells[i] = cell("z", emulator.WidthNarrow, style)
	}
	raw := []emulator.Row{first, middle, last}
	want, err := EncodeRows(raw)
	if err != nil {
		t.Fatal(err)
	}
	rows := RawRows(raw)
	next := make([]CompactRow, len(rows))
	saved := SelectForRetention(rows, next)
	if next[0].IsGrid() || !next[1].IsGrid() || next[2].IsGrid() {
		t.Fatal("expected to compact the two compressible rows but retain the per-cell truecolor grid")
	}
	for i, r := range next {
		if !r.IsGrid() {
			rows[i] = r
			// Overwrite the retired cells: neither delivery nor replay may
			// depend on the grid whose charge has been returned.
			clear(raw[i].Cells)
		}
	}
	if saved <= 0 {
		t.Fatal("replacements returned no capacity to the retention window")
	}
	for _, use := range []string{"delivery", "replay"} {
		got, err := EncodeStoredRows(rows)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s: %v\ngot %s\nwant %s", use, err, got, want)
		}
	}
}

func TestRetainedRowsCompareChargedCapacityAndGraphemes(t *testing.T) {
	// Same visible contents and wire representation. Only the second grid
	// pins enough unused cell capacity to justify retaining a projection.
	cluster := "x" + strings.Repeat("\u0301", 2048)
	raw := []emulator.Row{{Cells: make([]emulator.Cell, 1)}, {Cells: make([]emulator.Cell, 1, 80)}}
	for i := range raw {
		raw[i].Cells[0] = emulator.Cell{HasText: true, Width: emulator.WidthNarrow, Grapheme: cluster}
	}
	rows := RawRows(raw)
	next := make([]CompactRow, len(rows))
	saved := SelectForRetention(rows, next)
	if !next[0].IsGrid() || next[1].IsGrid() {
		t.Fatal("selection ignored cell capacity or grapheme storage when comparing identical projections")
	}
	before := int64(cap(raw[1].Cells))*int64(unsafe.Sizeof(emulator.Cell{})) + int64(len(cluster))
	if saved != before-next[1].ExtraBytes() {
		t.Errorf("released %d bytes, want raw charge %d less packed charge %d", saved, before, next[1].ExtraBytes())
	}
}
