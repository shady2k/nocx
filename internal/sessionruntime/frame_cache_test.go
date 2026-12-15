package sessionruntime

import (
	"bytes"
	"errors"
	"strings"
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
		if i == 2 {
			title := "new title <&>  "
			s.Title = &title
			s.Cwd = &CwdReport{Host: "local", Path: "/tmp/<é>"}
			s.Modes.BracketedPaste = true
			s.Modes.MouseTracking = true
			s.Modes.PointerShape = "pointer"
			s.Cursor.Visible = true
		}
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

func TestPublishedFrameSurvivesReflowAndBufferSwitch(t *testing.T) {
	s := obsSession(t, harnessGeometry(20, 4))
	check := func() {
		t.Helper()
		want, err := EncodeFrame(s.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.latest == nil || !bytes.Equal(s.latest.bytes, want) {
			t.Fatalf("the published frame differs from the full snapshot after geometry or buffer change")
		}
	}
	ingest := func(input string) {
		t.Helper()
		if err := s.Ingest([]byte(input)); err != nil {
			t.Fatal(err)
		}
		check()
	}
	ingest("\x1b]2;title<&>界\x07" + strings.Repeat("e\u0301界<&>", 12))
	if _, err := s.CommitGeometry(harnessGeometry(12, 5)); err != nil {
		t.Fatal(err)
	}
	check()
	ingest("\x1b[?1049h\x1b[?2004h\x1b[38;2;1;2;3malternate界")
	ingest("\x1b[?1049l")
}

func TestFrameCacheKeepsAtMostOneBoundedRectangle(t *testing.T) {
	var c frameCache
	s := denseSnapshot(80, 24)
	if _, err := c.encode(s); err != nil || len(c.rows) != len(s.Rows) {
		t.Fatalf("ordinary screen was not cached: %v", err)
	}
	wire := c.rows[0].wire
	for _, change := range []func(*Snapshot){
		func(s *Snapshot) { s.Geometry.Revision++ },
		func(s *Snapshot) { s.Identity.BufferInstance++ },
		func(s *Snapshot) { s.Identity.AltScreen = true },
	} {
		change(&s)
		if _, err := c.encode(s); err != nil || len(c.rows) != len(s.Rows) {
			t.Fatalf("changed rectangle was not cached: %v", err)
		}
		if &c.rows[0].wire[0] == &wire[0] {
			t.Fatal("a geometry or buffer change reused the old rectangle")
		}
		wire = c.rows[0].wire
	}

	// XML-sensitive text expands during JSON escaping, so the full cost
	// only becomes known after encoding.
	s.Rows = append([]emulator.Row(nil), s.Rows...)
	s.Rows[0].Cells = append([]emulator.Cell(nil), s.Rows[0].Cells...)
	s.Rows[0].Cells[0].Grapheme = strings.Repeat("<", maxFrameCacheBytes/5)
	s.Rows[0].Cells[0].HasText = true
	want, err := EncodeFrame(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.encode(s)
	if err != nil || !bytes.Equal(got, want) || len(c.rows) != 0 {
		t.Fatalf("oversized frame changed or was held in the cache: %v", err)
	}
}

func BenchmarkFrameCacheMiss(b *testing.B) {
	s := denseSnapshot(175, 47)
	b.ReportAllocs()
	for b.Loop() {
		var c frameCache
		if _, err := c.encode(s); err != nil {
			b.Fatal(err)
		}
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
