package sessionruntime

import (
	"encoding/json"
	"slices"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
)

// The publish path owns its copied emulator rows. Keep only the previous
// rectangle, under Session.mu. Serialized rows never point into a published
// frame: a single unmoving status bar must not pin an old full document.
type frameCache struct {
	rows           []cachedFrameRow
	geometry       GeometryCommit
	buffer         uint64
	alternate      bool
	partial        bool
	damageSequence uint64 // Ghostty sample paired with these rows
	departed       uint64 // screen departure count at publication
}

type cachedFrameRow struct {
	row  emulator.Row
	wire json.RawMessage
}

// Bound extra retained storage per session, including cells, graphemes and
// the encoded rows. Cache only the rows that fit on larger screens.
const maxFrameCacheBytes = 1 << 20

func (c *frameCache) supportsDamage(geometry GeometryCommit) bool {
	// Native tracking holds an entire render state. With a partial cache we
	// still need to read the uncached rows, so leave reuse to the Go cache.
	return len(c.rows) != 0 && !c.partial && c.geometry == geometry
}

func (c *frameCache) encode(s Snapshot) ([]byte, error) {
	rows := s.Rows
	cost := int64(len(rows)) * int64(unsafe.Sizeof(cachedFrameRow{}))
	if len(rows) == 0 || cost >= maxFrameCacheBytes {
		*c = frameCache{}
		return EncodeFrame(s)
	}

	if len(c.rows) != len(rows) || c.geometry != s.Geometry || c.buffer != s.Identity.BufferInstance || c.alternate != s.Identity.AltScreen {
		*c = frameCache{}
	}
	if c.partial && !c.hasOverlap(rows) {
		// On full redraws a batch marshal costs less than many individual
		// misses. Keep only a bounded sample of this revision so a stable
		// screen can start caching again on the very next publication.
		out, err := EncodeFrame(s)
		if err != nil {
			*c = frameCache{}
			return nil, err
		}
		clear(c.rows)
		for i, row := range rows[:min(len(rows), sampleRows)] {
			cost += RawRowBytes(row)
			if cost > maxFrameCacheBytes {
				break
			}
			c.rows[i].row = row
		}
		return out, nil
	}
	var next []cachedFrameRow
	var partial, oversized bool
	out, err := encodeFrame(s, func() ([]json.RawMessage, error) {
		next = make([]cachedFrameRow, len(rows))
		serialized := make([]json.RawMessage, len(rows))
		var scratch []byte
		shift := 0
		for i, row := range rows {
			wire, offset := c.lookup(i, row, shift)
			if wire == nil {
				var projected frameRow
				projected, scratch = encodeRow(row, scratch[:0])
				data, err := json.Marshal(projected)
				if err != nil {
					return nil, err
				}
				wire = data
			} else if offset != 0 {
				shift = offset
			}
			serialized[i] = wire
			// Keep screen indices stable across holes. An uncached row
			// still goes into this frame, never into the next lookup.
			charge := RawRowBytes(row) + int64(cap(wire))
			if cost+charge <= maxFrameCacheBytes {
				next[i] = cachedFrameRow{row: row, wire: wire}
				cost += charge
			} else {
				partial = true
				oversized = oversized || charge >= maxFrameCacheBytes
			}
		}
		return serialized, nil
	})
	if err != nil || oversized {
		*c = frameCache{}
	} else {
		*c = frameCache{rows: next, geometry: s.Geometry, buffer: s.Identity.BufferInstance, alternate: s.Identity.AltScreen, partial: partial}
	}
	return out, err
}

// Sample twice the four-row search radius. A missed overlap only costs
// reuse, never correctness: lookup still verifies every serialized row.
const sampleRows = 8

func (c *frameCache) hasOverlap(rows []emulator.Row) bool {
	for i, row := range rows[:min(len(rows), sampleRows)] {
		for _, prev := range c.rows[max(0, i-4):min(len(c.rows), i+5)] {
			if prev.row.Cells != nil && sameFrameRow(prev.row, row) {
				return true
			}
		}
	}
	return false
}

func sameFrameRow(a, b emulator.Row) bool {
	if a.Wrap != b.Wrap || a.Continuation != b.Continuation || len(a.Cells) != len(b.Cells) {
		return false
	}
	return len(a.Cells) == 0 || &a.Cells[0] == &b.Cells[0] || slices.Equal(a.Cells, b.Cells)
}

// Try the stationary row and the last successful scroll displacement first.
// Exact equality includes spacer cells, styles and line joining flags. Bound
// the search even if a program redraws the whole screen on every update.
func (c *frameCache) lookup(i int, row emulator.Row, shift int) (json.RawMessage, int) {
	for _, offset := range [...]int{0, shift, 1, -1, 2, -2, 3, -3, 4, -4} {
		j := i + offset
		if j < 0 || j >= len(c.rows) {
			continue
		}
		prev := c.rows[j]
		if prev.wire != nil && sameFrameRow(prev.row, row) {
			return prev.wire, offset
		}
	}
	return nil, 0
}
