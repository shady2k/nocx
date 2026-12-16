package sessionruntime

import (
	"bytes"
	"testing"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
)

func TestLargeScreenReusesRowsWithinBudget(t *testing.T) {
	var cache frameCache
	s := denseSnapshot(320, 90)
	var previous []byte
	for i := range 6 {
		s.Revision++
		if i > 1 {
			top := s.Rows[0]
			copy(s.Rows, s.Rows[1:])
			s.Rows[len(s.Rows)-1] = top
		}
		y := len(s.Rows) - 1
		s.Rows[y].Cells = append([]emulator.Cell(nil), s.Rows[y].Cells...)
		s.Rows[y].Cells[0].Grapheme = string(rune('a' + i))
		want, err := EncodeFrame(s)
		if err != nil {
			t.Fatal(err)
		}
		got, err := cache.encode(s)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("revision %d: large frame differs: %v", i, err)
		}
		cost := int64(cap(cache.rows)) * int64(unsafe.Sizeof(cachedFrameRow{}))
		for _, r := range cache.rows {
			cost += RawRowBytes(r.row) + int64(cap(r.wire))
		}
		if cost > maxFrameCacheBytes || len(cache.rows) == 0 || len(cache.rows[0].wire) == 0 {
			t.Fatalf("revision %d: no bounded reuse: %d bytes, %d slots", i, cost, len(cache.rows))
		}
		if i == 1 && &previous[0] != &cache.rows[0].wire[0] {
			t.Fatal("unchanged first row was re-encoded")
		}
		previous = cache.rows[0].wire
	}
}

func TestLargeScreenRecoversAfterFullRedraw(t *testing.T) {
	var c frameCache
	s := denseSnapshot(320, 90)
	for i := range 4 {
		if i == 1 {
			s = denseSnapshot(320, 90)
			for _, row := range s.Rows {
				row.Cells[0].Grapheme = "!"
			}
		}
		s.Revision = Revision(i + 1)
		got, err := c.encode(s)
		want, fullErr := EncodeFrame(s)
		if err != nil || fullErr != nil || !bytes.Equal(got, want) {
			t.Fatalf("revision %d: redraw differs: %v, %v", i, err, fullErr)
		}
		if i >= 2 && (len(c.rows) == 0 || c.rows[0].wire == nil) {
			t.Fatal("stable screen never resumed caching")
		}
	}
}

func BenchmarkLargeFrame(b *testing.B) {
	for _, name := range []string{"cursor", "redraw"} {
		b.Run(name, func(b *testing.B) {
			a, z := denseSnapshot(320, 90), denseSnapshot(320, 90)
			if name == "redraw" {
				for _, row := range z.Rows {
					row.Cells[0].Grapheme = "!"
				}
			}
			var c frameCache
			b.ReportAllocs()
			for b.Loop() {
				a, z = z, a
				a.Revision++
				a.Cursor.X = int(a.Revision % 320)
				if _, err := c.encode(a); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
