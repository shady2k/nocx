package sessionruntime

import (
	"encoding/binary"
	"encoding/json"
	"strconv"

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

func appendWireRuns(dst, b []byte) []byte {
	dst = append(dst, '[')
	for len(b) > 0 {
		s, n, tail := readRetainedRun(b)
		dst = appendStyleRun(dst, s, n)
		b = tail
		if len(b) > 0 {
			dst = append(dst, ',')
		}
	}
	return append(dst, ']')
}

func appendWireMarks(dst, marks []byte) []byte {
	dst = append(dst, '[')
	var pos uint64
	for len(marks) > 0 {
		delta, n := binary.Uvarint(marks)
		pos += delta
		marks = marks[n:]
		count, n := binary.Uvarint(marks)
		dst = append(dst, '[')
		dst = strconv.AppendUint(dst, pos, 10)
		dst = append(dst, ',')
		dst = strconv.AppendUint(dst, count, 10)
		dst = append(dst, ',')
		dst = strconv.AppendUint(dst, uint64(marks[n]), 10)
		dst = append(dst, ']')
		marks = marks[n+1:]
		if len(marks) > 0 {
			dst = append(dst, ',')
		}
	}
	return append(dst, ']')
}

// Expand straight into the batch, in frameRow field order. Marshal text
// with the wire encoder so control characters and HTML escape identically.
func (p *packedRow) appendWireRow(dst []byte) ([]byte, error) {
	text, err := json.Marshal(p.text)
	if err != nil {
		return nil, err
	}
	dst = append(dst, `{"text":`...)
	dst = append(dst, text...)
	if p.runBytes < len(p.data) {
		dst = append(dst, `,"marks":`...)
		dst = appendWireMarks(dst, p.data[p.runBytes:])
	}
	if p.runCount != 0 {
		dst = append(dst, `,"runs":`...)
		dst = appendWireRuns(dst, p.data[:p.runBytes])
	}
	if p.wrap {
		dst = append(dst, `,"wrap":true`...)
	}
	if p.continuation {
		dst = append(dst, `,"continuation":true`...)
	}
	return append(dst, '}'), nil
}

func encodeCompactBatch(rows []CompactRow) ([]byte, error) {
	// Estimate space for dense RGB runs and short decimal mark triples.
	// The estimate only sizes temporary output; append handles longer fields.
	size := 2
	for _, r := range rows {
		if p := r.packed; p != nil {
			size += len(p.text) + p.runCount*40 + 64 + (len(p.data)-p.runBytes)*5
		}
	}
	dst := make([]byte, 1, size)
	dst[0] = '['
	var scratch []byte
	for i, r := range rows {
		if i > 0 {
			dst = append(dst, ',')
		}
		if r.packed != nil && r.packed.compact() {
			var err error
			dst, err = r.packed.appendWireRow(dst)
			if err != nil {
				return nil, err
			}
			continue
		}
		var v frameRow
		if r.packed == nil {
			v, scratch = encodeRow(r.raw, scratch[:0])
		} else {
			v = r.packed.simpleRow()
		}
		data, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		dst = append(dst, data...)
	}
	return append(dst, ']'), nil
}
