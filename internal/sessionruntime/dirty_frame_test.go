package sessionruntime

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/emulator"
)

// Exercise combinations of edits across input boundaries. The independent
// full read is the oracle; no particular pattern of dirty bits is required.
func TestIncrementalPublicationAcrossMixedEdits(t *testing.T) {
	s := obsSession(t, harnessGeometry(24, 9))
	edits := []string{
		"abc", "界", "🙂", "\u0301", "\r\n", "\t", "\b", "\x1bM",
		"\x1b[?1049h", "\x1b[?1049l", "\x1b[2J", "\x1b[1J", "\x1b[K",
		"\x1b[2;4H", "\x1b[5;24H", "\x1b[2L", "\x1b[2M", "\x1b[4S",
		"\x1b[2T", "\x1b[2@", "\x1b[3P", "\x1b[3X", "\x1b[2;6r",
		"\x1b[r", "\x1b[4;38;2;99;32;200m", "\x1b[42m", "\x1b[0m",
		"\x1b[?7h", "\x1b[?7l", strings.Repeat("abc界", 12),
	}
	rng := rand.New(rand.NewPCG(42, 93)) //nolint:gosec // deterministic test schedule
	for i := range 512 {
		var input strings.Builder
		for range 1 + rng.IntN(5) {
			input.WriteString(edits[rng.IntN(len(edits))])
		}
		if err := s.Ingest([]byte(input.String())); err != nil {
			t.Fatal(err)
		}
		want, err := EncodeFrame(s.Snapshot())
		if err != nil || s.latest == nil || !bytes.Equal(want, s.latest.bytes) {
			t.Fatalf("edit %d (%q): stale publication: %v", i, input.String(), err)
		}
	}
}

func TestIncrementalPublicationMatchesIndependentRead(t *testing.T) {
	s := obsSession(t, harnessGeometry(120, 40))
	check := func() {
		t.Helper()
		snap := s.Snapshot()
		want, err := EncodeFrame(snap)
		if err != nil || s.latest == nil || !bytes.Equal(want, s.latest.bytes) {
			t.Fatalf("revision %d: publication differs from a fresh read: %v", snap.Revision, err)
		}
		// A public snapshot must not own the publisher's reusable rows.
		clear(snap.Rows[0].Cells)
	}
	write := func(text string) {
		t.Helper()
		if err := s.Ingest([]byte(text)); err != nil {
			t.Fatal(err)
		}
		check()
	}
	write("top\r\n" + strings.Repeat("line\r\n", 25))
	write("\x1b[15;3Hhello")
	if len(s.frameRows.rows) != 40 {
		t.Fatal("expected a cached 40-line screen")
	}
	old := s.frameRows.rows[0].row.Cells
	write("\x1b[15;3H\x1b[32me\u0301界🙂\x1b[0m")
	if &old[0] != &s.frameRows.rows[0].row.Cells[0] {
		t.Error("unchanged top line was rebuilt during a single-line update")
	}
	for _, text := range []string{
		// A combining suffix can arrive in the next PTY read.
		"e\u0301", "\u0301", "\x1b[15;9H\u0300",
		// Clear a wrapped line whose wide glyph left a spacer above.
		"\x1b[4;120H界", "\x1b[5;1H\x1b[2K", "\x1b[4;120HX",
		"\x1b[12;4H", "\x1b[44m\x1b[2K\x1b[0m", "\x1b[2;20r\x1b[20;1H\n",
		"\x1b[4;1H\x1b[3L", "\x1b[2M", "\x1b[r", strings.Repeat("scroll\r\n", 55),
		"\x1b[?1049hfullscreen", "\x1b[?1049l", "\x1b[?1049hnew\x1b[?1049l",
		"\x1b[?2026hheld\x1b[?2026l", "\x1b[2J", strings.Repeat("W", 241), "\x1bc",
	} {
		write(text)
	}
	for _, g := range []Geometry{harnessGeometry(40, 12), harnessGeometry(200, 50), harnessGeometry(320, 90)} {
		if _, err := s.CommitGeometry(g); err != nil {
			t.Fatal(err)
		}
		check()
		write("after resize")
	}
}

func TestFrameTrackerSkippedSampleForcesFreshRead(t *testing.T) {
	s := obsSession(t, harnessGeometry(80, 24))
	for _, text := range []string{"first", "\rsecond", "\rthird"} {
		if err := s.Ingest([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	tracker, ok := s.emulator.(frameChangeTracker)
	if !ok || s.frameRows.damageSequence == 0 {
		t.Fatal("real terminal did not establish a damage baseline")
	}
	// Simulate a second reader consuming an update after publication.
	if _, err := s.emulator.Ingest([]byte("\x1b[2;1Hbetween")); err != nil {
		t.Fatal(err)
	}
	tracker.UnchangedFrameRows(s.frameRows.damageSequence)
	if err := s.Ingest([]byte("\x1b[3;1Hafter")); err != nil {
		t.Fatal(err)
	}
	want, err := EncodeFrame(s.Snapshot())
	if err != nil || !bytes.Equal(want, s.latest.bytes) {
		t.Fatalf("a skipped sample left stale cells in the published frame: %v", err)
	}
}

func TestScrollReusesOnlyIdenticalPublishedRows(t *testing.T) {
	s := obsSession(t, harnessGeometry(24, 6))
	write := func(text string) {
		t.Helper()
		if err := s.Ingest([]byte(text)); err != nil {
			t.Fatal(err)
		}
		want, err := EncodeFrame(s.Snapshot())
		if err != nil || s.latest == nil || !bytes.Equal(want, s.latest.bytes) {
			t.Fatalf("published frame differs from independent read after %q: %v", text, err)
		}
	}
	write("one\r\ntwo\r\n\x1b[32m界e\u0301\x1b[0m\r\nfour\r\nfive\r\nsix")
	write("\r")
	before := s.frameRows.rows
	// Move two lines, then restyle a moved line without changing its text.
	write("\nseven\r\neight\x1b[2;1H\x1b[31mfour\x1b[0m")
	for _, i := range []int{0, 2} {
		if &s.frameRows.rows[i].row.Cells[0] != &before[i+2].row.Cells[0] {
			t.Fatalf("unchanged line %d allocated fresh cells after scrolling", i)
		}
	}
	write("\x1b[6;1H\nnine")
}

func BenchmarkActiveUpdates(b *testing.B) {
	for _, tc := range []struct {
		name  string
		input [2]string
	}{
		{"cursor", [2]string{"\x1b[4;5H", "\x1b[3;4H"}},
		{"line", [2]string{"\x1b[21;1Hdone", "\x1b[21;1Hbusy"}},
		{"scroll", [2]string{"\x1b[40;1Hnext\r\n", "more\r\n"}},
		{"redraw", [2]string{"\x1b[H" + strings.Repeat("A", 4800), "\x1b[H" + strings.Repeat("B", 4800)}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s, _, stop, err := newIngestWindowSession()
			if err != nil {
				b.Fatal(err)
			}
			defer stop()
			if err := s.Ingest([]byte(strings.Repeat("\x1b[32mhello\x1b[0m\r\n", 39))); err != nil {
				b.Fatal(err)
			}
			inputs := [2][]byte{[]byte(tc.input[0]), []byte(tc.input[1])}
			i := 0
			b.ReportAllocs()
			for b.Loop() {
				if err := s.Ingest(inputs[i]); err != nil {
					b.Fatal(err)
				}
				i ^= 1
			}
		})
	}
}

// failedPublicationTerminal consumes a real Ghostty sample, then fails one
// boundary read. Restrict the fault to the publication that took the sample.
type failedPublicationTerminal struct {
	emulator.Terminal
	frameChangeTracker
	failNextSample bool
	failBoundary   bool
	samples        int
}

func (t *failedPublicationTerminal) UnchangedFrameRows(previous uint64) (uint64, []bool) {
	t.samples++
	sequence, clean := t.frameChangeTracker.UnchangedFrameRows(previous)
	t.failBoundary = t.failNextSample
	t.failNextSample = false
	return sequence, clean
}

func (t *failedPublicationTerminal) ReportedRowsOnScreen() (int, error) {
	if t.failBoundary {
		t.failBoundary = false
		return 0, errors.New("test: active screen boundary unavailable")
	}
	return t.Terminal.ReportedRowsOnScreen()
}

func TestPublicationAndReconnectRecoverRowsFromSkippedFrame(t *testing.T) {
	s := obsSession(t, harnessGeometry(80, 24))
	term := observePublicationDamage(t, s)

	client := s.Consumers().Attach()
	ingest := func(input string) {
		t.Helper()
		if err := s.Ingest([]byte(input)); err != nil {
			t.Fatal(err)
		}
	}
	ingest("first")
	ingest("\x1b[1;1Hbefore")
	client.Take()

	term.failNextSample = true
	ingest("\x1b[2;1Hbetween")
	if term.failNextSample || term.failBoundary {
		t.Fatal("the boundary fault did not run after sampling")
	}
	if got := client.Take(); len(got) != 0 {
		t.Fatalf("received %d frames while the screen boundary was unreadable", len(got))
	}
	if s.frameRows.damageSequence != 0 {
		t.Error("a skipped publication left a Ghostty sample eligible for reuse")
	}

	ingest("\x1b[3;1Hafter")
	snapshot := s.Snapshot()
	if !bytes.Contains(snapshot.Screen, []byte("between")) {
		t.Fatal("independent screen read did not contain the skipped update")
	}
	want, err := EncodeFrame(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	check := func(client Consumer, action string) {
		t.Helper()
		frames := client.Take()
		if len(frames) != 1 {
			t.Fatalf("%s: got %d frames, want one", action, len(frames))
		}
		if !bytes.Equal(want, frames[0].Bytes) {
			t.Fatalf("%s: published frame differs from independent full read", action)
		}
	}
	check(client, "publication after the failed read")
	s.Consumers().Detach(client)
	reconnected := s.Consumers().Attach()
	check(reconnected, "reconnect")
	if err := s.Consumers().Resend(); err != nil {
		t.Fatal(err)
	}
	check(reconnected, "resend")
}

func TestLargePublishedScreenMatchesFullReadWithoutNativeTracking(t *testing.T) {
	s := obsSession(t, harnessGeometry(320, 90))
	term := observePublicationDamage(t, s)
	client := s.Consumers().Attach()
	for _, input := range []string{"top", "\x1b[90;1Hbottom", "\x1b[89;1H界", "\u0301", "\r\nscroll", "\r\nagain"} {
		if err := s.Ingest([]byte(input)); err != nil {
			t.Fatal(err)
		}
		got := client.Take()
		want, err := EncodeFrame(s.Snapshot())
		if err != nil || len(got) != 1 || !bytes.Equal(got[0].Bytes, want) {
			t.Fatalf("large screen after %q differs from the independent read: %v", input, err)
		}
	}
	if !s.frameRows.partial {
		t.Fatal("large screen did not exercise the partial cache")
	}
	if term.samples != 0 {
		t.Fatalf("partial cache sampled a native copy of the entire screen %d times", term.samples)
	}
}

func observePublicationDamage(t *testing.T, s *Session) *failedPublicationTerminal {
	t.Helper()
	tracker, ok := s.emulator.(frameChangeTracker)
	if !ok {
		t.Fatal("real terminal does not support frame damage")
	}
	term := &failedPublicationTerminal{Terminal: s.emulator, frameChangeTracker: tracker}
	s.emulator = term
	return term
}
