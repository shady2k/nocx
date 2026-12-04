package sessionruntime

import (
	"errors"
	"strings"

	"github.com/shady2k/nocx/internal/emulator"
)

// The interval machinery (nocx-zg3k3.5.2; ADR-0072, design §6.3): ONE
// authenticated execution interval in flight at a time, owned by the
// runtime and built ON the cell model. A block in the transcript is one
// command — the interval between its authenticated start and its
// authenticated completion — and only the runtime was there for the whole
// of it. The rows the output pushes off the live rectangle leave through
// [Session.SetRowStream] the moment they leave the screen (nocx-2v80t.3.6;
// ghostty's own scrollback is the buffer), and an interval's end marker
// follows its rows on the same stream. What this file holds is what the
// stream consumes: the boundary capture at the fence, the parking
// rendezvous for a completion that wins the race, the closing screens the
// end markers carry, and the struck-feed markers for a report the
// emulator could not read.
//
// The sealed observation record this file once also built and stored was
// retired by nocx-zg3k3.5.4 (owner's decision, recorded on nocx-zg3k3.5):
// a command's card is fed by the coordinator's block rows, and nothing
// read the record.

// ObservationScreen is one instant of a screen: the whole grid as
// [emulator.Row] — one row per screen row, cells WITH style, spacers
// included — with the caret, the size it was read at, and which buffer was
// active. Lines is nil when the screen could not be read, the same honest
// silence Snapshot.Rows keeps: a screen nobody read is not a screen nobody
// may be told about.
type ObservationScreen struct {
	Geometry  Geometry
	AltScreen bool
	Cursor    emulator.Cursor
	Lines     []emulator.Row
	// Anchor names the cursor and active-buffer identity from this exact
	// screen read. Nil means no exact absolute screen anchor was available.
	Anchor *ScreenRowAnchor
	// Reported is how many of Lines, from the top, the row stream had
	// already carried when the screen was read: rows a growing pane pulled
	// back out of the history (emulator.Terminal.ReportedRowsOnScreen,
	// nocx-2v80t.3.41). They are in the screen, and they are not rows still
	// to leave it (boundaryRowsThatLeave).
	Reported int
}

// observationOpen is the interval in flight (nocx-zg3k3.5.2; the sealed
// record it once accumulated was retired by nocx-zg3k3.5.4): the boundary
// and output-mark state a sealed interval's end marker is built from. The
// rows that depart during it stream straight out (rowstream.go).
type observationOpen struct {
	// EndRow is the departure count an interval parked at its completion
	// carried: the boundary of its own streamed rows. Only a parked interval
	// sets it; the end marker that finally settles it carries exactly this
	// count and no closing screen (the screen is never read at the
	// completion).
	EndRow uint64
	// Nonce is set only on an interval that authenticated COMPLETE but whose
	// fence's sighting has not arrived: the screen is NOT read at the
	// completion (the next command's rows may already be printed), so its
	// seal waits for the sighting that carries the boundary. Settled by an
	// event, never a timer: the next interval's start or the session's end
	// seals it without a closing screen (sealPendingWithoutScreenLocked).
	Nonce FenceNonce
	// Rebased names the fence whose SIGHTING opened this interval in flight —
	// splitObservationAtFenceLocked took its screen and its row window at that
	// fence, so this interval belongs to that fence's command. A completion
	// for any OTHER nonce is older than it, and parking it here would give one
	// record two overlapping row spans and emit an end marker behind the
	// stream (nocx-2v80t.3.9). Zero when the interval opened any other way: at
	// a seal, or at the session's first ingest.
	Rebased FenceNonce
	// OutputMarked is whether this interval's FIRST OSC 133 C has already
	// been sighted (nocx-2v80t.3.12; sightOutputMarkLocked). Everything
	// still on screen at that sighting — the prompt this interval opened
	// with, and (for an app-submitted command) the echoed command line the
	// bytes that follow it draw before the shell even starts running it —
	// is this interval's own PREFIX, never its output, and gets installed
	// as the suppression window a second time, from the mark's own screen
	// rather than the last fence's. A second and later C within the same
	// interval is ordinary output and does nothing: only the first ever
	// arms this, and it never rearms. False for the whole interval when no
	// C is ever sighted in it — a shell with no preexec support, or one
	// whose integration never activated — leaves the fence-installed window
	// (if any) as the only one, exactly as before this bead.
	OutputMarked bool
	// OutputStartRow is the cursor's row index at the instant OutputMarked was
	// set (nocx-2v80t.3.12, reopened): the boundary between this interval's
	// own prefix (rows [0, OutputStartRow), never its output) and its real
	// output (row OutputStartRow onward), BY POSITION — never by re-matching
	// text — because a command whose own output repeats its prefix's text
	// must still keep every line it wrote (the paired case the original bead
	// named). Meaningless while OutputMarked is false.
	OutputStartRow int
	// OutputMarkDeparted is [Session.screenDepartedRows] at the same
	// instant: how many rows had ALREADY left the top of the screen when
	// OutputStartRow was measured. Not [Session.departedRows]: a row the
	// suppression window withholds (the interval before's closing screen
	// leaving again) is never streamed, but it scrolls this interval's rows
	// up exactly as a streamed one does, and a cut that did not count it
	// took the command's own output off its closing screen
	// (nocx-2v80t.3.24). A command that never scrolls departs none of its own rows
	// before it seals, so OutputStartRow still names exactly the row its own
	// output began on when the closing screen is built — the gap the
	// original fix left, because it protected rows that later DEPART (the
	// stream) but never the rows an interval that never scrolls hands
	// straight to its own closing screen (closingRowsForStream). A command
	// that DOES scroll past its own prefix has that prefix reported as
	// departures like any other row, and the difference between the two
	// counts is exactly how much of the prefix a scroll has since carried
	// off — still by position, still never by text (outputMarkSkipLocked).
	OutputMarkDeparted uint64
	// OutputStartStreamRow is the absolute index in the ordered row stream at
	// which OSC 133 C was sighted. It differs from screenDepartedRows when a
	// prior interval's boundary screen is suppressed and must therefore be
	// carried independently from the screen-cut position above.
	OutputStartStreamRow uint64
	// OutputScreenAnchor is the same marker's backend-owned screen coordinate
	// and buffer identity. It is separate from OutputStartStreamRow.
	OutputScreenAnchor *ScreenRowAnchor
	// OutputStartTrack pins the row OutputStartRow names, so the closing
	// screen's cut is read from where that row is NOW, whatever a geometry
	// commit re-laid (outputStartSkipLocked, nocx-2v80t.5). The interval owns
	// it: parking carries it, a split hands it to the capture, and whatever
	// ends the interval releases it.
	OutputStartTrack emulator.RowTrack
	// streamedFrom is the absolute row-stream index of the first row this
	// interval has streamed (streamRowsLocked), set once, on the first
	// batch that carried rows. The helper session's resend reads it as its
	// lower bound: rows from here on are THIS command's own, and a
	// confirmed mark that leapt over them must not stop the resend from
	// offering them again (nocx-zg3k3.5.3 Round 7/8).
	streamedFrom    uint64
	streamedFromSet bool
	// OutputPrefix is what stood above the output's first row at the mark —
	// the prompt and the echoed command line — so the cut removes those rows
	// only while they still read as that, never output that overwrote them
	// in place (outputPrefixStandsLocked, nocx-2v80t.7).
	OutputPrefix []emulator.Row
	// OutputPrefixBasis is refreshed by refreshOutputPrefixesLocked after
	// ingest and before resize, and carried through splits and parking.
	// reflowOutputPrefixesLocked consumes its last primary-screen evidence.
	OutputPrefixBasis outputPrefixBasis
}

// takeObservationScreenLocked reads one instant of the emulator. It assumes
// the session lock, the way every locked screen read here does — the lock is
// what makes the several reads (geometry, buffer, caret, rows) ONE instant
// rather than a span a concurrent ingest could tear.
func (s *Session) takeObservationScreenLocked() (ObservationScreen, bool) {
	geom, err := s.emulator.Geometry()
	if err != nil {
		return ObservationScreen{}, false
	}
	alt, err := s.emulator.Screen()
	if err != nil {
		return ObservationScreen{}, false
	}
	cursor, err := s.emulator.Cursor()
	if err != nil {
		return ObservationScreen{}, false
	}
	reported, err := s.emulator.ReportedRowsOnScreen()
	if err != nil {
		return ObservationScreen{}, false
	}
	screen := ObservationScreen{
		Geometry:  geom,
		AltScreen: alt == emulator.ScreenAlternate,
		Cursor:    cursor,
		Reported:  reported,
	}
	grid := make([]emulator.Row, geom.Rows)
	for y := range grid {
		row, err := s.emulator.Row(y)
		if err != nil {
			// A screen nobody could read whole is no snapshot: the caller
			// answers honest silence rather than a partial one.
			return ObservationScreen{}, false
		}
		grid[y] = row
	}
	screen.Lines = grid
	if anchor, err := s.screenRowAnchorLocked(); err == nil {
		screen.Anchor = &anchor
	}
	return screen, true
}

// openObservationLocked opens the interval in flight, at the first ingest
// of an interval: the rows this first feed departs are the interval's own,
// so the interval exists before the feed is applied and its drain has an
// owner. No screen is read here — the opening screen fed only the retired
// record (nocx-zg3k3.5.4), and nothing else ever read it.
func (s *Session) openObservationLocked() {
	if s.observation != nil {
		return
	}
	s.observation = &observationOpen{}
}

// pendingBoundaryRow is one row of the window: the text a departing row is
// matched against, exactly as before, and a [emulator.RowTrack] pinned to the
// physical row at the instant the window was installed — the identity content
// alone cannot give (nocx-2v80t.3.10). Track is nil when the port refused to
// track the row (TrackRow returned an error, e.g. [emulator.ErrOutOfRange] on
// a screen too short to have a row there); a nil Track is treated as already
// dead, never as alive, because a window entry this port could not name at
// all can name nothing today either.
type pendingBoundaryRow struct {
	Row   emulator.Row
	Track emulator.RowTrack
	// Cursor marks the entry captured at the boundary's own cursor position —
	// the LAST of the window, since boundaryRowsThatLeave ends there. It is
	// the one row a shell can extend WITHOUT a preceding newline, so once
	// every other entry has left (matched) or ceased (purged), this one may
	// still be rewritten in place — the new prompt, or an app-submitted
	// command's own echo, printed over what the fence saw as blank — before
	// it finally departs (nocx-2v80t.3.12; see suppressBoundaryScreenLocked).
	Cursor bool
}

// alive answers whether the physical row a pendingBoundaryRow names can still
// be named at all — false for a nil Track (never pinned) and for one whose
// row has been destroyed since (an erase the pin's own coordinate space
// survives, a reset, or the library's retention pruning it beyond recall).
func (p pendingBoundaryRow) alive() bool {
	return p.Track != nil && p.Track.Alive()
}

// releasePendingScreenLocked frees every track the current window holds and
// empties it. The one place [Session.pendingScreen] is ever set to nil or
// replaced wholesale, so a track is never simply dropped on the floor: every
// path that used to write `s.pendingScreen = nil` calls this instead.
func (s *Session) releasePendingScreenLocked() {
	for _, p := range s.pendingScreen {
		if p.Track != nil {
			p.Track.Release()
		}
	}
	s.pendingScreen = nil
	s.pendingEntered = false
	s.pendingCapture = nil
}

// purgeDestroyedPendingScreenLocked drops, and releases, every window entry
// whose row has been destroyed since the window was installed — content that
// ceased rather than left, and can therefore never legitimately depart again
// (nocx-2v80t.3.10). It runs before the window is ever consulted for a match,
// so a row a `clear` destroyed cannot be mistaken for the next command's own
// output merely because that output reads the same.
//
// This is the identity half of the fix and the reflow-safe half: a
// [emulator.RowTrack] follows its row across a resize's reflow exactly as
// content does (TestAClosingScreenIsNotStoredAgainAfterAGeometryCommit stays
// green), and unlike content it also survives a coincidental repeat, because
// it names the row rather than reading it. It is not the WHOLE fix: an erase
// that leaves the row's own page slot in place (ordinary ED, verified against
// the real library — GhosttyTrackedGridRef stays alive through it) is
// destruction by this port's own contract (emulator.Terminal.DepartedRows:
// "an erase... destroyed ceased rather than left") that the library's tracked
// reference does not surface as one; sealPendingWithoutScreenLocked's
// reconciliation, which reads each entry's row back through its own pin
// (reconcilePendingScreenLocked, nocx-2v80t.3.13), is the other half, for
// exactly that case.
func (s *Session) purgeDestroyedPendingScreenLocked() {
	if len(s.pendingScreen) == 0 {
		return
	}
	kept := s.pendingScreen[:0]
	for _, p := range s.pendingScreen {
		if !p.alive() {
			if p.Track != nil {
				p.Track.Release()
			}
			continue
		}
		kept = append(kept, p)
	}
	s.pendingScreen = kept
	if len(s.pendingScreen) == 0 {
		s.pendingEntered = false
	}
}

// suppressBoundaryScreenLocked declines to stream the rows the interval sealed
// last already handed over as its closing screen.
//
// The window is that boundary's screen, and a candidate row is matched BY
// CONTENT rather than by position, because a geometry commit can land between
// the boundary and the rows that leave next and move which row leaves first:
// a pane that grows pulls rows back in ABOVE the window's head, and when the
// port still counted a shrink's pushed rows as no departure at all (before
// nocx-2v80t.3.41), the window's own head could vanish into the history
// unreported. Matching only the head is what this used to do, and a
// commit therefore killed the whole window on its first comparison: the
// closing screen the block before already holds was streamed again into the
// block after it, 26 and 27 rows at a time on the e2e, and deterministically
// in TestAClosingScreenIsNotStoredAgainAfterAGeometryCommit.
//
// Content is ambiguous by design, though: a row a `clear` destroyed and a row
// the NEXT command legitimately prints can read the same, and no comparison
// of the two texts can ever tell them apart (nocx-2v80t.3.10). That is what
// purgeDestroyedPendingScreenLocked runs for, first, every time: an entry
// still standing here has already been confirmed nameable — not necessarily
// UNCHANGED (an in-place rewrite the library does not treat as destruction is
// the harder case sealPendingWithoutScreenLocked's reconciliation closes),
// but not a row that ceased to exist. Content is what decides WHICH remaining
// entry a departing row belongs to; identity is what decides whether an entry
// may be matched against at all.
//
// A row that matches an entry consumes THAT entry — a row leaves once — and the
// entries before it STAY: they are rows a commit pushed off the screen, and one
// may still come back (a later growth pulls history back in) and leave, in
// which case it is suppressed like any other row of the boundary's screen. The
// window is cleared by the first arriving row that matches nothing in it, which
// is the first row of the next command's own output: that is what keeps a
// window from swallowing output that merely LOOKS like the boundary's screen,
// and a prompt row repeats all session long.
//
// The caller has already established that the interval in flight is the one
// that follows the boundary, and that the feed was not struck: a struck feed
// suppresses nothing, because the hole it names rides the batch that follows.
func (s *Session) suppressBoundaryScreenLocked(rows []emulator.Row) []emulator.Row {
	s.purgeDestroyedPendingScreenLocked()
	if len(s.pendingScreen) == 0 {
		// Nothing the interval before left is on the screen: every row that
		// leaves now is the next command's own.
		return rows
	}
	kept := rows[:0]
	// lineHeld says the row before this one was the window's: a row that
	// CONTINUES it is the rest of the same soft-wrapped line, however a
	// geometry commit re-laid it (nocx-2v80t.6), and is the window's too.
	lineHeld := false
	for i, row := range rows {
		at := -1
		for j := range s.pendingScreen {
			if sameVisibleRow(row, s.pendingScreen[j].Row) {
				at = j
				break
			}
		}
		// A row the window names is consumed as itself, so no entry outlives
		// the row it named. Only a continuation the window no longer names
		// in its re-laid form is taken by the shortcut.
		if at < 0 && lineHeld && row.Continuation {
			if c := s.pendingCapture; c != nil {
				c.Held = append(c.Held, row)
			} else {
				s.suppressedScreenRows++
			}
			continue
		}
		lineHeld = false
		if at < 0 && len(s.pendingScreen) == 1 && s.pendingScreen[0].Cursor {
			// The one entry left is the boundary's own cursor row (see
			// pendingBoundaryRow.Cursor): every other entry has already
			// either matched and left, or ceased and been purged, so this
			// is the LAST resort, never the first. It is matched by
			// IDENTITY — it is simply whichever entry survives to be the
			// window's sole member — and never by content, because content
			// is exactly what it may no longer carry: a shell can only
			// extend the cursor's own row without a preceding newline, so
			// the next prompt or an app-submitted command's own echo lands
			// there before the row finally departs, reading nothing like
			// the blank (or partial) line the fence saw (nocx-2v80t.3.12).
			// A row a shell writes anywhere else first needs a newline,
			// which makes it a brand-new row this window never named, so
			// the wildcard can never reach past this one entry.
			at = 0
		}
		if at < 0 {
			if !s.pendingEntered {
				// BEFORE the window's first row: this is a row from ABOVE the
				// boundary's screen — history a geometry commit pulled back onto
				// the screen, whose departure the emulator reports again because
				// the row left once already. It is not the boundary's screen, and
				// it must not END the window: one stray row would otherwise cost
				// every row the window still holds.
				//
				// That is not hypothetical. Measured on the e2e: a shrink and a
				// growth around a boundary handed back one row the interval
				// before already stored, the window died on it, and the block
				// after stored the whole closing screen a second time — 27
				// foreign rows (nocx-2v80t.3.9). The stray row itself is still
				// streamed, and it is the EMULATOR's contract that it should not
				// have been reported at all; what this guards is that the
				// boundary's own rows do not go with it.
				kept = append(kept, row)
				continue
			}
			// The boundary's screen is done: from here on, what leaves the
			// screen is the next command's own output.
			kept = append(kept, rows[i:]...)
			s.releasePendingScreenLocked()
			return kept
		}
		if t := s.pendingScreen[at].Track; t != nil {
			t.Release()
		}
		s.pendingScreen = append(s.pendingScreen[:at], s.pendingScreen[at+1:]...)
		if c := s.pendingCapture; c != nil {
			// The window is a sighting's, and nobody has authenticated it
			// yet: the row is HELD, not dropped, until the completion says
			// whose it was (splitObservationAtFenceLocked, nocx-2v80t.3.41).
			c.Held = append(c.Held, row)
		} else {
			s.suppressedScreenRows++
		}
		s.pendingEntered = true
		lineHeld = true
	}
	return kept
}

// drainObservationLocked moves the emulator's departure report OUT, to the
// session's row stream (nocx-2v80t.3.6). It runs under the session lock
// after every ingest, before the effects that may carry the fence that seals
// the interval — so a feed's own departures stream before the end marker of
// the interval that feed belongs to, and a boundary arriving in the same
// feed follows every row the feed departed.
//
// The runtime is the report's one reader ("a row is reported exactly once
// and by one reader"): draining at every ingest is what keeps the emulator's
// own accumulation empty. The rows handed out are the caller's — freshly
// copied by the port — and nothing of them is kept here; with no stream
// bound they are read and released, because the report must be emptied
// either way and ghostty's scrollback is the buffer the owner's decision
// names.
//
// A holed report is a marker on the stream: the row batch that follows the
// hole carries lost=1 (rowstream.go), spending one index for it. A feed
// that departed nothing but was struck still carries its
// marker, as a loss-only emission, so a hole at the very end of an interval
// is never silently dropped.
func (s *Session) drainObservationLocked() {
	s.settleOwedReflowLocked()
	if s.observation == nil {
		// No interval is in flight; nothing may claim the report's rows, so
		// they stay where they are for the interval that opens next.
		return
	}
	rows, err := s.emulator.DepartedRows()
	lost := uint64(0)
	if err != nil {
		lost = 1
	}
	if len(rows) == 0 && lost == 0 {
		return
	}
	// Every reported row left the top of the screen, streamed or not: the
	// count the closing screen's cut is measured against
	// (screenDepartedRows).
	s.screenDepartedRows += uint64(len(rows)) // #nosec G115 -- len is never negative
	// The interval sealed last left a screen behind, and its rows leave the
	// screen during the command that follows — reported as departures, at
	// their own pace. The block holds them as its closing screen already, so
	// they are not streamed again: a reported row that still equals the head
	// of what the boundary left is that row leaving, and everything after the
	// first row that is not one of them is the next command's own output.
	// The window is cleared at the first row that is not one of them, so a
	// cleared or rewritten screen cannot suppress the next command's rows
	// (nocx-2v80t.3.9). A struck feed suppresses nothing: the hole it names
	// rides the batch that follows it, and a batch withheld whole would
	// swallow that marker.
	holder := s.pendingCapture
	if lost == 0 {
		rows = s.suppressBoundaryScreenLocked(rows)
	}
	if len(rows) == 0 && lost == 0 {
		// A struck feed with an empty report still carries its marker: a
		// batch withheld whole would swallow the hole it names.
		return
	}
	if holder != nil && holder.Holding {
		// A row must stream while a sighting's window still holds rows its
		// completion has not claimed yet: it cannot wait any longer without
		// the stream's order breaking, so what the window holds is given back
		// first — through the window it replaced, which still withholds
		// whatever was that boundary's — and streams ahead of this batch.
		if owed := s.restorePriorWindowLocked(holder); len(owed) > 0 {
			s.streamRowsLocked(owed, 0)
		}
	}
	s.releasePendingScreenLocked()
	s.streamRowsLocked(rows, lost)
}

// streamRowsLocked hands one batch to the row stream at the session's own
// index. A loss SPENDS the indices it names (nocx-2v80t.3.26): the struck
// feed's symbolic count advances the index before this batch's first row,
// so every consumer reads FromRow minus LostRows as exactly where the
// delivery before it ended, and one arithmetic holds for this hole and for
// a bridge's drop alike. A loss-only emission (no rows) then has a position
// of its own — the end of the hole — and the interval's end marker, read
// from the same counter, agrees with it, so a hole at an interval's tail is
// carried rather than lost between two readers.
func (s *Session) streamRowsLocked(rows []emulator.Row, lost uint64) {
	s.departedRows += lost
	from := s.departedRows
	if len(rows) > 0 && s.observation != nil && !s.observation.streamedFromSet {
		s.observation.streamedFrom = from
		s.observation.streamedFromSet = true
		// The earliest start outlives every interval boundary: the helper's
		// resend reads it as its walk's lower bound after the interval has
		// ended, when the running start is gone and the coordinator's own
		// mark has leapt past rows its artifact never held
		// (nocx-zg3k3.5.11).
		if !s.streamedFromFloorSet || from < s.streamedFromFloor {
			s.streamedFromFloor = from
			s.streamedFromFloorSet = true
		}
	}
	s.departedRows += uint64(len(rows)) // #nosec G115 -- len is never negative
	if rs := s.rowStream; rs != nil {
		rs.OutputRows(from, rows, lost)
	}
}

// sealObservationLocked closes the interval in flight at the SIGHTING that
// just joined its meeting — the half that arrives in the ordered stream. The
// closing screen is the boundary's own: the screen as the fence sat on it.
// It is never a screen read at the authentication: the completion is on a
// different carrier and may win the race by whole feeds, and a screen read at
// it would name rows the next command had already printed (measured in the
// e2e: a block carrying the next command's rows at the head of the interval
// before it, nocx-2v80t.3.9).
//
// Two shapes meet here. When the fence was sighted FIRST the boundary is that
// sighting's capture — the screen taken at the fence in one instant with the
// count, carried whole by splitObservationAtFenceLocked — and the join seals
// the capture rather than re-reading anything (sealObservationFromCaptureLocked).
// When the COMPLETION arrived first the interval in flight was parked with no
// screen read at all (parkObservationLocked), and this join is the event that
// seals it: the screen read now is the screen the fence is sitting on, at the
// instant of the sighting's own ingest, before any byte of the next command's
// output has been fed.
//
// The parked interval's other ending is an EVENT, never a timer: when the
// fence's sighting never arrives at all, the next interval's start or the
// session's end seals it with no closing screen
// (sealPendingWithoutScreenLocked), and the block's `output may be
// incomplete` carries what that honestly means.
//
// A command that produced no output at all still seals an interval: it ran,
// the boundary arrived, and the end marker closes it with nothing departed.
func (s *Session) sealObservationLocked(nonce FenceNonce) {
	o := s.observation
	if o == nil {
		o = &observationOpen{}
	}
	closing := ObservationScreen{}
	if scr, ok := s.takeObservationScreenLocked(); ok {
		closing = scr
	}
	skip := s.outputStartSkipLocked(o.OutputStartTrack, o.OutputPrefix, o.OutputStartRow, o.OutputMarkDeparted, closing)
	releaseTrack(o.OutputStartTrack)
	s.expectBoundaryScreenLocked(closing)
	s.emitIntervalEndLocked(nonce, s.departedRows, closingRowsForStream(closing, skip), false, closing.Anchor)
	// The interval that follows opens at the boundary revision.
	s.observation = &observationOpen{}
}

// parkObservationLocked parks the interval in flight at its AUTHENTICATED
// completion, before any sighting: the screen is deliberately not read (the
// next command may already have printed), the boundary is the count the
// interval departed to, and the seal waits for the fence's sighting — which
// is in the ordered stream and arrives in the ordinary case. At most one
// interval is parked, and it is settled by an event, never a timer: the next
// interval's start, or the session's end (nocx-2v80t.3.9).
func (s *Session) parkObservationLocked(nonce FenceNonce) {
	o := s.observation
	if o == nil {
		return
	}
	// THE INTERVAL IN FLIGHT IS THE DEFERRED ONE AND KEEPS ITS OWN ROWS
	// (nocx-n5ent). A second command's completion arriving while the first
	// command's output is still unread asks to park THIS interval on the
	// second nonce — which would take the first command's remaining rows away
	// from it and hand them to an interval that never comes. The deferral is
	// the statement that the interval's own fence has not been read yet, so
	// nothing may re-park on it: the second command's half stays in the
	// rendezvous set, where its own fence's sighting closes it against the
	// interval that follows the flush.
	if s.holdsDeferredSettle() {
		return
	}
	if o.Nonce != (FenceNonce{}) && o.Nonce == nonce {
		// A duplicate completion must not refresh the parked boundary: the
		// interval's own end row is the count it had departed to when its
		// completion first arrived, and a second copy of the same event
		// changes nothing.
		return
	}
	s.observation = &observationOpen{
		Nonce:                nonce,
		EndRow:               s.departedRows,
		OutputMarked:         o.OutputMarked,
		OutputStartRow:       o.OutputStartRow,
		OutputMarkDeparted:   o.OutputMarkDeparted,
		OutputStartStreamRow: o.OutputStartStreamRow,
		OutputScreenAnchor:   o.OutputScreenAnchor,
		OutputStartTrack:     o.OutputStartTrack,
		OutputPrefix:         o.OutputPrefix,
		OutputPrefixBasis:    o.OutputPrefixBasis,
	}
}

// sealPendingWithoutScreenLocked settles an interval that authenticated
// complete but whose fence's sighting never arrived. It is settled by an
// EVENT, never a timer: the next interval's start, or the session's end.
//
// Its end marker carries the row count the interval departed to — the rows
// that streamed before the boundary are the interval's own — and NO closing
// screen: the screen was not read at the completion, and a screen read now
// would name rows the next command had already printed (nocx-2v80t.3.9).
// The end marker says its fence never arrived (nocx-2v80t.3.29): the settle
// degrades the session's completeness to [CompletenessNoFence] before
// sealing, and the marker's settledWithoutFence flag rides with it — the
// block's "output may be incomplete" — while the rows the interval did
// stream stand in its summary.
func (s *Session) sealPendingWithoutScreenLocked(nonce FenceNonce, parked *observationOpen) {
	releaseTrack(parked.OutputStartTrack)
	// The boundary screen this interval would have expected is EMPTY — no screen
	// was read at all — and an empty expectation must not wipe the one in force:
	// the rows the interval before left may still be about to leave the screen,
	// and losing their window is how a whole closing screen is stored twice
	// (nocx-2v80t.3.9). expectBoundaryScreenLocked says the same for a seal whose
	// screen read failed or was the alternate buffer's.
	// The parked count is the completion's own measurement and the last
	// trustworthy evidence of where the command's output ended — but the
	// interval kept streaming after it, and an end marker BEHIND rows the
	// runtime has already handed over puts the block's closing append behind
	// its own cursor and leaves the block unfrozen (measured at the wire: two
	// ends at one count while that interval's rows were already out,
	// nocx-2v80t.3.9). The rule is that an end marker is never less than what
	// the interval streamed: the rows it covers are the interval's own, and
	// the closing screen stays empty because no screen was ever read.
	// And the marker says the fence never arrived (nocx-2v80t.3.29): the
	// marker's own flag is the runtime's no-fence, and the block the
	// coordinator stores from this marker is the only place the person can see it.
	s.emitIntervalEndLocked(nonce, max(s.departedRows, parked.EndRow), nil, true)
	next := &observationOpen{}
	// The window this settle leaves standing was never re-captured, so a row
	// it names may since have been overwritten by exactly this interval's own
	// output — a `clear`, plainly, but any rewrite that happens to read the
	// same as what departs next is the same defect (nocx-2v80t.3.10), and a
	// reflow in between changes nothing about that (nocx-2v80t.3.13). This is
	// the one chance to notice before the next command's real content arrives
	// and a stale entry swallows it.
	s.reconcilePendingScreenLocked()
	s.observation = next
}

// reconcilePendingScreenLocked drops whatever part of the window no longer
// reads what it did when it was captured — the check
// [Session.expectBoundaryScreenLocked] cannot make, because the boundary that
// just sealed had no screen of its own to compare (sealPendingWithoutScreenLocked;
// nocx-2v80t.3.10).
//
// Each entry is read THROUGH ITS OWN PIN ([emulator.RowTrack.Row]): the pin
// says which row, wherever a reflow or a scroll has since carried it, and the
// read says whether that row still carries what the window recorded. An
// ordinary erase (`clear`'s ESC[H ESC[2J) leaves the pin alive — the library
// rewrites the row in place rather than discarding it
// (TestTrackRowStaysAliveThroughAPlainErase) — so content is the only signal
// it leaves, and this is where it is read.
//
// It used to read a fresh screen and compare BY POSITION instead, which a
// reflow breaks (departed_window_geometry_test.go), so it stood down whenever
// the geometry had moved since capture — and an erase followed by a resize
// before the next boundary was then closed by neither layer: the next
// command's first lines, repeating the erased rows' old text, were swallowed
// as though the destroyed rows were leaving again (nocx-2v80t.3.13,
// TestARowErasedInPlaceThenReflowedIsNotTakenForTheStoredScreen). Reading
// through the pin needs no geometry guard, and needs no assumption that no
// entry has been consumed yet either: an index never enters into it.
//
// Kept is the longest PREFIX still confirmed unwritten; the conservative
// direction, matching every other cut in this file — an occasional duplicate
// the block absorbs costs less than a false match swallowing real output. An
// entry whose row cannot be read at all (no pin, a pin no longer alive, the
// alternate screen holding the pane) is not confirmed, and cuts there.
func (s *Session) reconcilePendingScreenLocked() {
	if len(s.pendingScreen) == 0 {
		return
	}
	cut := len(s.pendingScreen)
	for i, p := range s.pendingScreen {
		if p.Track == nil {
			cut = i
			break
		}
		now, err := p.Track.Row()
		if err != nil || !stillReadsAsCaptured(p.Row, now) {
			cut = i
			break
		}
	}
	if cut == len(s.pendingScreen) {
		// Every entry still reads what it did when captured: nothing has
		// overwritten it, so the window stands whole.
		return
	}
	for _, p := range s.pendingScreen[cut:] {
		if p.Track != nil {
			p.Track.Release()
		}
	}
	s.pendingScreen = s.pendingScreen[:cut]
	if len(s.pendingScreen) == 0 {
		s.pendingEntered = false
	}
}

// stillReadsAsCaptured answers whether a pinned row, read now, still carries
// the line the window captured from it. The same visible line is the plain
// answer (sameVisibleRow). A row that is part of a soft-wrapped line — as
// captured or as read now — may have been re-cut by a reflow without anything
// writing to it, and the read then shows the shapes the port measures
// (TestTrackRowReadAcrossARewrap): narrowing, the pin's row reads the FIRST
// piece of what was captured; widening, a continuation is merged into its
// line's one row, which then contains what was captured. Both are accepted as
// unwritten; any other difference is a rewrite. A row that reads blank now and
// did not when captured is never accepted, which is the erase this exists for.
func stillReadsAsCaptured(captured, now emulator.Row) bool {
	if sameVisibleRow(captured, now) {
		return true
	}
	if !captured.Wrap && !captured.Continuation && !now.Wrap && !now.Continuation {
		return false
	}
	was, is := visibleRowText(captured), visibleRowText(now)
	if was == "" || is == "" {
		return false
	}
	return strings.Contains(is, was) || strings.HasPrefix(was, is)
}

// settlePendingLocked settles the interval that is parked waiting for its
// fence's sighting, if there is one, and answers whether it settled one. It
// is the event the review's no-timer rule asks for: the next interval's
// start, or the session's end, is what closes an interval whose sighting
// never arrived (nocx-2v80t.3.9).
//
// The arriving nonce is what makes the call safe at every event: a sighting
// or a completion for the PARKED nonce is the parked interval's own join,
// not a lost sighting, and settles nothing — the no-op the join relies on.
// The zero nonce means the session itself is ending, which settles whatever
// is parked.
func (s *Session) settlePendingLocked(arriving FenceNonce) bool {
	parked := s.observation
	if parked == nil || parked.Nonce == (FenceNonce{}) || parked.Nonce == arriving {
		return false
	}
	return s.settleParkedLocked(parked.Nonce)
}

// deferPendingLocked is [Session.settlePendingLocked] for an event that
// arrived over the AUTHENTICATED channel, and it does NOT take the settle
// (nocx-n5ent; ADR-0074 case 3, amended).
//
// The two carriers are ordered independently — the completion travels the
// authenticated channel, the fence and the command's rows travel the pty —
// and the shell sends its completion BEFORE it writes its fence
// (internal/shellintegration/scripts/nocx.bash). So a completion for another
// nonce, or an environment entry, is no proof that the parked interval's own
// bytes have been read: on the runner the pty still held about a drain's worth
// of the command's output when the settle fired, the interval was frozen at
// the count the fast channel had reached, and every row that departed
// afterwards belonged to a next interval that never came — 5000 rows printed,
// 3843 stored, `truncated=gap`, `endRow == cursor`, and no way for the person
// to see what the command had written.
//
// So the interval stays IN FLIGHT and keeps its own rows. It is sealed by its
// own fence's sighting — the byte stream's own proof that its output is over,
// with the screen the fence sat on — or, when that fence truly never comes, by
// the byte stream's next boundary or the session's end
// (flushDeferredSettleLocked). The bound is the helper's own stream and never
// a duration, which is ADR-0074's rule and stays it.
func (s *Session) deferPendingLocked(arriving FenceNonce) bool {
	parked := s.observation
	if parked == nil || parked.Nonce == (FenceNonce{}) || parked.Nonce == arriving {
		return false
	}
	return s.deferParkedLocked(parked.Nonce)
}

// deferParkedLocked is the deferral itself: record that the interval parked
// with the nonce is one whose settle the authenticated channel has asked for
// and the stream has not yet proved. It answers false when no interval is
// parked on that nonce — the rendezvous bound evicts meetings that are not the
// parked one, and an eviction of somebody else's meeting settles nothing.
func (s *Session) deferParkedLocked(nonce FenceNonce) bool {
	parked := s.observation
	if parked == nil || parked.Nonce != nonce {
		return false
	}
	// The interval in flight is already the deferred one: a second
	// authenticated event asks for the same settle and changes nothing. Later
	// completions do not stack, exactly as a second completion for the parked
	// nonce is the parked interval's own join.
	if s.deferredSettleSet {
		return true
	}
	s.deferredSettle, s.deferredSettleSet = parked.Nonce, true
	// Completeness is NOT degraded here: the interval's fence may still be
	// read off the pty, and an interval its own sighting seals is a boundary
	// that was met. The settle that does take the interval — the flush below —
	// is what says the boundary went unmet.
	return true
}

// flushDeferredSettleLocked takes the settle an authenticated-channel event
// asked for and could not take, at the event that proves the wait is over:
// the byte stream has reached another boundary (a later fence's sighting), or
// the session has ended. It is [Session.settleParkedLocked]'s own work — the
// meeting reads expired, the claim about the stream goes no-fence, and the
// interval seals with no closing screen at the count the stream has reached —
// so the residue ADR-0074 case 3 records is unchanged; what changed is only
// WHEN it is taken.
func (s *Session) flushDeferredSettleLocked() bool {
	if !s.deferredSettleSet {
		return false
	}
	nonce := s.deferredSettle
	s.deferredSettle, s.deferredSettleSet = FenceNonce{}, false
	return s.settleParkedLocked(nonce)
}

// holdsDeferredSettle answers whether the interval in flight is one whose
// settle the authenticated channel has already asked for (nocx-n5ent). It is
// the guard the parking path reads: a second command's completion must not
// take the interval in flight away from the first command's still-unread rows
// (parkObservationLocked).
func (s *Session) holdsDeferredSettle() bool {
	return s.deferredSettleSet && s.observation != nil && s.observation.Nonce == s.deferredSettle
}

// settleParkedLocked settles the interval parked with the nonce: its
// authenticated completion arrived and its fence's sighting never will. The
// meeting is marked [RendezvousExpired] — settled, still record — the
// session's completeness degrades to [CompletenessNoFence] because an
// authenticated boundary went unmet, and the parked record seals with NO
// closing screen at its parked EndRow (sealPendingWithoutScreenLocked). It
// does not tick: every caller is an event that ticks for its own change.
func (s *Session) settleParkedLocked(nonce FenceNonce) bool {
	parked := s.observation
	if parked == nil || parked.Nonce != nonce {
		return false
	}
	// A settle taken here is the one the deferral was holding (nocx-n5ent):
	// the interval it names is being sealed, so nothing is left deferred for
	// it. A deferral naming a DIFFERENT nonce belongs to another interval and
	// is left alone.
	if s.deferredSettleSet && s.deferredSettle == nonce {
		s.deferredSettle, s.deferredSettleSet = FenceNonce{}, false
	}
	if e := s.rendezvous[nonce]; e != nil && e.pending() {
		e.State = RendezvousExpired
		e.PinnedSource = nil
		s.rendezvousLatest, s.rendezvousHasLatest = nonce, true
	}
	if s.completeness == CompletenessComplete {
		s.completeness = CompletenessNoFence
	}
	s.sealPendingWithoutScreenLocked(nonce, parked)
	return true
}

// expectBoundaryScreenLocked installs the rows the interval just sealed left on
// the screen as the window the interval that follows must not stream again.
//
// A boundary that carries NOTHING — the screen read failed, the alternate buffer
// held the pane, or the interval was settled with no screen at all — leaves the
// window IN FORCE rather than clearing it: the rows the interval before left may
// still be about to leave, and an empty expectation that wipes them is how a
// whole closing screen is stored a second time. Measured on the e2e: a block
// holding the interval before's twenty-nine closing rows, the block after it
// starting at the very row the window should have held (nocx-2v80t.3.9).
func (s *Session) expectBoundaryScreenLocked(screen ObservationScreen) {
	s.installPendingScreenLocked(boundaryRowsThatLeave(screen), boundaryRowsTop(screen), true)
}

// installPendingScreenLocked is the one place s.pendingScreen is ever
// (re)installed wholesale, shared by expectBoundaryScreenLocked (a
// boundary's closing screen, cursor row included and marked as the
// last-resort wildcard) and sightOutputMarkLocked (an output mark's screen,
// cursor row excluded entirely — see that method for why the two must
// differ there). rows carries whichever of those a caller already decided
// on; includeCursor only controls whether its LAST entry is flagged as the
// wildcard candidate, since rows itself has already been trimmed or not by
// the caller. top is the screen row rows[0] was read from, which is where
// each entry's pin is taken: below the rows a growing pane pulled back
// (boundaryRowsTop), never at the screen's first row regardless.
//
// A caller that hands in no rows leaves the window IN FORCE rather than
// clearing it: the rows an earlier boundary left may still be about to
// leave, and wiping them on an empty expectation is how a whole closing
// screen was stored a second time (nocx-2v80t.3.9).
func (s *Session) installPendingScreenLocked(rows []emulator.Row, top int, includeCursor bool) {
	if len(rows) == 0 {
		return
	}
	s.releasePendingScreenLocked()
	cloned := cloneObservationRows(rows)
	pending := make([]pendingBoundaryRow, len(cloned))
	for i, row := range cloned {
		// A row this port cannot track (ErrOutOfRange on a screen this call
		// itself just measured would be a contradiction, but TrackRow can
		// still refuse for a reason this comment does not need to guess) is
		// carried as an entry with no pin: pendingBoundaryRow.alive treats a
		// nil Track as already dead, so it is dropped by the very next purge
		// rather than trusted on content alone.
		track, err := s.emulator.TrackRow(top + i)
		if err != nil {
			track = nil
		}
		pending[i] = pendingBoundaryRow{Row: row, Track: track, Cursor: includeCursor && i == len(cloned)-1}
	}
	s.pendingScreen = pending
	s.pendingEntered = false
}

// sightOutputMarkLocked is the runtime's join for a sighted OSC 133 C
// (nocx-2v80t.3.12): the FIRST one inside the interval in flight locates
// where that interval's own output begins, exactly the way a fence's
// sighting locates where one ends (ADR-0024 decision 1 — a sighted marker
// authorises nothing, and this one authorises less than the fence, since it
// does not even locate an authenticated event: it only marks a position
// inside an interval sessionruntime already authenticated by other means).
//
// Everything ABOVE the cursor at this instant — the prompt this interval
// opened with, and an app-submitted command's own echoed line (the app
// writes it to the pty only AFTER the attempt already exists, decision 5,
// so the shell's own preexec, and this sighting, always follow it) — is
// this interval's own prefix, never its output, and is installed as the
// suppression window rows still there when the mark is sighted are pinned
// by identity, exactly as a boundary's closing screen is
// (expectBoundaryScreenLocked).
//
// The cursor's OWN row is deliberately EXCLUDED, and this is the one place
// this join must NOT mirror the fence's: at a fence, whatever later
// overwrites the cursor row is the NEXT prompt or echo — never this
// interval's own output — so the wildcard match is correct there. At an
// output mark, the cursor's row is where control returns the instant preexec
// finishes: bash goes straight to running the command (decision 5's own
// ordering), so whatever gets written there next is the command's OWN FIRST
// LINE OF REAL OUTPUT. Installing it as a suppression candidate — even
// content-matched rather than wildcarded — would swallow a command whose
// first line happens to read blank, exactly the row this cursor position
// already does before anything runs. So the row is never a candidate at all.
//
// Reading the CURRENT screen here rather than reusing whatever the last
// fence installed is deliberate: for a session's very first interval there
// is no prior fence to have installed anything at all, which is the gap
// this join exists to close, and for every later interval the current
// screen is a superset of whatever survived from the fence-installed window
// (nothing departs merely by drawing a prompt and an echoed line), so
// replacing it loses nothing and corrects for anything that changed in
// between.
//
// Called at most once per interval: OutputMarked is checked and set here,
// and a later C within the SAME interval is silently ordinary output —
// sessionruntime's own rule for "only the first counts" (ADR-0024 decision
// 1 leaves C no authority to begin with; this is the runtime's own
// bookkeeping, not a second authenticator). Without it, a nested command's
// own preexec (a shell function, a subshell) would re-arm the window from
// whatever the outer command had already printed, suppressing genuine
// output the instant it departed.
func (s *Session) sightOutputMarkLocked() {
	o := s.observation
	if o == nil || o.OutputMarked {
		return
	}
	anchor, anchorErr := s.screenRowAnchorLocked()
	if anchorErr == nil {
		o.OutputScreenAnchor = &anchor
	} else {
		o.OutputScreenAnchor = nil
	}
	o.OutputMarked = true
	// Keep the helper's row-stream position and the backend's absolute screen
	// position distinct, but emit them together on the ordered row carrier.
	o.OutputStartStreamRow = s.departedRows
	s.emitOutputStartLocked(o.OutputStartStreamRow, o.OutputScreenAnchor)
	scr, ok := s.takeObservationScreenLocked()
	if !ok {
		return
	}
	rows := boundaryRowsThatLeave(scr)
	// OutputStartRow and OutputMarkDeparted are recorded regardless of
	// whether there is a prefix to suppress: they are the POSITION this
	// interval's own closing screen must be cut at (outputMarkSkipLocked),
	// and a cursor already at the top (startRow 0) is a true fact about that
	// position, not merely "nothing to do" for this method's other job below.
	startRow := len(rows) - 1
	if startRow < 0 {
		startRow = 0
	}
	o.OutputStartRow = startRow
	o.OutputMarkDeparted = s.screenDepartedRows
	o.OutputStartStreamRow = s.departedRows
	if startRow > 0 {
		o.OutputPrefix = cloneObservationRows(rows[:startRow])
	}
	// startRow counts from boundaryRowsTop, as the rows it was measured on
	// do; the pin names the screen row itself.
	if t, err := s.emulator.TrackRow(boundaryRowsTop(scr) + startRow); err == nil {
		o.OutputStartTrack = t
	}
	if len(rows) <= 1 {
		// Nothing above the cursor to protect: a blank screen with the
		// cursor already at the top, or the alternate buffer. The window
		// stands exactly as it was.
		return
	}
	s.installPendingScreenLocked(rows[:len(rows)-1], boundaryRowsTop(scr), false)
}

// sightClearBoundaryLocked joins a sighted EffectClearBoundary: the program
// erased the display and its saved lines (nocx-2v80t.3.17). Unlike a fence or
// an output mark this needs no rendezvous with anything sessionruntime
// authenticated — the erase is a real fact the emulator's own state already
// reflects (ADR-0066: the backend owns the whole VT grammar, not a private
// second reading) — so the whole of this method is handing the sighting to
// the row stream, on the SAME ordered carrier OutputRows and IntervalEnd
// travel on. That is what keeps it from ever being attributed to the wrong
// side of a row: everything the stream has already carried when this fires
// is before it, and everything still to come is after, in the one order the
// stream keeps.
//
// It does not touch s.observation, s.pendingScreen or any loss counter: an
// erase does not open, close or seal an interval (that is still only an
// authenticated boundary's to do), and the rows it destroyed were never
// "departed" in the first place — DepartedRows' own contract already says an
// erase ceases rows rather than handing them off, so there is nothing here
// for a departure count to reconcile against.
//
// With no row stream bound (a session with nobody watching its rows yet)
// this is a no-op, exactly as drainObservationLocked is: the fact has nobody
// to reach, and there is nothing else for it to do.
// sightEraseDisplayLocked forgets what stood above the interval's output:
// ED2 blanked it in place, so the rows the closing screen's cut would remove
// are whatever the command printed after it (nocx-2v80t.7). The emulator
// sights only the primary screen's erase, on the screen active when it ran.
func (s *Session) sightEraseDisplayLocked() {
	o := s.observation
	if o == nil || !o.OutputMarked {
		return
	}
	releaseTrack(o.OutputStartTrack)
	o.OutputStartTrack, o.OutputPrefix = nil, nil
	o.OutputPrefixBasis = outputPrefixBasis{}
	o.OutputStartRow, o.OutputMarkDeparted = 0, s.screenDepartedRows
	// ED2 resets the on-screen prefix only. The ordered stream still
	// belongs to the same command, including output that already scrolled.
}

func (s *Session) sightClearBoundaryLocked() {
	if rs := s.rowStream; rs != nil {
		rs.ClearBoundary()
	}
}

// sameVisibleRow reports whether two rows are the same LINE of text, whatever
// width the screen held when each was read.
//
// The suppression window below compares rows that were captured before a
// geometry commit with rows that leave after it, and a width change re-lays
// every row out: each row's cell slice is as wide as the pane was at the time,
// so the same line is never cell-equal across a reflow (80 cells against 148
// for the same eleven characters, measured — nocx-2v80t.3.9). What the window
// is deciding is whether the block before already holds this line, and that is
// a fact about the line, not about the layout: the comparison is on the
// graphemes, with the trailing blanks a wider screen pads with removed.
//
// The row's wrap flags are not compared either: a width change re-wraps rows, so
// one logical line may be one physical row before the change and two after, and a
// comparison that failed on wrapping would kill the window on the very reflow it
// exists for. Styles are not part of it for the reason a cell comparison never
// had them: a re-departing row comes back with the cells it had, a strict style
// comparison would miss it on a theme change, and a false match costs at most one
// suppressed row at the position the boundary's screen occupies — the ambiguity
// the block's own closing screen already absorbs.
//
// Two different rows that read the same are therefore one row to this window.
// That is the same tradeoff the order of the window already makes — a row that
// matches an entry consumes it — and it is bounded by the window being the
// boundary's own screen: a row the next command writes is not suppressed unless
// it reads exactly like a line the boundary left AND the window still expects
// one, which the clear-on-first-unmatched-row rule ends as soon as the next
// command's own output starts.
func sameVisibleRow(a, b emulator.Row) bool {
	return visibleRowText(a) == visibleRowText(b)
}

// visibleRowText is a row's visible line: the graphemes its cells carry, with
// the trailing blanks a wider screen pads with removed.
func visibleRowText(r emulator.Row) string {
	var sb strings.Builder
	for _, c := range r.Cells {
		if c.Grapheme != "" {
			sb.WriteString(c.Grapheme)
		}
	}
	return strings.TrimRight(sb.String(), " ")
}

// SuppressedScreenRows is how many rows the runtime declined to stream a
// second time because they were the interval before's closing screen leaving
// it again — rows a block already holds. A count, so "nothing left the
// screen" and "rows were suppressed" are never confused.
func (s *Session) SuppressedScreenRows() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.suppressedScreenRows
}

// boundaryRowsThatLeave is the rows of a boundary screen that are going to
// leave it: the rows at and above the cursor, in order. Everything below the
// cursor is written over in place by the next command's output and never
// departs, so a consumer that took the whole screen for the interval's tail
// would claim absolute rows no departure ever fills — and eat that command's
// own first rows instead (nocx-2v80t.3.9). A screen the alternate buffer owns
// leaves nothing at all: a full-screen program's rows never enter the
// scrollback, which is the same reason nothing departs while it holds the
// pane.
//
// The suppression window pins the WHOLE screen's leaving rows
// (expectBoundaryScreenLocked); closingRowsForStream trims further for the
// end marker, because only that is a claim about rows that are going to
// leave. Both are read at one instant with the interval's departure count
// (TestTheClosingScreenCarriesTheRowsThatLeaveNext).
func boundaryRowsThatLeave(scr ObservationScreen) []emulator.Row {
	if scr.AltScreen || len(scr.Lines) == 0 {
		return nil
	}
	end := scr.Cursor.Y + 1
	if end <= 0 || end > len(scr.Lines) {
		end = len(scr.Lines)
	}
	return scr.Lines[min(boundaryRowsTop(scr), end):end]
}

// boundaryRowsTop is the screen row boundaryRowsThatLeave starts at. The
// screen's top Reported rows were pulled back out of the history by a growing
// pane: the stream carried each of them when it went there, and nothing will
// be reported for them when they leave again
// (emulator.Terminal.ReportedRowsOnScreen). They are not rows still to leave,
// and a closing screen that carried them stored them a second time — 069..074
// twice in a hundred-row block on the e2e, the pane going 27 -> 33 rows
// between the output and the fence (nocx-2v80t.3.41). A window pinning the
// rows it names pins them from here too (installPendingScreenLocked).
func boundaryRowsTop(scr ObservationScreen) int {
	return min(max(scr.Reported, 0), len(scr.Lines))
}

// closingRowsForStream is the rows a boundary's own end marker actually
// carries — boundaryRowsThatLeave, minus a trailing entry this interval
// never wrote a single grapheme to (nocx-2v80t.3.12). The LAST of those rows
// sits at the cursor's own position, the one place a shell can still extend
// without a preceding newline: the next prompt, or an app-submitted
// command's own echoed line, both land there before that row finally
// departs (suppressBoundaryScreenLocked's Cursor wildcard is what catches
// either one on its way out, by identity, once it does). A cursor row this
// interval genuinely wrote into — its last output line with no trailing
// newline — is kept: the cut is on ABSENCE at the instant the fence sat
// there, never on what the row happens to read once something else writes
// into it, and a command whose entire output is one blank line still keeps
// that line, because it occupies the row BEFORE the cursor's own, not this
// one.
//
// This trims only what the interval's OWN closing append claims as its
// output; the suppression window (expectBoundaryScreenLocked) still installs
// the untrimmed rows, because the cursor's placeholder must still be
// recognised — and suppressed — when something else departs there next.
//
// skip is the count outputMarkSkipLocked computed: rows still on screen from
// BEFORE this interval's own output began (nocx-2v80t.3.12, reopened) — a
// command that never scrolls hands its closing append the whole screen
// otherwise, prior intervals' rows included, because nothing ever reported
// them as departed for boundaryRowsThatLeave to have excluded. Cut from the
// FRONT, by count, never by re-matching either end's text: skip names a
// position, not a pattern, so a command whose own output repeats its
// prefix's text keeps every line it actually wrote.
func closingRowsForStream(scr ObservationScreen, skip int) []emulator.Row {
	rows := boundaryRowsThatLeave(scr)
	if skip > 0 {
		if skip > len(rows) {
			skip = len(rows)
		}
		rows = rows[skip:]
	}
	if len(rows) == 0 {
		return rows
	}
	if visibleRowText(rows[len(rows)-1]) == "" {
		return rows[:len(rows)-1]
	}
	return rows
}

// outputStartSkipLocked is how many rows of the closing screen scr — counted
// from boundaryRowsTop, as closingRowsForStream cuts them — sit above the
// interval's first output row. It is read from the row's pin at the instant
// scr was read, so a geometry commit anywhere in between, a reflow that split
// or joined the command line, is already in the answer (nocx-2v80t.5).
//
// A pin that is alive but off the active screen means the whole prefix has
// left, and one whose row CEASED (a reset) means the prefix ceased with it:
// either way nothing on this screen precedes the output. Only when no pin was
// taken, or it cannot be located right now, does the count fall back to the
// positional arithmetic, which is exact whenever no commit re-laid the rows.
func (s *Session) outputStartSkipLocked(pin emulator.RowTrack, prefix []emulator.Row, startRow int, markDeparted uint64, scr ObservationScreen) int {
	skip, _ := s.outputStartSkipLocatedLocked(pin, prefix, startRow, markDeparted, scr)
	return skip
}

// outputStartSkipLocatedLocked is outputStartSkipLocked and whether the pin
// was LOCATED on the screen scr was read from. A caller that keeps a row from
// an earlier frame needs the difference: a located pin's row is the interval's
// output on this screen, while one the screen no longer holds (or a session
// that never took a pin) leaves the caller with its positional arithmetic and
// nothing to locate.
func (s *Session) outputStartSkipLocatedLocked(pin emulator.RowTrack, prefix []emulator.Row, startRow int, markDeparted uint64, scr ObservationScreen) (int, bool) {
	skip := outputMarkSkipLocked(startRow, markDeparted, s.screenDepartedRows)
	located := false
	if pin != nil {
		y, err := pin.ActiveRow()
		switch {
		case err == nil:
			skip = max(y-boundaryRowsTop(scr), 0)
			located = true
		case errors.Is(err, emulator.ErrOutOfRange):
			skip = 0
		}
	}
	if skip > 0 && !outputPrefixStands(boundaryRowsThatLeave(scr), skip, prefix) {
		return untouchedPrefixRows(boundaryRowsThatLeave(scr), skip, prefix), located
	}
	return skip, located
}

// untouchedPrefixRows is how many of a no-longer-standing prefix's leading
// rows are still exactly what the output mark saw, so they stay cut. A
// program that moves the cursor up past its own first row and rewrites from
// there (an inline TUI erasing its frame on the way out — claude does) touched
// only the rows from that one down; the rows above it are the prior blocks'
// and were never this interval's output (nocx-zg3k3.23). An in-place erase
// from the top (nocx-2v80t.7) rewrites row 0, so it still answers zero and
// keeps the whole screen.
//
// Compared row by row against the prefix's tail at the same positions, which
// is what skip already assumes: when a commit re-laid the rows the prefix
// tail no longer lines up unless the standing prefix was repaired at the
// commit (reflowOutputPrefixesLocked).
func untouchedPrefixRows(rows []emulator.Row, skip int, prefix []emulator.Row) int {
	skip = min(skip, len(rows))
	if skip > len(prefix) {
		return 0
	}
	tail := prefix[len(prefix)-skip:]
	n := 0
	for n < skip && sameRowText(rows[n], tail[n]) {
		n++
	}
	return n
}

// sameRowText reports whether two rows read the same, trailing blanks aside,
// with the same wrap.
func sameRowText(a, b emulator.Row) bool {
	return a.Wrap == b.Wrap && logicalText([]emulator.Row{a}) == logicalText([]emulator.Row{b})
}

// outputPrefixStands says the first skip rows of a closing screen are still
// the tail of the prefix the output mark saw — the rows that have not left
// yet, however a commit re-laid them. It compares logical lines, not rows: a
// reflow splits and joins rows; a commit repairs the standing prefix from
// its pin so changes to the visible top still compare at the same geometry.
// A prefix that no longer stands was rewritten in place — an erase and the command's own
// output over it (nocx-2v80t.7) — and none of those rows is the prefix.
func outputPrefixStands(rows []emulator.Row, skip int, prefix []emulator.Row) bool {
	if skip > len(rows) {
		skip = len(rows)
	}
	return strings.HasSuffix(logicalText(prefix), logicalText(rows[:skip]))
}

// logicalText is rows' text as lines: each cell's grapheme, a blank for an
// empty cell, nothing for the spacer columns a wide character leaves, a line
// break only where a line ends and not where it wraps, and the blanks only at
// a line's end trimmed.
func logicalText(rows []emulator.Row) string {
	var out, line strings.Builder
	for _, r := range rows {
		for _, c := range r.Cells {
			switch {
			case c.Width == emulator.WidthSpacerTail || c.Width == emulator.WidthSpacerHead:
			case c.Grapheme == "":
				line.WriteByte(' ')
			default:
				line.WriteString(c.Grapheme)
			}
		}
		if !r.Wrap {
			out.WriteString(strings.TrimRight(line.String(), " "))
			out.WriteByte('\n')
			line.Reset()
		}
	}
	out.WriteString(strings.TrimRight(line.String(), " "))
	return out.String()
}

// outputMarkSkipLocked is the count of leading rows closingRowsForStream must
// cut for an interval whose output-mark was sighted (nocx-2v80t.3.12,
// reopened): how much of the prefix outputMarkLocked measured is STILL on
// screen at closing, by position.
//
// startRow is the cursor's row index at the sighting (observationOpen's
// OutputStartRow / observationCapture's own copy) — the number of rows that
// sat above this interval's own first output row at that instant, every one
// of them either a prior interval's still-undeparted content or this
// interval's own prompt and echo. markDeparted is [Session.screenDepartedRows]
// at that same instant; departed is the same counter at closing. It counts
// rows that left the
// screen, streamed or withheld alike: a withheld row (the interval before's
// closing screen leaving again) moves this interval's rows up exactly as a
// streamed one does (nocx-2v80t.3.24).
//
// A row can only leave the prefix by ACTUALLY departing — DepartedRows
// always takes from the top of the active area, in order — so each row
// counted between markDeparted and departed is one fewer row of the prefix
// still standing, never a row of this interval's own output: those rows sit
// below the prefix at the sighting instant and cannot depart before it does.
// A command that scrolls past its whole prefix (departed-markDeparted >=
// startRow) leaves nothing to skip: every foreign row already left through
// the ordinary departure stream, exactly as before this bead, and the
// interval's closing screen is the screen as it stands, unbounded.
func outputMarkSkipLocked(startRow int, markDeparted, departed uint64) int {
	if startRow <= 0 {
		return 0
	}
	delta := departed - markDeparted
	if delta >= uint64(startRow) { // #nosec G115 -- startRow > 0, checked above
		return 0
	}
	return startRow - int(delta) // #nosec G115 -- delta < startRow, checked above
}

// emitIntervalEndLocked hands the row stream one interval's end marker: the
// nonce, the absolute row index one past the interval's last departed row,
// and the closing screen's rows. It is called with the session lock held,
// after the rows — the emission order is the stream's order (rowstream.go).
func (s *Session) emitIntervalEndLocked(nonce FenceNonce, endRow uint64, closing []emulator.Row, settledWithoutFence bool, anchors ...*ScreenRowAnchor) {
	if rs := s.rowStream; rs != nil {
		if anchored, ok := rs.(IntervalEndAnchorMarker); ok {
			var anchor *ScreenRowAnchor
			if len(anchors) > 0 {
				anchor = anchors[0]
			}
			anchored.IntervalEndWithAnchor(nonce, endRow, closing, anchor, settledWithoutFence)
			return
		}
		rs.IntervalEnd(nonce, endRow, closing, settledWithoutFence)
	}
}

// observationCapture is what a parking sighting took at the fence's instant:
// the interval's boundaries up to the fence, the absolute row index one past
// its last departed row, and the screen as the
// fence sat on it. The boundary is where the fence sits in the byte stream,
// so the [Session.Completed] that joins the sighting seals THIS — the screen
// as it was at the fence — and never a fresh read of a screen the stream has
// since moved past. The rows up to the fence are not here either: they
// streamed when they left; EndRow is what tells the stream where they stop.
type observationCapture struct {
	EndRow  uint64
	Closing ObservationScreen
	// OutputMarked is the SPLIT interval's own flag at the instant of the
	// split — carried here so an undo (returnObservationCaptureLocked, an
	// expired or evicted fence that authorised nothing) restores it rather
	// than leaving the rebased interval's fresh "false" standing in for an
	// interval that, since nothing about it actually ended, may already
	// have sighted its own C before this fence ever arrived.
	OutputMarked bool
	// OutputStartRow and OutputMarkDeparted are the split interval's own copy
	// of observationOpen's fields of the same name, same reason as
	// OutputMarked above: sealObservationFromCaptureLocked needs them to cut
	// the capture's closing screen at the right position (outputMarkSkipLocked),
	// and an undone split must hand them back
	// rather than leave the rebased interval's zero values standing in for a
	// mark it may already have sighted.
	OutputStartRow       int
	OutputMarkDeparted   uint64
	OutputStartStreamRow uint64
	OutputScreenAnchor   *ScreenRowAnchor
	// OutputStartTrack is the split interval's own pin, handed over with the
	// fields above so an undone split restores the interval's pin rather than
	// the rebased one's; released when the capture seals.
	OutputStartTrack emulator.RowTrack
	// OutputPrefix goes with the pin, for the same reason.
	OutputPrefix []emulator.Row
	// OutputPrefixBasis travels with the pin, including an undone split.
	OutputPrefixBasis outputPrefixBasis
	// OutputSkip is the closing screen's cut, measured from the pin at the
	// split — the instant Closing was read — so no later commit can move it.
	OutputSkip int
	// Holding says this capture installed the suppression window at its
	// sighting and its completion has not settled it yet
	// (splitObservationAtFenceLocked, nocx-2v80t.3.41). A sighting authorises
	// nothing (ADR-0024 decision 1), so until then its window only HOLDS the
	// rows it matches; it drops nothing.
	Holding bool
	// Prior is the suppression window that was in force when this capture
	// installed its own, kept with its pins while Holding: released when the
	// completion authenticates the boundary, put back when the held rows are
	// given back (restorePriorWindowLocked). PriorEntered is its
	// pendingEntered.
	Prior        []pendingBoundaryRow
	PriorEntered bool
	// Held is every departing row this capture's window matched while
	// Holding — bounded by the window, which is one screen. Authenticated,
	// they are the closing screen the end marker carries and are dropped;
	// otherwise they were never a boundary's and are owed to the stream.
	Held []emulator.Row
}

// splitObservationAtFenceLocked takes the boundary capture at a parking
// sighting and rebases the interval in flight to start here: the capture
// carries the interval's boundaries up to the fence, the row index it had
// departed to, and the screen at it; the interval in flight keeps collecting
// the output that FOLLOWS the fence, as the interval that follows. The fence
// itself is painted
// by nothing, so the closing screen ends where the command's visible output
// ended.
func (s *Session) splitObservationAtFenceLocked(rebase FenceNonce) *observationCapture {
	o := s.observation
	if o == nil {
		o = &observationOpen{}
	}
	cap := &observationCapture{
		EndRow:               s.departedRows,
		OutputMarked:         o.OutputMarked,
		OutputStartRow:       o.OutputStartRow,
		OutputMarkDeparted:   o.OutputMarkDeparted,
		OutputStartStreamRow: o.OutputStartStreamRow,
		OutputScreenAnchor:   o.OutputScreenAnchor,
		OutputStartTrack:     o.OutputStartTrack,
		OutputPrefix:         o.OutputPrefix,
		OutputPrefixBasis:    o.OutputPrefixBasis,
	}
	if scr, ok := s.takeObservationScreenLocked(); ok {
		cap.Closing = scr
	}
	cap.OutputSkip = s.outputStartSkipLocked(o.OutputStartTrack, o.OutputPrefix, o.OutputStartRow, o.OutputMarkDeparted, cap.Closing)
	// The screen the fence sits on is this boundary's closing screen, and its
	// rows can start leaving before the completion that authenticates the
	// boundary arrives — it rides another carrier. A pane that shrinks in
	// that gap pushes the screen's top rows into the history, which departs
	// them (emulator.Terminal.DepartedRows); so does the next command's
	// output. Either way the row leaving is the fenced block's closing screen,
	// exactly as it is after the seal, and streaming it puts it in that block
	// twice: the consumer holds every row that arrives before a block's end
	// marker as that block's and appends the closing screen after it
	// (nocx-2v80t.3.41; measured on the e2e, a shrink between the sighting
	// and the completion three times in one 500-command run). So the window
	// is this capture's from the SIGHTING, as it already is in the
	// completion-first order, where the seal is at the sighting too
	// (sealObservationLocked). A sighting authorises nothing (ADR-0024
	// decision 1), so the window it installs only holds: the one it replaced
	// is kept, and what it matches is kept, until the completion settles
	// whose rows they were (confirmCaptureWindowLocked,
	// unwindCaptureWindowLocked).
	if rows := boundaryRowsThatLeave(cap.Closing); len(rows) > 0 {
		cap.Prior, cap.PriorEntered = s.pendingScreen, s.pendingEntered
		s.pendingScreen, s.pendingEntered, s.pendingCapture = nil, false, nil
		s.installPendingScreenLocked(rows, boundaryRowsTop(cap.Closing), true)
		s.pendingCapture, cap.Holding = cap, true
	}
	s.observation = &observationOpen{Rebased: rebase}
	return cap
}

// sealObservationFromCaptureLocked seals the capture a parking sighting
// took: the content was taken AT the fence, so nothing is re-read, and the
// end marker stops the interval at the row index the sighting measured — the
// rows that streamed while the authenticated half was on its way belong to
// the interval that follows. The interval in flight already IS the interval
// that follows — the split rebased it at the fence — so this seals the
// capture and touches nothing else.
func (s *Session) sealObservationFromCaptureLocked(nonce FenceNonce, cap *observationCapture) {
	skip := cap.OutputSkip
	releaseTrack(cap.OutputStartTrack)
	cap.OutputStartTrack = nil
	// The window was installed at the sighting (splitObservationAtFenceLocked)
	// and has been doing its work since: installing it again here would name
	// rows that may already have left, and pin whatever row now sits where
	// they were. Authenticated, it simply stops being provisional.
	s.confirmCaptureWindowLocked(cap)
	s.emitIntervalEndLocked(nonce, cap.EndRow, closingRowsForStream(cap.Closing, skip), false, cap.Closing.Anchor)
}

// confirmCaptureWindowLocked settles a capture's window as the boundary's:
// the rows it held were the closing screen the end marker carries, so they
// are dropped — counted as suppressed, like every row the window withholds —
// and the window it replaced is released for good.
func (s *Session) confirmCaptureWindowLocked(cap *observationCapture) {
	if !cap.Holding {
		return
	}
	if s.pendingCapture == cap {
		s.pendingCapture = nil
	}
	s.suppressedScreenRows += uint64(len(cap.Held)) // #nosec G115 -- len is never negative
	releaseBoundaryRows(cap.Prior)
	cap.Holding, cap.Prior, cap.Held = false, nil, nil
}

// restorePriorWindowLocked gives a Holding capture's rows back: its window
// comes down, the window it replaced goes back into force, and the held rows
// are met by that one exactly as they would have been had the sighting never
// installed anything — what was ITS boundary's is still withheld, and the
// rest is answered, in order, as owed to the stream. The caller has
// established that the window in force, if any, is this capture's.
func (s *Session) restorePriorWindowLocked(cap *observationCapture) []emulator.Row {
	held, prior, entered := cap.Held, cap.Prior, cap.PriorEntered
	cap.Holding, cap.Prior, cap.Held = false, nil, nil
	s.releasePendingScreenLocked()
	s.pendingScreen, s.pendingEntered = prior, entered
	return s.suppressBoundaryScreenLocked(held)
}

// unwindCaptureWindowLocked un-does a capture's window when nobody
// authenticated its fence: the screen it named was never a boundary's.
//
// While its window is still the one in force nothing has streamed since the
// sighting (a streaming row gives the held rows back first,
// drainObservationLocked), so the held rows are given back and stream now,
// in order, with nothing after them yet. If another window has replaced it,
// rows have been met since that the held ones preceded, and a held row can
// no longer be put back in its place: the ones the prior window would not
// have withheld are carried as a counted loss rather than streamed out of
// order.
func (s *Session) unwindCaptureWindowLocked(cap *observationCapture) {
	if !cap.Holding {
		return
	}
	if s.pendingCapture == cap {
		if owed := s.restorePriorWindowLocked(cap); len(owed) > 0 {
			s.releasePendingScreenLocked()
			s.streamRowsLocked(owed, 0)
		}
		return
	}
	window, entered, owner := s.pendingScreen, s.pendingEntered, s.pendingCapture
	s.pendingScreen, s.pendingEntered, s.pendingCapture = nil, false, nil
	owed := s.restorePriorWindowLocked(cap)
	s.releasePendingScreenLocked()
	s.pendingScreen, s.pendingEntered, s.pendingCapture = window, entered, owner
	if len(owed) > 0 {
		s.streamRowsLocked(nil, uint64(len(owed))) // #nosec G115 -- len is never negative
	}
}

// releaseTrack frees a pin that may be absent.
func releaseTrack(t emulator.RowTrack) {
	if t != nil {
		t.Release()
	}
}

// releaseBoundaryRows frees the pins of window entries that are no longer
// any window's.
func releaseBoundaryRows(rows []pendingBoundaryRow) {
	for _, p := range rows {
		if p.Track != nil {
			p.Track.Release()
		}
	}
}

// returnObservationCaptureLocked hands a capture nobody authenticated back
// to the interval in flight. An expired sighting, or one evicted at the
// bound, was never a boundary — the output it fenced is nobody's but the
// session's own stream — so the split un-does itself: the interval in flight
// resumes its ORIGINAL mark state. The rows need no
// un-doing: they streamed when they left and their indices never moved, and
// the interval's end marker will stop at whatever the session has departed
// to when that boundary finally arrives.
func (s *Session) returnObservationCaptureLocked(cap *observationCapture) {
	s.unwindCaptureWindowLocked(cap)
	o := s.observation
	if o == nil {
		s.observation = &observationOpen{
			OutputMarked:         cap.OutputMarked,
			OutputStartRow:       cap.OutputStartRow,
			OutputMarkDeparted:   cap.OutputMarkDeparted,
			OutputStartStreamRow: cap.OutputStartStreamRow,
			OutputScreenAnchor:   cap.OutputScreenAnchor,
			OutputStartTrack:     cap.OutputStartTrack,
			OutputPrefix:         cap.OutputPrefix,
			OutputPrefixBasis:    cap.OutputPrefixBasis,
		}
		return
	}
	// The split is un-done, so the interval belongs to no fence again, and
	// its own C-sighting status is whatever it was before the split rather
	// than the rebased interval's fresh "false" (nocx-2v80t.3.12) — nothing
	// about the interval this fence sat inside actually ended.
	o.Rebased = FenceNonce{}
	o.OutputMarked = cap.OutputMarked
	o.OutputStartRow = cap.OutputStartRow
	o.OutputMarkDeparted = cap.OutputMarkDeparted
	o.OutputStartStreamRow = cap.OutputStartStreamRow
	o.OutputScreenAnchor = cap.OutputScreenAnchor
	// The rebased tail's own pin, if it sighted a C of its own, goes with it.
	releaseTrack(o.OutputStartTrack)
	o.OutputStartTrack = cap.OutputStartTrack
	o.OutputPrefix = cap.OutputPrefix
	o.OutputPrefixBasis = cap.OutputPrefixBasis
}

func cloneObservationRows(rows []emulator.Row) []emulator.Row {
	if rows == nil {
		return nil
	}
	out := make([]emulator.Row, len(rows))
	for i, r := range rows {
		out[i] = r
		if r.Cells != nil {
			cells := make([]emulator.Cell, len(r.Cells))
			copy(cells, r.Cells)
			out[i].Cells = cells
		}
	}
	return out
}

// EarliestIntervalStart returns the smallest absolute row-stream index any
// interval of this session has ever streamed from, and whether any interval
// has streamed rows at all. The helper session's resend reads it as its
// walk's lower bound (nocx-zg3k3.5.3 Round 8, as amended by nocx-zg3k3.5.11):
// rows from the start on are a command's own, and a confirmed mark that
// leapt over its head — the block's first delivery acking past rows the
// artifact never held (Round 7) — must not stop the resend from offering
// them again. The RUNNING interval's start could not carry this: it dies
// with the interval, and a command that completed while no coordinator
// watched — the tail-unwatched ordering — has an ended interval at the
// re-adopt, so the bound is folded across every interval boundary instead.
func (s *Session) EarliestIntervalStart() (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.streamedFromFloorSet {
		return 0, false
	}
	return s.streamedFromFloor, true
}
