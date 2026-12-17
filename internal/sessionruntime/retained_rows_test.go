package sessionruntime

import (
	"bytes"
	"encoding/json"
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
	// An exact-fit, single-cell grid is cheaper than a packed header.
	tiny := emulator.Row{Cells: []emulator.Cell{cell("!", emulator.WidthNarrow, style)}}
	raw := []emulator.Row{first, middle, tiny, last}
	frame, err := EncodeFrame(Snapshot{Rows: raw})
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Rows json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(frame, &wire); err != nil {
		t.Fatal(err)
	}
	want := wire.Rows
	rows := RawRows(raw)
	next := make([]CompactRow, len(rows))
	saved := SelectForRetention(rows, next)
	if next[0].IsGrid() || next[1].IsGrid() || !next[2].IsGrid() || next[3].IsGrid() {
		t.Fatal("only the tiny row should need its original grid")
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

func denseRGBRow(text string) emulator.Row {
	const cols = 278
	row := emulator.Row{Cells: make([]emulator.Cell, cols)}
	for x := range row.Cells {
		channel := byte(x % 256)
		fg := emulator.Color{Kind: emulator.ColorRGB, RGB: emulator.RGB{R: channel, G: 255, B: 200}}
		bg := emulator.Color{Kind: emulator.ColorRGB, RGB: emulator.RGB{R: 255, G: 255 - channel, B: 255}}
		row.Cells[x] = emulator.Cell{
			Width: emulator.WidthNarrow, HasText: true, Grapheme: text,
			Style: emulator.Style{Foreground: fg, Background: bg},
		}
	}
	return row
}

func TestDenseRowsFitUnconfirmedAndReplayExactly(t *testing.T) {
	for _, text := range []string{"x", "e\u0301\u0300"} {
		t.Run(text, func(t *testing.T) {
			row := denseRGBRow(text)
			want, err := EncodeRows([]emulator.Row{row})
			if err != nil {
				t.Fatal(err)
			}
			raw := RawRows([]emulator.Row{row})
			out := make([]CompactRow, 1)
			saved := SelectForRetention(raw, out)
			if out[0].IsGrid() || saved != raw[0].ExtraBytes()-out[0].ExtraBytes() {
				t.Fatal("dense row not packed or charged incorrectly")
			}
			held := int64(unsafe.Sizeof(CompactRow{})) + out[0].ExtraBytes()
			if held*4000 >= 20<<20 {
				t.Fatalf("4000 unconfirmed rows alone need %d bytes", held*4000)
			}
			clear(row.Cells)
			got, err := EncodeStoredRows(out)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("dense row changed on replay: %v", err)
			}
		})
	}
}

func TestDenseRGBReplayStaysWithinItsBudget(t *testing.T) {
	if raceDetector {
		t.Skip("the race build randomly drops pooled JSON buffers; make test-alloc-budgets measures the shipped path")
	}
	packed := make([]CompactRow, 1)
	row := denseRGBRow("x")
	SelectForRetention(RawRows([]emulator.Row{row}), packed)
	if packed[0].IsGrid() || packed[0].packed.runCount != len(row.Cells) {
		t.Fatal("dense RGB replay must exercise packed style runs")
	}
	// A batch of dense RGB rows without marks needs no per-row
	// allocations. Include the returned document in the budget.
	batch := make([]CompactRow, 32)
	for i := range batch {
		batch[i] = packed[0]
	}
	allocs := testing.AllocsPerRun(5, func() {
		if _, err := EncodeStoredRows(batch); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 24 {
		t.Fatalf("dense RGB replay: %.0f allocations, want at most 24", allocs)
	}
}

func TestRetainedLongRunsAndMarksMatchWire(t *testing.T) {
	// Cross the single-byte boundary for run length, mark position and
	// cluster length. A marks-only row must still omit implicit runs.
	plain := emulator.Row{Cells: make([]emulator.Cell, 240)}
	for i := range plain.Cells {
		plain.Cells[i] = emulator.Cell{Width: emulator.WidthNarrow, HasText: true, Grapheme: "x"}
	}
	plain.Cells[150].Grapheme = "a" + strings.Repeat("\u0301", 140)
	plain.Cells[151].Grapheme = "\u2028"
	styled := emulator.Row{Cells: append([]emulator.Cell(nil), plain.Cells...)}
	for i := range styled.Cells[:200] {
		styled.Cells[i].Style.Background = emulator.Color{Kind: emulator.ColorPalette, Palette: 255}
	}
	rows := []emulator.Row{plain, styled}
	want, err := EncodeRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]CompactRow, len(rows))
	SelectForRetention(RawRows(rows), out)
	got, err := EncodeStoredRows(out)
	if err != nil || !bytes.Equal(want, got) {
		t.Fatalf("long marks or runs changed on replay: %v", err)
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

func BenchmarkDenseRowReplay(b *testing.B) {
	const cols, lines = 278, 32
	grid := make([]emulator.Row, lines)
	for y := range grid {
		grid[y].Cells = make([]emulator.Cell, cols)
		for x := range grid[y].Cells {
			grid[y].Cells[x] = emulator.Cell{
				HasText: true, Grapheme: "e\u0301\u0300", Width: emulator.WidthNarrow,
				Style: emulator.Style{
					Foreground: emulator.Color{Kind: emulator.ColorRGB, RGB: emulator.RGB{R: byte(x % 256), G: 255, B: 200}},
					Background: emulator.Color{Kind: emulator.ColorRGB, RGB: emulator.RGB{R: 255, G: byte(y), B: 255}},
				},
			}
		}
	}
	raw := RawRows(grid)
	packed := make([]CompactRow, len(raw))
	SelectForRetention(raw, packed)
	for i := range raw {
		if packed[i].IsGrid() {
			packed[i] = raw[i]
		}
	}
	b.Run("raw", func(b *testing.B) {
		benchmarkRowReplay(b, raw)
	})
	b.Run("retained", func(b *testing.B) {
		benchmarkRowReplay(b, packed)
	})
}

func benchmarkRowReplay(b *testing.B, rows []CompactRow) {
	var held int64
	for _, row := range rows {
		held += row.ExtraBytes() + int64(unsafe.Sizeof(row))
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := EncodeStoredRows(rows); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(held), "retained-B")
}

func TestDenseRGBAndCombiningReplayAboveScratchCap(t *testing.T) {
	// Each dense row has 278 different RGB runs. Repeating 128 of them
	// crosses the initial scratch hint's 32768-run cap.
	const denseRows, cols = 128, 278
	dense := emulator.Row{Cells: make([]emulator.Cell, cols)}
	for i := range dense.Cells {
		dense.Cells[i] = emulator.Cell{
			Grapheme: "e\u0301", HasText: true, Width: emulator.WidthNarrow,
			Style: emulator.Style{Foreground: emulator.Color{
				Kind: emulator.ColorRGB,
				RGB:  emulator.RGB{R: byte(i % 256), G: 80, B: 255},
			}},
		}
	}
	raw := make([]emulator.Row, 0, denseRows+2)
	raw = append(raw, emulator.Row{Cells: []emulator.Cell{{Grapheme: "<", HasText: true}}})
	for range denseRows {
		raw = append(raw, dense)
	}
	raw = append(raw, emulator.Row{Cells: []emulator.Cell{{Grapheme: "界", HasText: true, Width: emulator.WidthWide}, {Width: emulator.WidthSpacerTail}}})

	want, err := EncodeRows(raw)
	if err != nil {
		t.Fatal(err)
	}
	batch := RawRows(raw)
	packed := make([]CompactRow, len(batch))
	SelectForRetention(batch, packed)
	for i := 1; i <= denseRows; i++ {
		if packed[i].IsGrid() || packed[i].packed.runCount != cols {
			t.Fatalf("row %d did not pack every RGB style run", i)
		}
		batch[i] = packed[i]
	}
	got, err := EncodeStoredRows(batch)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("mixed replay above the scratch cap changed the encoded rows: %v", err)
	}
}
