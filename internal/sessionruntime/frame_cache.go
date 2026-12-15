package sessionruntime

import (
	"bytes"
	"encoding/json"
	"slices"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
)

// The publish path owns its copied emulator rows. Keep only the previous
// rectangle, under Session.mu. Serialized rows never point into a published
// frame: a single unmoving status bar must not pin an old full document.
type frameCache struct {
	rows      []cachedFrameRow
	geometry  GeometryCommit
	buffer    uint64
	alternate bool
}

type cachedFrameRow struct {
	row  emulator.Row
	wire []byte
}

// Bound extra retained storage per session, including cells, graphemes and
// the encoded rows. Larger screens still use the ordinary full encoder.
const maxFrameCacheBytes = 1 << 20

func (c *frameCache) encode(s Snapshot) ([]byte, error) {
	rows := s.Rows
	cost := int64(len(rows)) * int64(unsafe.Sizeof(cachedFrameRow{}))
	for _, row := range rows {
		cost += RawRowBytes(row)
		if cost > maxFrameCacheBytes {
			*c = frameCache{}
			return EncodeFrame(s)
		}
	}
	if len(rows) == 0 {
		*c = frameCache{}
		return EncodeFrame(s)
	}

	// Let the canonical encoder validate the geometry and emit all live
	// metadata on every revision. Only the final rows array is replaceable.
	s.Rows = rows[:0]
	header, err := EncodeFrame(s)
	if err != nil {
		return nil, err
	}
	prefix, ok := bytes.CutSuffix(header, []byte(`"rows":[]}`))
	if !ok {
		s.Rows = rows
		*c = frameCache{}
		return EncodeFrame(s)
	}
	if c.geometry != s.Geometry || c.buffer != s.Identity.BufferInstance || c.alternate != s.Identity.AltScreen {
		*c = frameCache{}
	}
	next := make([]cachedFrameRow, len(rows))
	var scratch []byte
	shift := 0
	size := len(header)
	for i, row := range rows {
		wire, offset := c.lookup(i, row, shift)
		if wire == nil {
			var v frameRow
			v, scratch = encodeRow(row, scratch[:0])
			wire, err = json.Marshal(v)
			if err != nil {
				return nil, err
			}
		} else if offset != 0 {
			shift = offset
		}
		next[i] = cachedFrameRow{row: row, wire: wire}
		size += 1 + len(wire)
		cost += int64(cap(wire))
	}
	out := make([]byte, 0, size)
	out = append(out, prefix...)
	out = append(out, `"rows":[`...)
	for i, row := range next {
		if i != 0 {
			out = append(out, ',')
		}
		out = append(out, row.wire...)
	}
	if cost <= maxFrameCacheBytes {
		*c = frameCache{rows: next, geometry: s.Geometry, buffer: s.Identity.BufferInstance, alternate: s.Identity.AltScreen}
	} else {
		*c = frameCache{}
	}
	return append(out, ']', '}'), nil
}

// Try the stationary row and the last successful scroll displacement first.
// Exact equality includes spacer cells, styles and line joining flags. Bound
// the search even if a program redraws the whole screen on every update.
func (c *frameCache) lookup(i int, row emulator.Row, shift int) ([]byte, int) {
	for _, offset := range [...]int{0, shift, 1, -1, 2, -2, 3, -3, 4, -4} {
		j := i + offset
		if j < 0 || j >= len(c.rows) {
			continue
		}
		prev := c.rows[j]
		if prev.row.Wrap == row.Wrap && prev.row.Continuation == row.Continuation && slices.Equal(prev.row.Cells, row.Cells) {
			return prev.wire, offset
		}
	}
	return nil, 0
}
