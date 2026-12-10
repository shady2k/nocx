package serverpanel

// WHERE A CHILD'S OWN DIAGNOSTICS GO, and why they cannot be unbounded
// (ALX-3419). The child is a separately built component: its stderr used to be
// dropped (`cmd.Stderr = nil`), so the one process that could explain a panel
// that would not draw wrote to /dev/null — and a live blank-Services report
// arrived with an empty log to explain it.
//
// This file asserts the reading half of that fix, which needs no child: lines
// arrive split across writes, a line that never ends still reaches the log, and
// a component that talks forever cannot evict the log's history.

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/log/logtest"
)

// attrIs reads one bound attribute off a record: the component's own words
// travel as `line`, which is what a reader of nocx.log sees.
func attrIs(r logtest.Record, key, want string) bool {
	for _, a := range r.Attrs {
		if a.Key == key {
			return a.Value.String() == want
		}
	}
	return false
}

func TestComponentOutputForwardsLinesSplitAcrossWrites(t *testing.T) {
	t.Parallel()
	ctx, _ := logtest.New(t)
	out := &componentOutput{ctx: ctx}
	for _, chunk := range []string{"panel: ", "starting the bridge\npanel: list", "ening\n"} {
		if _, err := out.Write([]byte(chunk)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	// The two lines a person would read, in the order the component wrote them:
	// a line is a line because of its newline, not because of a write boundary.
	if !logtest.WaitFor(ctx, 5*time.Second, func(r logtest.Record) bool {
		return r.Message == "server panel: component output" && r.Level == slog.LevelInfo &&
			attrIs(r, "line", "panel: listening")
	}) {
		t.Fatal("a line split across two writes never reached the log")
	}
}

// A child that prints no newline and then dies must still be readable: its last
// line is flushed on Close, which is the difference between "the component said
// nothing" and "the component died mid-line".
func TestComponentOutputFlushesALineWithoutItsNewline(t *testing.T) {
	t.Parallel()
	ctx, _ := logtest.New(t)
	out := &componentOutput{ctx: ctx}
	if _, err := out.Write([]byte("no trailing newline")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if !logtest.WaitFor(ctx, 5*time.Second, func(r logtest.Record) bool {
		return attrIs(r, "line", "no trailing newline")
	}) {
		t.Fatal("the last line without a newline was lost")
	}
}

// THE BOUND. A component that writes a line per millisecond would otherwise fill
// the log file until its ceiling evicted the history somebody is reading.
func TestComponentOutputStopsAtTheLineCap(t *testing.T) {
	t.Parallel()
	ctx, _ := logtest.New(t)
	out := &componentOutput{ctx: ctx}
	for i := 0; i < componentLinesCap+50; i++ {
		if _, err := out.Write([]byte("line\n")); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if out.lines != componentLinesCap {
		t.Fatalf("forwarded %d lines, want the cap %d", out.lines, componentLinesCap)
	}
	if !out.suppressed {
		t.Fatal("past the cap the component must be silenced, and it was not")
	}
	// The silence is SAID, so a reader of the log knows the component kept
	// talking rather than that it stopped.
	if !logtest.WaitFor(ctx, 5*time.Second, func(r logtest.Record) bool {
		return r.Message == "server panel: the component is still talking and its further output is not logged"
	}) {
		t.Fatal("the component was silenced without a word in the log")
	}
}

// A single line longer than the bound is cut, not buffered forever: the writer
// holds an unterminated line until its newline arrives, and a component can
// print megabytes of one.
func TestComponentOutputCutsAVeryLongLine(t *testing.T) {
	t.Parallel()
	ctx, _ := logtest.New(t)
	out := &componentOutput{ctx: ctx}
	if _, err := out.Write([]byte(strings.Repeat("x", componentLineCap*3))); err != nil {
		t.Fatalf("write: %v", err)
	}
	if len(out.pending) > componentLineCap {
		t.Fatalf("buffered %d bytes of an unterminated line, want at most %d", len(out.pending), componentLineCap)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if !logtest.WaitFor(ctx, 5*time.Second, func(r logtest.Record) bool {
		for _, a := range r.Attrs {
			if a.Key == "line" {
				return len(a.Value.String()) == componentLineCap
			}
		}
		return false
	}) {
		t.Fatal("a line longer than the bound did not reach the log at its bound")
	}
}

// AND IT REACHES THE LOG FROM A REAL CHILD, through the spawner the product
// uses: the reading half above cannot prove that the writer is installed at all,
// and `cmd.Stderr = nil` was exactly a working writer that nothing installed.
//
// The last line has no newline on purpose: `os/exec` copies into an io.Writer
// and never closes it, so the flush has to happen when the process is reaped —
// which is the difference between "the component said nothing" and "the
// component's last words were dropped at exit".
func TestTheSpawnedChildsStderrReachesTheLog(t *testing.T) {
	t.Parallel()
	ctx, _ := logtest.New(t)
	proc, err := execSpawner(ctx, []string{"sh", "-c", `printf 'panel: first\npanel: last words' >&2`}, nil)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if err := proc.Wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	for _, want := range []string{"panel: first", "panel: last words"} {
		if !logtest.WaitFor(ctx, 5*time.Second, func(r logtest.Record) bool { return attrIs(r, "line", want) }) {
			t.Fatalf("the child's line %q never reached the log", want)
		}
	}
}
