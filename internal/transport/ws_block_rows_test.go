package transport

// The block rows stream's contract (nocx-2v80t.3.7): rows that leave the
// screen become the authenticated command's block, in order, and stop at the
// interval's authenticated end. What is NOT tested here is the helper's own
// half — until both halves merge there is no real source of rows, so these
// tests drive the WSServer's stream API the way the app wiring will, and the
// one criterion that says "over the real helper" waits for the merge, with
// the over-the-wire read-back test below proving the stored form end to end
// in the meantime.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/emulator"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/transport/control"
)

func aStreamRow(text string) emulator.Row {
	row := emulator.Row{Cells: make([]emulator.Cell, 0, len(text))}
	for _, r := range text {
		row.Cells = append(row.Cells, emulator.Cell{
			Grapheme: string(r), Width: emulator.WidthNarrow, HasText: true,
		})
	}
	return row
}

type closeFailureBlockStore struct {
	ledger     content.LedgerRepository
	fail       bool
	appendFail bool
}

func (s *closeFailureBlockStore) OpenBlockOutput(ctx context.Context, in content.OpenBlockOutput) (string, error) {
	return s.ledger.OpenBlockOutput(ctx, in)
}

func (s *closeFailureBlockStore) AppendBlockRows(ctx context.Context, in content.AppendBlockRows) error {
	if s.appendFail {
		return fmt.Errorf("injected block append failure")
	}
	return s.ledger.AppendBlockRows(ctx, in)
}

func (s *closeFailureBlockStore) CloseBlockRows(ctx context.Context, in content.CloseBlockRows) (content.BlockRowsSummary, error) {
	if s.fail {
		return content.BlockRowsSummary{}, fmt.Errorf("injected block close failure")
	}
	return s.ledger.CloseBlockRows(ctx, in)
}

func (s *closeFailureBlockStore) OpenBlockRowsForSession(ctx context.Context, sessionID string) (content.OpenBlockRowsEntry, error) {
	return s.ledger.OpenBlockRowsForSession(ctx, sessionID)
}

func (s *closeFailureBlockStore) RecordBlockRowsFence(ctx context.Context, in content.RecordBlockRowsFence) error {
	return s.ledger.RecordBlockRowsFence(ctx, in)
}

func (s *closeFailureBlockStore) RecordBlockRowsOutputStart(ctx context.Context, in content.RecordBlockRowsOutputStart) error {
	return s.ledger.RecordBlockRowsOutputStart(ctx, in)
}

func (s *closeFailureBlockStore) RecordClearBoundary(ctx context.Context, in content.RecordClearBoundary) (content.ClearBoundaryRecorded, error) {
	return s.ledger.RecordClearBoundary(ctx, in)
}

// blockingAppendStore blocks every AppendBlockRows call until the test opens
// the gate (nocx-2v80t.3.49): the store side of "an append blocked in
// storage", a real gate the test itself controls rather than a timing
// assumption. entered signals once per call, the instant it parks, which is
// what a test waits on to know the call is genuinely blocked.
type blockingAppendStore struct {
	ledger  content.LedgerRepository
	entered chan struct{}
	release chan struct{}
}

func newBlockingAppendStore(ledger content.LedgerRepository) *blockingAppendStore {
	return &blockingAppendStore{ledger: ledger, entered: make(chan struct{}, 64), release: make(chan struct{})}
}

func (s *blockingAppendStore) OpenBlockRowsForSession(ctx context.Context, sessionID string) (content.OpenBlockRowsEntry, error) {
	return s.ledger.OpenBlockRowsForSession(ctx, sessionID)
}

func (s *blockingAppendStore) RecordBlockRowsFence(ctx context.Context, in content.RecordBlockRowsFence) error {
	return s.ledger.RecordBlockRowsFence(ctx, in)
}

func (s *blockingAppendStore) RecordBlockRowsOutputStart(ctx context.Context, in content.RecordBlockRowsOutputStart) error {
	return s.ledger.RecordBlockRowsOutputStart(ctx, in)
}

func (s *blockingAppendStore) OpenBlockOutput(ctx context.Context, in content.OpenBlockOutput) (string, error) {
	return s.ledger.OpenBlockOutput(ctx, in)
}

func (s *blockingAppendStore) AppendBlockRows(ctx context.Context, in content.AppendBlockRows) error {
	s.entered <- struct{}{}
	<-s.release
	return s.ledger.AppendBlockRows(ctx, in)
}

func (s *blockingAppendStore) CloseBlockRows(ctx context.Context, in content.CloseBlockRows) (content.BlockRowsSummary, error) {
	return s.ledger.CloseBlockRows(ctx, in)
}

func (s *blockingAppendStore) RecordClearBoundary(ctx context.Context, in content.RecordClearBoundary) (content.ClearBoundaryRecorded, error) {
	return s.ledger.RecordClearBoundary(ctx, in)
}

func blockRowsBody(t *testing.T, db content.ContentDB, entryID string) string {
	t.Helper()
	row, err := db.Ledger().Entry(context.Background(), entryID)
	if err != nil {
		t.Fatalf("Entry(%s): %v", entryID, err)
	}
	if row == nil {
		t.Fatalf("no entry %s", entryID)
	}
	for _, ex := range row.Executions {
		for i := range ex.Artifacts {
			if ex.Artifacts[i].MediaType != content.MediaBlockRows {
				continue
			}
			art, err := db.Ledger().Artifact(context.Background(), ex.Artifacts[i].ID)
			if err != nil {
				t.Fatalf("Artifact: %v", err)
			}
			if art == nil {
				t.Fatal("metadata named an artifact the store does not hold")
			}
			var body strings.Builder
			for _, c := range art.Chunks {
				body.Write(c)
			}
			return body.String()
		}
	}
	return ""
}

// startsACommand submits the command the way a typed command really flows —
// the submit opens the entry and the shell's authenticated start attaches to
// it — and answers the entry the attempt rides (the attempt id IS the entry
// id; the store writes them as one row).
func startsACommand(t *testing.T, e *lifecycleTestEnv, pub *lifecyclepub.Publisher, lane lifecycle.LaneID, h lifecycle.DomainHandle, seq uint64, command string) string {
	t.Helper()
	got := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(h.Domain), command), 41))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, seq, lifecycleStartEvt(nil, command)))
	return got.ID
}

// streamRows reads a stored block the way a client does: the artifact body
// parsed line by line, each row's text rejoined from its cells. A cell-per-
// grapheme row never carries a contiguous string, so a substring assert on
// the body is an assertion about nothing.
func streamRows(t *testing.T, db content.ContentDB, entryID string) []struct {
	From uint64
	Text string
} {
	t.Helper()
	body := blockRowsBody(t, db, entryID)
	var out []struct {
		From uint64
		Text string
	}
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		if line == "" {
			continue
		}
		// A stored row carries its line as `text` (nocx-zg3k3.2.12).
		var loose struct {
			From uint64 `json:"from"`
			Row  struct {
				Text string `json:"text"`
			} `json:"row"`
		}
		if err := json.Unmarshal([]byte(line), &loose); err != nil {
			t.Fatalf("parse stored line: %v\nline: %s", err, line)
		}
		out = append(out, struct {
			From uint64
			Text string
		}{loose.From, loose.Row.Text})
	}
	return out
}

func assertBlockSealed(t *testing.T, db content.ContentDB, entryID string) {
	t.Helper()
	row, err := db.Ledger().Entry(context.Background(), entryID)
	if err != nil {
		t.Fatalf("Entry(%s): %v", entryID, err)
	}
	for _, ex := range row.Executions {
		for _, artifact := range ex.Artifacts {
			if artifact.MediaType != content.MediaBlockRows {
				continue
			}
			stored, err := db.Ledger().Artifact(context.Background(), artifact.ID)
			if err != nil {
				t.Fatalf("Artifact(%s): %v", artifact.ID, err)
			}
			if stored.State != content.ArtifactSealed {
				t.Fatalf("block %s state = %q, want sealed", entryID, stored.State)
			}
			return
		}
	}
	t.Fatalf("entry %s has no block rows artifact", entryID)
}

// The opposite event order is also load-bearing: ledger submit/start and the
// authenticated OPEN complete before the helper offers rows, so delivery
// appends immediately to the already-selected block.
func TestBlockRowsArrived_AppendsToTheAuthenticatedCommand(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "printf 'one\\ntwo\\n'")

	written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("one"), aStreamRow("two"),
	}, "")
	if !confirm || written != 2 {
		t.Fatalf("ack = (%d, %v), want exclusive end row 2", written, confirm)
	}
	kept := streamRows(t, db, attempt)
	if len(kept) != 2 {
		t.Fatalf("stored block holds %d rows, want 2", len(kept))
	}
	wantTexts := []string{"one", "two"}
	for i, want := range wantTexts {
		if kept[i].From != uint64(i) { //nolint:gosec // a row index, not a byte count
			t.Fatalf("row %d carries from=%d", i, kept[i].From)
		}
		if kept[i].Text != want {
			t.Fatalf("row %d reads %q, want %q", i, kept[i].Text, want)
		}
	}
}

func TestClosingOnlyBlockRetainsAbsoluteOutputCoordinates(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	e.ws.BlockOutputStartPlaneAttached(session.ID(sid))
	attempt := startsACommand(t, e, pub, lane, h, 2, "printf short")
	// Earlier commands advanced the helper's session-wide row coordinate.
	// This command finishes on screen without departing any rows.
	e.ws.BlockOutputStartRow(session.ID(sid), 4965)
	fence := lifecycleFence(0x63)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3,
		lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
	e.ws.BlockIntervalEnded(session.ID(sid), fence, 4965, []emulator.Row{
		aStreamRow("short output"), aStreamRow("second line"),
	}, false)

	assertBlockSealed(t, db, attempt)
	start := recordedOutputStart(t, db, attempt)
	if start == nil || *start != 4965 {
		t.Fatalf("output start = %v, want 4965", start)
	}
	rows := streamRows(t, db, attempt)
	if len(rows) != 2 || rows[0].From != 4965 || rows[1].From != 4966 {
		t.Fatalf("closing-only rows = %+v, want absolute output rows 4965/4966 above the recorded output start", rows)
	}
	lost, dropped := blockRowsSummaryOf(t, db, attempt)
	if lost != 0 || dropped != 0 {
		t.Fatalf("summary lost=%d dropped=%d, want no loss for rows before this block", lost, dropped)
	}
	entry, err := db.Ledger().Entry(context.Background(), attempt)
	if err != nil {
		t.Fatalf("Entry: %v", err)
	}
	for _, execution := range entry.Executions {
		for _, artifact := range execution.Artifacts {
			if artifact.MediaType != content.MediaBlockRows {
				continue
			}
			page, err := db.Ledger().ArtifactRange(context.Background(), artifact.ID, 4965, 2)
			if err != nil {
				t.Fatalf("ArtifactRange: %v", err)
			}
			if page.FirstRow != 4965 || page.EndRow != 4967 || page.RowCount != 2 ||
				len(page.RetainedRanges) != 1 || page.RetainedRanges[0] != (content.RowRange{From: 4965, To: 4967}) {
				t.Fatalf("closing-only geometry = %+v, want first4965/end4967/count2 and retained [4965,4967)", page)
			}
			return
		}
	}
	t.Fatal("no stored rows artifact")
}

func TestAnOutputStartMarkBeforeTheStartStillNamesTheBlocksStart(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	e.ws.BlockOutputStartPlaneAttached(session.ID(sid))
	// The shell's preexec mark can beat the lifecycle start to this stream.
	// It is still THIS command's mark (the shell writes one per command, in
	// order), so the block it belongs to takes it: the rows below it are the
	// command's echo, and the artifact records where its output begins
	// (nocx-4y82c.1.11 review 5).
	e.ws.BlockOutputStartRow(session.ID(sid), 2)
	attempt := startsACommand(t, e, pub, lane, h, 2, "printf output")
	if up, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("prompt"), aStreamRow("prior"), aStreamRow("output"),
	}, ""); !confirm || up != 3 {
		t.Fatalf("marked rows ack = (%d, %v), want the stream settled through 3", up, confirm)
	}
	rows := streamRows(t, db, attempt)
	if len(rows) != 1 || rows[0].Text != "output" || rows[0].From != 2 {
		t.Fatalf("fresh block rows = %+v, want the output from row 2 and no echo", rows)
	}
	if got := recordedOutputStart(t, db, attempt); got == nil || *got != 2 {
		t.Fatalf("recorded output start = %v, want 2", got)
	}
	if up, confirm := e.ws.BlockRowsArrived(session.ID(sid), 3, 0, []emulator.Row{aStreamRow("tail")}, ""); !confirm || up != 4 {
		t.Fatalf("post-mark ack = (%d, %v), want 4 confirmed", up, confirm)
	}
	rows = streamRows(t, db, attempt)
	if len(rows) != 2 || rows[1].Text != "tail" || rows[1].From != 3 {
		t.Fatalf("final rows = %+v", rows)
	}
}

func TestOutputStartReplayMarkJoinsCurrentBlockAheadOfQueuedAttempt(t *testing.T) {
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	e.ws.BlockOutputStartPlaneAttached(session.ID(sid))
	startsACommand(t, e, pub, lane, h, 2, "printf first")

	bs := e.ws.blockStream
	bs.mu.Lock()
	current := bs.current[session.ID(sid)]
	current.recoveredOutputInterval = true // model a block adopted from durable storage
	current.outputStartKnown = true
	current.outputStartMarked = true
	current.outputStartRow = 2
	current.awaitingOutputReplay = true
	bs.mu.Unlock()

	bs.mu.Lock()
	bs.queued[session.ID(sid)] = "next-attempt"
	bs.mu.Unlock()
	if up, confirm := e.ws.BlockRowsArrived(session.ID(sid), 2, 0, []emulator.Row{aStreamRow("held")}, ""); confirm || up != 0 {
		t.Fatalf("row before the replay mark = (%d, %v), want held", up, confirm)
	}

	// The current block's repeated mark must clear its replay gate even
	// though a later authenticated start is already queued.
	e.ws.BlockOutputStartRow(session.ID(sid), 2)
	bs.mu.Lock()
	awaitingReplay := current.awaitingOutputReplay
	pending := len(current.preOutputStart)
	_, queuedMark := bs.outputStartMarks[session.ID(sid)]
	bs.mu.Unlock()
	if awaitingReplay || pending != 0 || queuedMark {
		t.Fatalf("current replay state = awaiting %v, pending %d, queued mark %v", awaitingReplay, pending, queuedMark)
	}
}

func TestRecoveredOutputMarkDoesNotSkipPastEmptyDurableCursor(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	attempt := startsACommand(t, e, pub, lane, h, 2, "printf recovery")

	bs := e.ws.blockStream
	bs.mu.Lock()
	bs.current[session.ID(sid)].recoveredOutputInterval = true
	bs.mu.Unlock()
	e.ws.BlockOutputStartRow(session.ID(sid), 2)

	if up, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("first owed row"), aStreamRow("second owed row"), aStreamRow("third owed row"),
	}, ""); !confirm || up != 3 {
		t.Fatalf("recovered rows ack = (%d, %v), want the whole undurable prefix", up, confirm)
	}
	rows := streamRows(t, db, attempt)
	if len(rows) != 3 || rows[0].Text != "first owed row" || rows[0].From != 0 {
		t.Fatalf("recovered rows = %+v, want all rows from the empty durable cursor", rows)
	}
}

func TestAuthenticatedStartKeepsTheRowZeroPathWhenNoOutputMarkExists(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	e.ws.BlockOutputStartPlaneAttached(session.ID(sid))
	attempt := startsACommand(t, e, pub, lane, h, 2, "printf without shell integration")
	if up, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("ordinary output")}, ""); !confirm || up != 1 {
		t.Fatalf("ordinary no-mark row = (%d, %v), want row 1 confirmed", up, confirm)
	}
	rows := streamRows(t, db, attempt)
	if len(rows) != 1 || rows[0].From != 0 || rows[0].Text != "ordinary output" {
		t.Fatalf("ordinary no-mark rows = %+v, want output at authenticated row-zero boundary", rows)
	}
}

func TestOutputStartMarkCannotOpenABlockButStillNamesItsStart(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	e.ws.BlockOutputStartPlaneAttached(session.ID(sid))
	// A mark on its own authorizes nothing: rows offered before the
	// authenticated start belong to no block.
	e.ws.BlockOutputStartRow(session.ID(sid), 2)
	if up, confirm := e.ws.BlockRowsArrived(session.ID(sid), 2, 0, []emulator.Row{aStreamRow("early")}, ""); confirm || up != 0 {
		t.Fatalf("rows before authenticated Start = (%d, %v), want rejected", up, confirm)
	}
	attempt := startsACommand(t, e, pub, lane, h, 2, "printf output")
	// The mark that preceded the start is kept and names where this block's
	// output begins (nocx-4y82c.1.11 review 5): the rows below it are the
	// command's echo.
	if up, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("prompt"), aStreamRow("prior"), aStreamRow("output"),
	}, ""); !confirm || up != 3 {
		t.Fatalf("resend ack = (%d, %v), want the stream settled through 3", up, confirm)
	}
	rows := streamRows(t, db, attempt)
	if len(rows) != 1 || rows[0].From != 2 || rows[0].Text != "output" {
		t.Fatalf("fresh authenticated rows = %+v, want the output from row 2 and no echo", rows)
	}
	if got := recordedOutputStart(t, db, attempt); got == nil || *got != 2 {
		t.Fatalf("recorded output start = %v, want 2", got)
	}
}

// A shell can submit the next command before the helper has delivered the
// previous interval's queued rows. Those rows must remain with the interval
// that emitted them until its end marker opens the next block.
func TestBlockRowsArrived_WaitsForPriorIntervalBeforeNextOpen(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	firstFence := lifecycleFence(0x61)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))
	second := startsACommand(t, e, pub, lane, h, 5, "printf second")

	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("first-departed")}, ""); !confirm {
		t.Fatal("the first interval's delayed row was not confirmed")
	}
	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 1, []emulator.Row{aStreamRow("first-final")}, false)

	// A replay from below the closed interval's own boundary is confirmed at
	// that boundary — so the helper's mark may advance — and enters no block.
	// Its closing screen never streams again: the runtime holds it back.
	if written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("first-tail-replayed")}, ""); !confirm || written != 1 {
		t.Fatalf("replayed row ack = (%d, %v), want the closed boundary 1", written, confirm)
	}
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 1, 0, []emulator.Row{aStreamRow("second-departed")}, ""); !confirm {
		t.Fatal("the second interval's row was not confirmed")
	}

	firstRows := streamRows(t, db, first)
	if len(firstRows) != 2 || firstRows[0].Text != "first-departed" || firstRows[1].Text != "first-final" {
		t.Fatalf("first block rows = %+v, want its two rows", firstRows)
	}
	secondRows := streamRows(t, db, second)
	if len(secondRows) != 1 || secondRows[0].Text != "second-departed" {
		t.Fatalf("second block rows = %+v, want its one row", secondRows)
	}
}

// A long command's output crosses the screen. At its end marker the rows still
// ON the screen are appended to it as its closing screen, and those rows leave
// the screen later, one at a time, as the next command's output pushes them
// off — so the next interval's stream re-delivers them at the very indices the
// closed block stored them at, and they belong to the block that already holds
// them. How many leave is the SCREEN's business, not the count's: the row the
// boundary's cursor sits above is overwritten in place and never leaves, so a
// rule that drops len(closing) rows eats the next command's first output
// (measured in the e2e: 33 closing rows, 32 departures, the successor's first
// row lost and its block never containing `-001`). Identity against the screen
// is what separates a row leaving again from the successor's own row.
func TestBlockRowsArrived_RowsBehindTheBoundaryEnterNoBlock(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	firstFence := lifecycleFence(0x91)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))
	second := startsACommand(t, e, pub, lane, h, 5, "printf second")
	// The second block starts at absolute row 4 after the first block's
	// closing screen; deliver its output-start mark while it is queued.
	e.ws.BlockOutputStartRow(session.ID(sid), 4)
	secondFence := lifecycleFence(0x92)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 6, lifecycleCompleteEvt(lifecycle.AttemptID(second), 0, secondFence)))

	// The first command's departed rows, then its end marker at row 2 carrying
	// the two rows the boundary sat on — a screenful that has not left the
	// screen yet.
	if written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("first-1"), aStreamRow("first-2"),
	}, ""); !confirm || written != 2 {
		t.Fatalf("first rows ack = (%d, %v), want rows 0..1 written", written, confirm)
	}
	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 2, []emulator.Row{
		aStreamRow("first-3"), aStreamRow("first-4"),
	}, false)

	// A replay of the closed interval's own departed rows is confirmed and
	// stored nowhere. Its closing screen never arrives again at all: the
	// runtime holds it back (rowstream.go), so there is no delivery of it to
	// refuse — the ownership of those rows is the runtime's.
	if written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("first-1-again"), aStreamRow("first-2-again"),
	}, ""); !confirm || written != 2 {
		t.Fatalf("replay ack = (%d, %v), want the closed boundary 2", written, confirm)
	}
	if written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 4, 0, []emulator.Row{aStreamRow("second-1")}, ""); !confirm || written != 5 {
		t.Fatalf("second rows ack = (%d, %v), want the successor's first row written at 4", written, confirm)
	}
	e.ws.BlockIntervalEnded(session.ID(sid), secondFence, 5, []emulator.Row{aStreamRow("second-2")}, false)

	firstRows := streamRows(t, db, first)
	wantFirst := []struct {
		From uint64
		Text string
	}{{0, "first-1"}, {1, "first-2"}, {2, "first-3"}, {3, "first-4"}}
	if len(firstRows) != len(wantFirst) {
		t.Fatalf("first block holds %d rows, want its own rows and its closing screen: %+v", len(firstRows), firstRows)
	}
	for i, want := range wantFirst {
		if firstRows[i].From != want.From || firstRows[i].Text != want.Text {
			t.Fatalf("first block row %d = (%d, %q), want (%d, %q)", i, firstRows[i].From, firstRows[i].Text, want.From, want.Text)
		}
	}
	secondRows := streamRows(t, db, second)
	wantSecond := []struct {
		From uint64
		Text string
	}{{4, "second-1"}, {5, "second-2"}}
	if len(secondRows) != len(wantSecond) {
		t.Fatalf("second block holds %d rows, want exactly its own and no row of the previous command: %+v", len(secondRows), secondRows)
	}
	for i, want := range wantSecond {
		if secondRows[i].From != want.From || secondRows[i].Text != want.Text {
			t.Fatalf("second block row %d = (%d, %q), want (%d, %q)", i, secondRows[i].From, secondRows[i].Text, want.From, want.Text)
		}
	}
	assertBlockSealed(t, db, first)
	assertBlockSealed(t, db, second)
}

// The end marker and the authenticated completion that names its fence travel
// on different carriers, so the end marker routinely arrives first and parks.
// Its EndRow is the boundary from that moment: the rows that stream after it
// belong to the interval that follows, and the ended interval's own block must
// not swallow them. Without that, a long command's block absorbs the head of
// the next command's output, the next block opens short, and the closing
// append lands behind a cursor that already moved.
func TestBlockRowsArrived_RowsAfterAParkedEndMarkerWaitForTheNextInterval(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	firstFence := lifecycleFence(0xa1)

	// The first interval's own rows, then its end marker at row 2 — parked,
	// because its completion has not been published yet.
	if written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("first-1"), aStreamRow("first-2"),
	}, ""); !confirm || written != 2 {
		t.Fatalf("first rows ack = (%d, %v), want rows 0..1 written", written, confirm)
	}
	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 2, []emulator.Row{aStreamRow("first-screen")}, false)

	// The shell has moved on and its next command's output is already
	// leaving the screen, while the completion is still on its way. None of
	// it may enter the first interval's block, and the mark must not claim
	// it is written either.
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 2, 0, []emulator.Row{
		aStreamRow("second-1"), aStreamRow("second-2"),
	}, ""); confirm {
		t.Fatal("rows past a parked boundary were acknowledged as written")
	}

	// The completion arrives, the fence resolves, and the first interval
	// seals with its own rows and its closing screen — and nothing else.
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 5, lifecyclePromptEvt()))

	firstRows := streamRows(t, db, first)
	wantFirst := []struct {
		From uint64
		Text string
	}{{0, "first-1"}, {1, "first-2"}, {2, "first-screen"}}
	if len(firstRows) != len(wantFirst) {
		t.Fatalf("first block holds %d rows, want its own and no row of the next command: %+v", len(firstRows), firstRows)
	}
	for i, want := range wantFirst {
		if firstRows[i].From != want.From || firstRows[i].Text != want.Text {
			t.Fatalf("first block row %d = (%d, %q), want (%d, %q)", i, firstRows[i].From, firstRows[i].Text, want.From, want.Text)
		}
	}
	assertBlockSealed(t, db, first)

	// The next interval's block opens on the rows held for it — once, at
	// their own absolute indices — and its own output follows.
	second := startsACommand(t, e, pub, lane, h, 6, "printf second")
	secondFence := lifecycleFence(0xa2)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 7, lifecycleCompleteEvt(lifecycle.AttemptID(second), 0, secondFence)))
	if written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 4, 0, []emulator.Row{aStreamRow("second-3")}, ""); !confirm || written != 5 {
		t.Fatalf("second rows ack = (%d, %v), want row 4 written", written, confirm)
	}
	e.ws.BlockIntervalEnded(session.ID(sid), secondFence, 5, []emulator.Row{aStreamRow("second-screen")}, false)

	secondRows := streamRows(t, db, second)
	wantSecond := []struct {
		From uint64
		Text string
	}{{2, "second-1"}, {3, "second-2"}, {4, "second-3"}, {5, "second-screen"}}
	if len(secondRows) != len(wantSecond) {
		t.Fatalf("second block holds %d rows, want its own four: %+v", len(secondRows), secondRows)
	}
	for i, want := range wantSecond {
		if secondRows[i].From != want.From || secondRows[i].Text != want.Text {
			t.Fatalf("second block row %d = (%d, %q), want (%d, %q)", i, secondRows[i].From, secondRows[i].Text, want.From, want.Text)
		}
	}
	assertBlockSealed(t, db, second)
}

// A queued block's authenticated completion can beat the prior interval's
// ordered end marker. Its close must wait with the queued block, otherwise the
// prior interval loses the current destination before its own end arrives.
func TestBlockRowsQueuedEndWaitsForPriorInterval(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	firstFence := lifecycleFence(0x71)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))
	second := startsACommand(t, e, pub, lane, h, 5, "printf second")
	secondFence := lifecycleFence(0x72)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 6, lifecycleCompleteEvt(lifecycle.AttemptID(second), 0, secondFence)))

	e.ws.BlockIntervalEnded(session.ID(sid), secondFence, 2, nil, false)
	e.ws.blockStream.mu.Lock()
	current := e.ws.blockStream.current[session.ID(sid)]
	queuedEndCount := len(e.ws.blockStream.queuedEnds[session.ID(sid)])
	e.ws.blockStream.mu.Unlock()
	if current == nil {
		t.Fatal("queued end removed the current block")
	}
	if current.attempt != first {
		t.Fatalf("queued end replaced current block with %q, want %q", current.attempt, first)
	}
	if queuedEndCount != 1 {
		t.Fatalf("queued end count = %d, want 1", queuedEndCount)
	}

	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 1, nil, false)
	assertBlockSealed(t, db, first)
	assertBlockSealed(t, db, second)
}

// observedRowsSubmission signals a frame's admission after the production
// lane submission accepted it, not when its goroutine happened to start.
type observedRowsSubmission struct {
	control.Submission
	admitted chan string
	observe  *atomic.Bool
}

func (s observedRowsSubmission) TrySubmit(ctx context.Context, task control.Task) *control.Rejection {
	observe := s.observe.Load()
	if rejected := s.Submission.TrySubmit(ctx, task); rejected != nil {
		return rejected
	}
	if observe {
		s.admitted <- task.Key
	}
	return nil
}

func (s observedRowsSubmission) Shutdown() {
	if shutdownable, ok := s.Submission.(control.Shutdownable); ok {
		shutdownable.Shutdown()
	}
}

func TestBlockRowsUnknownAttemptOnNestedDomainClose_DoesNotStickTheQueue(t *testing.T) {
	testBlockRowsExitWhileSubmitIsHeld(t, false)
}

func TestBlockRowsCompleteWithEarlyEndWhileSubmitIsHeld(t *testing.T) {
	testBlockRowsExitWhileSubmitIsHeld(t, true)
}

func testBlockRowsExitWhileSubmitIsHeld(t *testing.T, completed bool) {
	t.Helper()
	db := newLedgerStore(t)
	gate := newStoreGate()
	admitted := make(chan string, 16)
	var observe atomic.Bool
	openDone := make(chan struct{})
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithSetup(t, &gatedLedgerDB{ContentDB: db, gate: gate}, func(ws *WSServer) {
		ws.lifecycleSub = observedRowsSubmission{Submission: ws.lifecycleSub, admitted: admitted, observe: &observe}
		ws.openStep = func(step string) {
			if step == "done" {
				close(openDone)
			}
		}
	})
	t.Cleanup(gate.open)
	// The open handler replays lifecycle facts after its answer, and that
	// replay submits through the same observed submission. A frame it admits
	// would be read as this test's own Submit, so wait for the open to end
	// before observing admissions.
	select {
	case <-openDone:
	case <-time.After(wantWithin):
		t.Fatal("initial open did not finish replaying lifecycle")
	}
	id := session.ID(sid)
	e.ws.AttachBlockRows(id)

	if err := pub.BindTransport("T2", noopPort{}); err != nil {
		t.Fatalf("BindTransport T2: %v", err)
	}
	h2, err := pub.RequestDomain(lane, &h.Domain, "T2")
	if err != nil {
		t.Fatalf("RequestDomain nested: %v", err)
	}
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 2, lifecycle.Event{
		Kind: lifecycle.KindDomainSuspended, DomainSuspended: &lifecycle.DomainSuspendedEvent{},
	}))
	mustLifecycleIngest(t, pub, "T2", lifecycleEnv(lane, h2, 1, lifecycleHelloEvt()))
	ackEstablishmentFrom(t, pub, lane, h2, e.conn)

	observe.Store(true)
	waitAdmission := func(what string) {
		t.Helper()
		select {
		case key := <-admitted:
			if key != string(lane) {
				t.Fatalf("%s queued for %q, want %q", what, key, lane)
			}
		case <-time.After(wantWithin):
			t.Fatalf("%s did not enter the session's order", what)
		}
	}
	queueFrame := func(transport lifecycle.TransportID, env lifecycle.Envelope) <-chan error {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- pub.Ingest(t.Context(), transport, env) }()
		waitAdmission(string(env.Event.Kind))
		return done
	}
	waitFrame := func(what string, done <-chan error) {
		t.Helper()
		select {
		case frameErr := <-done:
			if frameErr != nil {
				t.Fatalf("%s: %v", what, frameErr)
			}
		case <-time.After(wantWithin):
			t.Fatalf("%s did not finish", what)
		}
	}

	command := "exit"
	if completed {
		command = "printf child"
	}
	exit := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(h2.Domain), command), 41))
	waitAdmission("submit")
	gate.waitEntered(t, "the child's Submit")
	childShellID := lifecycle.AttemptID("child-shell-attempt")
	start := queueFrame("T2", lifecycleEnv(lane, h2, 2, lifecycleStartEvt(&childShellID, command)))
	if _, confirmed := e.ws.BlockRowsArrived(id, 0, 0, []emulator.Row{aStreamRow("child output")}, ""); confirmed {
		t.Fatal("child output was confirmed while its Submit remained blocked")
	}
	closeDomain := lifecycle.Event{Kind: lifecycle.KindDomainClosed, DomainClosed: &lifecycle.DomainClosedEvent{}}
	var terminal, domainEnd <-chan error
	if completed {
		fence := lifecycleFence(0x94)
		e.ws.BlockIntervalEnded(id, fence, 1, []emulator.Row{aStreamRow("child screen")}, false)
		// The rows carrier can already be past the child's boundary while
		// Start and Complete are still waiting to project.
		if _, confirmed := e.ws.BlockRowsArrived(id, 1, 0, []emulator.Row{aStreamRow("early parent row")}, ""); confirmed {
			t.Fatal("the next interval's row was confirmed before its Start")
		}
		terminal = queueFrame("T2", lifecycleEnv(lane, h2, 3, lifecycleCompleteEvt(childShellID, 0, fence)))
	} else {
		terminal = queueFrame("T2", lifecycleEnv(lane, h2, 3, closeDomain))
	}
	if completed {
		// After a complete-and-end, closing the child returns control to the parent.
		domainEnd = queueFrame("T2", lifecycleEnv(lane, h2, 4, closeDomain))
	}
	activate := queueFrame("T", lifecycleEnv(lane, h, 3, lifecycle.Event{
		Kind: lifecycle.KindDomainActivated, DomainActivated: &lifecycle.DomainActivatedEvent{},
	}))
	parentID := lifecycle.AttemptID("parent-shell-attempt")
	parentStart := queueFrame("T", lifecycleEnv(lane, h, 4, lifecycleStartEvt(&parentID, "printf next")))
	gate.open()
	waitFrame("child Start", start)
	waitFrame("child terminal frame", terminal)
	if domainEnd != nil {
		waitFrame("child domain close", domainEnd)
	}
	waitFrame("parent activation", activate)
	waitFrame("parent Start", parentStart)

	nextFence := lifecycleFence(0x93)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 5, lifecycleCompleteEvt(parentID, 0, nextFence)))
	parentEnd := uint64(1)
	wantParentRows := []string{"parent output"}
	if completed {
		parentEnd = 2
		wantParentRows = append([]string{"early parent row"}, wantParentRows...)
	}
	e.ws.BlockIntervalEnded(id, nextFence, parentEnd, []emulator.Row{aStreamRow("parent output")}, false)

	wantStatus := content.EntryUnknown
	wantRows := []string{"child output"}
	if completed {
		wantStatus = content.EntrySuccess
		wantRows = append(wantRows, "child screen")
	}
	row, err := db.Ledger().Entry(t.Context(), exit.ID)
	if err != nil || row == nil || row.Phase != content.PhaseClosed || row.Status != wantStatus {
		t.Fatalf("child entry = %+v, %v, want closed/%s", row, err, wantStatus)
	}
	for _, want := range []struct {
		id   string
		rows []string
	}{{exit.ID, wantRows}, {string(parentID), wantParentRows}} {
		if n := blockRowsArtifactCount(t, db, want.id); n != 1 {
			t.Fatalf("entry %s has %d block artifacts, want one", want.id, n)
		}
		assertBlockSealed(t, db, want.id)
		var texts []string
		for _, r := range streamRows(t, db, want.id) {
			texts = append(texts, r.Text)
		}
		if !slices.Equal(texts, want.rows) {
			t.Fatalf("entry %s contains %q, want %q", want.id, texts, want.rows)
		}
	}
}

func TestBlockRowsSubmitReservationDoesNotOpenAfterAnotherStart(t *testing.T) {
	db := newLedgerStore(t)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	gate := newStoreGate()
	e.ws.blockRowsStore = &gatedBlockStore{LedgerRepository: db.Ledger(), gate: gate}
	t.Cleanup(gate.open)
	id := session.ID(sid)
	e.ws.AttachBlockRows(id)

	shellID := lifecycle.AttemptID("permitted-start")
	done := make(chan error, 1)
	go func() {
		done <- pub.Ingest(t.Context(), "T", lifecycleEnv(lane, h, 2, lifecycleStartEvt(&shellID, "echo first")))
	}()
	gate.waitEntered(t, "the first command's OpenBlockOutput")

	// The submit holds rows while the authenticated start is still absent.
	// Finishing an unrelated store open must not promote the reservation.
	e.ws.blockStream.reserveAttempt(id, "submit-not-started")
	gate.open()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ingest first start: %v", err)
		}
	case <-time.After(wantWithin):
		t.Fatal("the first start did not return")
	}
	select {
	case <-gate.entered:
		t.Fatal("the submit's reservation was promoted to a store open without a start")
	default:
	}
}

func TestBlockRowsUnknownReleasesSubmitReservation(t *testing.T) {
	e, _, _, _, sid, _ := newLifecycleLedgerEnv(t, true)
	id := session.ID(sid)
	e.ws.AttachBlockRows(id)
	bs := e.ws.blockStream
	bs.reserveAttempt(id, "superseded-before-start")
	if _, confirmed := e.ws.BlockRowsArrived(id, 0, 0, []emulator.Row{aStreamRow("before supersede")}, ""); confirmed {
		t.Fatal("rows were confirmed before the command started")
	}
	bs.abandonAttempt(t.Context(), e.ws, id, "superseded-before-start")
	got := awaitBlockClosed(t, e)
	if got.EntryID != "superseded-before-start" || got.Kept {
		t.Fatalf("block.closed = %+v, want the unstarted entry not kept", got)
	}
	bs.mu.Lock()
	pending := len(bs.pending[id])
	bs.mu.Unlock()
	if pending != 0 {
		t.Fatalf("%d batches still held for an entry that cannot start", pending)
	}
}

// blockRowsArtifactCount is how many block-rows artifacts an entry carries —
// one per block the stream opened for it.
func blockRowsArtifactCount(t *testing.T, db content.ContentDB, entryID string) int {
	t.Helper()
	row, err := db.Ledger().Entry(context.Background(), entryID)
	if err != nil {
		t.Fatalf("Entry(%s): %v", entryID, err)
	}
	n := 0
	for _, ex := range row.Executions {
		for i := range ex.Artifacts {
			if ex.Artifacts[i].MediaType == content.MediaBlockRows {
				n++
			}
		}
	}
	return n
}

// submitsInChild is startsACommand for a command typed inside a child
// domain, whose frames ride the child's own transport.
func submitsInChild(t *testing.T, e *lifecycleTestEnv, pub *lifecyclepub.Publisher, lane lifecycle.LaneID, h lifecycle.DomainHandle, tID lifecycle.TransportID, seq uint64, command string) string {
	t.Helper()
	got := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(h.Domain), command), 41))
	mustLifecycleIngest(t, pub, tID, lifecycleEnv(lane, h, seq, lifecycleStartEvt(nil, command)))
	return got.ID
}

// TestBlockRowsSshJourney_EveryBlockKeepsItsOwnRows pins nocx-2v80t.3.24's
// row attribution across a whole ssh session, in the order the journey
// produced it against a real sshd: the local `ssh` block is sealed at the
// child's hello (the fenceless environment entry, nocx-2v80t.3.21), a remote
// command runs and completes, the remote `exit` destroys the shell that would
// have completed it (so it goes Unknown), and the parent reclaims the lane —
// at which point the lane's fact names the local `ssh` attempt OPEN again,
// because in the lifecycle it is: it completes for real a moment later, with
// the status the ssh client exited with.
//
// That re-report used to open the entered block a SECOND time — a fresh
// artifact for the same entry, taking the stream's single queued slot from
// whatever held it — and the ssh's real end then sealed "exit / Connection
// closed" into it. An entered block is over at the entry: its later
// completion settles the attempt, not a new block.
func TestBlockRowsSshJourney_EveryBlockKeepsItsOwnRows(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	// The local `ssh`, handing the lane to a child that says hello.
	sshAttempt := startsACommand(t, e, pub, lane, h, 2, "ssh host")
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycle.Event{
		Kind: lifecycle.KindDomainSuspended, DomainSuspended: &lifecycle.DomainSuspendedEvent{},
	}))
	if err := pub.BindTransport("T2", noopPort{}); err != nil {
		t.Fatalf("BindTransport T2: %v", err)
	}
	h2, err := pub.RequestDomain(lane, &h.Domain, "T2")
	if err != nil {
		t.Fatalf("RequestDomain nested: %v", err)
	}
	mustLifecycleIngest(t, pub, "T2", lifecycleEnv(lane, h2, 1, lifecycleHelloEvt()))
	ackEstablishmentFrom(t, pub, lane, h2, e.conn)
	var noFence [32]byte
	e.ws.BlockIntervalEnded(session.ID(sid), noFence, 0, []emulator.Row{aStreamRow("password:")}, false)

	// A remote command, completed on the child's transport.
	remote := submitsInChild(t, e, pub, lane, h2, "T2", 2, "echo journey-1-ok")
	remoteFence := lifecycleFence(0xa1)
	mustLifecycleIngest(t, pub, "T2", lifecycleEnv(lane, h2, 3, lifecycleCompleteEvt(lifecycle.AttemptID(remote), 0, remoteFence)))
	e.ws.BlockIntervalEnded(session.ID(sid), remoteFence, 0, []emulator.Row{aStreamRow("journey-1-ok")}, false)

	// The remote `exit`: its start reaches the kernel, its shell dies.
	mustLifecycleIngest(t, pub, "T2", lifecycleEnv(lane, h2, 4, lifecyclePromptEvt()))
	exitAttempt := submitsInChild(t, e, pub, lane, h2, "T2", 5, "exit")
	mustLifecycleIngest(t, pub, "T2", lifecycleEnv(lane, h2, 6, lifecycle.Event{
		Kind: lifecycle.KindDomainClosed, DomainClosed: &lifecycle.DomainClosedEvent{},
	}))

	// The parent reclaims the lane; its `ssh` is still running there, and
	// completes for real with the client's own status.
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecycle.Event{
		Kind: lifecycle.KindDomainActivated, DomainActivated: &lifecycle.DomainActivatedEvent{},
	}))
	sshFence := lifecycleFence(0xa2)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 5, lifecycleCompleteEvt(lifecycle.AttemptID(sshAttempt), 0, sshFence)))
	e.ws.BlockIntervalEnded(session.ID(sid), sshFence, 0,
		[]emulator.Row{aStreamRow("exit"), aStreamRow("Connection to host closed.")}, false)

	// The next local command gets its own block, with its own rows.
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 6, lifecyclePromptEvt()))
	next := startsACommand(t, e, pub, lane, h, 7, "echo local-after-exit")
	nextFence := lifecycleFence(0xa3)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 8, lifecycleCompleteEvt(lifecycle.AttemptID(next), 0, nextFence)))
	e.ws.BlockIntervalEnded(session.ID(sid), nextFence, 0, []emulator.Row{aStreamRow("local-after-exit")}, false)

	if n := blockRowsArtifactCount(t, db, sshAttempt); n != 1 {
		t.Fatalf("the entered ssh block has %d rows artifacts, want exactly the one sealed at the entry", n)
	}
	for _, want := range []struct {
		entry, what string
		rows        []string
	}{
		{sshAttempt, "the local ssh", []string{"password:"}},
		{remote, "the remote command", []string{"journey-1-ok"}},
		{next, "the local command after the session", []string{"local-after-exit"}},
	} {
		assertBlockSealed(t, db, want.entry)
		got := streamRows(t, db, want.entry)
		var texts []string
		for _, r := range got {
			texts = append(texts, r.Text)
		}
		if strings.Join(texts, "\n") != strings.Join(want.rows, "\n") {
			t.Fatalf("%s block holds %q, want %q", want.what, texts, want.rows)
		}
	}
	assertBlockSealed(t, db, exitAttempt)
}

func TestBlockRowsPendingRowsSplitAtPriorEnd(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	firstFence := lifecycleFence(0x81)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))
	second := startsACommand(t, e, pub, lane, h, 5, "printf second")
	secondFence := lifecycleFence(0x82)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 6, lifecycleCompleteEvt(lifecycle.AttemptID(second), 0, secondFence)))
	e.ws.blockStream.mu.Lock()
	e.ws.blockStream.flushing[session.ID(sid)] = true
	e.ws.blockStream.mu.Unlock()
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("first-tail")}, ""); confirm {
		t.Fatal("rows queued behind a flush were acknowledged early")
	}
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 1, 0, []emulator.Row{aStreamRow("second-row")}, ""); confirm {
		t.Fatal("next-interval rows queued behind a flush were acknowledged early")
	}
	e.ws.blockStream.mu.Lock()
	e.ws.blockStream.flushing[session.ID(sid)] = false
	e.ws.blockStream.mu.Unlock()

	e.ws.BlockIntervalEnded(session.ID(sid), secondFence, 2, nil, false)
	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 1, []emulator.Row{aStreamRow("first-final")}, false)

	firstRows := streamRows(t, db, first)
	if len(firstRows) != 2 || firstRows[0].Text != "first-tail" || firstRows[1].Text != "first-final" {
		t.Fatalf("first block rows = %+v, want exactly its two rows", firstRows)
	}
	secondRows := streamRows(t, db, second)
	if len(secondRows) != 1 || secondRows[0].Text != "second-row" {
		t.Fatalf("second block rows = %+v, want exactly its one row", secondRows)
	}
	assertBlockSealed(t, db, first)
	assertBlockSealed(t, db, second)
}

func TestBlockRowsCloseFailureRetainsCurrentForRetry(t *testing.T) {
	db := newLedgerStore(t)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	failing := &closeFailureBlockStore{ledger: db.Ledger(), fail: true}
	e.ws.blockRowsStore = failing
	e.ws.AttachBlockRows(session.ID(sid))

	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	firstFence := lifecycleFence(0x91)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))
	second := startsACommand(t, e, pub, lane, h, 5, "printf second")
	secondFence := lifecycleFence(0x92)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 6, lifecycleCompleteEvt(lifecycle.AttemptID(second), 0, secondFence)))

	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 0, nil, false)
	e.ws.blockStream.mu.Lock()
	current := e.ws.blockStream.current[session.ID(sid)]
	queued := e.ws.blockStream.queued[session.ID(sid)]
	pending := len(e.ws.blockStream.pendingCloses[session.ID(sid)])
	_, fenceRetained := e.ws.blockStream.fences[session.ID(sid)][fmt.Sprintf("%x", firstFence)]
	e.ws.blockStream.mu.Unlock()
	if current == nil || current.attempt != first {
		t.Fatalf("current after failed close = %+v, want %q", current, first)
	}
	if queued != second {
		t.Fatalf("queued after failed close = %q, want %q", queued, second)
	}
	if pending != 1 || !fenceRetained {
		t.Fatalf("failed close recovery state = pending %d, fence retained %v; want 1, true", pending, fenceRetained)
	}

	failing.fail = false
	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 0, nil, false)
	e.ws.BlockIntervalEnded(session.ID(sid), secondFence, 0, nil, false)
	assertBlockSealed(t, db, first)
	assertBlockSealed(t, db, second)
	e.ws.blockStream.mu.Lock()
	finalCurrent := e.ws.blockStream.current[session.ID(sid)]
	finalPending := len(e.ws.blockStream.pendingCloses[session.ID(sid)])
	e.ws.blockStream.mu.Unlock()
	if finalCurrent != nil || finalPending != 0 {
		t.Fatalf("close retry left state: current=%+v pending=%d", finalCurrent, finalPending)
	}
}

func TestBlockRowsClosingAppendFailureRetainsCurrentForRetry(t *testing.T) {
	db := newLedgerStore(t)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	failing := &closeFailureBlockStore{ledger: db.Ledger(), appendFail: true}
	e.ws.blockRowsStore = failing
	e.ws.AttachBlockRows(session.ID(sid))

	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	firstFence := lifecycleFence(0x93)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))
	second := startsACommand(t, e, pub, lane, h, 5, "printf second")
	secondFence := lifecycleFence(0x94)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 6, lifecycleCompleteEvt(lifecycle.AttemptID(second), 0, secondFence)))

	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 0, []emulator.Row{aStreamRow("first-final")}, false)
	e.ws.blockStream.mu.Lock()
	current := e.ws.blockStream.current[session.ID(sid)]
	pending := len(e.ws.blockStream.pendingCloses[session.ID(sid)])
	e.ws.blockStream.mu.Unlock()
	if current == nil || current.attempt != first || pending != 1 {
		t.Fatalf("append failure state = current=%+v pending=%d; want first and one retry", current, pending)
	}

	failing.appendFail = false
	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 0, []emulator.Row{aStreamRow("first-final")}, false)
	e.ws.BlockIntervalEnded(session.ID(sid), secondFence, 0, nil, false)
	assertBlockSealed(t, db, first)
	assertBlockSealed(t, db, second)
}

// Rows racing ahead of the authenticated Start stay unacknowledged until
// Start opens the durable block and flushes them.
func TestBlockRowsArrived_BeforeStartIsHeldUntilOpen(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	var confirmed []uint64
	e.ws.AttachBlockRowsWithConfirmation(session.ID(sid), func(upTo uint64) {
		confirmed = append(confirmed, upTo)
	})

	const command = "printf before-start"
	got := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(h.Domain), command), 42))
	e.ws.blockStream.mu.Lock()
	current := e.ws.blockStream.current[session.ID(sid)]
	reserved := e.ws.blockStream.reserved[session.ID(sid)]
	e.ws.blockStream.mu.Unlock()
	if current != nil || reserved != got.ID {
		t.Fatalf("pre-start state = current:%v reserved:%q, want no block and a reservation for %q", current != nil, reserved, got.ID)
	}

	written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("before-start"),
	}, "")
	if confirm {
		t.Fatalf("pre-start rows were acknowledged through %d; the helper cannot replay them", written)
	}

	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleStartEvt(nil, command)))

	kept := streamRows(t, db, got.ID)
	if len(kept) != 1 || kept[0].Text != "before-start" {
		t.Fatalf("Start stored rows = %+v, want the held pre-start row", kept)
	}
	// The held row sits at index 0, so the mark the helper may advance to is
	// the exclusive end of what the store holds: 1.
	if len(confirmed) != 1 || confirmed[0] != 1 {
		t.Fatalf("deferred confirmation = %v, want [1]", confirmed)
	}
}

// An authenticated end can resolve while the bind retry is flushing rows.
// The close must park behind that flush, or the artifact can seal before the
// deferred rows reach the store.
func TestBlockRowsCloseWaitsForDeferredRows(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	attempt := startsACommand(t, e, pub, lane, h, 2, "printf deferred")

	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("seed")}, ""); !confirm {
		t.Fatal("seed row was not confirmed")
	}
	existing := streamRows(t, db, attempt)
	from := existing[len(existing)-1].From + 1
	e.ws.blockStream.mu.Lock()
	block := e.ws.blockStream.current[session.ID(sid)]
	pending := []pendingRows{{from: from, rows: []emulator.Row{aStreamRow("deferred")}}}
	e.ws.blockStream.pending[session.ID(sid)] = pending
	e.ws.blockStream.flushing[session.ID(sid)] = true
	e.ws.blockStream.mu.Unlock()

	e.ws.closeBlockRows(context.Background(), session.ID(sid), attempt, from+1, []emulator.Row{aStreamRow("closing")}, "deferred-close", false)
	e.ws.blockStream.mu.Lock()
	parked := len(e.ws.blockStream.pendingCloses[session.ID(sid)])
	stillOpen := e.ws.blockStream.open[session.ID(sid)][attempt] != nil
	e.ws.blockStream.mu.Unlock()
	if parked != 1 || !stillOpen {
		t.Fatalf("close gate state = parked:%d open:%v, want parked:1 open:true", parked, stillOpen)
	}
	e.ws.blockStream.mu.Lock()
	delete(e.ws.blockStream.pending, session.ID(sid))
	// A real caller counts the batch as flushingBytes at the same lock hold
	// that extracts it (nocx-2v80t.3.51); this test drives flushPendingRows
	// directly, so it stands in for that caller here.
	e.ws.blockStream.beginFlushLocked(session.ID(sid), pending)
	e.ws.blockStream.mu.Unlock()

	e.ws.blockStream.flushPendingRows(context.Background(), e.ws, session.ID(sid), block, pending, nil)
	kept := streamRows(t, db, attempt)
	if len(kept) != 3 || kept[0].Text != "seed" || kept[1].Text != "deferred" || kept[2].Text != "closing" {
		t.Fatalf("flush-before-close rows = %+v, want seed, deferred, closing", kept)
	}
	row, err := db.Ledger().Entry(context.Background(), attempt)
	if err != nil {
		t.Fatalf("Entry: %v", err)
	}
	for _, ex := range row.Executions {
		for _, artifact := range ex.Artifacts {
			if artifact.MediaType != content.MediaBlockRows {
				continue
			}
			stored, err := db.Ledger().Artifact(context.Background(), artifact.ID)
			if err != nil {
				t.Fatalf("Artifact: %v", err)
			}
			if stored.State != content.ArtifactSealed {
				t.Fatalf("deferred block state = %q, want sealed", stored.State)
			}
		}
	}
}

// A newer command can end while an older block is flushing deferred rows. The
// close belongs to the newer attempt, not to the block whose append happened to
// drain the gate.
func TestBlockRowsCloseKeepsTheAttemptThatEndedDuringAFlush(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("first")}, ""); !confirm {
		t.Fatal("first row was not confirmed")
	}
	firstFence := lifecycleFence(0x41)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))
	second := startsACommand(t, e, pub, lane, h, 5, "printf second")

	e.ws.blockStream.mu.Lock()
	firstBlock := e.ws.blockStream.open[session.ID(sid)][first]
	pending := []pendingRows{{from: 1, rows: []emulator.Row{aStreamRow("deferred")}}}
	e.ws.blockStream.pending[session.ID(sid)] = pending
	e.ws.blockStream.flushing[session.ID(sid)] = true
	e.ws.blockStream.mu.Unlock()
	if firstBlock == nil {
		t.Fatal("first block was not open")
	}

	e.ws.closeBlockRows(context.Background(), session.ID(sid), second, 2, []emulator.Row{aStreamRow("second-final")}, "second-close", false)
	e.ws.blockStream.mu.Lock()
	parked := len(e.ws.blockStream.pendingCloses[session.ID(sid)])
	e.ws.blockStream.mu.Unlock()
	if parked != 1 {
		t.Fatalf("newer close parked = %d, want 1", parked)
	}

	e.ws.blockStream.mu.Lock()
	delete(e.ws.blockStream.pending, session.ID(sid))
	// A real caller counts the batch as flushingBytes at the same lock hold
	// that extracts it (nocx-2v80t.3.51).
	e.ws.blockStream.beginFlushLocked(session.ID(sid), pending)
	e.ws.blockStream.mu.Unlock()
	e.ws.blockStream.flushPendingRows(context.Background(), e.ws, session.ID(sid), firstBlock, pending, nil)

	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 2, []emulator.Row{aStreamRow("first-final")}, false)
	assertBlockSealed(t, db, first)
	assertBlockSealed(t, db, second)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 6, lifecycleCompleteEvt(lifecycle.AttemptID(second), 0, lifecycleFence(0x42))))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 7, lifecyclePromptEvt()))

	nextSeq := uint64(8)
	for i := 3; i <= 30; i++ {
		attempt := startsACommand(t, e, pub, lane, h, nextSeq, fmt.Sprintf("printf command-%02d", i))
		if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow(fmt.Sprintf("command-%02d", i))}, ""); !confirm {
			t.Fatalf("command %d row was not confirmed", i)
		}
		fence := lifecycleFence(byte(i))
		mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, nextSeq+1, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
		e.ws.BlockIntervalEnded(session.ID(sid), fence, 1, []emulator.Row{aStreamRow("final")}, false)
		assertBlockSealed(t, db, attempt)
		if i < 30 {
			mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, nextSeq+2, lifecyclePromptEvt()))
		}
		nextSeq += 3
	}
}

// The batch flushPendingRows hands to the store counts against the
// coordinator bound for as long as the store has not answered
// (nocx-2v80t.3.49, ADR-0075 decision 6, "every queue"). The caller already
// took this batch out of bs.pending before calling flushPendingRows, so
// nothing else counts it — and AppendBlockRows genuinely blocks here, a
// fake's own gate rather than a timing assumption, standing in for a store
// that has fallen behind. Rows that keep arriving while it is blocked must
// see the blocked batch as held: the bound is four rows, two are already
// stuck in the store, so only two more may accumulate before the overflow
// rule fires — not four more, which is what an unheld in-flight batch would
// allow (roughly twice the configured buffer).
func TestFlushingBatchCountsAgainstTheBufferBound(t *testing.T) {
	db := newLedgerStore(t)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	store := newBlockingAppendStore(db.Ledger())
	e.ws.blockRowsStore = store
	e.ws.AttachBlockRows(session.ID(sid))
	// SetBlockRowsBufferBytes clamps to MinBlockRowsBufferBytes (4 MiB), far
	// above what a handful of test rows can exercise, so the bound is set
	// directly on the attached session the way these tests already reach
	// other blockStream fields — a four-row bound, kept small enough that the
	// test's own arithmetic (2 in flight + 2 accepted = the bound) is exact.
	rowBytes := heldRowsBytes([]emulator.Row{aStreamRow("x")})
	e.ws.blockStream.mu.Lock()
	e.ws.blockStream.budgets[session.ID(sid)] = rowBytes * 4
	e.ws.blockStream.mu.Unlock()

	attempt := startsACommand(t, e, pub, lane, h, 2, "printf rows")
	e.ws.blockStream.mu.Lock()
	block := e.ws.blockStream.current[session.ID(sid)]
	e.ws.blockStream.mu.Unlock()
	if block == nil {
		t.Fatal("the command's block never opened")
	}

	// Two rows are handed straight to flushPendingRows, matching how a real
	// caller reaches it: already taken out of bs.pending, with flushing set
	// first. Its first store call parks on the fake's gate.
	inFlight := []pendingRows{
		{from: 0, rows: []emulator.Row{aStreamRow("x")}},
		{from: 1, rows: []emulator.Row{aStreamRow("x")}},
	}
	e.ws.blockStream.mu.Lock()
	e.ws.blockStream.flushing[session.ID(sid)] = true
	delete(e.ws.blockStream.pending, session.ID(sid))
	// A real caller counts the batch as flushingBytes at the same lock hold
	// that extracts it (nocx-2v80t.3.51).
	e.ws.blockStream.beginFlushLocked(session.ID(sid), inFlight)
	e.ws.blockStream.mu.Unlock()
	go e.ws.blockStream.flushPendingRows(context.Background(), e.ws, session.ID(sid), block, inFlight, nil)
	select {
	case <-store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the flush never reached the store")
	}

	accepted := 0
	for from := uint64(2); from < 2+4; from++ {
		// Accepted into bs.pending answers (0, false) — not yet confirmed,
		// since nothing has reached the store. The overflow rule answers
		// (fromRow+len, true) instead: dropped rather than held, and
		// confirmed because nothing will ever come back for it — the
		// unrecorded map is what tells the two apart here.
		e.ws.BlockRowsArrived(session.ID(sid), from, 0, []emulator.Row{aStreamRow("x")}, "")
		e.ws.blockStream.mu.Lock()
		_, overflowed := e.ws.blockStream.unrecorded[session.ID(sid)]
		e.ws.blockStream.mu.Unlock()
		if overflowed {
			break
		}
		accepted++
	}
	if accepted != 2 {
		t.Fatalf("the bound accepted %d rows behind the blocked batch, want 2 (a 4-row bound minus the 2 already in flight)", accepted)
	}
	e.ws.blockStream.mu.Lock()
	fromOverflow, overflowed := e.ws.blockStream.unrecorded[session.ID(sid)]
	e.ws.blockStream.mu.Unlock()
	if !overflowed || fromOverflow != 4 {
		t.Fatalf("unrecorded = (%d, %v), want the overflow to fire at row 4 (2 rows already in flight + 2 accepted)", fromOverflow, overflowed)
	}

	// Releasing the store lets the blocked batch land, and flushPendingRows
	// then recurses onto the two rows the bound had accepted behind it
	// (takePendingRows) — nothing above was ever meant to be lost, only
	// held back until the store could take it.
	close(store.release)
	deadline := time.After(5 * time.Second)
	for {
		e.ws.blockStream.mu.Lock()
		stillFlushing := e.ws.blockStream.flushing[session.ID(sid)]
		e.ws.blockStream.mu.Unlock()
		if !stillFlushing {
			break
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatal("the flush never finished after the store was released")
		}
	}
	kept := streamRows(t, db, attempt)
	if len(kept) != 4 {
		t.Fatalf("stored rows = %+v, want all 4: the 2 held in the blocked batch and the 2 the bound accepted behind it", kept)
	}
	for i, row := range kept {
		if row.From != uint64(i) || row.Text != "x" { //nolint:gosec // a row index, not a byte count
			t.Fatalf("stored row %d = %+v, want from=%d text=x", i, row, i)
		}
	}
}

// Paired with TestFlushingBatchCountsAgainstTheBufferBound: an append that
// LANDS drops out of the bound the instant it does, rather than staying
// spent (nocx-2v80t.3.49). heldBytesLocked is read directly — the same
// measure holdLocked checks against the budget — before and after the
// store's gate opens.
func TestFlushingBatchReleasesTheBudgetOnceItLands(t *testing.T) {
	db := newLedgerStore(t)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	store := newBlockingAppendStore(db.Ledger())
	e.ws.blockRowsStore = store
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "printf rows")
	e.ws.blockStream.mu.Lock()
	block := e.ws.blockStream.current[session.ID(sid)]
	e.ws.blockStream.mu.Unlock()
	if block == nil {
		t.Fatal("the command's block never opened")
	}

	pending := []pendingRows{{from: 0, rows: []emulator.Row{aStreamRow("x")}}}
	e.ws.blockStream.mu.Lock()
	e.ws.blockStream.flushing[session.ID(sid)] = true
	delete(e.ws.blockStream.pending, session.ID(sid))
	// A real caller counts the batch as flushingBytes at the same lock hold
	// that extracts it (nocx-2v80t.3.51).
	e.ws.blockStream.beginFlushLocked(session.ID(sid), pending)
	e.ws.blockStream.mu.Unlock()
	go e.ws.blockStream.flushPendingRows(context.Background(), e.ws, session.ID(sid), block, pending, nil)
	select {
	case <-store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the flush never reached the store")
	}

	e.ws.blockStream.mu.Lock()
	held := e.ws.blockStream.heldBytesLocked(session.ID(sid))
	e.ws.blockStream.mu.Unlock()
	if want := heldRowsBytes([]emulator.Row{aStreamRow("x")}); held != want {
		t.Fatalf("held bytes while the append is in flight = %d, want %d (the batch's own cost, counted until it lands)", held, want)
	}

	close(store.release)
	deadline := time.After(5 * time.Second)
	for {
		e.ws.blockStream.mu.Lock()
		stillFlushing := e.ws.blockStream.flushing[session.ID(sid)]
		e.ws.blockStream.mu.Unlock()
		if !stillFlushing {
			break
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatal("the flush never finished after the store was released")
		}
	}

	e.ws.blockStream.mu.Lock()
	held = e.ws.blockStream.heldBytesLocked(session.ID(sid))
	e.ws.blockStream.mu.Unlock()
	if held != 0 {
		t.Fatalf("held bytes after the append landed = %d, want 0 — the budget must be released, not kept spent", held)
	}
	kept := streamRows(t, db, attempt)
	if len(kept) != 1 || kept[0].Text != "x" {
		t.Fatalf("stored rows = %+v, want the one row the batch carried", kept)
	}
}

// THE REFUSAL. Output retention off: NOTHING is stored — not even a first
// chunk — and the rows are not confirmed either: the helper's mark means
// stored (nocx-zg3k3.5.3), so a refused span stays behind it and the
// resend offers the rows again for a decision taken under the policy then
// in force.
func TestBlockRowsArrived_RefusedCommandStoresNothingAndConfirmsNothing(t *testing.T) {
	policy := content.NewPolicy()
	policy.SetOutputEnabled(false)
	db := newLedgerStoreWithPolicy(t, policy)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "make secret")

	written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("classified")}, "")
	if confirm || written != 0 {
		t.Fatalf("ack = (%d, %v), want nothing confirmed: the store refused the keep", written, confirm)
	}
	if body := blockRowsBody(t, db, attempt); body != "" {
		t.Fatalf("a refused command stored %q — not even a first chunk may be written", body)
	}
}

// THE END, completion first. The fence the kernel accepted resolves the end
// marker: the closing rows go in, the block seals, and the attached client
// hears both that it grew and that it closed.
func TestBlockIntervalEnded_SealsWhenTheCompletionArrivedFirst(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}

	fence := lifecycleFence(0x44)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))

	// The end marker arrives AFTER its completion and must still be
	// authenticated by it.
	e.ws.BlockIntervalEndedWithAnchor(session.ID(sid), fence, 1, []emulator.Row{aStreamRow("final screen")}, &proto.OutputStartScreenAnchor{
		Row: 91, ScreenRevision: 17, BufferKind: "normal", BufferInstance: "42", Cols: 80, Rows: 24,
	}, false)

	kept := streamRows(t, db, attempt)
	if len(kept) != 2 || kept[1].From != 1 || kept[1].Text != "final screen" {
		t.Fatalf("the sealed block's rows = %+v, want the streamed row and the closing screen", kept)
	}
	row, err := db.Ledger().Entry(context.Background(), attempt)
	if err != nil {
		t.Fatalf("Entry: %v", err)
	}
	for _, ex := range row.Executions {
		for i := range ex.Artifacts {
			if ex.Artifacts[i].MediaType == content.MediaBlockRows {
				art, _ := db.Ledger().Artifact(context.Background(), ex.Artifacts[i].ID)
				if art.State != content.ArtifactSealed {
					t.Fatalf("the block is %q, want sealed", art.State)
				}
			}
		}
	}
	// The attached client heard about both.
	deadline := time.Now().Add(wantWithin)
	if _, err := awaitFrame(e.conn, deadline, isNotification("block.grew")); err != nil {
		t.Fatalf("no block.grew reached the subscriber: %v", err)
	}
	if _, err := awaitFrame(e.conn, deadline, isNotification("block.closed")); err != nil {
		t.Fatalf("no block.closed reached the subscriber: %v", err)
	}
}

// THE END, no fence at all: an authenticated environment entry
// (nocx-2v80t.3.21) has none to carry — the shell that would have printed
// one is no longer the one holding the terminal — so it resolves to the
// session's CURRENT block directly rather than waiting for a fence that can
// never arrive.
func TestBlockIntervalEnded_NoFenceResolvesToTheCurrentBlock(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "ssh host")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("Welcome")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}

	var noFence [32]byte
	e.ws.BlockIntervalEnded(session.ID(sid), noFence, 1, []emulator.Row{aStreamRow("password:")}, false)

	kept := streamRows(t, db, attempt)
	if len(kept) != 2 || kept[1].From != 1 || kept[1].Text != "password:" {
		t.Fatalf("the sealed block's rows = %+v, want the streamed row and the entry's closing screen", kept)
	}
	assertBlockSealed(t, db, attempt)

	deadline := time.Now().Add(wantWithin)
	if _, err := awaitFrame(e.conn, deadline, isNotification("block.closed")); err != nil {
		t.Fatalf("no block.closed reached the subscriber: %v", err)
	}
}

// With no current block to seal, the zero-nonce end is dropped rather than
// parked: parking it would wait forever for a fence a zero nonce can never
// carry, which is exactly the shape nocx-2v80t.3.9's own bound exists to
// end for an ordinary fence — extended here to the one case that bound
// cannot reach, because there is no fence to ever resolve at all.
func TestBlockIntervalEnded_NoFenceWithNoCurrentBlockIsDropped(t *testing.T) {
	e, _, _, _, sid, _ := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	var noFence [32]byte
	e.ws.BlockIntervalEnded(session.ID(sid), noFence, 0, nil, false)

	bs := e.ws.blockStream
	bs.mu.Lock()
	parked := len(bs.ends[session.ID(sid)])
	bs.mu.Unlock()
	if parked != 0 {
		t.Fatalf("a fenceless end with nothing to close was parked (%d ends), want dropped", parked)
	}
}

// TestBlockGrewAndClosed_OverTheWireConformsToContract is the stage review's
// finding 4 (nocx-2v80t.3.15): block.grew and block.closed were only ever
// awaited by their method name (isNotification), never validated against
// their own schemas — a field the handler stopped sending, or renamed, would
// have gone unnoticed by every existing test. This drives the same
// authenticated close as the test above and validates the params the two
// notifications ACTUALLY carried, off the real socket (AGENTS.md rule 5's
// third check), rather than a payload built by the test.
func TestBlockGrewAndClosed_OverTheWireConformsToContract(t *testing.T) {
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}

	fence := lifecycleFence(0x47)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
	e.ws.BlockIntervalEndedWithAnchor(session.ID(sid), fence, 1, []emulator.Row{aStreamRow("final screen")}, &proto.OutputStartScreenAnchor{Row: 91, ScreenRevision: 17, BufferKind: "normal", BufferInstance: "42", Cols: 80, Rows: 24}, false)

	deadline := time.Now().Add(wantWithin)
	grewMsg, err := awaitFrame(e.conn, deadline, isNotification("block.grew"))
	if err != nil {
		t.Fatalf("no block.grew reached the subscriber: %v", err)
	}
	grewFrame, ok := decodeFrame(grewMsg)
	if !ok {
		t.Fatalf("block.grew frame did not decode: %s", grewMsg)
	}
	validateJSON(t, loadSchema(t, "block.grew.schema.json"), grewFrame.Params, "block.grew params (real socket)")

	closedMsg, err := awaitFrame(e.conn, deadline, isNotification("block.closed"))
	if err != nil {
		t.Fatalf("no block.closed reached the subscriber: %v", err)
	}
	closedFrame, ok := decodeFrame(closedMsg)
	if !ok {
		t.Fatalf("block.closed frame did not decode: %s", closedMsg)
	}
	validateJSON(t, loadSchema(t, "block.closed.schema.json"), closedFrame.Params, "block.closed params (real socket)")
	var closed blockClosedParams
	if err := json.Unmarshal(closedFrame.Params, &closed); err != nil {
		t.Fatalf("decode block.closed params: %v", err)
	}
	wantAnchor := &proto.OutputStartScreenAnchor{
		Row: 91, ScreenRevision: 17, BufferKind: "normal", BufferInstance: "42", Cols: 80, Rows: 24,
	}
	if closed.ScreenAnchor == nil || *closed.ScreenAnchor != *wantAnchor {
		t.Fatalf("block.closed anchor = %+v, want %+v", closed.ScreenAnchor, wantAnchor)
	}
}

// createSessionRow writes the durable `sessions` row a real hosted open
// would already have written before any block ever runs on it
// (session_open.go's recordHostedBinding / claimSpawn) — this lightweight
// lifecycle test harness never hosts a real session, so a test that reaches
// content.RecordClearBoundary's own FOREIGN KEY on sessions(id) has to write
// it by hand, exactly as production's own open path would have.
func createSessionRow(t *testing.T, db content.ContentDB, sid string) {
	t.Helper()
	if err := db.Ledger().CreateSession(context.Background(), content.Session{
		ID: sid, WorkspaceID: "ws-lifecycle",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
}

// TestBlockClearBoundary_KeepsTheRunningCommandAndNotifies (nocx-2v80t.3.17):
// a real erase inside a command that is still running — almost always
// `clear` itself — must never hide the very block reporting it. The running
// command's own entry is named as keepEntryId, and the store's own
// exclusion (content.RecordClearBoundary) is scoped so the same entry can
// never be excluded either — this asserts the LIVE half, the notification
// an attached client uses to remove every OTHER block right away.
func TestBlockClearBoundary_KeepsTheRunningCommandAndNotifies(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	createSessionRow(t, db, sid)
	e.ws.AttachBlockRows(session.ID(sid))

	// An earlier command, sealed — this is what the boundary must hide.
	before := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}
	fence := lifecycleFence(0x51)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(before), 0, fence)))
	e.ws.BlockIntervalEnded(session.ID(sid), fence, 1, []emulator.Row{aStreamRow("final screen")}, false)
	deadline := time.Now().Add(wantWithin)
	if _, err := awaitFrame(e.conn, deadline, isNotification("block.closed")); err != nil {
		t.Fatalf("the earlier command never closed: %v", err)
	}
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))

	// `clear` itself: still running when the erase is sighted inside it.
	attempt := startsACommand(t, e, pub, lane, h, 5, "clear")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 1, 0, []emulator.Row{aStreamRow("")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}

	e.ws.BlockClearBoundary(session.ID(sid))

	deadline = time.Now().Add(wantWithin)
	msg, err := awaitFrame(e.conn, deadline, isNotification("block.cleared"))
	if err != nil {
		t.Fatalf("no block.cleared reached the subscriber: %v", err)
	}
	frame, ok := decodeFrame(msg)
	if !ok {
		t.Fatalf("block.cleared frame did not decode: %s", msg)
	}
	var params struct {
		SessionID   string  `json:"sessionId"`
		KeepEntryID *string `json:"keepEntryId"`
	}
	if err = json.Unmarshal(frame.Params, &params); err != nil {
		t.Fatalf("decode block.cleared params: %v", err)
	}
	if params.SessionID != sid {
		t.Fatalf("sessionId = %q, want the sighted session %q: the live tier's wipe is scoped by it (nocx-zg3k3.10.4)", params.SessionID, sid)
	}
	if params.KeepEntryID == nil || *params.KeepEntryID != attempt {
		t.Fatalf("keepEntryId = %v, want the running command's own entry %q", params.KeepEntryID, attempt)
	}

	// The durable half: the earlier, sealed command is hidden from an
	// ordinary pane read, but its record still exists — never deleted
	// (nocx-zg3k3.10.3's owner decision) — and `clear`'s own still-running
	// block is not hidden by its own report of the erase.
	page, err := db.Ledger().QueryEntries(context.Background(), content.LedgerQuery{
		Scope: content.ScopePane, PaneID: "01930000-0000-7000-8000-0000000000a1", Limit: 10,
	})
	if err != nil {
		t.Fatalf("QueryEntries: %v", err)
	}
	var ids []string
	for _, e := range page.Entries {
		ids = append(ids, e.ID)
	}
	for _, id := range ids {
		if id == before {
			t.Fatalf("the sealed command %q is still shown after the clear boundary: %v", before, ids)
		}
	}
	found := false
	for _, id := range ids {
		if id == attempt {
			found = true
		}
	}
	if !found {
		t.Fatalf("the still-running command %q was hidden by its own report of the clear: %v", attempt, ids)
	}
	if _, err := db.Ledger().Entry(context.Background(), before); err != nil {
		t.Fatalf("the hidden entry is no longer readable by id — it must never be deleted: %v", err)
	}
}

// TestBlockClearBoundary_NoOpenBlockKeepsNothing: an erase sighted with no
// interval open (a plain scrollback, or between commands) names no entry to
// keep — every block the client currently shows is removed.
func TestBlockClearBoundary_NoOpenBlockKeepsNothing(t *testing.T) {
	e, _, _, _, sid, db := newLifecycleLedgerEnv(t, true)
	createSessionRow(t, db, sid)
	e.ws.AttachBlockRows(session.ID(sid))

	e.ws.BlockClearBoundary(session.ID(sid))

	deadline := time.Now().Add(wantWithin)
	msg, err := awaitFrame(e.conn, deadline, isNotification("block.cleared"))
	if err != nil {
		t.Fatalf("no block.cleared reached the subscriber: %v", err)
	}
	frame, ok := decodeFrame(msg)
	if !ok {
		t.Fatalf("block.cleared frame did not decode: %s", msg)
	}
	var params struct {
		SessionID   string  `json:"sessionId"`
		KeepEntryID *string `json:"keepEntryId"`
	}
	if err = json.Unmarshal(frame.Params, &params); err != nil {
		t.Fatalf("decode block.cleared params: %v", err)
	}
	if params.SessionID != sid {
		t.Fatalf("sessionId = %q, want the sighted session %q: the live tier's wipe is scoped by it (nocx-zg3k3.10.4)", params.SessionID, sid)
	}
	if params.KeepEntryID != nil {
		t.Fatalf("keepEntryId = %q, want null: nothing was open", *params.KeepEntryID)
	}
}

// TestBlockClearBoundary_AnEndedBlockIsNotTheErasuresInterval
// (nocx-1ebrs.66.1.17): the rows tier can state an interval's end before the
// lifecycle has published the completion that names it, and an erase sighted
// after that end happened in the interval that FOLLOWS — not in the block
// whose end the stream already holds. Naming the ended block as keepEntryId
// tells every attached client to keep exactly the block the erase hides,
// which is the block too many the e2e spec caught after `clear`.
func TestBlockClearBoundary_AnEndedBlockIsNotTheErasuresInterval(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	createSessionRow(t, db, sid)
	e.ws.AttachBlockRows(session.ID(sid))

	// The block on screen before the erase, with its rows.
	before := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}
	// Its end marker reaches the rows tier now; the completion that names
	// it — the fence — has not been ingested, so the end is parked and the
	// block is still the current one.
	fence := lifecycleFence(0x61)
	e.ws.BlockIntervalEnded(session.ID(sid), fence, 1, []emulator.Row{aStreamRow("final screen")}, false)

	e.ws.BlockClearBoundary(session.ID(sid))

	msg, err := awaitFrame(e.conn, time.Now().Add(wantWithin), isNotification("block.cleared"))
	if err != nil {
		t.Fatalf("no block.cleared reached the subscriber: %v", err)
	}
	frame, ok := decodeFrame(msg)
	if !ok {
		t.Fatalf("block.cleared frame did not decode: %s", msg)
	}
	var params struct {
		KeepEntryID *string `json:"keepEntryId"`
	}
	if err = json.Unmarshal(frame.Params, &params); err != nil {
		t.Fatalf("decode block.cleared params: %v", err)
	}
	if params.KeepEntryID != nil {
		t.Fatalf("keepEntryId = %q, want null: the erase was sighted after block %q's own end marker, so it happened in the interval that follows, and %q is one of the blocks the erase hides",
			*params.KeepEntryID, before, before)
	}
}

// TestBlockClearBoundary_AnEndedBlockIsHiddenEvenBeforeItSeals is the same
// sighting read back from the store: the block whose end marker had already
// reached the rows stream is hidden even though its own completion had not
// sealed its entry yet. A cursor scoped to sealed entries alone leaves that
// block to reappear on the next pane read, and the record is never deleted
// either way (nocx-zg3k3.10.3).
func TestBlockClearBoundary_AnEndedBlockIsHiddenEvenBeforeItSeals(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	createSessionRow(t, db, sid)
	e.ws.AttachBlockRows(session.ID(sid))

	before := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}
	fence := lifecycleFence(0x62)
	e.ws.BlockIntervalEnded(session.ID(sid), fence, 1, []emulator.Row{aStreamRow("final screen")}, false)

	e.ws.BlockClearBoundary(session.ID(sid))

	// The completion lands after the sighting, sealing the ended block. The
	// boundary is already written: it had to cover `before` when it was.
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(before), 0, fence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))

	page, err := db.Ledger().QueryEntries(context.Background(), content.LedgerQuery{
		Scope: content.ScopePane, PaneID: "01930000-0000-7000-8000-0000000000a1", Limit: 10,
	})
	if err != nil {
		t.Fatalf("QueryEntries: %v", err)
	}
	var ids []string
	for _, entry := range page.Entries {
		ids = append(ids, entry.ID)
	}
	for _, id := range ids {
		if id == before {
			t.Fatalf("the block %q whose end marker preceded the erase is still shown after the clear boundary: %v", before, ids)
		}
	}
	if _, err := db.Ledger().Entry(context.Background(), before); err != nil {
		t.Fatalf("the hidden entry is no longer readable by id — it must never be deleted: %v", err)
	}
}

// TestBlockClearBoundary_SuccessorOutputMarkEndsTheCurrentInterval
// (nocx-atpw5.1.12): the erase a `clear` makes is sighted on the rows plane,
// and so is `clear`'s own output-start mark (OSC 133 C, written by the shell's
// preexec hook before any of its output) — in that order, on the one ordered
// carrier. The previous command's end reaches the block stream on two other
// carriers: the lifecycle completion (behind a frame commit that is a store
// write) and the fence's sighting (behind the join). Either can still be in
// flight when the erase lands, because a person may type `clear` while the
// previous command runs and the shell then runs it the instant the prompt is
// back — which is exactly what the e2e does, its promptReady waits for the
// editor and not for the prompt. The successor's own output mark has arrived
// by then, and it says the interval that follows has begun its output: the
// current block is over for attribution, so the erase hides it instead of
// naming it as the block to keep.
func TestBlockClearBoundary_SuccessorOutputMarkEndsTheCurrentInterval(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	createSessionRow(t, db, sid)
	e.ws.AttachBlockRows(session.ID(sid))

	before := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}
	// Its own output-start mark, then the next command's: one mark per
	// interval, in the order the shell wrote them.
	e.ws.BlockOutputStartRow(session.ID(sid), 1)
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 1, 0, []emulator.Row{aStreamRow("")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}
	e.ws.BlockOutputStartRow(session.ID(sid), 2)

	e.ws.BlockClearBoundary(session.ID(sid))

	msg, err := awaitFrame(e.conn, time.Now().Add(wantWithin), isNotification("block.cleared"))
	if err != nil {
		t.Fatalf("no block.cleared reached the subscriber: %v", err)
	}
	frame, ok := decodeFrame(msg)
	if !ok {
		t.Fatalf("block.cleared frame did not decode: %s", msg)
	}
	var params struct {
		KeepEntryID *string `json:"keepEntryId"`
	}
	if err = json.Unmarshal(frame.Params, &params); err != nil {
		t.Fatalf("decode block.cleared params: %v", err)
	}
	if params.KeepEntryID != nil {
		t.Fatalf("keepEntryId = %q, want null: the interval after %q had already written its output-start mark when the erase was sighted, so %q is one of the blocks the erase hides",
			*params.KeepEntryID, before, before)
	}

	// The durable half agrees: the block is hidden from an ordinary pane
	// read, and its record is still there (nocx-zg3k3.10.3).
	page, err := db.Ledger().QueryEntries(context.Background(), content.LedgerQuery{
		Scope: content.ScopePane, PaneID: "01930000-0000-7000-8000-0000000000a1", Limit: 10,
	})
	if err != nil {
		t.Fatalf("QueryEntries: %v", err)
	}
	for _, entry := range page.Entries {
		if entry.ID == before {
			t.Fatalf("the block %q before the erase is still shown after the clear boundary: %+v", before, page.Entries)
		}
	}
	if _, err := db.Ledger().Entry(context.Background(), before); err != nil {
		t.Fatalf("the hidden entry is no longer readable by id — it must never be deleted: %v", err)
	}
}

// TestBlockClearBoundary_KeepsTheIntervalQueuedBehindAnEndedBlock is the
// same interleaving with the interval that follows already open: the ended
// block's close is still writing to the store when `clear` is submitted and
// installed behind it. The erase happened inside THAT interval, so that is
// the one kept — the ended block is hidden, and the `clear` block a person
// is watching stays.
func TestBlockClearBoundary_KeepsTheIntervalQueuedBehindAnEndedBlock(t *testing.T) {
	db := newLedgerStore(t)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	createSessionRow(t, db, sid)
	store := newBlockingAppendStore(db.Ledger())
	e.ws.blockRowsStore = store
	e.ws.AttachBlockRows(session.ID(sid))

	before := startsACommand(t, e, pub, lane, h, 2, "make watch")
	e.ws.blockStream.mu.Lock()
	block := e.ws.blockStream.current[session.ID(sid)]
	e.ws.blockStream.mu.Unlock()
	if block == nil {
		t.Fatal("the command's block never opened")
	}
	// The block's own row is held in the stream, and the flush that would
	// hand it to the store is started by this test and genuinely blocked in
	// storage — a gate the test holds, not a timing assumption.
	e.ws.blockStream.mu.Lock()
	e.ws.blockStream.flushing[session.ID(sid)] = true
	e.ws.blockStream.mu.Unlock()
	e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, "")
	e.ws.blockStream.mu.Lock()
	pending := e.ws.blockStream.pending[session.ID(sid)]
	delete(e.ws.blockStream.pending, session.ID(sid))
	e.ws.blockStream.beginFlushLocked(session.ID(sid), pending)
	e.ws.blockStream.mu.Unlock()
	if len(pending) == 0 {
		t.Fatal("the streamed row never reached the pending batch")
	}
	go e.ws.blockStream.flushPendingRows(context.Background(), e.ws, session.ID(sid), block, pending, nil)
	select {
	case <-store.entered:
	case <-time.After(wantWithin):
		t.Fatal("the flush never reached the store")
	}
	var once sync.Once
	release := func() { once.Do(func() { close(store.release) }) }
	t.Cleanup(func() {
		release()
		deadline := time.Now().Add(wantWithin)
		for {
			e.ws.blockStream.mu.Lock()
			flushing := e.ws.blockStream.flushing[session.ID(sid)]
			e.ws.blockStream.mu.Unlock()
			if !flushing {
				return
			}
			if time.Now().After(deadline) {
				t.Error("the flush never finished after the store was released")
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	})

	// The command finishes: its fence is published and its prompt is ready,
	// but its close parks behind the blocked append — the block is still the
	// current one, with its own end stated.
	fence := lifecycleFence(0x63)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(before), 0, fence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))
	e.ws.BlockIntervalEnded(session.ID(sid), fence, 1, []emulator.Row{aStreamRow("final screen")}, false)

	// `clear` runs: its block is installed behind the current one, inside
	// the window where the ended block has not left the stream yet.
	next := startsACommand(t, e, pub, lane, h, 5, "clear")

	e.ws.BlockClearBoundary(session.ID(sid))

	msg, err := awaitFrame(e.conn, time.Now().Add(wantWithin), isNotification("block.cleared"))
	if err != nil {
		t.Fatalf("no block.cleared reached the subscriber: %v", err)
	}
	frame, ok := decodeFrame(msg)
	if !ok {
		t.Fatalf("block.cleared frame did not decode: %s", msg)
	}
	var params struct {
		KeepEntryID *string `json:"keepEntryId"`
	}
	if err = json.Unmarshal(frame.Params, &params); err != nil {
		t.Fatalf("decode block.cleared params: %v", err)
	}
	if params.KeepEntryID == nil || *params.KeepEntryID != next {
		got := "null"
		if params.KeepEntryID != nil {
			got = *params.KeepEntryID
		}
		t.Fatalf("keepEntryId = %q, want %q: the erase was sighted inside the interval submitted behind the ended block %q, and the ended block is one of the blocks the erase hides",
			got, next, before)
	}
}

// TestBlockCleared_OverTheWireConformsToContract validates the REAL result
// off the real socket (AGENTS.md rule 5's third check), rather than a
// payload the test built.
// TestBlockClearBoundary_DoesNotKeepAnIntervalWhoseCompletionArrived
// (nocx-atpw5.1.12): a command's end reaches the coordinator twice, on two
// carriers ADR-0074 says are ordered independently — the authenticated
// completion and the fence's sighting. The client's prompt returns on the
// completion, so a person who types `clear` the moment the prompt is back can
// have the erase sighted while the rows plane has not yet delivered the
// previous interval's end marker. That interval is over all the same: its
// authenticated completion has arrived, so the erase cannot be inside it, and
// the block it left must not be the one the client is told to keep.
func TestBlockClearBoundary_DoesNotKeepAnIntervalWhoseCompletionArrived(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	createSessionRow(t, db, sid)
	e.ws.AttachBlockRows(session.ID(sid))

	before := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}

	// A finishes. The completion is the half the client's prompt_ready
	// follows, so it has arrived by the time a person can type `clear`; the
	// fence's own sighting — a rows-plane event — has not.
	fence := lifecycleFence(0x61)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(before), 0, fence)))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 4, lifecyclePromptEvt()))

	e.ws.BlockClearBoundary(session.ID(sid))

	msg, err := awaitFrame(e.conn, time.Now().Add(wantWithin), isNotification("block.cleared"))
	if err != nil {
		t.Fatalf("no block.cleared reached the subscriber: %v", err)
	}
	frame, ok := decodeFrame(msg)
	if !ok {
		t.Fatalf("block.cleared frame did not decode: %s", msg)
	}
	var params struct {
		KeepEntryID *string `json:"keepEntryId"`
	}
	if err = json.Unmarshal(frame.Params, &params); err != nil {
		t.Fatalf("decode block.cleared params: %v", err)
	}
	if params.KeepEntryID != nil {
		t.Fatalf("keepEntryId = %q, want null: %q's authenticated completion has arrived, so the erase cannot be inside its interval",
			*params.KeepEntryID, before)
	}
}

func TestBlockCleared_OverTheWireConformsToContract(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	createSessionRow(t, db, sid)
	e.ws.AttachBlockRows(session.ID(sid))
	startsACommand(t, e, pub, lane, h, 2, "clear")

	e.ws.BlockClearBoundary(session.ID(sid))

	deadline := time.Now().Add(wantWithin)
	msg, err := awaitFrame(e.conn, deadline, isNotification("block.cleared"))
	if err != nil {
		t.Fatalf("no block.cleared reached the subscriber: %v", err)
	}
	frame, ok := decodeFrame(msg)
	if !ok {
		t.Fatalf("block.cleared frame did not decode: %s", msg)
	}
	validateJSON(t, loadSchema(t, "block.cleared.schema.json"), frame.Params, "block.cleared params (real socket)")
}

// THE END, end marker first — the order ADR-0024 decision 7 says is real.
// The fence has not been seen yet, so the end waits (bounded) for its
// completion, and the completion resolves it: one meeting, either order.
func TestBlockIntervalEnded_WaitsForTheCompletionThatNamesIt(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("working")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}

	fence := lifecycleFence(0x45)
	// The end arrives while the kernel holds no fence for anyone.
	e.ws.BlockIntervalEnded(session.ID(sid), fence, 1, []emulator.Row{aStreamRow("final screen")}, false)
	if body := blockRowsBody(t, db, attempt); strings.Contains(body, "final screen") {
		t.Fatal("an unauthenticated end marker appended the closing rows")
	}

	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
	kept := streamRows(t, db, attempt)
	found := false
	for _, r := range kept {
		if r.Text == "final screen" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the parked end never resolved; rows = %+v", kept)
	}
}

// A TEARDOWN with no end marker seals what arrived. The interval's own end
// never will come; the rows already stored are the block's truth.
func TestDetachBlockRows_SealsAnUnendedBlock(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("partial")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}

	e.ws.DetachBlockRows(session.ID(sid))
	kept := streamRows(t, db, attempt)
	if len(kept) != 1 || kept[0].Text != "partial" {
		t.Fatalf("the sealed block lost what arrived: %+v", kept)
	}
	// And a detached session's rows are nobody's: the stream is inert.
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 5, 0, []emulator.Row{aStreamRow("late")}, ""); confirm {
		t.Fatal("a detached session's stream still answered")
	}
}

// THE INERT TODAY. Without a rows source the attempt-fact hook opens
// nothing: a block that opens and can never close is the defect, so until
// the halves merge and the wiring lands, no start may open one.
func TestBlockRowsStream_IsInertWithoutASource(t *testing.T) {
	e, pub, lane, h, _, db := newLifecycleLedgerEnv(t, true)

	attempt := startsACommand(t, e, pub, lane, h, 2, "make watch")
	if body := blockRowsBody(t, db, attempt); body != "" {
		t.Fatalf("a block opened with no rows source to feed it:\n%s", body)
	}
	if _, confirm := e.ws.BlockRowsArrived(lifecycleSessionOf(t, e), 0, 0, []emulator.Row{aStreamRow("x")}, ""); confirm {
		t.Fatal("rows were confirmed with no source attached")
	}
}

// Rows outside an authenticated attempt are prompt scroll, not the next
// command's output. They are dropped, and not confirmed: the mark means
// stored (nocx-zg3k3.5.3), and no artifact holds them.
func TestBlockRowsArrived_NoAttemptRowsAreDroppedUnconfirmed(t *testing.T) {
	e, _, _, _, sid, _ := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 7, 0, []emulator.Row{aStreamRow("prompt")}, "")
	if confirm || written != 0 {
		t.Fatalf("no-attempt rows ack = (%d, %v), want (0, false)", written, confirm)
	}
	e.ws.blockStream.mu.Lock()
	defer e.ws.blockStream.mu.Unlock()
	if len(e.ws.blockStream.pending[session.ID(sid)]) != 0 {
		t.Fatal("no-attempt rows were retained for a future command")
	}
}

// lifecycleSessionOf is the session id the env's lane is registered to.
func lifecycleSessionOf(t *testing.T, e *lifecycleTestEnv) session.ID {
	t.Helper()
	e.ws.lifecycleMu.Lock()
	defer e.ws.lifecycleMu.Unlock()
	for _, id := range e.ws.lifecycleLanes {
		return id
	}
	t.Fatal("the env registered no lane")
	return ""
}

// THE READ-BACK, OVER THE WIRE (AGENTS.md rule 5's third check): rows the
// store holds come back through the EXISTING read path — ledger.get's
// metadata and ledger.artifact's body — off a real socket, and the body
// parses line by line into the vocabulary the contract declares. The
// command here is driven through the real submit-and-authenticated-start
// path, so what the wire answers is what the coordinator stored, not a
// payload the test assembled.
func TestBlockRowsReadBack_OverTheWireConformsToContract(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "printf 'a\\nb\\n'")
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
		aStreamRow("a"), aStreamRow("b"),
	}, ""); !confirm {
		t.Fatal("the streamed rows were not confirmed")
	}
	fence := lifecycleFence(0x46)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
	e.ws.BlockIntervalEnded(session.ID(sid), fence, 2, []emulator.Row{aStreamRow("done")}, false)

	// The artifact id, off ledger.get's metadata (what a restored block's
	// client reads first).
	getResp := jsonrpcCallWithID(t, e.conn, "ledger.get", map[string]any{"id": attempt}, 51)
	getSchema := loadSchema(t, "ledger.get.schema.json")
	var getEnvelope struct {
		Result json.RawMessage  `json:"result"`
		Error  *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(getResp, &getEnvelope); err != nil {
		t.Fatalf("ledger.get response: %v", err)
	}
	if getEnvelope.Error != nil {
		t.Fatalf("ledger.get refused the block's entry: %+v", getEnvelope.Error)
	}
	var getResult map[string]any
	if err := json.Unmarshal(getEnvelope.Result, &getResult); err != nil {
		t.Fatalf("ledger.get result: %v", err)
	}
	if err := getSchema.Validate(getResult); err != nil {
		t.Fatalf("ledger.get does not conform to its contract: %v", err)
	}

	// The body, off ledger.artifact.
	artifactID := rowsArtifactID(t, db, attempt)
	artResp := jsonrpcCallWithID(t, e.conn, "ledger.artifact", map[string]any{"id": artifactID}, 52)
	artSchema := loadSchema(t, "ledger.artifact.schema.json")
	rowsSchema := loadSchema(t, "ledger.blockRows.schema.json")
	var artEnvelope struct {
		Result json.RawMessage  `json:"result"`
		Error  *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(artResp, &artEnvelope); err != nil {
		t.Fatalf("ledger.artifact response: %v", err)
	}
	if artEnvelope.Error != nil {
		t.Fatalf("ledger.artifact refused the block's body: %+v", artEnvelope.Error)
	}
	var artResult map[string]any
	if err := json.Unmarshal(artEnvelope.Result, &artResult); err != nil {
		t.Fatalf("ledger.artifact result: %v", err)
	}
	if err := artSchema.Validate(artResult); err != nil {
		t.Fatalf("ledger.artifact does not conform to its contract: %v", err)
	}
	body, _ := artResult["body"].(string)
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("the body holds %d lines, want the two streamed rows and the closing screen", len(lines))
	}
	for i, line := range lines {
		var doc any
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		if err := rowsSchema.Validate(doc); err != nil {
			t.Fatalf("stored line %d does not conform to ledger.blockRows.schema.json: %v", i, err)
		}
	}
}

func rowsArtifactID(t *testing.T, db content.ContentDB, entryID string) string {
	t.Helper()
	row, err := db.Ledger().Entry(context.Background(), entryID)
	if err != nil {
		t.Fatalf("Entry: %v", err)
	}
	if row == nil {
		t.Fatalf("no entry %s", entryID)
	}
	for _, ex := range row.Executions {
		for i := range ex.Artifacts {
			if ex.Artifacts[i].MediaType == content.MediaBlockRows {
				return ex.Artifacts[i].ID
			}
		}
	}
	t.Fatalf("entry %s carries no block rows artifact", entryID)
	return ""
}

// blockRowsSummaryOf reads a sealed block's summary the way a reader does:
// the artifact's payload, which the close rewrote to it.
func blockRowsSummaryOf(t *testing.T, db content.ContentDB, entryID string) (lost, dropped uint64) {
	t.Helper()
	row, err := db.Ledger().Entry(context.Background(), entryID)
	if err != nil {
		t.Fatalf("Entry(%s): %v", entryID, err)
	}
	for _, ex := range row.Executions {
		for _, artifact := range ex.Artifacts {
			if artifact.MediaType != content.MediaBlockRows {
				continue
			}
			stored, err := db.Ledger().Artifact(context.Background(), artifact.ID)
			if err != nil {
				t.Fatalf("Artifact(%s): %v", artifact.ID, err)
			}
			var summary struct {
				LostRows    uint64 `json:"lostRows"`
				DroppedRows uint64 `json:"droppedRows"`
			}
			if err := json.Unmarshal([]byte(stored.Payload), &summary); err != nil {
				t.Fatalf("decode the block's summary %q: %v", stored.Payload, err)
			}
			return summary.LostRows, summary.DroppedRows
		}
	}
	t.Fatalf("entry %s has no block rows artifact", entryID)
	return 0, 0
}

// A loss-only delivery (nocx-2v80t.3.26, finding 4) — no rows, a loss at the
// gap it names — is how the helper states a hole at the very end of an
// interval. It used to be discarded here before it reached the store, so the
// block's summary said nothing was lost. It reaches the summary, the ack
// moves to the end of the gap, and the closing screen lands after the hole.
// Paired with the ordinary tail, which records no loss.
func TestBlockRowsArrived_ALossOnlyDeliveryReachesTheSummary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hole     bool
		wantLost uint64
	}{
		{name: "a hole at the tail", hole: true, wantLost: 1},
		{name: "the ordinary tail", hole: false, wantLost: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
			e.ws.AttachBlockRows(session.ID(sid))
			attempt := startsACommand(t, e, pub, lane, h, 2, "cat big")

			if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{
				aStreamRow("one"), aStreamRow("two"),
			}, ""); !confirm {
				t.Fatal("the ordinary rows were not confirmed")
			}
			endRow := uint64(2)
			if tc.hole {
				written, confirm := e.ws.BlockRowsArrived(session.ID(sid), 3, 1, nil, "")
				if !confirm || written != 3 {
					t.Fatalf("the loss-only delivery was answered (%d, %v), want confirmed through 3", written, confirm)
				}
				endRow = 3
			}
			fence := lifecycleFence(0x61)
			mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
			e.ws.BlockIntervalEnded(session.ID(sid), fence, endRow, []emulator.Row{aStreamRow("$ ")}, false)

			assertBlockSealed(t, db, attempt)
			lost, dropped := blockRowsSummaryOf(t, db, attempt)
			if lost != tc.wantLost || dropped != 0 {
				t.Fatalf("summary lost=%d dropped=%d, want lost=%d dropped=0", lost, dropped, tc.wantLost)
			}
			rows := streamRows(t, db, attempt)
			if len(rows) != 3 || rows[2].Text != "$ " || rows[2].From != endRow {
				t.Fatalf("stored rows = %+v, want one, two and the closing screen at %d", rows, endRow)
			}
		})
	}
}

// The same loss-only tail, arriving while an earlier append is still being
// flushed, is held with the rows and split to the interval it ends — a hole
// at the end row belongs to the interval that END closes, never to the next.
func TestBlockRowsPendingLossOnlyTailStaysWithItsInterval(t *testing.T) {
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	first := startsACommand(t, e, pub, lane, h, 2, "printf first")
	firstFence := lifecycleFence(0x71)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(first), 0, firstFence)))
	e.ws.blockStream.mu.Lock()
	e.ws.blockStream.flushing[session.ID(sid)] = true
	e.ws.blockStream.mu.Unlock()
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("first-tail")}, ""); confirm {
		t.Fatal("rows queued behind a flush were acknowledged early")
	}
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 2, 1, nil, ""); confirm {
		t.Fatal("a loss queued behind a flush was acknowledged early")
	}
	e.ws.blockStream.mu.Lock()
	e.ws.blockStream.flushing[session.ID(sid)] = false
	e.ws.blockStream.mu.Unlock()

	e.ws.BlockIntervalEnded(session.ID(sid), firstFence, 2, []emulator.Row{aStreamRow("first-final")}, false)

	assertBlockSealed(t, db, first)
	if lost, _ := blockRowsSummaryOf(t, db, first); lost != 1 {
		t.Fatalf("the first block's summary names %d lost, want the tail's 1", lost)
	}
	rows := streamRows(t, db, first)
	if len(rows) != 2 || rows[1].Text != "first-final" || rows[1].From != 2 {
		t.Fatalf("first block rows = %+v, want first-tail and the closing screen at 2", rows)
	}
}

// A clear whose durable half failed is not announced as done (nocx-2v80t.3.26,
// finding 7): the store never recorded the cursor, so a reconnect would show
// every block the live removal hid, and the live half and the read-time half
// would disagree about what is visible — the one thing block.cleared's
// contract says they never do. Paired with TestBlockClearBoundary_Keeps…,
// where the write succeeds and the notification follows.
func TestBlockClearBoundary_AClearThatDidNotPersistIsNotAnnounced(t *testing.T) {
	db := newLedgerStore(t)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	createSessionRow(t, db, sid)
	e.ws.blockRowsStore = &clearFailureBlockStore{closeFailureBlockStore{ledger: db.Ledger()}}
	e.ws.AttachBlockRows(session.ID(sid))
	attempt := startsACommand(t, e, pub, lane, h, 2, "clear")

	e.ws.BlockClearBoundary(session.ID(sid))

	// An observable event AFTER the clear on the same ordered socket: once
	// block.grew has arrived, anything the clear sent is already in the inbox.
	if _, confirm := e.ws.BlockRowsArrived(session.ID(sid), 0, 0, []emulator.Row{aStreamRow("after")}, ""); !confirm {
		t.Fatal("the streamed row was not confirmed")
	}
	if _, err := awaitFrame(e.conn, time.Now().Add(wantWithin), isNotification("block.grew")); err != nil {
		t.Fatalf("no block.grew reached the subscriber: %v", err)
	}
	if msg, ok := inboxOf(e.conn).take(isNotification("block.cleared")); ok {
		t.Fatalf("a clear the store never recorded was announced as done: %s", msg)
	}
	if rows := streamRows(t, db, attempt); len(rows) != 1 {
		t.Fatalf("the running block holds %d rows, want 1", len(rows))
	}
}

type clearFailureBlockStore struct{ closeFailureBlockStore }

func (s *clearFailureBlockStore) RecordClearBoundary(context.Context, content.RecordClearBoundary) (content.ClearBoundaryRecorded, error) {
	return content.ClearBoundaryRecorded{}, fmt.Errorf("injected clear boundary failure")
}

// awaitBlockClosed answers the next block.closed the subscriber hears, its
// params validated against the contract off the real socket.
func awaitBlockClosed(t *testing.T, e *lifecycleTestEnv) blockClosedParams {
	t.Helper()
	msg, err := awaitFrame(e.conn, time.Now().Add(wantWithin), isNotification("block.closed"))
	if err != nil {
		t.Fatalf("no block.closed reached the subscriber: %v", err)
	}
	frame, ok := decodeFrame(msg)
	if !ok {
		t.Fatalf("block.closed frame did not decode: %s", msg)
	}
	validateJSON(t, loadSchema(t, "block.closed.schema.json"), frame.Params, "block.closed params (real socket)")
	var got blockClosedParams
	if err := json.Unmarshal(frame.Params, &got); err != nil {
		t.Fatalf("block.closed params: %v", err)
	}
	return got
}

// EVERY RESOLVED END IS SAID (nocx-2v80t.3.27). The renderer finishes a
// block on block.closed and on nothing else, so an end the coordinator
// resolved for a block the store did not keep has to be said too — the
// renderer cannot know that no notification is coming. The kept case is the
// pair: the same end, the same notification, and `kept` says which it was.
func TestBlockIntervalEnded_EveryResolvedEndSaysBlockClosed(t *testing.T) {
	t.Run("kept: the store holds the block's rows", func(t *testing.T) {
		e, pub, lane, h, sid, _ := newLifecycleLedgerEnv(t, true)
		e.ws.AttachBlockRows(session.ID(sid))
		attempt := startsACommand(t, e, pub, lane, h, 2, "make watch")
		fence := lifecycleFence(0x51)
		mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
		e.ws.BlockIntervalEnded(session.ID(sid), fence, 0, []emulator.Row{aStreamRow("done")}, false)

		got := awaitBlockClosed(t, e)
		if got.EntryID != attempt || !got.Kept {
			t.Fatalf("block.closed = %+v, want entry %q kept", got, attempt)
		}
	})

	t.Run("not kept: output retention refused the block", func(t *testing.T) {
		policy := content.NewPolicy()
		policy.SetOutputEnabled(false)
		db := newLedgerStoreWithPolicy(t, policy)
		e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
		e.ws.AttachBlockRows(session.ID(sid))
		attempt := startsACommand(t, e, pub, lane, h, 2, "make secret")
		fence := lifecycleFence(0x52)
		mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
		e.ws.BlockIntervalEnded(session.ID(sid), fence, 0, []emulator.Row{aStreamRow("classified")}, false)

		got := awaitBlockClosed(t, e)
		if got.EntryID != attempt || got.Kept {
			t.Fatalf("block.closed = %+v, want entry %q not kept", got, attempt)
		}
	})

	t.Run("no block at all: a shell-originated attempt with no store", func(t *testing.T) {
		e, pub, lane, h, sid, _ := newLifecycleLedgerEnv(t, false)
		e.ws.AttachBlockRows(session.ID(sid))
		shellID := lifecycle.AttemptID("att-shell-closed")
		fence := lifecycleFence(0x53)
		mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 2, lifecycleStartEvt(&shellID, "ls")))
		// The end marker first this time: it parks until the completion
		// names its fence, and the meeting is what closes it.
		e.ws.BlockIntervalEnded(session.ID(sid), fence, 0, []emulator.Row{aStreamRow("a b c")}, false)
		mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(shellID, 0, fence)))

		got := awaitBlockClosed(t, e)
		if got.EntryID != string(shellID) || got.Kept {
			t.Fatalf("block.closed = %+v, want entry %q not kept", got, shellID)
		}
	})
}

// THE SESSION'S END settles what is still open (ADR-0074 decision 3): a
// completion whose end marker never came, and a block whose command never
// ended, are each said closed at the detach — the renderer waits for
// block.closed and nothing after this can send it (nocx-2v80t.3.27).
func TestHelperSessionEnded_SaysEveryUnendedBlockClosed(t *testing.T) {
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))

	attempt := startsACommand(t, e, pub, lane, h, 2, "make watch")
	fence := lifecycleFence(0x54)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 3, lifecycleCompleteEvt(lifecycle.AttemptID(attempt), 0, fence)))
	// No end marker: the helper went away first.
	e.ws.HelperSessionEnded(session.ID(sid))

	got := awaitBlockClosed(t, e)
	if got.EntryID != attempt || !got.Kept {
		t.Fatalf("block.closed = %+v, want entry %q kept", got, attempt)
	}
	if got.ScreenAnchor != nil {
		t.Fatalf("detach close anchor = %+v, want null because no ending screen was captured", got.ScreenAnchor)
	}
}

// The struct half of the contract: both answers of `kept` marshal to what
// the schema accepts, and `kept` is sent even when false — a false that the
// encoder dropped would read as a missing required field.
func TestHeldBytesCountsAnchorOnlyPendingEnd(t *testing.T) {
	sid := session.ID("s-anchor-only")
	anchor := &proto.OutputStartScreenAnchor{
		Row: 7, ScreenRevision: 3, BufferKind: "normal", BufferInstance: "1", Cols: 80, Rows: 24,
	}
	bs := &blockStream{
		pendingCloses: map[session.ID][]pendingEnd{
			sid: {{screenAnchor: anchor}},
		},
	}

	if got, want := bs.heldBytesLocked(sid), screenAnchorBytes(anchor); got != want {
		t.Fatalf("held bytes for anchor-only end = %d, want %d", got, want)
	}
}

func TestBlockClosed_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "block.closed.schema.json")
	anchor := &proto.OutputStartScreenAnchor{
		Row: 73, ScreenRevision: 12, BufferKind: "alternate", BufferInstance: "18446744073709551615", Cols: 80, Rows: 24,
	}
	for _, p := range []blockClosedParams{
		{EntryID: "e1", Kept: true, ScreenAnchor: anchor},
		{EntryID: "e2", Kept: false, ScreenAnchor: nil},
	} {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("marshal %+v: %v", p, err)
		}
		validateJSON(t, schema, raw, "block.closed params (DTO)")
	}
}

// THE PATHS THAT END A BLOCK WITHOUT A COMPLETION each say block.closed too
// (nocx-2v80t.3.30): the renderer closes a block on that notification alone,
// so an end the stream settles in silence is a block running forever on
// screen.
func TestBlockClosed_EndsWithoutACompletionAreSaid(t *testing.T) {
	t.Run("an attempt gone unknown whose block never opened", func(t *testing.T) {
		e, _, _, _, sid, _ := newLifecycleLedgerEnv(t, true)
		e.ws.AttachBlockRows(session.ID(sid))
		e.ws.blockStream.abandonAttempt(context.Background(), e.ws, session.ID(sid), "att-never-opened")

		got := awaitBlockClosed(t, e)
		if got.EntryID != "att-never-opened" || got.Kept {
			t.Fatalf("block.closed = %+v, want entry att-never-opened not kept", got)
		}
	})

	t.Run("an environment entry with no store: the block is tracked, unkept", func(t *testing.T) {
		e, pub, lane, h, sid, _ := newLifecycleLedgerEnv(t, false)
		e.ws.AttachBlockRows(session.ID(sid))
		sshID := lifecycle.AttemptID("att-ssh-nostore")
		mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 2, lifecycleStartEvt(&sshID, "ssh host")))

		var noFence [32]byte
		e.ws.BlockIntervalEnded(session.ID(sid), noFence, 0, nil, false)

		got := awaitBlockClosed(t, e)
		if got.EntryID != string(sshID) || got.Kept {
			t.Fatalf("block.closed = %+v, want entry %q not kept", got, sshID)
		}
	})
}

func TestBlockRowsEarlyOutputAnchorPrecedesStoredGrowth(t *testing.T) {
	schema := loadSchema(t, "block.outputStart.schema.json")
	e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
	id := session.ID(sid)
	e.ws.AttachBlockRows(id)
	gate := newStoreGate()
	e.ws.blockRowsStore = &gatedBlockStore{LedgerRepository: db.Ledger(), gate: gate}
	t.Cleanup(gate.open)

	const command = "printf output"
	submitted := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(h.Domain), command), 41))
	done := make(chan error, 1)
	go func() {
		done <- pub.Ingest(t.Context(), "T", lifecycleEnv(lane, h, 2, lifecycleStartEvt(nil, command)))
	}()
	gate.waitEntered(t, "the authenticated Start's block open")

	// The rows carrier is independent of the lifecycle frame. It can deliver
	// the screen anchor and departed rows while Start still owns the open.
	e.ws.BlockOutputStartRowWithAnchor(id, 20, proto.OutputStartScreenAnchor{
		Row: 7, ScreenRevision: 12, BufferKind: "normal", BufferInstance: "1", Cols: 80, Rows: 24,
	})
	if up, ok := e.ws.BlockRowsArrived(id, 20, 0, []emulator.Row{aStreamRow("GET-001")}, ""); ok || up != 0 {
		t.Fatalf("pending row = (%d, %v), want unconfirmed until the open", up, ok)
	}
	gate.open()
	select {
	case ingestErr := <-done:
		if ingestErr != nil {
			t.Fatalf("ingest Start: %v", ingestErr)
		}
	case <-time.After(wantWithin):
		t.Fatal("Start did not finish after the open was released")
	}

	// Growth without the screen anchor releases every stored row into the
	// running body, even when the painted live grid still shows that row.
	raw, readErr := awaitFrame(e.conn, time.Now().Add(wantWithin), isAnyNotification("block.outputStart", "block.grew"))
	if readErr != nil {
		t.Fatalf("read anchor or growth: %v", readErr)
	}
	frame, ok := decodeFrame(raw)
	if !ok {
		t.Fatalf("invalid notification: %s", raw)
	}
	if frame.Method != "block.outputStart" {
		t.Fatalf("first output notification = %s, want block.outputStart before block.grew", frame.Method)
	}
	validateJSON(t, schema, frame.Params, "cached block.outputStart params")
	var anchor blockOutputStartParams
	if err := json.Unmarshal(frame.Params, &anchor); err != nil {
		t.Fatal(err)
	}
	if anchor.EntryID != submitted.ID || anchor.Row != 7 || anchor.FromRow != 20 || anchor.ScreenRevision != 12 {
		t.Fatalf("wrong anchor for the started block: %+v", anchor)
	}
	readNotification(t, e.conn, "block.grew", wantWithin)
	rows := streamRows(t, db, submitted.ID)
	if len(rows) != 1 || rows[0].From != 20 || rows[0].Text != "GET-001" {
		t.Fatalf("stored rows = %+v, want GET-001 once at row 20", rows)
	}
}

func TestBlockOutputStart_OverTheWireConformsToContract(t *testing.T) {
	schema := loadSchema(t, "block.outputStart.schema.json")
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnv(t, true)
	e.ws.AttachBlockRows(session.ID(sid))
	entry := startsACommand(t, e, pub, lane, h, 2, "printf output")
	e.ws.BlockOutputStartRowWithAnchor(session.ID(sid), 900, proto.OutputStartScreenAnchor{
		Row: 4, ScreenRevision: 12, BufferKind: "alternate", BufferInstance: "2", Cols: 80, Rows: 24,
	})
	params := readNotification(t, e.conn, "block.outputStart", wantWithin)
	validateJSON(t, schema, params, "block.outputStart params")
	var got blockOutputStartParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	if got.EntryID != entry || got.Row != 4 || got.FromRow != 900 || got.ScreenRevision != 12 || got.BufferKind != "alternate" || got.BufferInstance != "2" || got.Cols != 80 || got.Rows != 24 {
		t.Fatalf("anchor = %+v; must carry screen row 4 AND stream row 900", got)
	}
}

func TestRepeatedOutputAnchorPreservesBlockAndStreamCursor_OverTheWireConformsToContract(t *testing.T) {
	for _, recovered := range []bool{false, true} {
		name := "fresh"
		if recovered {
			name = "recovered"
		}
		t.Run(name, func(t *testing.T) {
			schema := loadSchema(t, "block.outputStart.schema.json")
			e, pub, lane, h, sid, db := newLifecycleLedgerEnv(t, true)
			id := session.ID(sid)
			e.ws.AttachBlockRows(id)
			entry := startsACommand(t, e, pub, lane, h, 2, "top")
			bs := e.ws.blockStream
			bs.mu.Lock()
			current := bs.current[id]
			current.recoveredOutputInterval = recovered
			current.awaitingOutputReplay = recovered
			bs.mu.Unlock()
			revision := uint64(12)
			for _, row := range []uint64{4, 0, 0} {
				e.ws.BlockOutputStartRowWithAnchor(id, 0, proto.OutputStartScreenAnchor{
					Row: row, ScreenRevision: revision, BufferKind: "normal", BufferInstance: "1", Cols: 80, Rows: 24,
				})
				params := readNotification(t, e.conn, "block.outputStart", wantWithin)
				validateJSON(t, schema, params, "repeated block.outputStart params")
				var got blockOutputStartParams
				if err := json.Unmarshal(params, &got); err != nil {
					t.Fatal(err)
				}
				if got.EntryID != entry || got.FromRow != 0 || got.Row != row || got.ScreenRevision != revision {
					t.Fatalf("anchor = %+v", got)
				}
				bs.mu.Lock()
				same := bs.current[id] == current
				successor := current.successorMarked
				cursor := current.expectedFirstRow
				artifact := current.artifactID
				bs.mu.Unlock()
				if !same || successor || cursor != 0 || artifact == "" {
					t.Fatalf("repaint changed block: same=%v successor=%v cursor=%d artifact=%s", same, successor, cursor, artifact)
				}
				revision++
			}
			if up, ok := e.ws.BlockRowsArrived(id, 0, 0, []emulator.Row{aStreamRow("summary")}, ""); !ok || up != 1 {
				t.Fatalf("rows = (%d,%v)", up, ok)
			}
			rows := streamRows(t, db, entry)
			if len(rows) != 1 || rows[0].Text != "summary" || rows[0].From != 0 {
				t.Fatalf("artifact rows = %+v", rows)
			}
		})
	}
}

func TestBlockOutputStart_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "block.outputStart.schema.json")
	for _, p := range []blockOutputStartParams{
		{EntryID: "e1", Row: 0, FromRow: 0, ScreenRevision: 0, BufferKind: "normal", BufferInstance: "1", Cols: 1, Rows: 1},
		{EntryID: "e2", Row: 4, FromRow: 900, ScreenRevision: 12, BufferKind: "alternate", BufferInstance: "18446744073709551615", Cols: 80, Rows: 24},
	} {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("marshal %+v: %v", p, err)
		}
		validateJSON(t, schema, raw, "block.outputStart params (DTO)")
	}
}
