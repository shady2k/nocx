package sessionruntime

import (
	"bytes"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/emulator"
)

func TestFrameCachePreservesFullSnapshots(t *testing.T) {
	var c frameCache
	var first, original []byte
	for i := range 14 {
		s := denseSnapshot(120, 40)
		s.Revision = Revision(i + 1)
		s.BaseRow = uint64(i)
		s.Cursor.X = i
		switch i {
		case 1, 2:
			s.Rows = append(s.Rows[i:], s.Rows[:i]...)
		case 3:
			s.Rows[0].Cells[0].Style.Attributes ^= emulator.AttrInverse
		case 4:
			s.Rows[1].Wrap = true
			s.Rows[2].Continuation = true
		case 5:
			s.Rows[0].Cells[0].Grapheme = "<\u2028&"
		case 6:
			s.Identity.AltScreen = true
			s.Identity.BufferInstance++
		case 7:
			s = denseSnapshot(80, 24)
		case 8:
			s.Rows = nil
		case 9:
			s.BaseRow = MaxScreenRowOffset
		}
		want, e := EncodeFrame(s)
		got, err := c.encode(s)
		if (err == nil) != (e == nil) || errors.Is(err, ErrNoScreen) != errors.Is(e, ErrNoScreen) || !bytes.Equal(got, want) {
			t.Fatalf("snapshot %d: got %v, want %v or byte-identical frame", i, err, e)
		}
		if i == 0 {
			first, original = got, want
		}
	}
	if !bytes.Equal(first, original) {
		t.Fatal("subsequent publications changed a retained frame")
	}
}

func BenchmarkScrollingFrame(b *testing.B) {
	s := denseSnapshot(175, 47)
	for _, name := range []string{"full", "cached"} {
		b.Run(name, func(b *testing.B) {
			var c frameCache
			b.ReportAllocs()
			for b.Loop() {
				s.Revision++
				top := s.Rows[0]
				copy(s.Rows, s.Rows[1:])
				s.Rows[len(s.Rows)-1] = top
				var err error
				if name == "full" {
					_, err = EncodeFrame(s)
				} else {
					_, err = c.encode(s)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
