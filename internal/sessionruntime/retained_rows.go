package sessionruntime

import (
	"encoding/binary"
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
	text string
	// One owned allocation: style runs followed by delta-coded marks.
	// Simple rows have no marks and keep their single run in wire form.
	data               []byte
	runBytes, runCount int
	markCount          int
	bytes              int64
	wrap, continuation bool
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
		var p packedRow
		v, runs, textCap := projectRow(r.raw, scratch[:0], &p)
		p.runBytes = len(runs)
		p.markCount = len(v.Marks)
		scratch = runs
		// Positions count graphemes, not columns. Adjacent marks usually
		// take three bytes rather than three machine words.
		previous := 0
		for _, m := range v.Marks {
			scratch = binary.AppendUvarint(scratch, uint64(m[0]-previous)) //nolint:gosec // positions increase
			previous = m[0]
			scratch = binary.AppendUvarint(scratch, uint64(m[1])) //nolint:gosec // rune count
			scratch = append(scratch, byte(m[2]))                 //nolint:gosec // emulator.Width is uint8
		}
		cost := packedHeader + int64(textCap) + int64(len(scratch))
		if cost >= ceiling {
			continue
		}
		if len(scratch) != 0 {
			p.data = make([]byte, len(scratch))
			copy(p.data, scratch)
		}
		p.text, p.wrap, p.continuation, p.bytes = v.Text, v.Wrap, v.Continuation, cost
		replacements[i].packed = &p
		saved += raw - cost
	}
	return saved
}

// EncodeStoredRows emits the same array as EncodeRows for any mixture of
// forms. Live delivery and every replay reuse the packed projection.
func EncodeStoredRows(rows []CompactRow) ([]byte, error) {
	out := make([]frameRow, len(rows))
	scratch := replayScratch(rows)
	for i, r := range rows {
		if r.packed != nil {
			out[i], scratch = r.packed.frameRow(scratch)
		} else {
			out[i], scratch = encodeRow(r.raw, scratch)
		}
	}
	return json.Marshal(out)
}

// Expanding a packed run with two RGB colours takes about 32 JSON bytes.
// Earlier rows retain slices of the backing array, so each growth otherwise
// keeps another allocation alive until the whole batch has been marshalled.
// Plain rows and ready-to-send runs need no scratch. Cap the initial hint,
// not the output: longer batches still grow normally.
func replayScratch(rows []CompactRow) []byte {
	const (
		bytesPerRun = 32
		maxHint     = 1 << 20
	)
	runs := 0
	for _, row := range rows {
		if row.packed != nil {
			runs += row.packed.runCount
			if runs >= maxHint/bytesPerRun {
				return make([]byte, 0, maxHint)
			}
		}
	}
	return make([]byte, 0, runs*bytesPerRun)
}
