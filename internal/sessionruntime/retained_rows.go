package sessionruntime

import (
	"encoding/json"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
)

// CompactRow is an immutable row shared by live delivery and replay. Keeping
// the grid header inline lets its cells outlive the incoming batch without
// retaining headers (and therefore cells) belonging to other rows.
type CompactRow struct {
	raw    emulator.Row
	packed *packedRow
}

type packedRow struct {
	value frameRow
	bytes int64
}

// TrimSparseRows drops only tails the wire encoder already omits. Copy
// rather than reslice: even a zero-length view keeps a whole grid alive.
// Keep dense rows as-is to bound copying to less than the space saved.
func TrimSparseRows(rows []emulator.Row) []emulator.Row {
	var out []emulator.Row
	for i, row := range rows {
		cells := trimTrailingDefaultBlanks(row.Cells)
		if len(cells)*2 >= len(row.Cells) {
			continue
		}
		if out == nil {
			out = append([]emulator.Row(nil), rows...)
		}
		out[i].Cells = make([]emulator.Cell, len(cells))
		copy(out[i].Cells, cells)
	}
	if out == nil {
		return rows
	}
	return out
}

// RawRows takes ownership of the grids without copying or encoding cells.
func RawRows(rows []emulator.Row) []CompactRow {
	out := make([]CompactRow, len(rows))
	for i := range rows {
		out[i].raw = rows[i]
	}
	return out
}

// RawRowBytes is the raw storage in addition to the CompactRow slot, so a
// caller can decide admission before allocating the batch's slots.
func RawRowBytes(row emulator.Row) int64 {
	n := int64(cap(row.Cells)) * int64(unsafe.Sizeof(emulator.Cell{}))
	for _, c := range row.Cells {
		n += int64(len(c.Grapheme))
	}
	return n
}

// ExtraBytes is the retained charge excluding the common slot itself.
func (r CompactRow) ExtraBytes() int64 {
	if r.packed != nil {
		return r.packed.bytes
	}
	return RawRowBytes(r.raw)
}

// IsGrid distinguishes unchanged slots from packed replacements.
func (r CompactRow) IsGrid() bool { return r.packed == nil }

// SelectForRetention prepares one caller-bounded batch without modifying its
// published rows. Each output slot receives a cheaper packed replacement or
// the zero value (keep the input). The return value is the charge released
// when the caller installs the replacements. Temporary runs storage scales
// with the widest single row, not the number of rows prepared.
func SelectForRetention(rows, replacements []CompactRow) int64 {
	const slot = int64(unsafe.Sizeof(CompactRow{}))
	const packedHeader = int64(unsafe.Sizeof(packedRow{}))
	const markSize = int64(unsafe.Sizeof([3]int{}))
	var scratch []byte
	var saved int64
	for i, r := range rows {
		replacements[i] = CompactRow{}
		if !r.IsGrid() {
			continue
		}
		raw := RawRowBytes(r.raw)
		// Leave a one-eighth margin on the whole row: near ties aren't
		// worthwhile, and the allocator rounds separate objects separately.
		ceiling := raw - (raw+slot)/8
		if packedHeader >= ceiling {
			continue
		}
		var v frameRow
		var textCap int
		v, scratch, textCap = projectRow(r.raw, scratch[:0], len(r.raw.Cells))
		cost := packedHeader + int64(textCap) + int64(cap(v.Marks))*markSize + int64(len(v.Runs))
		if cost >= ceiling {
			continue
		}
		// Only the runs alias reusable scratch. Copy precisely their length
		// so the published backing array has exactly the capacity charged.
		if len(v.Runs) != 0 {
			runs := make(json.RawMessage, len(v.Runs))
			copy(runs, v.Runs)
			v.Runs = runs
		}
		replacements[i].packed = &packedRow{value: v, bytes: cost}
		saved += raw - cost
	}
	return saved
}

// EncodeStoredRows emits the same array as EncodeRows for any mixture of
// forms. Live delivery and every replay reuse the packed projection.
func EncodeStoredRows(rows []CompactRow) ([]byte, error) {
	out := make([]frameRow, len(rows))
	var scratch []byte
	for i, r := range rows {
		if r.packed != nil {
			out[i] = r.packed.value
		} else {
			out[i], scratch = encodeRow(r.raw, scratch)
		}
	}
	return json.Marshal(out)
}
