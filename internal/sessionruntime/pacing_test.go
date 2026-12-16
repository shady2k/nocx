package sessionruntime

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestHiddenScreenPublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := realRuntime(t)
		c := s.Consumers().Attach()
		write := func(text string) {
			t.Helper()
			if err := s.Ingest([]byte(text)); err != nil {
				t.Fatal(err)
			}
		}
		want := func(text string) {
			t.Helper()
			frames := c.Take()
			if text == "" && len(frames) == 0 {
				return
			}
			if text == "" || len(frames) != 1 || frames[0].Revision != s.Revision() ||
				!strings.Contains(decodeTallyFrame(t, frames[0].Bytes).text, text) {
				t.Fatalf("want one current frame containing %q (empty means none), got %d", text, len(frames))
			}
		}
		if err := s.SetScreenVisible(false); err != nil {
			t.Fatal(err)
		}
		write("a")
		want("a")
		write("b")
		time.Sleep(199 * time.Millisecond)
		write("c")
		want("")
		time.Sleep(time.Millisecond)
		synctest.Wait()
		want("abc")
		write("d")
		if err := s.Resend(); err != nil {
			t.Fatal(err)
		}
		want("abcd")
		write("e")
		write("\x1b]133;B\x07")
		want("abcde")
		if effects := c.Effects(); len(effects) != 1 || effects[0].ScreenRevision != uint64(s.Revision()) {
			t.Fatalf("prompt not paired with the published revision: %+v", effects)
		}
		write("f")
		if _, err := s.CommitGeometry(harnessGeometry(90, 25)); err != nil {
			t.Fatal(err)
		}
		want("abcdef")
		write("g")
		if err := s.SetScreenVisible(true); err != nil {
			t.Fatal(err)
		}
		want("abcdefg")
		write("h")
		want("abcdefgh")
		time.Sleep(time.Second)
		synctest.Wait()
		want("")
		if err := s.SetScreenVisible(false); err != nil {
			t.Fatal(err)
		}
		write("i")
		want("abcdefghi")
		write("j")
		if err := s.Fail("exited"); err != nil {
			t.Fatal(err)
		}
		if frames := c.Take(); len(frames) != 1 || !strings.Contains(decodeTallyFrame(t, frames[0].Bytes).text, "abcdefghij") {
			t.Fatal("exit lost the final pending write")
		}
	})
}

func TestHiddenScreenMetadataAndCompletedRedrawAreUrgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := realRuntime(t)
		c := s.Consumers().Attach()
		if err := s.SetScreenVisible(false); err != nil {
			t.Fatal(err)
		}
		for _, output := range []string{"ready", "\x1b]2;title\x07", "\x1b]7;file:///work\x07", "\x1b[?2026hpartial", " redrawn\x1b[?2026l"} {
			if err := s.Ingest([]byte(output)); err != nil {
				t.Fatal(err)
			}
			frames := c.Take()
			if strings.HasSuffix(output, "partial") {
				if len(frames) != 0 {
					t.Fatal("published an incomplete synchronized redraw")
				}
				continue
			}
			if len(frames) != 1 || frames[0].Revision != s.Revision() {
				t.Fatalf("expected the current frame immediately after %q, got %d", output, len(frames))
			}
		}
	})
}

func TestHiddenDeadlineCannotExposeAHalfDrawnScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := realRuntime(t, holdBoundOf(time.Hour))
		c := s.Attach()
		if err := s.SetScreenVisible(false); err != nil {
			t.Fatal(err)
		}
		for _, part := range []string{"first", "queued", "\x1b[?2026hhalf"} {
			if err := s.Ingest([]byte(part)); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if err := s.SetScreenVisible(true); err != nil {
			t.Fatal(err)
		}
		if frames := c.Take(); len(frames) != 1 || strings.Contains(decodeTallyFrame(t, frames[0].Bytes).text, "half") {
			t.Fatal("the hidden timer or reveal broke a synchronized output hold")
		}
		if err := s.Ingest([]byte("done\x1b[?2026l")); err != nil {
			t.Fatal(err)
		}
		if frames := c.Take(); len(frames) != 1 || !strings.Contains(decodeTallyFrame(t, frames[0].Bytes).text, "firstqueuedhalfdone") {
			t.Fatal("missing finished redraw on release")
		}
	})
}

func TestRevealCancelsPacingWhenTheScreenCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var screen *unreadableLastRow
		s, _, _ := realRuntime(t, func(cfg *Config) {
			screen = &unreadableLastRow{Terminal: cfg.Emulator}
			cfg.Emulator = screen
		})
		c := s.Consumers().Attach()
		if err := s.SetScreenVisible(false); err != nil {
			t.Fatal(err)
		}
		if err := s.Ingest([]byte("first")); err != nil {
			t.Fatal(err)
		}
		if len(c.Take()) != 1 {
			t.Fatal("first hidden frame was not published")
		}
		if err := s.Ingest([]byte(" update")); err != nil {
			t.Fatal(err)
		}
		if len(c.Take()) != 0 {
			t.Fatal("the second hidden frame was not deferred")
		}

		screen.fail = true
		if err := s.SetScreenVisible(true); err != nil {
			t.Fatal(err)
		}
		if len(c.Take()) != 0 {
			t.Fatal("reveal published an unreadable screen")
		}
		screen.fail = false
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		if len(c.Take()) != 0 {
			t.Fatal("the old hidden deadline published a frame after reveal")
		}
		if err := s.Ingest([]byte(" visible")); err != nil {
			t.Fatal(err)
		}
		if frames := c.Take(); len(frames) != 1 || frames[0].Revision != s.Revision() {
			t.Fatal("visible output did not publish the current frame immediately")
		}
	})
}
