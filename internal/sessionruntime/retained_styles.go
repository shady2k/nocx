package sessionruntime

import (
	"encoding/binary"

	"github.com/shady2k/nocx/internal/emulator"
)

// Private, immutable storage, read only from appendRetainedRun, never from
// a peer or disk. Three two-bit ColorKinds select zero, one or three bytes
// each. Unit lengths and undecorated cells need no additional fields.
const (
	explicitLength = 1 << 6
	decoratedRun   = 1 << 7
)

func appendRetainedColor(b []byte, c emulator.Color) []byte {
	switch c.Kind {
	case emulator.ColorRGB:
		return append(b, c.RGB.R, c.RGB.G, c.RGB.B)
	case emulator.ColorPalette:
		return append(b, c.Palette)
	}
	return b
}

func appendRetainedRun(b []byte, s emulator.Style, n int) []byte {
	tag := byte(s.Foreground.Kind) | byte(s.Background.Kind)<<2 | byte(s.UnderlineColor.Kind)<<4
	if n != 1 {
		tag |= explicitLength
	}
	if s.Attributes != 0 || s.Underline != 0 {
		tag |= decoratedRun
	}
	b = append(b, tag)
	b = appendRetainedColor(b, s.Foreground)
	b = appendRetainedColor(b, s.Background)
	b = appendRetainedColor(b, s.UnderlineColor)
	if tag&decoratedRun != 0 {
		b = binary.LittleEndian.AppendUint16(b, uint16(s.Attributes))
		b = append(b, byte(s.Underline))
	}
	if n != 1 {
		b = binary.AppendUvarint(b, uint64(n)) //nolint:gosec // nonempty run
	}
	return b
}

func readRetainedColor(b []byte, kind byte) (emulator.Color, []byte) {
	switch emulator.ColorKind(kind & 3) {
	case emulator.ColorRGB:
		return emulator.Color{Kind: emulator.ColorRGB, RGB: emulator.RGB{R: b[0], G: b[1], B: b[2]}}, b[3:]
	case emulator.ColorPalette:
		return emulator.Color{Kind: emulator.ColorPalette, Palette: b[0]}, b[1:]
	}
	return emulator.Color{}, b
}

func readRetainedRun(b []byte) (s emulator.Style, n int, rest []byte) {
	tag := b[0]
	b = b[1:]
	s.Foreground, b = readRetainedColor(b, tag)
	s.Background, b = readRetainedColor(b, tag>>2)
	s.UnderlineColor, b = readRetainedColor(b, tag>>4)
	if tag&decoratedRun != 0 {
		s.Attributes = emulator.Attributes(binary.LittleEndian.Uint16(b))
		s.Underline = emulator.Underline(b[2])
		b = b[3:]
	}
	n = 1
	if tag&explicitLength != 0 {
		v, k := binary.Uvarint(b)
		n = int(v) //nolint:gosec // encoded from a positive int
		b = b[k:]
	}
	return s, n, b
}

// frameRow expands private retained storage into the same DTO as a live row.
func (p *packedRow) frameRow(scratch []byte) (frameRow, []byte) {
	row := frameRow{Text: p.text, Wrap: p.wrap, Continuation: p.continuation}
	if p.markCount == 0 && p.runCount == 0 {
		row.Runs = p.data
		return row, scratch
	}
	if p.runCount != 0 {
		start := len(scratch)
		scratch = append(scratch, '[')
		runs := p.data[:p.runBytes]
		for len(runs) > 0 {
			style, length, tail := readRetainedRun(runs)
			scratch = appendStyleRun(scratch, style, length)
			runs = tail
			if len(runs) > 0 {
				scratch = append(scratch, ',')
			}
		}
		scratch = append(scratch, ']')
		row.Runs = scratch[start:]
	}
	if p.markCount != 0 {
		row.Marks = make([][3]int, p.markCount)
		var pos uint64
		marks := p.data[p.runBytes:]
		for i := range row.Marks {
			delta, n := binary.Uvarint(marks)
			pos += delta
			marks = marks[n:]
			count, n := binary.Uvarint(marks)
			row.Marks[i] = [3]int{int(pos), int(count), int(marks[n])} //nolint:gosec // encoded from int positions and counts
			marks = marks[n+1:]
		}
	}
	return row, scratch
}
