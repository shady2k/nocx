package session

// The row stream bridge (nocx-2v80t.3.6): the session side of the streamed
// block output. The runtime hands departed rows to its RowStream the moment
// they leave the screen, under its own lock. The shared row byte pool accounts
// the wire FIFO, the retained resend window, closing emissions and dropped
// end records. The FIFO, preparation worker and replay share charged batches.
// This bridge never waits for preparation or delivery.
//
// The queue is a plain FIFO guarded by a mutex rather than a channel — an
// append never blocks, so the runtime's lock is never held waiting on a slow
// pump — and it is bounded in BYTES (nocx-2v80t.3.36, AD-10): rowBufferBytes,
// the person's setting, sent at spawn. Rows, end markers and clear
// boundaries all spend it.
//
// When a hand-off would not fit, the buffer has overflowed, and the owner's
// rule applies: the block in flight ENDS, INCOMPLETE. The bridge keeps ONE
// marker saying so — a rows document with no rows and `incomplete` — rather
// than the rows or markers it cannot hold, and it records nothing until the
// next command starts after the stream is healthy: everything handed over
// until the pump has delivered that marker is dropped (rowsDropping), and
// after it only the rows are, until the runtime's next end marker, which is
// carried with its own fence and closes the interval that was running
// through the overflow (rowsAwaitingBoundary). The rows after it are the
// next command's, recorded again. Nothing is folded and no end is replaced
// by a stand-in: an end or a clear that fell inside the overflow is gone,
// and the coordinator settles each command whose end it never received from
// that command's own completion. A clear lost there stays lost — losing a
// clear is safer than losing output.
//
// Order is the invariant the bridge exists to keep: the runtime emits rows
// and markers in stream order, one FIFO queue preserves it exactly as
// produced, and one pump per session writes the frames in the order it
// dequeues them. Nothing between the runtime and the wire reorders, and
// nothing that is queued is ever dropped, so every delivered batch's FromRow
// minus its LostRows is exactly where the batch before it ended
// (content.AppendBlockRows refuses a loss that names no gap).

import (
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"time"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/sessionruntime"
)

// rowsPerFrame bounds one rows document before it is encoded. A batch the
// runtime hands over is at most one feed's departures, and a feed is bounded
// (sessionruntime.MaxIngestBytes), but the JSON a row costs depends on the
// geometry and the content, so the pump splits batches at a row count whose
// document is far below the carrier's bound at every geometry the product
// sizes: 32 dense full-width rows at 200 columns encode to a fraction of
// MaxOutputRowsPayloadBytes, with the style runs included. A batch of none
// is still carried: a struck feed with no readable rows is a marker that
// must reach the coordinator, so the bound bounds only the split.
const rowsPerFrame = 32

// rowRecording is the bridge's state: recording, dropping everything until
// the pump has delivered the incomplete marker, or dropping rows until the
// next end marker starts a command the stream can record whole.
type rowRecording uint8

const (
	rowsRecording rowRecording = iota
	rowsDropping
	rowsAwaitingBoundary
)

// rowEmission is one hand-off from the runtime: a row batch, an interval's
// end marker, or a sighted clear boundary — or the bridge's own incomplete
// marker, which states that the buffer overflowed. The rows are the
// runtime's gift — freshly copied by the emulator's report, owned by whoever
// takes them next — so the pump marshals them OFF the runtime's lock.
type rowEmission struct {
	end           bool
	clear         bool
	outputStart   bool
	markSequence  uint64
	nonce         sessionruntime.FenceNonce
	from          uint64
	anchor        *proto.OutputStartScreenAnchor
	closingAnchor *proto.OutputStartScreenAnchor
	lost          uint64
	rows          []sessionruntime.CompactRow
	hold          *batchHold
	closing       []emulator.Row
	// noFence is an end marker's settledWithoutFence (nocx-2v80t.3.29).
	noFence bool
	// incomplete makes this emission the buffer's one overflow marker
	// (nocx-2v80t.3.36).
	incomplete bool
	// bytes is the FIFO's own charge; the shared row slots are charged once to hold.
	bytes int64
}

// emissionBytes counts storage owned by the FIFO record, not the data rows
// shared with the preparation worker and resend window.
func emissionBytes(em rowEmission) int64 {
	const emissionOverhead = int64(unsafe.Sizeof(rowEmission{}))
	n := emissionOverhead
	n += int64(cap(em.closing)) * int64(unsafe.Sizeof(emulator.Row{}))
	for _, r := range em.closing {
		n += sessionruntime.RawRowBytes(r)
	}
	for _, anchor := range [2]*proto.OutputStartScreenAnchor{em.anchor, em.closingAnchor} {
		if anchor != nil {
			n += int64(unsafe.Sizeof(*anchor)) + int64(len(anchor.BufferInstance))
		}
	}
	return n
}

// A span indexes the shared slots at their original departure positions.
// An ACK changes only this view, never an in-flight sender's or replay's.
type retainedRowSpan struct {
	from uint64
	rows []sessionruntime.CompactRow
	hold *batchHold
}

// rowBridge is the session's sessionruntime.RowStream. All three methods are
// called with the runtime's lock held: they must not block, must not call
// back into the runtime, and do nothing here but hand off.
type rowBridge struct{ hs *hostSession }

func (b *rowBridge) OutputRows(from uint64, rows []emulator.Row, lost uint64) {
	// A single read of short lines can exceed even an empty pool before
	// preparation can run. Trim multi-frame bursts outside rowMu, leaving
	// ordinary small writes to the asynchronous packer.
	if len(rows) > rowsPerFrame {
		rows = sessionruntime.TrimSparseRows(rows)
	}
	b.hs.enqueueRowEmission(rowEmission{from: from, lost: lost}, rows)
}

func (b *rowBridge) IntervalEnd(nonce sessionruntime.FenceNonce, endRow uint64, closing []emulator.Row, settledWithoutFence bool) {
	b.IntervalEndWithAnchor(nonce, endRow, closing, nil, settledWithoutFence)
}

func (b *rowBridge) IntervalEndWithAnchor(nonce sessionruntime.FenceNonce, endRow uint64, closing []emulator.Row, anchor *sessionruntime.ScreenRowAnchor, settledWithoutFence bool) {
	b.hs.enqueueRowEmission(rowEmission{
		end: true, nonce: nonce, from: endRow, closing: closing,
		closingAnchor: screenAnchorDTO(anchor), noFence: settledWithoutFence,
	}, nil)
}

// ClearBoundary hands off one sighted erase-saved-lines (nocx-2v80t.3.17), on
// the same FIFO the rows and the end markers travel, so it reaches the wire
// in the position it occurred and can never be attributed to the wrong side
// of a row.
func (b *rowBridge) ClearBoundary() {
	b.hs.enqueueRowEmission(rowEmission{clear: true}, nil)
}

func (b *rowBridge) OutputStartRow(from uint64) {
	b.outputStartRow(from, nil)
}

func screenAnchorDTO(anchor *sessionruntime.ScreenRowAnchor) *proto.OutputStartScreenAnchor {
	if anchor == nil {
		return nil
	}
	cols, colsOK := screenDimensionToUint32(anchor.Identity.Cols)
	rows, rowsOK := screenDimensionToUint32(anchor.Identity.Rows)
	if !colsOK || !rowsOK || anchor.Identity.BufferInstance == 0 || anchor.Row > sessionruntime.MaxScreenRowOffset || uint64(anchor.Revision) > sessionruntime.MaxScreenRowOffset {
		return nil
	}
	kind := "normal"
	if anchor.Identity.AltScreen {
		kind = "alternate"
	}
	return &proto.OutputStartScreenAnchor{
		Row: anchor.Row, ScreenRevision: uint64(anchor.Revision), BufferKind: kind,
		BufferInstance: strconv.FormatUint(anchor.Identity.BufferInstance, 10), Cols: cols, Rows: rows,
	}
}

func (b *rowBridge) OutputStartRowWithAnchor(from uint64, anchor sessionruntime.ScreenRowAnchor) {
	b.outputStartRow(from, screenAnchorDTO(&anchor))
}

func screenDimensionToUint32(value int) (uint32, bool) {
	if value <= 0 || int64(value) > int64(^uint32(0)) {
		return 0, false
	}
	return uint32(value), true // #nosec G115 -- bounded to positive uint32 range above
}

func (b *rowBridge) outputStartRow(from uint64, anchor *proto.OutputStartScreenAnchor) {
	b.hs.rowMu.Lock()
	b.hs.outputStartRow = from
	b.hs.outputStartAnchor = anchor
	b.hs.outputStartKnown = true
	b.hs.outputStartSequence++
	sequence := b.hs.outputStartSequence
	b.hs.rowMu.Unlock()
	b.hs.enqueueRowEmission(rowEmission{outputStart: true, from: from, anchor: anchor, markSequence: sequence}, nil)
}

// enqueueRowEmission appends one emission to the FIFO if the buffer can hold
// it, and otherwise ends the block in flight incomplete (the header's rule).
// Nothing here blocks: an append and a byte count, under rowMu.
func (s *hostSession) enqueueRowEmission(em rowEmission, departed []emulator.Row) {
	s.rowMu.Lock()
	batch := !em.end && !em.clear && !em.outputStart
	if batch {
		s.rowStreamNext = em.from + uint64(len(departed)) // #nosec G115 -- len is never negative
	}
	switch s.rowState {
	case rowsDropping:
		s.rowMu.Unlock()
		return
	case rowsAwaitingBoundary:
		if !em.end {
			s.rowMu.Unlock()
			return
		}
	}
	em.bytes = emissionBytes(em)
	budget := s.rowBufferBytes
	if budget <= 0 {
		budget = DefaultRowBufferBytes
	}
	if s.rowPool.limit != budget {
		s.rowPool.configure(budget)
	}
	fits := s.rowPool.charge(rowOwnerFIFO, em.bytes)
	if fits && len(departed) > 0 {
		bytes := retainedBatchBytes(departed)
		fits = s.rowPool.charge(rowOwnerResend, bytes)
		if fits {
			// Only admitted rows need slots. This transfers the owned cell
			// slices; neither canonical projection nor JSON runs on ingest.
			em.rows = sessionruntime.RawRows(departed)
			em.hold = &batchHold{refs: 3, bytes: bytes, pending: em.rows}
			s.resendWindow = append(s.resendWindow, retainedRowSpan{from: em.from, rows: em.rows, hold: em.hold})
			s.schedulePackingLocked(em.hold)
		} else {
			s.rowPool.release(rowOwnerFIFO, em.bytes)
		}
	}
	if !fits {
		// The first row this buffer does not record: the dropped batch's own
		// first, or where the stream stood when a marker would not fit.
		from := s.rowStreamNext
		if batch {
			from = em.from
		}
		marker := rowEmission{incomplete: true, from: from}
		marker.bytes = emissionBytes(marker)
		if !s.rowPool.charge(rowOwnerOverflowMarker, marker.bytes) {
			// markerReserve is part of the pool invariant; reaching this means
			// accounting was corrupted rather than ordinary exhaustion.
			s.rowMu.Unlock()
			panic("row byte pool could not fit its reserved incomplete marker")
		}
		s.rowQueue = append(s.rowQueue, marker)
		s.rowQueuedBytes += marker.bytes
		s.rowState = rowsDropping
		s.rowMu.Unlock()
		s.rowsIncomplete.Add(1)
		s.rowBufferOverflows.Add(1)
		s.log.Warn("session row buffer overflowed: the block in flight ends incomplete",
			"session", s.id.Session, "fromRow", from, "bufferBytes", budget,
			"overflowsTotal", s.rowBufferOverflows.Load())
		s.wakeRows()
		return
	}
	if em.end && s.rowState == rowsAwaitingBoundary {
		// The next command starts after this end, with the stream healthy.
		s.rowState = rowsRecording
	}
	s.rowQueue = append(s.rowQueue, em)
	s.rowQueuedBytes += em.bytes
	s.rowMu.Unlock()
	s.wakeRows()
}

// wakeRows is a buffered wake of one: a pending signal already says "the
// queue is non-empty", so a second one while it is still unread would say
// nothing more — the pump drains to empty before it waits on this channel
// again, so a coalesced wake never leaves an emission unseen.
func (s *hostSession) wakeRows() {
	select {
	case s.rowWake <- struct{}{}:
	default:
	}
}

// requestRowsDrain arms a one-shot signal that the pump closes the moment it
// next finds its own queue empty with nothing owed, and wakes the pump so it
// does not wait for some other event to notice (nocx-2v80t.3.52).
//
// Called from stop() right after runtime.Fail returns, this is not a race
// with more work arriving the way rowsDone's own close used to be: Fail is
// the runtime's last word — nothing it marks unavailable can ever hand the
// bridge another emission — so the queue this arms against can only ever
// shrink from here, never grow again. Waiting for it is therefore waiting
// for a state that is approached monotonically, not raced for: whatever Fail
// just enqueued (a forged sighting's held rows, nocx-2v80t.3.47) and any
// marker already owed before it are what the pump has left to resolve, and
// the caller may safely act — remove subscribers, end the pump — only once
// this closes.
func (s *hostSession) requestRowsDrain() <-chan struct{} {
	s.rowMu.Lock()
	done := s.rowsDrainDone
	if done == nil {
		done = make(chan struct{})
		s.rowsDrainDone = done
	}
	s.rowMu.Unlock()
	s.wakeRows()
	return done
}

// The pump has found no work, but its empty observation may predate the
// final hand-off or a replacement reader's attach. Both the FIFO and the
// replay obligation must still be idle before stop can tear down the readers.
func (s *hostSession) signalRowsDrainedIfWaiting() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rowMu.Lock()
	if len(s.rowQueue) != 0 || s.rowReplayDueLocked() {
		s.rowMu.Unlock()
		return
	}
	done := s.rowsDrainDone
	s.rowsDrainDone = nil
	s.rowMu.Unlock()
	if done != nil {
		close(done)
	}
}

// drainRequested answers whether stop() is waiting on requestRowsDrain right
// now — the one question deliverForPump and the owed-marker gate need to
// tell "still worth retrying forever" from "shutdown is waiting on this and
// nothing will ever wake it again" (nocx-2v80t.3.52, round 2).
func (s *hostSession) drainRequested() bool {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	return s.rowsDrainDone != nil
}

// The shutdown drain's give-up machinery (nocx-2v80t.3.54). drainRequested
// tells the pump "stop() is waiting"; these tell it "the waiting ended":
// either the pump's own bounded send ran past stopGrace, or stop()'s wait
// on the drain ran out and abandonRowsDrain ended the drain by fiat.
// Either way the latch is one-way — nothing further is attempted, and
// every emission walked past afterwards is stated as a loss rather than
// silently dropped.

// drainAbandoned answers whether the give-up latch is set.
func (s *hostSession) drainAbandoned() bool {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	return s.rowDrainAbandoned
}

// latchDrainAbandoned sets the give-up latch: one drain-time send already
// ran past its bound — the sink is not merely slow, it is wedged — so
// nothing further in this drain is attempted.
func (s *hostSession) latchDrainAbandoned() {
	s.rowMu.Lock()
	s.rowDrainAbandoned = true
	s.rowMu.Unlock()
}

// abandonRowsDrain is stop()'s one bound on the drain wait. It runs only
// when that bound ran out with the pump unreachable — stuck inside a send
// that took deliverForPump's unbounded branch before the drain was armed,
// which no arm can interrupt — and it ends the drain by fiat: it latches
// the give-up flag, so a pump that much later unblocks attempts nothing
// more; it states the in-flight send's loss by name; and it drops and
// states every still-queued emission. The queue is emptied here exactly
// once, so the pump's own walk-past-and-count can never state a loss
// twice: whichever side reaches an emission first states it, and the
// other sees it gone. The buffer's own incomplete markers are not
// re-counted — their loss was stated at the overflow, before delivery was
// ever attempted.
func (s *hostSession) abandonRowsDrain() {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	s.rowDrainAbandoned = true
	if s.rowSending {
		if s.rowInFlight.incomplete {
			s.log.Warn("session row pump: the send in flight at shutdown was the buffer's own incomplete marker; its loss was already counted",
				"session", s.id.Session)
		} else {
			s.rowLossCountedSeq = s.rowSendSeq
			s.stateRowLoss(s.rowInFlight)
		}
	}
	for {
		em, ok := s.dequeueRowEmissionLocked()
		if !ok {
			break
		}
		s.releaseRowEmissionLocked(em)
		if em.incomplete {
			s.log.Warn("session row pump: a queued incomplete marker was never delivered at shutdown; its loss was already counted",
				"session", s.id.Session, "fromRow", em.from)
			continue
		}
		s.stateRowLoss(em)
	}
}

// deliverForPump is deliverRowEmission, bounded ONLY once stop() is
// draining. The Sink interface takes no context and its one production
// implementation (internal/helper/host.Host.write) is a plain,
// deadline-less io.Writer call behind a connection-wide writer mutex —
// there is no cancellation this package can reach into for an in-flight
// send, and no deadline a per-session drain may set: the wire is one
// connection shared by every session on it (D12), and one session's end
// must not poison another's writes. Outside a drain this calls
// deliverRowEmission directly, unbounded, exactly as before: a
// slow-but-alive subscriber is still worth an unbounded wait during
// ordinary operation, and bounding every send would be a behaviour change
// this bug does not ask for.
//
// During a drain, a send that never returns would hang stop() — and every
// session teardown behind it — forever, with no way to interrupt it.
// Bounded to stopGrace, the SAME grace the process's own tail already
// gets from owner.stop, rather than a new invented duration: past it the
// delivery is abandoned rather than waited on further, the drain's
// give-up latch is set, and the pump attempts nothing after it.
//
// Every emission is already registered in flight by whoever took it off the
// queue (nextRowWork) or before an owed marker's attempt (serveRows), and
// keeps that registration until serveRows settles the attempt: the sweep that
// ends an overdue drain by fiat can name and count it even when the send has
// just returned but its loss is not yet stated. A drain that was abandoned
// before the attempt started delivers nothing at all.
func (s *hostSession) deliverForPump(em rowEmission, subs []*subscriber) (delivered, gaveUp bool) {
	if s.drainAbandoned() {
		return false, false
	}
	if !s.drainRequested() {
		return s.deliverRowEmission(em, subs), false
	}
	// If the deadline wins, the sender still owns the FIFO record (which
	// may itself hold a closing screen) and the shared batch until the
	// sink actually returns. An ACK cannot release either one early.
	done := make(chan bool)
	abandoned := make(chan struct{})
	go func() {
		ok := s.deliverRowEmission(em, subs)
		select {
		case done <- ok:
		case <-abandoned:
			s.releaseRowEmission(em)
		}
	}()
	select {
	case ok := <-done:
		return ok, false
	case <-time.After(stopGrace):
		s.latchDrainAbandoned()
		close(abandoned)
		s.log.Warn("session row pump: a delivery at shutdown did not return within the grace period; abandoning it",
			"session", s.id.Session, "incomplete", em.incomplete, "end", em.end)
		return false, true
	}
}

// beginRowSend names the emission the pump is about to put on the wire, so
// abandonRowsDrain can count a send it can no longer wait for; rowSendSeq
// numbers the send, which is how the pump returning from the very send the
// sweep stated recognises its loss as already stated (countRowLossOnce).
func (s *hostSession) beginRowSend(em rowEmission) {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	s.beginRowSendLocked(em)
}

// beginRowSendLocked is beginRowSend for a caller already holding rowMu:
// nextRowWork registers a dequeued emission in the same critical section as
// the pop, so there is no instant where it belongs to neither the queue nor
// the in-flight send and abandonRowsDrain could miss it.
func (s *hostSession) beginRowSendLocked(em rowEmission) {
	s.rowSendSeq++
	s.rowSending = true
	s.rowInFlight = em
	s.rowLossCountedSeq = 0
}

// endRowSendLocked clears the in-flight registration once serveRows has
// resolved the attempt; the seq stays, which is what lets a sweep that ran
// DURING the attempt be attributed to it. Caller holds rowMu.
func (s *hostSession) endRowSendLocked() {
	s.rowSending = false
	s.rowInFlight = rowEmission{}
	s.rowLossCountedSeq = 0
}

func (s *hostSession) endRowSend() {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	s.endRowSendLocked()
}

// stateRowLoss states one emission the drain gave up on, through the same
// counter and log class the buffer's overflow uses: the statement is the
// same — the block in flight ends without these rows — and rowsIncomplete
// is the session's ONE loss counter, not a second one beside it.
func (s *hostSession) stateRowLoss(em rowEmission) {
	s.rowsIncomplete.Add(1)
	kind := "rows"
	switch {
	case em.end:
		kind = "interval end"
	case em.clear:
		kind = "clear boundary"
	}
	s.log.Warn("session row pump: output was not delivered at shutdown and is counted as a loss",
		"session", s.id.Session, "kind", kind, "fromRow", em.from,
		"lossesTotal", s.rowsIncomplete.Load())
}

// settleRowAsLostLocked states em's loss unless abandonRowsDrain already
// stated it for this very attempt, then ends the in-flight registration.
// Both the check and the statement happen under rowMu, so stop()'s sweep
// cannot observe a resolved send whose loss is not yet counted, nor count
// the same send twice. Caller holds rowMu.
func (s *hostSession) settleRowAsLostLocked(em rowEmission) {
	if s.rowLossCountedSeq != s.rowSendSeq {
		s.stateRowLoss(em)
	}
	s.endRowSendLocked()
}

// releaseRowEmission ends the FIFO/in-flight owner's charge after delivery.
func (s *hostSession) releaseRowEmission(em rowEmission) {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	s.releaseRowEmissionLocked(em)
}

func (s *hostSession) releaseRowEmissionLocked(em rowEmission) {
	owner := rowOwnerFIFO
	if em.incomplete {
		owner = rowOwnerOverflowMarker
	}
	s.rowPool.release(owner, em.bytes)
	s.dropBatchLocked(em.hold)
}

// dequeueRowEmission pops the FIFO's head, or answers false with nothing
// queued. Popping the incomplete marker is where the stream is healthy
// again: everything queued before it has gone, so from here the bridge waits
// only for the next command to start.
func (s *hostSession) dequeueRowEmission() (rowEmission, bool) {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	return s.dequeueRowEmissionLocked()
}

// dequeueRowEmissionLocked is dequeueRowEmission for a caller already
// holding rowMu — abandonRowsDrain's sweep drains the queue under the lock
// it holds rather than re-taking it per emission.
func (s *hostSession) dequeueRowEmissionLocked() (rowEmission, bool) {
	if len(s.rowQueue) == 0 {
		return rowEmission{}, false
	}
	em := s.rowQueue[0]
	s.rowQueue[0] = rowEmission{}
	s.rowQueue = s.rowQueue[1:]
	s.rowQueuedBytes -= em.bytes
	// The charge follows the emission while it is in flight; releasing here
	// would open capacity while deliverRowEmission still holds its rows.
	if em.incomplete {
		s.rowState = rowsAwaitingBoundary
	}
	return em, true
}

type rowPumpWork struct {
	emission rowEmission
	subs     []*subscriber
	replay   bool
}

// Caller holds mu and rowMu. A drain request is not abandonment: a bound
// reader is still owed its prefix until stop's existing deadline expires.
func (s *hostSession) rowReplayDueLocked() bool {
	return len(s.subs) > 0 && s.resendDue && !s.rowDrainAbandoned
}

// Choose replay or live delivery AND its readers in one attachment epoch.
// In particular, a queued clear or closing screen has no equivalent in the
// retained window: leave it in the FIFO until a newly bound reader has its
// prefix, rather than popping it and trying to reconstruct it on a retry.
func (s *hostSession) nextRowWork() (rowPumpWork, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rowMu.Lock()
	replay := s.rowReplayDueLocked()
	if replay {
		s.resendDue = false
		s.rowMu.Unlock()
		return rowPumpWork{subs: s.subscribersLocked(), replay: true}, true
	}
	em, ok := s.dequeueRowEmissionLocked()
	if !ok {
		s.rowMu.Unlock()
		return rowPumpWork{}, false
	}
	s.beginRowSendLocked(em)
	s.rowMu.Unlock()
	return rowPumpWork{emission: em, subs: s.subscribersLocked()}, true
}

// serveRows is the bridge's one pump. It writes each emission to every
// subscriber bound at that moment — rows are the session's stream, and each
// reader holds its own attachment — and ends when the session does. With no
// subscriber bound there is nothing to deliver and nothing to mourn: the
// rows were handed over once by the runtime; the retained helper window
// is the buffer the eventual resend reads from the confirmed watermark.
//
// The owed marker is a gate, not a courtesy retry: while one is owed nothing
// else is dequeued, however many attempts it takes, because the marker is the
// only statement of the loss it names and anything delivered ahead of it
// would overtake that statement (nocx-2v80t.3.49). A failed attempt parks on
// the next wake rather than spinning — attach (session.go) wakes this pump
// the moment a new subscriber binds, precisely so a marker owed to "nobody
// bound" is retried without waiting for the next row or end to arrive.
//
// Shutdown drains by CONSTRUCTION, not by select order (nocx-2v80t.3.52):
// stop() (session.go) calls requestRowsDrain after runtime.Fail returns —
// Fail is itself one of the events that can still hand this bridge a row
// (nocx-2v80t.3.47) — and waits for the signal signalRowsDrainedIfWaiting
// fires below, before it ever removes a subscriber or closes rowsDone. A
// racing select that could take the rowsDone arm while a wake sat unread
// beside it, dropping whatever the wake was for, is exactly the defect this
// replaces: rowsDone is only closed once the caller has already SEEN the
// queue reach empty with nothing owed, so its own close settles nothing that
// still mattered.
//
// A drain must still terminate whatever the sink does (nocx-2v80t.3.52,
// round 2), or stop() — and every session teardown behind it — hangs on a
// dead or wedged coordinator connection forever. Two failure modes, two
// answers:
//
//   - A send that FAILS (returns promptly, refused): once draining, the
//     owed-marker gate stops retrying it forever. The loss is already
//     stated — enqueueRowEmission counted it and logged it the instant the
//     buffer overflowed, before delivery was ever attempted — so giving up
//     here restates nothing; it only stops waiting for a subscriber that is
//     not coming back.
//   - A send that BLOCKS (never returns): deliverForPump bounds it to
//     stopGrace once draining, and the FIRST send that runs past that
//     bound latches the drain's give-up flag (drainAbandoned) — the sink
//     is not merely slow, it is wedged. Past the latch nothing is
//     attempted: no second abandoned goroutine racing the first one's
//     eventual, unordered write, and no stopGrace per remaining item on a
//     sink already known to be wedged. Every emission walked past then is
//     stated as a loss (stateRowLoss), and stop() carries the same two
//     ends on its own side: its wait on the drain is bounded by the same
//     grace, and when a send that predates the arm never returns, its
//     sweep (abandonRowsDrain) ends the drain by fiat and does the
//     counting the pump cannot reach.
func (s *hostSession) serveRows() {
	for {
		if s.owedMarker != nil {
			// Whether the drain was already requested when this attempt
			// STARTED: only such an attempt is the drain's own. One that
			// began before stop() armed the drain and failed after it gives
			// the marker no attempt at shutdown at all, so it parks on the
			// wake requestRowsDrain sends, and the drain's attempt follows
			// (nocx-2v80t.3.49).
			drainAttempt := s.drainRequested()
			delivered, gaveUp := false, false
			if !s.drainAbandoned() {
				s.mu.Lock()
				subs := s.subscribersLocked()
				s.mu.Unlock()
				s.beginRowSend(*s.owedMarker)
				delivered, gaveUp = s.deliverForPump(*s.owedMarker, subs)
				s.endRowSend()
			}
			switch {
			case delivered:
				s.releaseRowEmission(*s.owedMarker)
				s.owedMarker = nil
			case s.drainAbandoned() || drainAttempt:
				if !gaveUp {
					s.log.Warn("session row pump: the owed incomplete marker could not be delivered at shutdown; the loss was already counted",
						"session", s.id.Session)
					s.releaseRowEmission(*s.owedMarker)
				}
				s.owedMarker = nil
			default:
				select {
				case <-s.rowWake:
					continue
				case <-s.rowsDone:
					return
				}
			}
		}
		work, ok := s.nextRowWork()
		if work.replay {
			if s.resendFromScrollback(work.subs) {
				continue
			}
			// A failed prefix must not be overtaken by a queued boundary.
			// A rebind, new output, or shutdown wakes the retry.
			s.rowMu.Lock()
			s.resendDue = true
			s.rowMu.Unlock()
			select {
			case <-s.rowWake:
			case <-s.rowsDone:
				return
			}
			continue
		}
		if !ok {
			// owedMarker is guaranteed nil here: either it was nil on entry,
			// or the branch above just cleared it before falling through to
			// this dequeue in the same iteration. So this is exactly the
			// "queue empty, nothing owed" instant requestRowsDrain waits for.
			s.signalRowsDrainedIfWaiting()
			select {
			case <-s.rowWake:
			case <-s.rowsDone:
				return
			}
			continue
		}
		em := work.emission
		delivered, gaveUp := false, false
		if !s.drainAbandoned() {
			delivered, gaveUp = s.deliverForPump(em, work.subs)
		}
		s.settleRowEmission(em, work.subs, delivered, gaveUp)
	}
}

// settleRowEmission resolves one popped emission after its delivery attempt,
// keeping it registered in flight until its loss — if any — is stated under
// rowMu. These are the accounting branches serveRows runs; they live together
// so the sweep that ends an overdue drain and the pump settling the same
// attempt can never observe a gap where the emission belongs to neither the
// queue nor the in-flight send.
func (s *hostSession) settleRowEmission(em rowEmission, subs []*subscriber, delivered, gaveUp bool) {
	// A reader that bound after this attempt began is the one reason a
	// boundary is worth a second attempt: the pump popped it, so the
	// closing screen lives nowhere else. Pointer identity, never slice
	// order — subscribersLocked walks a Go map whose traversal order is
	// randomized on every call, so an unchanged set would read as changed
	// and every reader would receive the boundary again, up to the whole
	// grace. A reader that merely left or moved position is not owed it.
	//
	// Not gated on the drain either: a reader attached while the write was
	// in flight is owed the boundary in ordinary work too. The shutdown
	// grace bounds how long the drain waits, never whose snapshot survives.
	if !delivered && !gaveUp && em.end {
		s.mu.Lock()
		current := s.subscribersLocked()
		replaced := slices.ContainsFunc(current, func(sub *subscriber) bool {
			return !slices.Contains(subs, sub)
		})
		s.rowMu.Lock()
		requeued := replaced && !s.rowDrainAbandoned
		if requeued {
			s.rowQueue = append([]rowEmission{em}, s.rowQueue...)
			s.rowQueuedBytes += em.bytes
			s.resendDue = true
			s.endRowSendLocked()
		}
		s.rowMu.Unlock()
		s.mu.Unlock()
		if requeued {
			return
		}
	}
	switch {
	case delivered:
		s.endRowSend()
	case em.incomplete:
		// An undelivered incomplete marker remains charged while owedMarker
		// owns it; its loss was already stated at the overflow.
		if !gaveUp {
			owed := em
			s.owedMarker = &owed
		}
		s.endRowSend()
	default:
		s.rowMu.Lock()
		// Decide and settle under one lock: if the drain became waitable
		// or was already abandoned after deliverForPump returned, this
		// attempt is still a shutdown loss and must be stated before the
		// registration comes off. A send that fails promptly outside a
		// drain stays unstated, as before: the pump keeps retrying it the
		// ordinary way, on the next wake.
		drainWaiting := gaveUp || s.rowsDrainDone != nil || s.rowDrainAbandoned
		if drainWaiting {
			s.settleRowAsLostLocked(em)
		} else {
			s.endRowSendLocked()
		}
		s.resendDue = true
		s.rowMu.Unlock()
		// An end is kept by name either way: the boundary is the
		// boundary, and the coordinator's return owes its marker however
		// the drop happened.
		s.keepDroppedEnd(em)
	}
	// An undelivered incomplete marker remains charged while owedMarker
	// owns it; other emissions release only after their send resolves.
	if !gaveUp && (delivered || !em.incomplete) {
		s.releaseRowEmission(em)
	}
}

// droppedEnd is one interval end the pump dropped for want of a subscriber:
// the boundary's own identity, kept so the coordinator's return can be
// handed the marker again (nocx-zg3k3.5.3). The pump alone holds these.
type droppedEnd struct {
	nonce   sessionruntime.FenceNonce
	endRow  uint64
	noFence bool
}

// maxResendEnds bounds the dropped ends one resend carries. One per command
// that ended while nobody watched; more means commands ran for a coordinator
// that was away for the whole span the scrollback could answer for anyway.
const maxResendEnds = 64

// resendFromScrollback delivers the unconfirmed span from the helper's bounded
// retained window, in original absolute-index order, interleaving dropped end
// markers. It never reads the mutable emulator history: absent retained rows
// are helper-pool loss and are stated incomplete at their first missing index.
func (s *hostSession) resendFromScrollback(subs []*subscriber) bool {
	// Count first: runtime callbacks append their retained spans while holding
	// the runtime lock, so every departure at or below d is present in the
	// following window snapshot. Departures after d are filtered below.
	d := s.runtime.DepartedRowCount()
	s.rowMu.Lock()
	ends := append([]droppedEnd(nil), s.resendEnds...)
	// Emissions still queued have not reached any reader yet. If a new
	// attachment caused this replay, stop just before the first such row;
	// the queue will carry that suffix after the retained prefix and neither
	// duplicate it nor let it overtake the replay.
	mark := s.resendReclaimed
	for _, em := range s.rowQueue {
		if !em.end && !em.clear && !em.outputStart && em.from < d {
			d = em.from
			break
		}
	}
	// The window is ordered by departure index, and ACK has already removed
	// the confirmed prefix. Pin only the batches this replay can use, not
	// the live suffix that is still queued. One slot per batch was reserved
	// at admission; no replay copy of the cell grids or encoded documents.
	window := s.resendWindow
	for i, span := range window {
		if span.from >= d {
			window = window[:i]
			break
		}
	}
	spans := make([]retainedRowSpan, len(window))
	copy(spans, window)
	for _, span := range spans {
		span.hold.refs++
	}
	// The output mark is position, not authority, but a replacement reader
	// needs it before the retained-window rows so the coordinator can join
	// those rows to an authenticated Start without a lifecycle-envelope field.
	// Take the mark under the same lock as the replay cut.
	outputStartRow, outputStartKnown := s.outputStartRow, s.outputStartKnown
	outputStartAnchor := s.outputStartAnchor
	outputStartSequence := s.outputStartSequence
	s.rowMu.Unlock()
	defer s.releaseReplay(spans)
	if outputStartKnown {
		for _, sub := range subs {
			if s.drainAbandoned() {
				return false
			}
			// The replay mark stands in for every queued mark at or below this
			// snapshot. Advancing the subscriber's sequence here prevents a
			// delayed live emission from duplicating it after retained rows.
			if sub.outputStartSequence < outputStartSequence {
				sub.outputStartSequence = outputStartSequence
			}
			if sink, ok := sub.sink.(interface {
				SendOutputStartRow(proto.OutputStartRowFrame) error
			}); ok {
				if err := sink.SendOutputStartRow(proto.OutputStartRowFrame{Session: s.raw, Subscriber: sub.raw, FromRow: outputStartRow, Anchor: outputStartAnchor}); err != nil {
					s.log.Warn("session output-start replay mark not delivered", "session", s.id.Session, "subscriber", sub.id, "fromRow", outputStartRow, "err", err)
				}
			}
		}
	}
	if mark > d {
		mark = d
	}
	remaining := spans
	if mark >= d && len(ends) == 0 {
		return true
	}
	s.log.Debug("session row resend: retained window", "session", s.id.Session, "mark", mark, "departed", d, "ends", len(ends), "batches", len(spans))
	// Stream order is rows below a boundary, then the boundary itself. A
	// row absent from the bounded window is helper-pool exhaustion, not live
	// scrollback pruning: state ADR-0075's incomplete marker at that exact
	// position, then continue with any later retained original rows.
	endIndex := 0
	var scratch [rowsPerFrame]sessionruntime.CompactRow
	for at := mark; at < d; {
		if endIndex < len(ends) && ends[endIndex].endRow <= at {
			e := ends[endIndex]
			if !s.deliverIntervalEnd(rowEmission{end: true, nonce: e.nonce, from: e.endRow, noFence: e.noFence}, subs) {
				return false
			}
			endIndex++
			continue
		}
		until := d
		if endIndex < len(ends) {
			until = min(until, ends[endIndex].endRow)
		}
		rows, next, ok := s.replayFrame(&remaining, at, until, &scratch)
		if !ok {
			return false
		}
		if len(rows) == 0 {
			if !s.sendIncompleteResend(subs, at) {
				return false
			}
		} else if !s.sendRowFrames(subs, proto.OutputRowsDoc{FromRow: at}, rows, nil) {
			return false
		}
		at = next
	}
	for endIndex < len(ends) {
		e := ends[endIndex]
		if !s.deliverIntervalEnd(rowEmission{end: true, nonce: e.nonce, from: e.endRow, noFence: e.noFence}, subs) {
			return false
		}
		endIndex++
	}
	s.rowMu.Lock()
	if !s.resendDue {
		s.rowPool.release(rowOwnerDroppedEnds, int64(len(s.resendEnds))*int64(unsafe.Sizeof(droppedEnd{})))
		s.resendEnds = nil
	}
	s.rowMu.Unlock()
	return true
}

func (s *hostSession) sendIncompleteResend(subs []*subscriber, from uint64) bool {
	payload, err := json.Marshal(proto.OutputRowsDoc{FromRow: from, Incomplete: true})
	if err != nil {
		return false
	}
	delivered := len(subs) > 0
	for _, sub := range subs {
		if s.drainAbandoned() {
			return false
		}
		if err := sub.sink.SendOutputRows(proto.OutputRowsFrame{Session: s.raw, Subscriber: sub.raw, FromRow: from, Payload: payload}); err != nil {
			delivered = false
		}
	}
	return delivered
}

// keepDroppedEnd records one undelivered interval end by name, the record
// the coordinator's return is handed again (nocx-zg3k3.5.3). Every drop
// path goes through this: the boundary is the boundary whatever took the
// frame.
func (s *hostSession) keepDroppedEnd(em rowEmission) {
	if !em.end {
		return
	}
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	if s.packing.closed {
		return
	}
	if s.rowPool.limit == 0 {
		limit := s.rowBufferBytes
		if limit <= 0 {
			limit = DefaultRowBufferBytes
		}
		s.rowPool.configure(limit)
	}
	charge := int64(unsafe.Sizeof(droppedEnd{}))
	for {
		if len(s.resendEnds) < maxResendEnds && s.rowPool.charge(rowOwnerDroppedEnds, charge) {
			break
		}
		if len(s.resendEnds) == 0 {
			return
		}
		s.resendEnds[0] = droppedEnd{}
		s.resendEnds = s.resendEnds[1:]
		s.rowPool.release(rowOwnerDroppedEnds, charge)
	}
	s.resendEnds = append(s.resendEnds, droppedEnd{
		nonce: em.nonce, endRow: em.from, noFence: em.noFence,
	})
}

func (s *hostSession) releaseReplay(spans []retainedRowSpan) {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	for _, span := range spans {
		s.dropBatchLocked(span.hold)
	}
}

// Return one original frame or a contiguous hole. Most frames are simply
// a slice of one batch. Only a frame straddling two allocations needs the
// fixed scratch; the split is at 32 rows, a hole or a boundary, just as on
// the original replay walk. A huge hole is skipped in constant time.
func (s *hostSession) replayFrame(spans *[]retainedRowSpan, at, until uint64, scratch *[rowsPerFrame]sessionruntime.CompactRow) ([]sessionruntime.CompactRow, uint64, bool) {
	var rows []sessionruntime.CompactRow
	for len(*spans) > 0 && at < until && len(rows) < rowsPerFrame {
		span := (*spans)[0]
		if at < span.from {
			if len(rows) == 0 {
				return nil, min(until, span.from), true
			}
			break
		}
		if !s.waitPacked(span.hold) {
			return nil, at, false
		}
		offset := at - span.from
		available := span.rows[offset:]
		n := min(uint64(len(available)), until-at, uint64(rowsPerFrame-len(rows))) //nolint:gosec // bounded slice lengths
		if len(rows) == 0 {
			rows = available[:n]
		} else {
			if &rows[0] != &scratch[0] {
				copy(scratch[:], rows)
			}
			rows = append(scratch[:len(rows)], available[:n]...)
		}
		at += n
		if n == uint64(len(available)) { //nolint:gosec // bounded slice length
			*spans = (*spans)[1:]
		}
	}
	if len(rows) == 0 {
		return nil, until, true
	}
	return rows, at, true
}

func (s *hostSession) sendRowFrames(subs []*subscriber, doc proto.OutputRowsDoc, rows []sessionruntime.CompactRow, hold *batchHold) bool {
	if len(subs) == 0 {
		return false
	}
	delivered := true
	for {
		n := min(len(rows), rowsPerFrame)
		payload, err := s.rowsPayload(rows[:n], doc, hold, len(rows)-n)
		if err != nil {
			if err != errPackingClosed {
				s.log.Warn("session rows not encodable", "session", s.id.Session, "fromRow", doc.FromRow, "err", err)
			}
			return false
		}
		taken := false
		for _, sub := range subs {
			if s.drainAbandoned() {
				return false
			}
			if err := sub.sink.SendOutputRows(proto.OutputRowsFrame{
				Session: s.raw, Subscriber: sub.raw, FromRow: doc.FromRow, Payload: payload,
			}); err != nil {
				s.log.Warn("session rows not delivered", "session", s.id.Session,
					"subscriber", sub.id, "fromRow", doc.FromRow, "err", err)
				continue
			}
			taken = true
		}
		delivered = delivered && taken
		rows = rows[n:]
		if len(rows) == 0 {
			return delivered
		}
		// The runtime's gap is immediately before the first frame alone.
		doc.FromRow += uint64(n) //nolint:gosec // n is a bounded slice length
		doc.LostRows = 0
	}
}

// deliverRowEmission marshals once and sends per subscriber, and answers
// whether at least one subscriber took every frame of it. A send error
// ends nothing here: it already means the connection under that sink is
// dying, and releaseConnection does the teardown — one dead reader must not
// take the others' frames with it.
func (s *hostSession) deliverRowEmission(em rowEmission, subs []*subscriber) bool {
	if em.outputStart {
		for _, sub := range subs {
			if s.drainAbandoned() {
				return false
			}
			if sub.outputStartSequence >= em.markSequence {
				continue
			}
			sink, ok := sub.sink.(interface {
				SendOutputStartRow(proto.OutputStartRowFrame) error
			})
			if !ok {
				s.log.Warn("session output-start mark not delivered: sink lacks row-mark support", "session", s.id.Session, "subscriber", sub.id, "fromRow", em.from)
				continue
			}
			if err := sink.SendOutputStartRow(proto.OutputStartRowFrame{Session: s.raw, Subscriber: sub.raw, FromRow: em.from, Anchor: em.anchor}); err != nil {
				s.log.Warn("session output-start mark not delivered", "session", s.id.Session, "subscriber", sub.id, "fromRow", em.from, "err", err)
			}
		}
		return len(subs) > 0
	}
	if em.clear {
		payload, err := json.Marshal(proto.ClearBoundaryDoc{Kind: "clear"})
		if err != nil {
			s.log.Warn("session clear boundary not encodable", "session", s.id.Session, "err", err)
			return false
		}
		for _, sub := range subs {
			if s.drainAbandoned() {
				return false
			}
			if err := sub.sink.SendClearBoundary(proto.ClearBoundaryFrame{
				Session: s.raw, Subscriber: sub.raw, Payload: payload,
			}); err != nil {
				s.log.Warn("session clear boundary not delivered", "session", s.id.Session,
					"subscriber", sub.id, "err", err)
			}
		}
		return len(subs) > 0
	}
	if em.end {
		return s.deliverIntervalEnd(em, subs)
	}
	// LostRows is the runtime's own loss (a struck feed immediately before
	// em.from); the incomplete marker carries no rows and says so.
	doc := proto.OutputRowsDoc{FromRow: em.from, LostRows: em.lost, Incomplete: em.incomplete}
	return s.sendRowFrames(subs, doc, em.rows, em.hold)
}

func (s *hostSession) deliverIntervalEnd(em rowEmission, subs []*subscriber) bool {
	// A settled-without-fence end is the one boundary with no closing
	// screen. Distinguish that from a missing screen or encode failure.
	if em.noFence {
		s.log.Debug("interval end settled without its fence: no closing screen",
			"session", s.id.Session, "nonce", hex.EncodeToString(em.nonce[:]),
			"endRow", em.from, "closingRows", len(em.closing))
	}
	if len(subs) == 0 {
		return false
	}
	closing, err := encodedRowsOrNothing(em.closing)
	if err != nil {
		s.log.Warn("session closing screen not encodable", "session", s.id.Session, "err", err)
		return false
	}
	payload, err := json.Marshal(proto.IntervalEndDoc{
		Nonce:        hex.EncodeToString(em.nonce[:]),
		EndRow:       em.from,
		Closing:      closing,
		ScreenAnchor: em.closingAnchor,
		NoFence:      em.noFence,
	})
	if err != nil {
		s.log.Warn("session interval end not encodable", "session", s.id.Session, "err", err)
		return false
	}
	taken := false
	for _, sub := range subs {
		if s.drainAbandoned() {
			return false
		}
		if err := sub.sink.SendIntervalEnd(proto.IntervalEndFrame{
			Session: s.raw, Subscriber: sub.raw, EndRow: em.from, Payload: payload,
		}); err != nil {
			s.log.Warn("session interval end not delivered", "session", s.id.Session,
				"subscriber", sub.id, "endRow", em.from, "err", err)
			continue
		}
		taken = true
	}
	return taken
}

// encodedRowsOrNothing encodes closing rows for an end marker, or nothing:
// json.RawMessage(nil) marshals as null, and null is the contract's answer
// for a screen that could not be read — an answer, never an omission. An
// encode FAILURE is neither: it is returned, and the caller says so rather
// than shipping an end marker whose closing screen quietly became null.
func encodedRowsOrNothing(rows []emulator.Row) (json.RawMessage, error) {
	if rows == nil {
		return nil, nil
	}
	raw, err := sessionruntime.EncodeRows(rows)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// confirmRows advances the session's confirmed-written mark: the
// coordinator's acknowledgement that every row and end marker up to
// upToRow is written where it must survive. The mark only ever moves
// forward — an acknowledgement behind it is a stale redelivery of one that
// landed, and is answered ok rather than refused, the way an idempotent ack
// is — and one ahead of what the session ever departed is refused by name,
// because confirming rows that were never sent would make the next resend
// skip output nobody holds.
func (s *hostSession) confirmRows(sink Sink, id proto.SubscriberID, upToRow uint64) error {
	s.mu.Lock()
	sub, ok := s.subs[id]
	if !ok || sub.sink != sink {
		s.mu.Unlock()
		return ErrNotAttached
	}
	departed := s.runtime.DepartedRowCount()
	if upToRow > departed {
		s.mu.Unlock()
		return ErrConfirmAhead
	}
	s.mu.Unlock()
	// A high watermark is not proof when the helper has a hole at the head.
	// Reclaim only the contiguous retained prefix beginning at the last
	// proven watermark; an ack beyond a hole leaves both bytes and mark intact.
	proven := s.reclaimRetainedPrefix(upToRow)
	s.mu.Lock()
	if proven > s.rowsConfirmed {
		s.rowsConfirmed = proven
	}
	s.mu.Unlock()
	return nil
}

func (s *hostSession) reclaimRetainedPrefix(upTo uint64) uint64 {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	if upTo <= s.resendReclaimed {
		return s.resendReclaimed
	}
	start, cursor := s.resendReclaimed, s.resendReclaimed
	// Do not mutate accounting until the proof boundary is known.
	for _, span := range s.resendWindow {
		end := span.from + uint64(len(span.rows)) //nolint:gosec // slice index cannot be negative
		if span.from > cursor || end <= cursor {
			break
		}
		if upTo < end {
			cursor = upTo
			break
		}
		cursor = end
		if cursor >= upTo {
			break
		}
	}
	if cursor == start {
		return start
	}
	target := cursor
	for len(s.resendWindow) > 0 && start < target {
		span := &s.resendWindow[0]
		end := span.from + uint64(len(span.rows)) //nolint:gosec // slice index cannot be negative
		if target < end {
			cut := int(target - span.from) //nolint:gosec // bounded by span length
			span.from, span.rows = target, span.rows[cut:]
			break
		}
		s.dropBatchLocked(span.hold)
		start = end
		s.resendWindow[0] = retainedRowSpan{}
		s.resendWindow = s.resendWindow[1:]
	}
	s.resendReclaimed = target
	return target
}
