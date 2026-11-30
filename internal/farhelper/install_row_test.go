package farhelper_test

// The background install's row (nocx-oalo1.8.6, ADR-tyekqwf3): what it says,
// when it starts, when it stops, and the fence that keeps a late callback from
// redrawing a row that has already gone.
//
// Every wait here is on an observable event — an attempt's first progress
// call, the row's observer, the axis publishing a decision — never on a
// duration. The install bodies are the test's own, so "stuck" is a channel
// the test holds rather than a slow machine.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/waittest"
)

type rowEvent struct {
	kind string
	row  farhelper.InstallRow
	id   string
}

// fakeRows is the observer, and it records rather than draws: the assertions
// are about the sequence of truth the registry told it.
type fakeRows struct {
	mu     sync.Mutex
	events []rowEvent
}

func (r *fakeRows) Started(row farhelper.InstallRow) { r.add(rowEvent{kind: "started", row: row}) }

func (r *fakeRows) Progress(row farhelper.InstallRow) {
	r.add(rowEvent{kind: "progress", row: row})
}

func (r *fakeRows) Ended(operationID string) { r.add(rowEvent{kind: "ended", id: operationID}) }

func (r *fakeRows) add(ev rowEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *fakeRows) snapshot() []rowEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rowEvent(nil), r.events...)
}

func (r *fakeRows) count(kind string) int {
	n := 0
	for _, ev := range r.snapshot() {
		if ev.kind == kind {
			n++
		}
	}
	return n
}

func (r *fakeRows) waitFor(t *testing.T, what string, done func([]rowEvent) bool) []rowEvent {
	t.Helper()
	waittest.WaitForDetail(t, what, func() string {
		return fmt.Sprintf("the row observer holds %+v", r.snapshot())
	}, func() bool {
		return done(r.snapshot())
	})
	return r.snapshot()
}

// startInstalling brings a granted connection to the install step and hands
// back the harness. The caller's own cleanup for a held install body MUST be
// registered after this returns: cleanups run last-registered-first, and the
// registry's Close waits for the body.
func startInstalling(t *testing.T, rows *fakeRows, body func(context.Context, farhelper.InstallProgress) error) *harness {
	t.Helper()
	h := newHarness(t, func(c *farhelper.Config) { c.InstallRows = rows })
	h.install.onInstall = body
	h.granted(machine)
	h.conns.Put(connected("conn-1", 1))
	return h
}

func TestAnInstallRowsStartsOnTheFirstCopyingStepAndNamesItsMachine(t *testing.T) {
	rows := &fakeRows{}
	proceed := make(chan struct{})
	h := startInstalling(t, rows, func(_ context.Context, progress farhelper.InstallProgress) error {
		progress(farhelper.InstallStageCopying, 0, 1024)
		<-proceed
		return nil
	})
	t.Cleanup(func() { closeOnce(proceed) })

	events := rows.waitFor(t, "the install's first row", func(events []rowEvent) bool {
		return len(events) > 0
	})
	started := events[0]
	if started.kind != "started" {
		t.Fatalf("the first row event is %q, want started", started.kind)
	}
	if started.row.OperationID == "" {
		t.Fatal("the row has no operation id")
	}
	if started.row.Revision != 1 {
		t.Fatalf("the started row's revision is %d, want 1", started.row.Revision)
	}
	if started.row.Machine != "u@host.example" {
		t.Fatalf("the row's machine is %q, want the display name", started.row.Machine)
	}
	if started.row.Stage != farhelper.InstallStageCopying {
		t.Fatalf("the row's stage is %q, want copying", started.row.Stage)
	}
	if started.row.Done != 0 || started.row.Total != 1024 {
		t.Fatalf("the row's counters are %d/%d, want 0/1024", started.row.Done, started.row.Total)
	}
	// The install directory is a path and must never reach the row.
	if started.row.Machine == h.install.result.Dir {
		t.Fatal("the install directory reached the row")
	}
}

func TestAnInstallRowsDropsARepeatedStageAndPercentage(t *testing.T) {
	rows := &fakeRows{}
	h := startInstalling(t, rows, func(_ context.Context, progress farhelper.InstallProgress) error {
		progress(farhelper.InstallStageCopying, 0, 100)
		progress(farhelper.InstallStageCopying, 0, 100)  // same stage, same percent
		progress(farhelper.InstallStageCopying, 50, 100) // moved
		progress(farhelper.InstallStageCopying, 50, 100) // same whole percent
		progress(farhelper.InstallStageChecking, 0, 0)   // stage moved, no percent
		return nil
	})

	events := rows.waitFor(t, "the install's row to end", func(events []rowEvent) bool {
		return lastKind(events) == "ended"
	})
	if len(events) != 4 {
		t.Fatalf("the install published %+v, want a start, two moves and one end", events)
	}
	var revisions []uint64
	for _, ev := range events[:3] {
		revisions = append(revisions, ev.row.Revision)
	}
	if got := fmt.Sprint(revisions); got != "[1 2 3]" {
		t.Fatalf("published revisions are %s, want [1 2 3]", got)
	}
	if events[1].row.Done != 50 || events[2].row.Stage != farhelper.InstallStageChecking {
		t.Fatalf("the row did not follow the install: %+v", events)
	}
	h.want("conn-1", farhelper.StateServing, "", farhelper.ActionNone)
	if rows.count("started") != 1 {
		t.Fatalf("the row was started %d times, want once", rows.count("started"))
	}
	if rows.count("ended") != 1 {
		t.Fatalf("the row was ended %d times, want once", rows.count("ended"))
	}
}

func TestAnAlreadyInstalledHelperDrawsNoRow(t *testing.T) {
	rows := &fakeRows{}
	h := newHarness(t, func(c *farhelper.Config) { c.InstallRows = rows })
	h.granted(machine)
	h.install.found = true
	h.conns.Put(connected("conn-1", 1))

	h.want("conn-1", farhelper.StateServing, "", farhelper.ActionNone)
	if events := rows.snapshot(); len(events) != 0 {
		t.Fatalf("an already installed helper drew a row: %+v", events)
	}
	if h.install.count() != 0 {
		t.Fatalf("the install seam ran %d times, want none", h.install.count())
	}
}

func TestARefusedInstallEndsItsRowOnce(t *testing.T) {
	rows := &fakeRows{}
	h := startInstalling(t, rows, func(_ context.Context, progress farhelper.InstallProgress) error {
		progress(farhelper.InstallStageCopying, 10, 100)
		return errors.New("the copy failed")
	})

	h.want("conn-1", farhelper.StateUnavailable, farhelper.ReasonInstallFailed, farhelper.ActionNone)
	rows.waitFor(t, "the refused install's row to end", func(events []rowEvent) bool {
		return lastKind(events) == "ended"
	})
	if rows.count("started") != 1 || rows.count("ended") != 1 {
		t.Fatalf("a refused install drew %d rows and ended %d, want one each", rows.count("started"), rows.count("ended"))
	}
}

func TestADisplacedInstallLosesItsRowWithoutWaitingForTheStuckWrite(t *testing.T) {
	rows := &fakeRows{}
	proceed := make(chan struct{})
	h := startInstalling(t, rows, func(_ context.Context, progress farhelper.InstallProgress) error {
		progress(farhelper.InstallStageCopying, 0, 100)
		// A remote write that ignores the cancellation, which is exactly the
		// SFTP this rule exists for.
		<-proceed
		progress(farhelper.InstallStageCopying, 90, 100)
		return nil
	})
	t.Cleanup(func() { closeOnce(proceed) })

	rows.waitFor(t, "the install's row", func(events []rowEvent) bool {
		return len(events) == 1
	})
	h.consents.Revoke(machine)
	rows.waitFor(t, "the displaced install's row to end", func(events []rowEvent) bool {
		return lastKind(events) == "ended"
	})
	// The body is still blocked: the removal did not wait for it.
	h.want("conn-1", farhelper.StateUnavailable, farhelper.ReasonConsentPending, farhelper.ActionNone)
	events := rows.snapshot()
	if len(events) != 2 {
		t.Fatalf("a displaced install published %+v, want one row and one end", events)
	}
	if events[1].id != events[0].row.OperationID {
		t.Fatalf("the removal names %q, the row named %q", events[1].id, events[0].row.OperationID)
	}
	closeOnce(proceed)
	// The late progress and the fenced-out result change nothing.
	rows.waitFor(t, "no frame after the removal", func(events []rowEvent) bool {
		return len(events) == 2
	})
	if rows.count("ended") != 1 {
		t.Fatalf("the row was ended %d times, want once", rows.count("ended"))
	}
}

func TestAProgressCallbackFromAnOldGenerationChangesNothing(t *testing.T) {
	rows := &fakeRows{}
	proceed := make(chan struct{})
	h := startInstalling(t, rows, func(_ context.Context, progress farhelper.InstallProgress) error {
		progress(farhelper.InstallStageCopying, 0, 100)
		<-proceed
		progress(farhelper.InstallStageCopying, 80, 100)
		return nil
	})
	t.Cleanup(func() { closeOnce(proceed) })

	rows.waitFor(t, "the install's row", func(events []rowEvent) bool {
		return len(events) == 1
	})
	// A new transport generation displaces the decision; the row goes with it.
	// A new transport generation, cut rather than connected: the decision is
	// displaced and no second attempt starts, so every frame after this one
	// belongs to the old attempt — which is what the assertion is about.
	h.conns.update("conn-1", func(c *farhelper.Connection) {
		c.Generation = 2
		c.State = hostconn.Reconnecting
	})
	rows.waitFor(t, "the old generation's row to end", func(events []rowEvent) bool {
		return lastKind(events) == "ended"
	})
	closeOnce(proceed)
	rows.waitFor(t, "no frame from the old generation", func(events []rowEvent) bool {
		return len(events) == 2
	})
	if rows.count("progress") != 0 {
		t.Fatalf("a callback from the old generation drew a progress frame: %+v", rows.snapshot())
	}
	if rows.count("ended") != 1 {
		t.Fatalf("the row was ended %d times, want once", rows.count("ended"))
	}
}

func lastKind(events []rowEvent) string {
	if len(events) == 0 {
		return ""
	}
	return events[len(events)-1].kind
}

func closeOnce(ch chan struct{}) {
	defer func() { _ = recover() }()
	close(ch)
}
