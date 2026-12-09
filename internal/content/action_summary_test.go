package content_test

// What one TOOL step says about itself before anybody opens it
// (nocx-imadt.1.1, ALX-2838).
//
// THE PROPERTY THIS FILE IS ABOUT is that the account is READ, never
// remembered: the outcome is the entry's own recorded status, the interval is
// that attempt's own recorded start and end, and the preview is a bounded
// prefix of the body the durable path already masked and kept. That is what
// makes the live frame and the restored one the same answer — and it is why
// every case below goes through the store's public seam rather than through a
// second derivation a test could agree with.
//
// The paired ends matter as much as the happy path (AGENTS.md rule 3): an
// outcome with no body, a body that is not the whole of what was printed, and
// an attempt nobody closed are three different rows, and each says something
// the other two do not.

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/shady2k/nocx/internal/content"
)

// submitStep records one action entry the way the kernel does and returns its
// id: the row a TOOL step is drawn from.
func submitStep(t *testing.T, led content.LedgerRepository, id string, opensBlock bool) string {
	t.Helper()
	payload := map[string]any{"tool": "session.read", "effect": string(content.EffectObserve)}
	if opensBlock {
		// A call that became a block of its own: the block is its account and
		// the wire says null for its summary (ADR-0040).
		payload["opensBlock"] = true
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("action payload: %v", err)
	}
	res, err := led.Submit(context.Background(), content.SubmitEntry{
		ID: id, Client: "agent", EnvironmentID: "local",
		Cwd: "/repo", Kind: content.EntryAction, Intent: "session.read", Payload: string(raw),
	})
	if err != nil {
		t.Fatalf("Submit action %s: %v", id, err)
	}
	return res.ID
}

// startStep opens the attempt the step's interval is read from.
func startStep(t *testing.T, led content.LedgerRepository, entryID string) int64 {
	t.Helper()
	executor := "agent"
	execID, err := led.StartExecution(context.Background(), content.StartExecution{
		EntryID: entryID, Attempt: 1, Executor: &executor,
	})
	if err != nil {
		t.Fatalf("StartExecution(%s): %v", entryID, err)
	}
	return execID
}

// finishStep closes the attempt with the recorded outcome the summary must
// report, and the body capture that precedes it is what a preview is read
// from.
func finishStep(t *testing.T, led content.LedgerRepository, execID int64, status content.EntryStatus) content.ActionSummary {
	t.Helper()
	var got content.ActionSummary
	if err := led.FinishExecution(context.Background(), execID, content.FinishExecution{
		EndedAt:           time.Now().UnixMilli(),
		TerminationReason: content.TermCompleted,
		Status:            status,
		Summary:           &got,
	}); err != nil {
		t.Fatalf("FinishExecution(%d): %v", execID, err)
	}
	return got
}

// captureStep stores the attempt's masked body — the same write the kernel's
// recordToolResult makes, on the same seam.
func captureStep(t *testing.T, led content.LedgerRepository, entryID, body string, truncated *content.Truncation) {
	t.Helper()
	captured, err := led.CaptureOutput(context.Background(), content.CaptureOutput{
		EntryID: entryID, ArtifactID: uuid.NewString(),
		MediaType: content.MediaText, CaptureMethod: content.CaptureRawOutput, CaptureVersion: 1,
		Truncated: truncated, Seq: 1, Body: []byte(body),
	})
	if err != nil {
		t.Fatalf("CaptureOutput(%s): %v", entryID, err)
	}
	if !captured {
		t.Fatalf("CaptureOutput(%s) refused the body", entryID)
	}
}

// The whole of the ordinary case: the outcome, the interval and the preview
// are the row's own recorded facts.
func TestActionSummary_ReportsTheRecordedOutcomeIntervalAndPreview(t *testing.T) {
	_, led := newLedger(t)
	envReady(t, led, "local")
	action := submitStep(t, led, "00000000-0000-7000-8000-0000000000a1", false)
	execID := startStep(t, led, action)
	captureStep(t, led, action, "Filesystem  Size  Used Avail\n/dev/disk1  460Gi  300Gi  160Gi", nil)
	got := finishStep(t, led, execID, content.EntrySuccess)
	if got.Outcome != content.EntrySuccess {
		t.Fatalf("outcome = %q, want success", got.Outcome)
	}
	if got.StartedAt == nil {
		t.Fatal("startedAt is null: the attempt recorded a start")
	}
	if got.DurationMs == nil || *got.DurationMs < 0 {
		t.Fatalf("durationMs = %v, want the recorded interval", got.DurationMs)
	}
	// One line: the body arrived with a newline and a row is one line.
	if got.Preview != "Filesystem Size Used Avail /dev/disk1 460Gi 300Gi 160Gi" {
		t.Fatalf("preview = %q, want the flattened body", got.Preview)
	}
	if got.Truncated != nil {
		t.Fatalf("truncated = %v, want null: nothing marked this body incomplete", *got.Truncated)
	}
}

// A failed call is a failure whatever its body says, and a success with no
// body is still a success. Asserted together because an outcome derived from
// the presence of text would pass either one alone.
func TestActionSummary_OutcomeIsTheRecordNotThePresenceOfABody(t *testing.T) {
	_, led := newLedger(t)
	envReady(t, led, "local")

	failed := submitStep(t, led, "00000000-0000-7000-8000-0000000000b1", false)
	failedExec := startStep(t, led, failed)
	captureStep(t, led, failed, "permission denied", nil)
	gotFailed := finishStep(t, led, failedExec, content.EntryFailure)

	empty := submitStep(t, led, "00000000-0000-7000-8000-0000000000b2", false)
	emptyExec := startStep(t, led, empty)
	gotEmpty := finishStep(t, led, emptyExec, content.EntrySuccess)

	if gotFailed.Outcome != content.EntryFailure || gotFailed.Preview != "permission denied" {
		t.Fatalf("failed step = %+v, want a failure that still shows its body", gotFailed)
	}

	if gotEmpty.Outcome != content.EntrySuccess {
		t.Fatalf("outcome of a bodyless success = %q, want success", gotEmpty.Outcome)
	}
	if gotEmpty.Preview != "" {
		t.Fatalf("preview of a bodyless step = %q, want empty — a placeholder is the renderer's sentence", gotEmpty.Preview)
	}
}

// The preview is bounded in CODE POINTS and says nothing about completeness:
// an ellipsis is a display fact and the wire's job is to say what is there.
func TestActionSummary_APreviewIsOneBoundedLineWithoutAnEllipsis(t *testing.T) {
	_, led := newLedger(t)
	envReady(t, led, "local")
	action := submitStep(t, led, "00000000-0000-7000-8000-0000000000c1", false)
	execID := startStep(t, led, action)
	// More than StepPreviewRunes Cyrillic runes: two bytes each, so a byte cut
	// would split a glyph and a byte bound would return a different count, and
	// the body has to outrun the bound or the assertions below test nothing.
	captureStep(t, led, action, strings.Repeat("я", content.StepPreviewRunes+64), nil)
	got := finishStep(t, led, execID, content.EntrySuccess)
	if n := utf8.RuneCountInString(got.Preview); n != content.StepPreviewRunes {
		t.Fatalf("preview is %d runes, want the %d-rune bound", n, content.StepPreviewRunes)
	}
	if strings.ContainsAny(got.Preview, "\n\r") {
		t.Fatalf("preview carries a line break: %q", got.Preview)
	}
	if strings.Contains(got.Preview, "…") || strings.Contains(got.Preview, "...") {
		t.Fatalf("preview drew an ellipsis: %q — incompleteness is a marker, not a glyph", got.Preview)
	}
}

// A body the durable path recorded as incomplete says so, and it says so in
// the same summary the outcome is in. The marker survives what the preview
// cannot: retention can take the text, and "this was already incomplete" stays
// true.
func TestActionSummary_ATruncatedBodySaysSoBesideItsPreview(t *testing.T) {
	_, led := newLedger(t)
	envReady(t, led, "local")
	action := submitStep(t, led, "00000000-0000-7000-8000-0000000000d1", false)
	execID := startStep(t, led, action)
	capCut := content.TruncCap
	captureStep(t, led, action, "the beginning of a long build log", &capCut)
	got := finishStep(t, led, execID, content.EntrySuccess)
	if got.Truncated == nil || *got.Truncated != content.TruncCap {
		t.Fatalf("truncated = %v, want cap — the row recorded an incomplete body", got.Truncated)
	}
	if got.Preview == "" {
		t.Fatal("preview is empty: an incomplete body is still a readable prefix")
	}
}

// An attempt nobody closed is not a spinner: the outcome is unknown, the
// start is whatever the store recorded, and the interval is null because half
// of it does not exist.
func TestActionSummary_AnUnsettledAttemptIsUnknownAndHasNoDuration(t *testing.T) {
	_, led := newLedger(t)
	envReady(t, led, "local")
	action := submitStep(t, led, "00000000-0000-7000-8000-0000000000e1", false)
	startStep(t, led, action)

	ctx := context.Background()
	turn := submitTurn(t, led, "00000000-0000-7000-8000-000000000099", "question")
	if _, err := led.AddCause(ctx, turn, action); err != nil {
		t.Fatal(err)
	}
	children, err := led.Caused(ctx, turn)
	if err != nil || len(children) != 1 || children[0].Summary == nil {
		t.Fatalf("Caused: children = %+v, err = %v", children, err)
	}
	got := children[0].Summary

	if got.Outcome != content.EntryUnknown {
		t.Fatalf("outcome = %q, want unknown for an unclosed attempt", got.Outcome)
	}
	if got.DurationMs != nil {
		t.Fatalf("durationMs = %d, want null: an interval with no end is not an interval", *got.DurationMs)
	}
}

func TestActionSummary_AContinuationCannotReuseAnOlderAttemptCapture(t *testing.T) {
	_, led := newLedger(t)
	envReady(t, led, "local")
	ctx := context.Background()
	action := submitStep(t, led, "00000000-0000-7000-8000-0000000000e2", false)
	first := startStep(t, led, action)
	captureStep(t, led, action, "previous attempt", nil)
	finishStep(t, led, first, content.EntryInterrupted)

	executor := "agent"
	second, err := led.StartExecution(ctx, content.StartExecution{
		EntryID: action, Attempt: 2, Executor: &executor,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := finishStep(t, led, second, content.EntryFailure)

	if got.Outcome != content.EntryFailure || got.Preview != "" || got.Truncated != nil {
		t.Fatalf("summary = %+v, want failure without a capture from this attempt", got)
	}
}

func TestActionSummary_FailedCloseLeavesNoReceipt(t *testing.T) {
	_, led := newLedger(t)
	envReady(t, led, "local")
	var got content.ActionSummary
	err := led.FinishExecution(context.Background(), 42, content.FinishExecution{
		EndedAt: time.Now().UnixMilli(), Status: content.EntrySuccess, Summary: &got,
	})
	if err == nil || got.Outcome != "" {
		t.Fatalf("uncommitted receipt = %+v, err = %v", got, err)
	}
}

// The restored turn reads the SAME account in one batched read: a step child
// that draws its own row carries a summary, and a child whose call became a
// block carries null — the block is its account (ADR-0040).
func TestCaused_FillsEachToolStepsSummaryAndNullForABlock(t *testing.T) {
	_, led := newLedger(t)
	ctx := context.Background()
	envReady(t, led, "local")

	turn := submitTurn(t, led, "00000000-0000-7000-8000-000000000010", "what is on disk?")
	step := submitStep(t, led, "00000000-0000-7000-8000-000000000011", false)
	stepExec := startStep(t, led, step)
	captureStep(t, led, step, "160Gi available", nil)
	live := finishStep(t, led, stepExec, content.EntrySuccess)

	opened := submitStep(t, led, "00000000-0000-7000-8000-000000000012", true)
	openedExec := startStep(t, led, opened)
	captureStep(t, led, opened, "the command's own output", nil)
	finishStep(t, led, openedExec, content.EntrySuccess)

	for _, child := range []string{step, opened} {
		if _, err := led.AddCause(ctx, turn, child); err != nil {
			t.Fatalf("AddCause(%s): %v", child, err)
		}
	}

	caused, err := led.Caused(ctx, turn)
	if err != nil {
		t.Fatalf("Caused: %v", err)
	}
	if len(caused) != 2 {
		t.Fatalf("caused = %d children, want 2", len(caused))
	}
	byID := map[string]content.CausedEntry{}
	for _, c := range caused {
		byID[c.EntryID] = c
	}
	gotStep, ok := byID[step]
	if !ok || gotStep.Summary == nil {
		t.Fatalf("the TOOL child carries no summary: %+v", gotStep)
	}
	if !reflect.DeepEqual(*gotStep.Summary, live) {
		t.Fatalf("summary = %+v, want the committed receipt %+v", *gotStep.Summary, live)
	}
	gotOpened, ok := byID[opened]
	if !ok {
		t.Fatal("the block-opening child is missing from the flow")
	}
	if gotOpened.Summary != nil {
		t.Fatalf("the block-opening child carries a summary: %+v — the block is its account", *gotOpened.Summary)
	}
}
