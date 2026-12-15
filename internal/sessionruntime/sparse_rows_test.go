package sessionruntime

// The sparse admission copy (nocx-4jp7t) must drop exactly what the wire
// codec already omits, keep every row that is cheaper to leave dense, and
// never leave a small view pinning the whole dense grid it came from.

import (
	"bytes"
	"testing"

	"github.com/shady2k/nocx/internal/emulator"
)

func TestTrimSparseRowsMatchesTheWireCodecAndReleasesTheOriginalGrid(t *testing.T) {
	const cols = 278
	text := func(s string) emulator.Cell {
		return emulator.Cell{Grapheme: s, HasText: true, Width: emulator.WidthNarrow}
	}
	wide := emulator.Cell{Grapheme: "界", HasText: true, Width: emulator.WidthWide}
	spacer := emulator.Cell{Width: emulator.WidthSpacerTail}
	styledBlank := emulator.Cell{Style: emulator.Style{Background: emulator.Color{Kind: emulator.ColorPalette, Palette: 4}}}

	blank := emulator.Cell{Width: emulator.WidthNarrow}
	makeRow := func(content ...emulator.Cell) emulator.Row {
		cells := make([]emulator.Cell, cols)
		for i := range cells {
			cells[i] = blank
		}
		copy(cells, content)
		return emulator.Row{Cells: cells}
	}
	filled := func(n int) []emulator.Cell {
		out := make([]emulator.Cell, n)
		for i := range out {
			out[i] = text("x")
		}
		return out
	}

	sparse := makeRow(text("<"), wide, spacer, text("e\u0301"), text("&"))
	dense := makeRow(filled(200)...) // 200/278: keeping it as-is costs less than copying
	allBlank := makeRow()
	styledTail := makeRow(text("a"), text("b"), styledBlank)
	styledInside := makeRow(text("a"), styledBlank, text("b"), styledBlank)
	wideTail := makeRow(text("a"), wide, spacer)
	half := makeRow(filled(cols / 2)...) // exactly half the row: still dense by the copy rule

	rows := []emulator.Row{sparse, dense, allBlank, styledTail, styledInside, wideTail, half}
	want, err := EncodeRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	sparsePtr := &rows[0].Cells[0]
	densePtr := &rows[1].Cells[0]

	trimmed := TrimSparseRows(rows)
	if got, err := EncodeRows(trimmed); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("trimmed rows changed on the wire: %v\ngot %s\nwant %s", err, got, want)
	}
	if len(trimmed[0].Cells) != 5 {
		t.Fatalf("sparse row kept %d cells, want 5", len(trimmed[0].Cells))
	}
	if trimmed[0].Cells == nil || cap(trimmed[0].Cells) != len(trimmed[0].Cells) {
		t.Fatalf("sparse row keeps capacity %d for %d cells; a reslice would pin the original grid",
			cap(trimmed[0].Cells), len(trimmed[0].Cells))
	}
	if &trimmed[0].Cells[0] == sparsePtr {
		t.Fatal("sparse row still shares the original grid's backing array")
	}
	if len(trimmed[1].Cells) != cols || &trimmed[1].Cells[0] != densePtr {
		t.Fatal("dense row was copied instead of retained as-is")
	}
	if len(trimmed[2].Cells) != 0 {
		t.Fatalf("all-blank row kept %d cells, want none", len(trimmed[2].Cells))
	}
	if len(trimmed[3].Cells) != 3 {
		t.Fatalf("row ending in a styled blank kept %d cells, want the blank at cell 3", len(trimmed[3].Cells))
	}
	if len(trimmed[4].Cells) != 4 {
		t.Fatalf("row with a styled blank inside kept %d cells, want its content through cell 4", len(trimmed[4].Cells))
	}
	if len(trimmed[5].Cells) != 3 {
		t.Fatalf("row ending in a wide spacer kept %d cells, want the spacer at cell 3", len(trimmed[5].Cells))
	}
	if len(trimmed[6].Cells) != cols {
		t.Fatalf("half-full row kept %d cells, want the dense %d", len(trimmed[6].Cells), cols)
	}
	// The caller's original rows are untouched; only the returned shallow
	// copy drops the sparse cells.
	if rows[0].Cells[0] != text("<") || len(rows[0].Cells) != cols {
		t.Fatal("TrimSparseRows mutated the caller's rows")
	}
	// Retaining nothing of the original sparse grids: once the source is
	// reused, the trimmed rows still encode to the same bytes.
	clear(rows[0].Cells)
	clear(rows[2].Cells)
	if got, err := EncodeRows(trimmed); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("trimmed rows depended on the released grids: %v\ngot %s\nwant %s", err, got, want)
	}
}

func TestTrimSparseRowsLeavesADenseBatchAlone(t *testing.T) {
	cells := make([]emulator.Cell, 80)
	for i := range cells {
		cells[i] = emulator.Cell{Grapheme: "x", HasText: true, Width: emulator.WidthNarrow}
	}
	rows := []emulator.Row{{Cells: cells}, {Cells: cells}}
	got := TrimSparseRows(rows)
	if len(got) != 2 || &got[0] != &rows[0] || &got[0].Cells[0] != &rows[0].Cells[0] {
		t.Fatal("a batch with no sparse tail was copied")
	}
}
