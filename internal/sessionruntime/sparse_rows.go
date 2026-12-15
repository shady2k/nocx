package sessionruntime

import "github.com/shady2k/nocx/internal/emulator"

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
