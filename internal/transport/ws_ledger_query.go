package transport

// ledger.query / ledger.get — the read path of the one authoritative ledger
// (nocx-rtg0.20, design §6.2 and §6.6).
//
// ledger.query IS THE ONLY ORDERING IMPLEMENTATION. The frontend cache
// renders what it holds and never answers a recall query with an ordering of
// its own, or the same keystroke returns different results depending on which
// pane it came from. The order is ingest_seq DESC — the backend-assigned
// total order (§6.3), so two windows submitting inside one millisecond still
// have an order, which a wall clock cannot give them and a UUIDv7 does not
// claim to.
//
// WHAT CROSSES. Ledger facts, on the control plane, as AD-1 permits since
// nocx-m64b — never a raw byte and never a chunk body. The detail read
// returns artifact METADATA precisely because "the recall read must not haul
// bytes" (ADR-0019 §6): the bodies are fetched one artifact at a time, by
// whoever actually wants them.
//
// WHAT THIS FILE DOES NOT DECIDE. Three facts have owners elsewhere and are
// READ here, never re-derived:
//
//   - the host a row ran on — the environment resolved by the page's own
//     join (nocx-rtg0.25, Environment.Host);
//   - the redaction receipt — content.EntryMaskingOf over the entry payload
//     the open wrote (nocx-rtg0.24). Re-running the detector over the stored
//     text would be a second owner of one fact, and would mask text that is
//     already masked;
//   - the exit code — content.ShellExitCodeOf over the shell arm of the same
//     payload.
//
// The result shapes are declared once in contracts/ledger.query.schema.json
// and contracts/ledger.get.schema.json.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/secrets"
)

// ── wire shapes ───────────────────────────────────────────────────────────

// ledgerEntryWire is one row of recall. It carries every per-entry column
// history.query's contract declares, plus the ledger's own identity (seq and
// the environment), so the cutover in nocx-rtg0.19 is a mapping rather than a
// second read.
//
// Nothing here is omitempty: the schema requires every key, and a field that
// disappears when it is empty is a field the renderer has to special-case.
type ledgerEntryWire struct {
	ID    string `json:"id"`
	Seq   int64  `json:"seq"`
	EnvID string `json:"environmentId"`
	// Host is the environment's endpoint, "" for the local machine — and
	// NULL when no environment row carries the entry's environment_id, which
	// is "unknown" and must not be rendered as "local".
	Host *string `json:"host"`
	Cwd  string  `json:"cwd"`
	Kind string  `json:"kind"`
	// Source is who submitted the content or intent this row represents —
	// entries.source, never derived from the kind. The restore badge is
	// painted from it (frontend/src/restore-client.ts).
	Source      string `json:"source"`
	Intent      string `json:"intent"`
	Phase       string `json:"phase"`
	Status      string `json:"status"`
	SubmittedAt int64  `json:"submittedAt"`
	StartedAt   *int64 `json:"startedAt"`
	EndedAt     *int64 `json:"endedAt"`
	DurationMs  *int64 `json:"durationMs"`
	// ExitCode is the shell arm's fact. Null is a real value — an
	// interrupted command has none — and is never rendered as zero.
	ExitCode    *int            `json:"exitCode"`
	MaskedCount int             `json:"maskedCount"`
	MaskedKinds []string        `json:"maskedKinds"`
	Redactions  []redactionWire `json:"redactions"`
	// Unreconciled is the third state (nocx-k6p18.5): the row's session was
	// carried over from a previous coordinator and NOBODY COULD BE ASKED
	// whether it still exists, so the row is neither running nor finished and
	// this says why. A CAUSE, never a verdict — `absent` requires an answer,
	// and none of the values here is one.
	//
	// It is always present and null in the ordinary case, never omitted:
	// absent and null are different bytes, and a renderer must be able to
	// tell "this build does not send the field" from "this row is
	// reconciled". That distinction is what vault.status's missing
	// defaultProvider cost a release to learn.
	Unreconciled *string `json:"unreconciled"`
	// TerminationReason is the latest execution's own verdict on how it
	// ended, null while none has — the one fact that tells a command the
	// person stopped from a program that failed on its own, which status
	// cannot (both are "failure"). A restore draws its block from this row.
	TerminationReason *string `json:"terminationReason"`
}

// ledgerQueryResponse is the page plus the three facts that keep it honest.
//
// hasRows is the one that looks redundant and is not: it separates "the
// ledger answered and had nothing" from "the ledger has nothing to answer
// from". history.query turns it into source=store vs source=session, and a
// reader that cannot tell them apart renders "no history" for "history is
// off".
type ledgerQueryResponse struct {
	Entries   []ledgerEntryWire `json:"entries"`
	Scope     string            `json:"scope"`
	Exhausted bool              `json:"exhausted"`
	HasRows   bool              `json:"hasRows"`
	Coverage  *int64            `json:"coverage"`
}

// ledgerEdgeWire is one relation touching the entry, in either direction.
type ledgerEdgeWire struct {
	From    string          `json:"from"`
	To      string          `json:"to"`
	Rel     string          `json:"rel"`
	Payload json.RawMessage `json:"payload"`
}

// ledgerArtifactWire is one artifact's METADATA and its capture provenance
// (ADR-0019 §6: derived text must be able to say how it was taken). There is
// no field for the bodies, deliberately — the shape is what makes "the
// recall read must not haul bytes" true rather than merely intended.
type ledgerArtifactWire struct {
	ID             string          `json:"id"`
	ExecutionID    int64           `json:"executionId"`
	MediaType      string          `json:"mediaType"`
	DerivedFrom    *string         `json:"derivedFrom"`
	State          string          `json:"state"`
	ByteLen        int64           `json:"byteLen"`
	ChunkCount     int             `json:"chunkCount"`
	Pinned         bool            `json:"pinned"`
	Truncated      *string         `json:"truncated"`
	CaptureMethod  string          `json:"captureMethod"`
	CaptureVersion int             `json:"captureVersion"`
	TerminalCols   *int            `json:"terminalCols"`
	TerminalRows   *int            `json:"terminalRows"`
	Stream         *string         `json:"stream"`
	ByteOffset     *int64          `json:"byteOffset"`
	ByteEnd        *int64          `json:"byteEnd"`
	Encoding       string          `json:"encoding"`
	Gaps           []ledgerGapWire `json:"gaps"`
	Payload        json.RawMessage `json:"payload"`
}

// ledgerGapWire is one dropped byte range in a captured stream.
type ledgerGapWire struct {
	Start  int64  `json:"start"`
	End    int64  `json:"end"`
	Reason string `json:"reason"`
}

type ledgerRunFactsWire struct {
	Model string            `json:"model,omitempty"`
	Usage *content.RunUsage `json:"usage,omitempty"`
}

// ledgerGetResponse is the detail read (§6.2): the entry, its edges and its
// artifact metadata. The entry is the SAME shape a page row has, so one
// mapping serves both — two mappings of one shape disagree the first time
// either grows a field.
type ledgerGetResponse struct {
	RunFacts  *ledgerRunFactsWire  `json:"runFacts,omitempty"`
	Entry     ledgerEntryWire      `json:"entry"`
	Edges     []ledgerEdgeWire     `json:"edges"`
	Artifacts []ledgerArtifactWire `json:"artifacts"`
	// Caused is the entry's causal flow (nocx-h1l4o): the `caused-by` edges
	// above, resolved and ordered by the position the turn assigned. It is
	// beside `edges` rather than instead of them because they answer
	// different questions — `edges` is every relation touching this entry
	// in either direction, `caused` is the ONE relation the restore draws
	// with, joined to the rows it points at.
	Caused []ledgerCausedWire `json:"caused"`
	// ProseEvicted says the prose of THIS RUN is no longer kept (ADR-0040's
	// retention rule, ADR-0019 §7): retention took the bodies of the run's
	// `text` children as a unit, and the renderer drawing the turn has ONE
	// sentence to say rather than one per hole. It is the detail read's
	// fact — the page never asks it, so it is never on the query row; a
	// command whose own terminal body was evicted says its own sentence and
	// does not set this.
	ProseEvicted bool `json:"proseEvicted"`
}

// ledgerCausedWire is one entry a turn caused: where it sits in the turn,
// and what a reader draws it with. Effect and resource are an ACTION entry's
// facts and are null on every other kind, honestly — a command a turn ran is
// not a tool call.
type ledgerCausedWire struct {
	// There is no `at`, and the absence is the point (ADR-0040). It said
	// where in the turn's ANSWER this cause happened, in UTF-16 code units
	// (nocx-9sqii), so that the renderer could cut one stored answer back
	// into the fragments it was drawn as. It existed only because the unit
	// that was DRAWN and the unit that was STORED were different things;
	// they are the same thing now — a run of prose is a `text` child with a
	// seat of its own — so Position IS the place and there is nothing left
	// to cut.
	EntryID  string `json:"entryId"`
	Position int    `json:"position"`
	Kind     string `json:"kind"`
	// Source is who submitted the child's content — the same entries.source
	// fact a page row carries, so a restored turn's badge never guesses it
	// from the child's kind.
	Source string `json:"source"`
	Intent string `json:"intent"`
	// Args is what an ACTION child asked for, and null on every other kind.
	// A restored call is named from it exactly as the live announcement was
	// (agent.runToolCall.args): the tool and the derived resource are the
	// same for two calls of one session-scoped tool, so without this a
	// restore would say less than the live view did.
	Args       map[string]any      `json:"args"`
	Effect     *string             `json:"effect"`
	Resource   *content.GrantScope `json:"resource"`
	OpensBlock bool                `json:"opensBlock"`
	// Summary is the recorded account of a TOOL child, and null for every
	// other kind (ALX-2838). It is the very object agent.runToolCall's
	// `settled` phase carries, read for the whole turn in a constant number
	// of statements: a restored step says what the live one said, because
	// both are the ledger's answer rather than two processes' recollections.
	Summary *agentToolSummaryWire `json:"summary"`
}

// ledgerCausedWireOf maps one resolved cause to the wire. The empty effect —
// which is what a non-action row has — becomes null rather than "": the
// enum on the wire is closed, and an empty string is not in it.
func ledgerCausedWireOf(c content.CausedEntry) ledgerCausedWire {
	w := ledgerCausedWire{
		EntryID:    c.EntryID,
		Position:   c.Position,
		Kind:       string(c.Kind),
		Source:     string(c.Source),
		Intent:     c.Intent,
		Args:       c.Args,
		Resource:   c.Resource,
		OpensBlock: c.OpensBlock,
	}
	if c.Effect != "" {
		effect := string(c.Effect)
		w.Effect = &effect
	}
	if c.Summary != nil {
		summary := agentToolSummaryWireOf(*c.Summary)
		w.Summary = &summary
	}
	return w
}

// ── params ────────────────────────────────────────────────────────────────

// ledgerQueryParams is the request. The earlier decision to leave params
// unpinned was wrong: ledger.query.params.schema.json is now the wire contract,
// and its registered validator remains runtime enforcement for these filters.
//
//	scope         — required; directory | host | everywhere
//	environmentId — required for scope=directory and scope=host
//	cwd           — required for scope=directory
//	paneId        — optional; narrows the page to ONE pane's blocks — the
//	                read restore is made of (nocx-ycla4). A UUIDv7, because
//	                it is the durable frontend-minted anchor (design §6.1)
//	kind, status  — optional; the closed enums, refused when unknown
//	text          — optional; the search box, a case-insensitive substring
//	                over the intent within the rung. history.query's filter
//	                (nocx-ms7v) over the ledger's column, so the overlay's
//	                box means the same thing after the cutover as before it
//	since         — optional; a wall-clock floor on submitted_at
//	before        — optional; the paging cursor, an ingest_seq
//	limit         — optional; <1 → 50, above the ceiling → the ceiling
type ledgerQueryParams struct {
	Scope         string  `json:"scope"`
	EnvironmentID *string `json:"environmentId"`
	Cwd           *string `json:"cwd"`
	PaneID        *string `json:"paneId"`
	Kind          *string `json:"kind"`
	Status        *string `json:"status"`
	Text          *string `json:"text"`
	Since         *int64  `json:"since"`
	Before        *int64  `json:"before"`
	Limit         *int    `json:"limit"`
}

type ledgerGetParams struct {
	ID string `json:"id"`
}

// defaultLedgerPageLimit is the page size when the caller sends none. It is
// deliberately history.query's: one product object — a page of recall — with
// two page sizes is how the two drift apart.
const defaultLedgerPageLimit = defaultHistoryPageLimit

// ── the handler ───────────────────────────────────────────────────────────

// ledgerReadHandlers answers ledger.query and ledger.get. It holds the
// LedgerOperation (nil → the content store is not wired) and the Responder;
// never the *WSServer, and never the connection — a read needs no session.
type ledgerReadHandlers struct {
	op   capability.LedgerOperation // nil → content store not wired
	r    Responder
	rows *rowReadFlow // nil in a hand-built handler: no slot policy
}

func (h ledgerReadHandlers) handleQuery(ctx context.Context, req jsonrpcRequest) {
	if h.op == nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32601, Message: "method not found: content store not wired"})
		return
	}
	var p ledgerQueryParams
	if msg := decodeParams(req.Params, &p); msg != "" {
		h.invalid(req, msg)
		return
	}
	q, msg := ledgerQueryOf(p)
	if msg != "" {
		h.invalid(req, msg)
		return
	}

	var out ledgerQueryResponse
	err := h.op.Run(ctx, func(ctx context.Context, svc capability.LedgerService) error {
		page, err := svc.QueryEntries(ctx, q)
		if err != nil {
			return err
		}
		// Never nil: no matches is [] (the schema says so, and a null throws
		// the overlay's first .map — the nocx-25k9.14 defect class).
		entries := make([]ledgerEntryWire, 0, len(page.Entries))
		for _, row := range page.Entries {
			wire, err := ledgerEntryWireOf(row)
			if err != nil {
				return err
			}
			entries = append(entries, wire)
		}
		out = ledgerQueryResponse{
			Entries: entries, Scope: string(q.Scope),
			Exhausted: page.Exhausted, HasRows: page.HasRows, Coverage: page.Coverage,
		}
		return nil
	})
	if err != nil {
		answerOperationRefusal(h.r, req, err)
		return
	}
	_ = h.r.TryResult(req.ID, mustMarshal(out))
}

func (h ledgerReadHandlers) handleGet(ctx context.Context, req jsonrpcRequest) {
	if h.op == nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32601, Message: "method not found: content store not wired"})
		return
	}
	var p ledgerGetParams
	if msg := decodeParams(req.Params, &p); msg != "" {
		h.invalid(req, msg)
		return
	}
	if msg := validateLedgerGet(p); msg != "" {
		h.invalid(req, msg)
		return
	}

	var out ledgerGetResponse
	// An id no row carries is a fact about the REQUEST, so it is reported as
	// invalid params rather than as a server fault — and never as an empty
	// success, which reads as "that command left no trace".
	missing := false
	err := h.op.Run(ctx, func(ctx context.Context, svc capability.LedgerService) error {
		row, err := svc.Entry(ctx, p.ID)
		if err != nil {
			return err
		}
		if row == nil {
			missing = true
			return nil
		}
		entry, err := ledgerEntryWireOf(row.Summary())
		if err != nil {
			return err
		}
		edges, err := svc.Edges(ctx, p.ID)
		if err != nil {
			return err
		}
		wireEdges := make([]ledgerEdgeWire, 0, len(edges))
		for _, e := range edges {
			payload, err := ledgerRawObject(e.Payload, "edge payload")
			if err != nil {
				return err
			}
			wireEdges = append(wireEdges, ledgerEdgeWire{
				From: e.From, To: e.To, Rel: string(e.Rel), Payload: payload,
			})
		}
		// EVERY body this entry has, from BOTH places one can hang
		// (ADR-0040 decision 3): the entry's own, and each execution's.
		//
		// The own ones come first and they were missing entirely until
		// nocx-dc2fr.7's end-to-end check found it. An artifact belongs to
		// its BLOCK now and names an execution only when an attempt produced
		// it — a run of assistant prose was printed, not attempted, so its
		// body has no execution to hang on. This loop flattened
		// `row.Executions` alone, so every prose body was stored, read back
		// by the ledger into `row.Artifacts`, and then silently dropped at
		// the wire: the live turn was right, and the restored one drew every
		// sentence of it blank. Both unit suites were green, because the
		// store's test asked the store and the renderer's test supplied the
		// facts itself — the hole was exactly the seam neither crossed.
		artifacts := []ledgerArtifactWire{}
		for _, a := range row.Artifacts {
			if row.Kind == content.EntryAction && isToolResultArtifact(a) {
				continue // TOOL output only belongs to an execution.
			}
			wire, err := ledgerArtifactWireOf(a)
			if err != nil {
				return err
			}
			artifacts = append(artifacts, wire)
		}
		// An execution's artifacts attach to the run, and the run's id rides
		// each one, so a caller that cares which attempt produced what still
		// can tell.
		var actionAttempt int
		if row.Kind == content.EntryAction {
			for _, ex := range row.Executions {
				actionAttempt = max(actionAttempt, ex.Attempt)
			}
		}
		for _, ex := range row.Executions {
			for _, a := range ex.Artifacts {
				if row.Kind == content.EntryAction && isToolResultArtifact(a) && ex.Attempt != actionAttempt {
					continue
				}
				wire, err := ledgerArtifactWireOf(a)
				if err != nil {
					return err
				}
				artifacts = append(artifacts, wire)
			}
		}
		// The causal flow: the caused-by edges above, resolved and ordered
		// by the ledger. A turn that caused nothing answers [], which is
		// the same answer a reader gets for any entry that is not a turn.
		// Named apart from the closure's `err` deliberately: reusing it
		// here makes `err` live past the two loops above, and govet's
		// shadow check then reports their own inner `err` declarations —
		// pre-existing lines this change has no business rewriting.
		caused, causedErr := svc.Caused(ctx, p.ID)
		if causedErr != nil {
			return causedErr
		}
		wireCaused := make([]ledgerCausedWire, 0, len(caused))
		for _, c := range caused {
			wireCaused = append(wireCaused, ledgerCausedWireOf(c))
		}
		var runFacts *ledgerRunFactsWire
		for _, ex := range row.Executions {
			if ex.State == nil {
				continue
			}
			var facts content.RunFacts
			if err := json.Unmarshal([]byte(ex.Payload), &facts); err != nil {
				return err
			}
			runFacts = &ledgerRunFactsWire{Model: facts.Model, Usage: facts.Usage}
		}
		out = ledgerGetResponse{
			RunFacts: runFacts,
			Entry:    entry, Edges: wireEdges, Artifacts: artifacts, Caused: wireCaused,
			ProseEvicted: row.ProseEvicted,
		}
		return nil
	})
	if err != nil {
		answerOperationRefusal(h.r, req, err)
		return
	}
	if missing {
		h.invalid(req, fmt.Sprintf("no ledger entry carries id %q", p.ID))
		return
	}
	_ = h.r.TryResult(req.ID, mustMarshal(out))
}

func isToolResultArtifact(a content.Artifact) bool {
	return a.MediaType == content.MediaText && a.CaptureMethod == content.CaptureRawOutput
}

// ledgerArtifactParams is the request: one artifact id, and optionally the
// page of a stored-rows artifact the reader wants. Absent range fields are a
// whole body — the read every existing caller makes — while either range
// field names a paged stored-row read, which is the path ADR-y45sp41c admits
// through a slot and may answer with a retry hint.
type ledgerArtifactParams struct {
	ID       string  `json:"id"`
	FromRow  *uint64 `json:"fromRow,omitempty"`
	RowLimit *int    `json:"rowLimit,omitempty"`
}

// paged reports whether this request is a stored-row page rather than a whole
// body. Either field is enough: fromRow alone asks for the rest of the block,
// rowLimit alone asks for its first page.
func (p ledgerArtifactParams) paged() bool { return p.FromRow != nil || p.RowLimit != nil }

// ledgerArtifactResponse is the body and what a reader needs to know about
// it. Separate from ledger.get because the recall read must not haul bytes
// (ADR-0019 §6) — the page carries metadata and whoever wants a body asks.
type ledgerArtifactResponse struct {
	ID        string  `json:"id"`
	MediaType string  `json:"mediaType"`
	Body      string  `json:"body"`
	Truncated *string `json:"truncated"`
	ByteLen   int64   `json:"byteLen"`
	// The stored-rows coordinates (nocx-t7xhe). FirstRow/LastRow/RangeStart
	// are null for a body that is not stored rows and for an empty rows
	// artifact; RowCount and RangeCount are 0 there. A reader reserves a
	// block's height from RowCount before any page of it arrives, and pages
	// with HasMoreBefore/HasMoreAfter.
	FirstRow *uint64 `json:"firstRow"`
	LastRow  *uint64 `json:"lastRow"`
	EndRow   *uint64 `json:"endRow"`
	RowCount int     `json:"rowCount"`
	// RetainedRanges is the whole artifact's geometry: the runs of stream rows
	// the store holds, each [from, to). A reader reserves the FirstRow..EndRow
	// span once and spends one notice on each gap between these runs, so a page
	// arriving later never moves the block (ADR-y45sp41c).
	RetainedRanges []ledgerRowRangeWire `json:"retainedRanges"`
	RangeStart     *uint64              `json:"rangeStart"`
	RangeCount     int                  `json:"rangeCount"`
	HasMoreBefore  bool                 `json:"hasMoreBefore"`
	HasMoreAfter   bool                 `json:"hasMoreAfter"`
}

// ledgerRowRangeWire is one retained run on the wire. To is exclusive.
type ledgerRowRangeWire struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
}

// maxArtifactRowLimit bounds one page of a stored-rows read. It is larger than
// any viewport — a reader asks for the rows in and around what it shows plus a
// screen or two — and small enough that a page cannot approach the per-command
// cap on its own.
const maxArtifactRowLimit = 10_000

func validateLedgerArtifactRaw(raw json.RawMessage) string {
	var p ledgerArtifactParams
	if msg := decodeParams(raw, &p); msg != "" {
		return msg
	}
	if strings.TrimSpace(p.ID) == "" || utf8.RuneCountInString(p.ID) > maxIDRunes {
		return "id is required and bounded"
	}
	if p.RowLimit != nil && (*p.RowLimit < 1 || *p.RowLimit > maxArtifactRowLimit) {
		return fmt.Sprintf("rowLimit must be between 1 and %d", maxArtifactRowLimit)
	}
	return ""
}

// handleArtifact answers one artifact's body.
//
// An id no artifact carries is INVALID PARAMS and not an empty success: the
// caller asked for a body, and "there is none" is what a restored block
// renders as a hole. An empty success would say the command printed nothing,
// which is a different sentence about the same block (ADR-0019 §7).
func (h ledgerReadHandlers) handleArtifact(ctx context.Context, req jsonrpcRequest) {
	if h.op == nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32601, Message: "method not found: content store not wired"})
		return
	}
	var p ledgerArtifactParams
	if msg := decodeParams(req.Params, &p); msg != "" {
		h.invalid(req, msg)
		return
	}
	if msg := validateLedgerArtifactRaw(req.Params); msg != "" {
		h.invalid(req, msg)
		return
	}

	// THE SLOT IS TAKEN BEFORE THE STORE IS ASKED (ADR-y45sp41c). A whole-body
	// read is not on this path: the renderer's lazy reader pages every stored
	// rows artifact, so only a page can grow the response queue without bound.
	var release func()
	if p.paged() && h.rows != nil {
		if !h.rows.tryAcquire() {
			answerRowReadDeferred(h.r, req)
			return
		}
		release = releaseOnce(h.rows.release)
		// A failure before the response exists must not keep the slot.
		defer func() {
			if release != nil {
				release()
			}
		}()
	}

	out, missing, notRows, err := h.readArtifact(ctx, p)
	if err != nil {
		answerOperationRefusal(h.r, req, err)
		return
	}
	if notRows {
		h.invalid(req, "an artifact that is not stored rows has no row page")
		return
	}
	if missing {
		h.invalid(req, "no artifact carries that id")
		return
	}

	payload := mustMarshal(out)
	if release == nil {
		_ = h.r.TryResult(req.ID, payload)
		return
	}
	// THE SLOT BELONGS TO THE RESPONSE, NEVER TO THIS CALL (ADR-y45sp41c). The
	// witness runs when the frame has left the socket; if the frame cannot be
	// queued it runs at once, because there is no delivery left to wait for.
	sentRelease := release
	release = nil
	if sent, ok := h.r.(interface {
		TryResultSent(id json.RawMessage, result json.RawMessage, sent func()) error
	}); ok {
		if err := sent.TryResultSent(req.ID, payload, sentRelease); err != nil {
			sentRelease()
		}
		return
	}
	_ = h.r.TryResult(req.ID, payload)
	sentRelease()
}

// readArtifact is the two shapes of ledger.artifact, in one place so the
// response DTO is written once: a whole body, or a page of stored rows.
func (h ledgerReadHandlers) readArtifact(ctx context.Context, p ledgerArtifactParams) (ledgerArtifactResponse, bool, bool, error) {
	var (
		out      ledgerArtifactResponse
		missing  bool
		notRows  bool
		fromRow  uint64
		rowLimit int
	)
	if p.FromRow != nil {
		fromRow = *p.FromRow
	}
	if p.RowLimit != nil {
		rowLimit = *p.RowLimit
	}
	err := h.op.Run(ctx, func(ctx context.Context, svc capability.LedgerService) error {
		if p.paged() {
			page, err := svc.ArtifactRange(ctx, p.ID, fromRow, rowLimit)
			if err != nil {
				if errors.Is(err, content.ErrArtifactNotRows) {
					notRows = true
					return nil
				}
				return err
			}
			if page == nil {
				missing = true
				return nil
			}
			out = ledgerArtifactResponseOf(page.Artifact, page.FirstRow, page.LastRow, page.EndRow,
				page.RowCount, page.RetainedRanges, page.RangeStart, page.RangeCount,
				page.HasMoreBefore, page.HasMoreAfter, page.RowCount > 0)
			return nil
		}
		art, err := svc.Artifact(ctx, p.ID)
		if err != nil {
			return err
		}
		if art == nil {
			missing = true
			return nil
		}
		out = ledgerArtifactResponseOf(art, art.FirstRow, art.LastRow, art.EndRow, art.RowCount,
			art.RetainedRanges, art.FirstRow, art.RowCount, false, false, art.RowCount > 0)
		return nil
	})
	return out, missing, notRows, err
}

// ledgerArtifactResponseOf is the one mapping from an artifact (and its row
// coordinates) to the wire. A body that is not stored rows carries null
// coordinates and zero counts; saying anything else would make one field mean
// two things.
func ledgerArtifactResponseOf(art *content.Artifact, first, last, end uint64, rowCount int,
	retained []content.RowRange, rangeStart uint64, rangeCount int, moreBefore, moreAfter, rows bool,
) ledgerArtifactResponse {
	var sb strings.Builder
	for _, c := range art.Chunks {
		sb.Write(c)
	}
	var truncated *string
	if art.Truncated != nil {
		v := string(*art.Truncated)
		truncated = &v
	}
	out := ledgerArtifactResponse{
		ID: art.ID, MediaType: string(art.MediaType), Body: sb.String(),
		Truncated: truncated, ByteLen: art.ByteLen,
		RetainedRanges: []ledgerRowRangeWire{},
		HasMoreBefore:  moreBefore, HasMoreAfter: moreAfter,
	}
	if rows {
		out.FirstRow, out.LastRow, out.EndRow = &first, &last, &end
		out.RowCount = rowCount
		out.RetainedRanges = make([]ledgerRowRangeWire, 0, len(retained))
		for _, rr := range retained {
			out.RetainedRanges = append(out.RetainedRanges, ledgerRowRangeWire{From: rr.From, To: rr.To})
		}
		out.RangeStart, out.RangeCount = &rangeStart, rangeCount
	}
	return out
}

func (h ledgerReadHandlers) invalid(req jsonrpcRequest, msg string) {
	_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params: " + msg})
}

// ── mapping ───────────────────────────────────────────────────────────────

// ledgerEntryWireOf is the ONE mapping from a stored row to the wire, used by
// both the page and the detail read. The two sparse readers it calls are the
// owners of their keys; this function decides nothing about them.
func ledgerEntryWireOf(row content.LedgerEntrySummary) (ledgerEntryWire, error) {
	masking, err := content.EntryMaskingOf(row.Payload)
	if err != nil {
		return ledgerEntryWire{}, err
	}
	exit, err := content.ShellExitCodeOf(row.Payload)
	if err != nil {
		return ledgerEntryWire{}, err
	}
	// The store slices BYTES; the renderer decorates UTF-16 code units. The
	// conversion happens once, here at the wire, exactly as history.query
	// does it — one owner for "where does this segment sit on screen".
	reds := make([]redactionWire, 0, len(masking.Redactions))
	for _, red := range masking.Redactions {
		start, end := secrets.ToUTF16Span(row.Intent, red.Start, red.End)
		reds = append(reds, redactionWire{
			Kind: red.Kind, Start: start, End: end, Prefix: red.Prefix, Suffix: red.Suffix,
		})
	}
	kinds := masking.MaskedKinds
	if kinds == nil {
		kinds = []string{}
	}
	var host *string
	if row.Environment != nil {
		h := row.Environment.Host()
		host = &h
	}
	// The store derives the third state; the wire carries it verbatim. No
	// sentence is chosen here — the renderer owns the words, keyed on this
	// closed vocabulary.
	var unreconciled *string
	if row.Unreconciled != nil {
		cause := string(*row.Unreconciled)
		unreconciled = &cause
	}
	var termination *string
	if row.TerminationReason != nil {
		reason := string(*row.TerminationReason)
		termination = &reason
	}
	return ledgerEntryWire{
		ID: row.ID, Seq: row.IngestSeq, EnvID: row.EnvironmentID, Host: host,
		Cwd: row.Cwd, Kind: string(row.Kind), Source: string(row.Source), Intent: row.Intent,
		Phase: string(row.Phase), Status: string(row.Status),
		SubmittedAt: row.SubmittedAt, StartedAt: row.StartedAt, EndedAt: row.EndedAt,
		DurationMs: row.DurationMs, ExitCode: exit,
		MaskedCount: masking.MaskedCount, MaskedKinds: kinds, Redactions: reds,
		Unreconciled: unreconciled, TerminationReason: termination,
	}, nil
}

func ledgerArtifactWireOf(a content.Artifact) (ledgerArtifactWire, error) {
	payload, err := ledgerRawObject(a.Payload, "artifact payload")
	if err != nil {
		return ledgerArtifactWire{}, err
	}
	gaps := make([]ledgerGapWire, 0, len(a.Gaps))
	for _, g := range a.Gaps {
		gaps = append(gaps, ledgerGapWire{Start: g.Start, End: g.End, Reason: g.Reason})
	}
	var truncated *string
	if a.Truncated != nil {
		v := string(*a.Truncated)
		truncated = &v
	}
	var stream *string
	if a.Stream != nil {
		v := string(*a.Stream)
		stream = &v
	}
	// The wire's executionId is a plain integer, and the contract owns that
	// shape. Every artifact reaching here came off the entry's executions,
	// so the pointer is never nil on this path; ADR-0040 made the column
	// nullable for a body no attempt produced (a `text` block's), and
	// putting THAT on the wire belongs to the contracts task.
	var execID int64
	if a.ExecutionID != nil {
		execID = *a.ExecutionID
	}
	return ledgerArtifactWire{
		ID: a.ID, ExecutionID: execID, MediaType: string(a.MediaType),
		DerivedFrom: a.DerivedFrom, State: string(a.State), ByteLen: a.ByteLen,
		ChunkCount: a.ChunkCount, Pinned: a.Pinned, Truncated: truncated,
		CaptureMethod: string(a.CaptureMethod), CaptureVersion: a.CaptureVersion,
		TerminalCols: a.TerminalCols, TerminalRows: a.TerminalRows, Stream: stream,
		ByteOffset: a.ByteOffset, ByteEnd: a.ByteEnd, Encoding: a.Encoding,
		Gaps: gaps, Payload: payload,
	}, nil
}

// ledgerRawObject puts a stored sparse-extension column on the wire as the
// JSON object it is. An empty column is the empty object — the column's own
// default, and "this row carries no extension". Anything else that does not
// parse is refused rather than repaired: a payload the store cannot read is
// corruption, and answering with {} would hide it.
func ledgerRawObject(payload, what string) (json.RawMessage, error) {
	if strings.TrimSpace(payload) == "" {
		return json.RawMessage("{}"), nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &probe); err != nil {
		return nil, fmt.Errorf("%s is not a JSON object: %w", what, err)
	}
	return json.RawMessage(payload), nil
}

// ── validation ────────────────────────────────────────────────────────────

// ledgerQueryOf turns the request into the store's own query, or names what
// is wrong with it. Everything it refuses would otherwise come back as an
// empty page, and an empty page is the answer most likely to be believed:
// "nothing ever failed on this host" is indistinguishable from "you
// misspelled the status".
//
// The rung's coordinates are checked for PRESENCE, not for a non-empty
// value — "" is a legitimate cwd (a command whose directory was never known)
// — with one exception: an environment id is a hash and the empty string is
// not one, so a rung whose environment is "" would match nothing at all.
func ledgerQueryOf(p ledgerQueryParams) (content.LedgerQuery, string) {
	var q content.LedgerQuery
	switch p.Scope {
	case "directory":
		q.Scope = content.ScopeDirectory
	case "host":
		q.Scope = content.ScopeHost
	case "everywhere":
		q.Scope = content.ScopeEverywhere
	default:
		return q, "scope must be one of directory, host, everywhere"
	}
	if p.EnvironmentID != nil {
		q.EnvironmentID = *p.EnvironmentID
	}
	if p.Cwd != nil {
		q.Cwd = *p.Cwd
	}
	if q.Scope != content.ScopeEverywhere && q.EnvironmentID == "" {
		return q, "environmentId is required for scope=directory and scope=host"
	}
	if q.Scope == content.ScopeDirectory && p.Cwd == nil {
		return q, "cwd is required for scope=directory"
	}
	// The pane filter is what makes restore possible, and the id is checked
	// rather than believed: an id that is not a UUIDv7 could only match
	// nothing, and an empty page is the answer most likely to be believed —
	// "that tab never had any blocks" is indistinguishable from "you sent a
	// malformed id" unless one of them is refused.
	if p.PaneID != nil {
		if msg := layoutID("paneId", *p.PaneID); msg != "" {
			return q, msg
		}
		q.PaneID = *p.PaneID
	}
	if p.Kind != nil {
		switch content.EntryKind(*p.Kind) {
		case content.EntryShell, content.EntryAsk, content.EntryAction, content.EntryFrame, content.EntryText:
			q.Kind = content.EntryKind(*p.Kind)
		default:
			return q, "kind must be one of shell, ask, action, frame, text"
		}
	}
	if p.Status != nil {
		switch content.EntryStatus(*p.Status) {
		case content.EntryPending, content.EntryRunning, content.EntrySuccess,
			content.EntryFailure, content.EntryInterrupted, content.EntryUnknown:
			q.Status = content.EntryStatus(*p.Status)
		default:
			return q, "status must be one of pending, running, success, failure, interrupted, unknown"
		}
	}
	// Absent and empty are the same state on the wire — no filter — exactly
	// as history.query treats them: the client omits the field when the search
	// box is empty, and clearing the box sends "". The needle crosses
	// VERBATIM: it is bound as a parameter, never spliced into SQL, and it is
	// not trimmed or case-folded here, because the store owns the matching
	// rule and a second owner would be a second semantics.
	if p.Text != nil {
		q.Text = *p.Text
	}
	if p.Since != nil {
		if *p.Since < 0 {
			return q, "since must be epoch milliseconds"
		}
		q.Since = p.Since
	}
	if p.Before != nil {
		// The cursor is an ingest_seq, which starts at 1. It is deliberately
		// NOT the interim history path's row id: seq is this design's total
		// order and the two are never mixed.
		if *p.Before < 1 {
			return q, "before must be the seq of the entry the previous page ended at"
		}
		q.Before = p.Before
	}
	// The limit is CLAMPED rather than refused — the page size is a product
	// contract, not a rejection — but it is never unbounded: an unbounded
	// limit is a denial of service the renderer can trigger by accident.
	q.Limit = defaultLedgerPageLimit
	if p.Limit != nil {
		q.Limit = *p.Limit
		if q.Limit < 1 {
			q.Limit = defaultLedgerPageLimit
		} else if q.Limit > content.MaxLedgerPageLimit {
			q.Limit = content.MaxLedgerPageLimit
		}
	}
	return q, ""
}

func validateLedgerGet(p ledgerGetParams) string {
	if strings.TrimSpace(p.ID) == "" || utf8.RuneCountInString(p.ID) > maxIDRunes {
		return "id is required and bounded"
	}
	return ""
}

func validateLedgerQueryRaw(raw json.RawMessage) string {
	var p ledgerQueryParams
	if msg := decodeParams(raw, &p); msg != "" {
		return msg
	}
	_, msg := ledgerQueryOf(p)
	return msg
}

func validateLedgerGetRaw(raw json.RawMessage) string {
	var p ledgerGetParams
	if msg := decodeParams(raw, &p); msg != "" {
		return msg
	}
	return validateLedgerGet(p)
}
