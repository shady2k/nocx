package content

// The SQLite half of session output recording (nocx-22k1c.1). The WHY is in
// session_output.go; this file is the mechanism.
//
// ── The cap, and why it drops what it drops ───────────────────────────────
//
// The bound is the user's own per-command cap (Policy.OutputCapBytes,
// settings.HistoryOutputCapKB), and its declared semantics are "head and tail
// together, middle dropped" — errors live in the tail and the invocation in
// the head. capBody in capture-client.ts cuts a frozen block half and half,
// and this cuts a live stream the same way, so the two halves of one product
// do not disagree about what a cap means.
//
// A live stream cannot be cut the way a finished body can: nothing knows how
// long it will be. So the head is RESERVED at the first append — head_end is
// fixed there and never moves — and everything after it is droppable. When
// the recording would exceed the cap the OLDEST droppable chunk goes, then
// the next, until it fits. Exceeding the cap is what the cap is for and never
// fails the write.
//
// head_end is fixed at the first append rather than recomputed from the live
// setting, deliberately. A head that moved with the knob would either orphan
// bytes already marked head (the cap shrinks) or promote bytes the cap has
// already dropped (it grows), and the second is a recording that claims a
// head it does not hold.
//
// ── Idempotency ──────────────────────────────────────────────────────────
//
// (session_id, byte_offset) is the chunk table's key and a re-sent run
// inserts nothing. That is what lets the recorder retry an append whose error
// it could not classify: the alternative is a cursor it dare not advance,
// which is the stall this whole feature exists to remove.
//
// ── Two kinds of hole, kept in stream order ───────────────────────────────
//
// The gap list is exactly the complement of the retained chunks in the
// recording's interval. Skip extends the interval with a reasoned hole;
// Append extends it with contiguous bytes and adds only the ranges it
// actually evicts. Neither operation can fill a previously committed hole.
// Chunk changes and gap metadata commit together, so the list stays exact
// from the creation of the recording until it is removed. In particular, a
// skip between two evicted chunks keeps its own reason: those bytes were
// never here to evict.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// sessionOutputChunkBytes bounds one inserted chunk row. It is the eviction
// granularity as well as the row size for large writes: the cap is enforced by
// dropping whole chunks, so a recording can sit up to one chunk under its cap.
//
// sessionOutputInlineChunkBytes bounds tail-chunk coalescing to a single 4 KiB
// SQLite table leaf page (~4061 B maxLocal minus row overhead). Extending a row
// past that threshold spills into overflow pages, which SQLite rewrites on every
// subsequent UPDATE and increases WAL writes instead of reducing them.
const (
	sessionOutputChunkBytes       = 16 << 10
	sessionOutputInlineChunkBytes = 3968
)

var _ SessionOutputRepository = (*sqliteContent)(nil)

// Stance answers from the live policy, never from a value read at open: the
// History settings apply without a restart (app.go's registry notifier), and
// this is what the product's "a detached session is not being recorded"
// sentence is derived from.
func (s *sqliteContent) Stance() SessionOutputStance {
	switch {
	case !s.policy.Enabled():
		return SessionOutputHistoryOff
	case !s.policy.OutputEnabled():
		return SessionOutputRetentionOff
	default:
		return SessionOutputKept
	}
}

// Append records one run of bytes at its stream offset.
func (s *sqliteContent) Append(ctx context.Context, in SessionOutputAppend) (SessionOutputResult, error) {
	if in.SessionID == "" {
		return SessionOutputResult{}, errors.New("content: session output: session id is required")
	}
	// Decided before the transaction opens, exactly as CaptureOutput decides
	// its two refusals: nothing is written for a body nobody wants, and the
	// caller is told it was refused rather than that it failed.
	if s.Stance() != SessionOutputKept {
		return SessionOutputResult{}, nil
	}
	capBytes := int64(s.policy.OutputCapBytes())

	var out SessionOutputResult
	err := s.run(ctx, func(ctx context.Context) error {
		var runErr error
		out, runErr = s.appendSessionOutput(ctx, in, capBytes)
		return runErr
	})
	if err != nil {
		return SessionOutputResult{}, err
	}
	return out, nil
}

// Skip advances the recording across a range nobody recorded. The contract
// is on SessionOutputRepository; this is the mechanism.
//
// The two refusals are decided before any transaction opens, exactly as
// Append's are, so nothing is written for a call that was never going to be
// kept. The empty reason is a refusal and not a default: a hole with no
// reason is what makes a reader guess, and the guess it used to make was the
// cap.
func (s *sqliteContent) Skip(ctx context.Context, sessionID string, resumeAt uint64, reason string) (SessionOutputResult, error) {
	if sessionID == "" {
		return SessionOutputResult{}, errors.New("content: session output: session id is required")
	}
	if reason == "" {
		return SessionOutputResult{}, errors.New("content: session output: a skipped range needs a reason; an unexplained hole is one a reader has to guess about")
	}
	if s.Stance() != SessionOutputKept {
		return SessionOutputResult{}, nil
	}
	capBytes := int64(s.policy.OutputCapBytes())
	// Offsets are byte counts of a stream one process produced; they cannot
	// reach the int64 ceiling in any run this program survives.
	at := int64(resumeAt) //nolint:gosec

	var out SessionOutputResult
	err := s.run(ctx, func(ctx context.Context) error {
		var runErr error
		out, runErr = s.skipSessionOutput(ctx, sessionID, at, reason, capBytes)
		return runErr
	})
	if err != nil {
		return SessionOutputResult{}, err
	}
	return out, nil
}

// skipSessionOutput runs ON the writer goroutine (see run's contract) and
// must never call back into run.
//
// What is true on disk if it fails at each step, and how the next start
// recovers: everything below happens inside ONE transaction, so a failure
// before the commit leaves the recording exactly as it was — same cursor,
// same gaps, same chunks — and the caller's next Skip does the whole thing
// again from that unchanged state (resumeAt is the caller's own number, not
// a delta, so a retry is the same call). A failure after the commit is not a
// failure of this function: the hole is durable and the cursor has moved, and
// a repeated Skip to the same resumeAt is the no-op below. There is no window
// in which the cursor has advanced and the gap has not, because they are one
// UPDATE.
func (s *sqliteContent) skipSessionOutput(ctx context.Context, sessionID string, at int64, reason string, capBytes int64) (SessionOutputResult, error) {
	tx, txEnd, err := s.beginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return SessionOutputResult{}, err
	}
	defer txEnd.rollback()

	now := time.Now().UnixMilli()
	// The recording's coordinate space begins at the START OF THE STREAM and
	// not at `at`, because that is what makes the hole measurable: a
	// recording opened by a skip is missing [0,at), and anchoring it at `at`
	// instead would report a session that produced its first `at` bytes
	// invisibly. The head is still reserved where the bytes will actually
	// arrive — there is nothing before `at` for it to protect.
	row, err := loadOrCreateSessionOutput(ctx, tx, sessionID, 0, at, capBytes, now)
	if err != nil {
		return SessionOutputResult{}, err
	}

	switch {
	case at == row.next:
		// The same skip, sent again — a retry after an error the caller
		// could not classify. A zero-width gap is not a hole, and recording
		// one would turn a retry into a fiction.
		if commitErr := txEnd.commit(); commitErr != nil {
			return SessionOutputResult{}, commitErr
		}
		return SessionOutputResult{Kept: true}, nil
	case at < row.next:
		// The caller HAD these bytes: the recording already covers them.
		// This is the half of the old sentence that survives.
		return SessionOutputResult{}, fmt.Errorf(
			"%w: session %s is at %d, skip resumes at %d",
			ErrSessionOutputDiscontinuous, sessionID, row.next, at)
	}

	gaps, err := decodeSessionOutputGaps(row.gaps)
	if err != nil {
		return SessionOutputResult{}, err
	}
	gaps = appendSessionOutputGap(gaps, Gap{Start: row.next, End: at, Reason: reason})
	encoded, truncated, err := encodeSessionOutputGaps(gaps)
	if err != nil {
		return SessionOutputResult{}, err
	}
	if _, updateErr := tx.ExecContext(ctx,
		`UPDATE session_output
		    SET next_offset = ?, truncated = ?, gaps = ?, updated_at = ?
		  WHERE session_id = ?`,
		at, truncated, encoded, now, sessionID); updateErr != nil {
		return SessionOutputResult{}, fmt.Errorf("content: session output: record a skipped range: %w", updateErr)
	}
	if commitErr := txEnd.commit(); commitErr != nil {
		return SessionOutputResult{}, commitErr
	}
	// Dropped is zero and not merely unset: a skip evicts nothing. It cannot
	// — the bytes it names were never here to evict.
	return SessionOutputResult{Kept: true}, nil
}

// sessionOutputRow is the recording's own row, read at the top of an append.
type sessionOutputRow struct {
	next      int64
	byteLen   int64
	headEnd   int64
	gaps      string
	truncated sql.NullString
}

// appendSessionOutput runs ON the writer goroutine (see run's contract) and
// must never call back into run.
func (s *sqliteContent) appendSessionOutput(ctx context.Context, in SessionOutputAppend, capBytes int64) (SessionOutputResult, error) {
	// BEGIN IMMEDIATE for the reason Submit and CaptureOutput both state: the
	// write lock is taken at BEGIN rather than at the first write, so a
	// second writer waits instead of failing an upgrade.
	tx, txEnd, err := s.beginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return SessionOutputResult{}, err
	}
	defer txEnd.rollback()

	now := time.Now().UnixMilli()
	// Offsets are byte counts of a stream one process produced; they cannot
	// reach the int64 ceiling in any run this program survives.
	offset := int64(in.Offset) //nolint:gosec
	row, err := loadOrCreateSessionOutput(ctx, tx, in.SessionID, offset, offset, capBytes, now)
	if err != nil {
		return SessionOutputResult{}, err
	}

	end := offset + int64(len(in.Body))
	switch {
	case len(in.Body) == 0:
		// A zero-length read is a non-event, not a degrade. The row exists
		// now, which is what makes "this session produced nothing" a
		// recording rather than an absence.
		if commitErr := txEnd.commit(); commitErr != nil {
			return SessionOutputResult{}, commitErr
		}
		return SessionOutputResult{Kept: true}, nil
	case offset < row.next && end == row.next:
		// The run that ended at the cursor, sent again — a retry after an
		// error the caller could not classify. Every chunk of it is already
		// there under the same key.
		if commitErr := txEnd.commit(); commitErr != nil {
			return SessionOutputResult{}, commitErr
		}
		return SessionOutputResult{Kept: true}, nil
	case offset != row.next:
		return SessionOutputResult{}, fmt.Errorf(
			"%w: session %s is at %d, append starts at %d",
			ErrSessionOutputDiscontinuous, in.SessionID, row.next, offset)
	}

	inlineLimit, insertLimit := sessionOutputChunkLimits(capBytes)
	if insertErr := appendSessionOutputChunks(ctx, tx, in.SessionID, offset, end, row.headEnd, inlineLimit, insertLimit, in.Body); insertErr != nil {
		return SessionOutputResult{}, insertErr
	}
	row.byteLen += int64(len(in.Body))
	row.next = end

	dropped, evicted, err := evictSessionOutput(ctx, tx, in.SessionID, &row, capBytes)
	if err != nil {
		return SessionOutputResult{}, err
	}
	if len(evicted) != 0 {
		gaps, err := decodeSessionOutputGaps(row.gaps)
		if err != nil {
			return SessionOutputResult{}, err
		}
		encoded, truncated, err := encodeSessionOutputGaps(mergeSessionOutputGaps(gaps, evicted))
		if err != nil {
			return SessionOutputResult{}, err
		}
		row.gaps = encoded
		row.truncated = truncated
	}
	if _, updateErr := tx.ExecContext(ctx,
		`UPDATE session_output
		    SET next_offset = ?, byte_len = ?, truncated = ?, gaps = ?, updated_at = ?
		  WHERE session_id = ?`,
		row.next, row.byteLen, row.truncated, row.gaps, now, in.SessionID); updateErr != nil {
		return SessionOutputResult{}, fmt.Errorf("content: session output: update recording: %w", updateErr)
	}
	if commitErr := txEnd.commit(); commitErr != nil {
		return SessionOutputResult{}, commitErr
	}
	return SessionOutputResult{Kept: true, Dropped: uint64(dropped)}, nil //nolint:gosec // dropped ≥ 0
}

// loadOrCreateSessionOutput reads the recording's row, creating it on the
// first append or the first skip. The head is reserved HERE and nowhere
// else — see the header.
//
// `first` is where the recording's coordinate space begins and `headStart`
// is where the bytes it will actually hold begin. An append passes the same
// offset for both, which is what it has always done. A skip passes 0 and the
// resume point, because the range it is about lies BEFORE anything this
// recording will ever hold, and a recording anchored past it could not
// describe it.
func loadOrCreateSessionOutput(ctx context.Context, tx *sql.Tx, sessionID string, first, headStart, capBytes, now int64) (sessionOutputRow, error) {
	var row sessionOutputRow
	err := tx.QueryRowContext(ctx,
		`SELECT next_offset, byte_len, head_end, gaps, truncated FROM session_output WHERE session_id = ?`,
		sessionID).Scan(&row.next, &row.byteLen, &row.headEnd, &row.gaps, &row.truncated)
	if err == nil {
		return row, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return row, fmt.Errorf("content: session output: read recording: %w", err)
	}
	row = sessionOutputRow{next: first, headEnd: headStart + capBytes/2, gaps: "[]"}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO session_output
		    (session_id, first_offset, next_offset, byte_len, head_end, truncated, gaps, started_at, updated_at)
		 VALUES (?, ?, ?, 0, ?, NULL, '[]', ?, ?)`,
		sessionID, first, row.next, row.headEnd, now, now); err != nil {
		return row, fmt.Errorf("content: session output: open recording: %w", err)
	}
	return row, nil
}

// sessionOutputChunkLimits bounds both in-place tail coalescing and new chunk
// inserts. Small caps scale chunks proportionally so eviction leaves room for
// recent tail bytes instead of dropping the whole droppable half at once.
func sessionOutputChunkLimits(capBytes int64) (inlineLimit, insertLimit int64) {
	insertLimit = int64(sessionOutputChunkBytes)
	if quarter := capBytes / 4; quarter > 0 && quarter < insertLimit {
		insertLimit = quarter
	}
	if capBytes > 0 && capBytes < insertLimit {
		insertLimit = capBytes
	}
	inlineLimit = int64(sessionOutputInlineChunkBytes)
	if insertLimit < inlineLimit {
		inlineLimit = insertLimit
	}
	return inlineLimit, insertLimit
}

// appendSessionOutputChunks extends a contiguous tail chunk within one leaf
// page before inserting new rows, cutting at head_end so every chunk remains
// wholly inside the protected head or wholly droppable.
func appendSessionOutputChunks(
	ctx context.Context, tx *sql.Tx, sessionID string,
	offset, end, headEnd, inlineLimit, insertLimit int64, body []byte,
) error {
	base := offset
	extended, err := extendTailSessionOutputChunk(ctx, tx, sessionID, offset, end, headEnd, inlineLimit, body)
	if err != nil {
		return err
	}
	offset += extended

	for at := offset; at < end; {
		stop := at + insertLimit
		if stop > end {
			stop = end
		}
		if at < headEnd && stop > headEnd {
			stop = headEnd
		}
		head := 0
		if at < headEnd {
			head = 1
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO session_output_chunks (session_id, byte_offset, body, head)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT (session_id, byte_offset) DO NOTHING`,
			sessionID, at, body[at-base:stop-base], head); err != nil {
			return fmt.Errorf("content: session output: append chunk at %d: %w", at, err)
		}
		at = stop
	}
	return nil
}

// extendTailSessionOutputChunk appends contiguous bytes to the newest chunk row
// when it has inline capacity on the same side of head_end, avoiding a new
// chunk row and index B-tree write per small fragment.
func extendTailSessionOutputChunk(
	ctx context.Context, tx *sql.Tx, sessionID string,
	offset, end, headEnd, inlineLimit int64, body []byte,
) (int64, error) {
	if offset >= end {
		return 0, nil
	}
	var tailAt int64
	var tailBody []byte
	err := tx.QueryRowContext(ctx,
		`SELECT byte_offset, body FROM session_output_chunks
		  WHERE session_id = ? ORDER BY byte_offset DESC LIMIT 1`,
		sessionID).Scan(&tailAt, &tailBody)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("content: session output: read tail chunk: %w", err)
	}
	// Never merge across a Skip hole, past inlineLimit, or across head_end.
	if tailAt+int64(len(tailBody)) != offset || int64(len(tailBody)) >= inlineLimit {
		return 0, nil
	}
	if tailAt < headEnd && offset >= headEnd {
		return 0, nil
	}
	space := inlineLimit - int64(len(tailBody))
	if tailAt < headEnd && headEnd-offset < space {
		space = headEnd - offset
	}
	if space <= 0 {
		return 0, nil
	}
	take := end - offset
	if take > space {
		take = space
	}
	merged := make([]byte, len(tailBody)+int(take))
	copy(merged, tailBody)
	copy(merged[len(tailBody):], body[:take])
	if _, err := tx.ExecContext(ctx,
		`UPDATE session_output_chunks SET body = ? WHERE session_id = ? AND byte_offset = ?`,
		merged, sessionID, tailAt); err != nil {
		return 0, fmt.Errorf("content: session output: extend tail chunk at %d: %w", tailAt, err)
	}
	return take, nil
}

// evictSessionOutput drops the oldest droppable chunks and returns their
// exact ranges. The primary-key seek starts at the fixed head boundary:
// insertion splits at headEnd, so every earlier chunk is protected and every
// chunk at or beyond it is droppable, even after the cap changes.
func evictSessionOutput(ctx context.Context, tx *sql.Tx, sessionID string, row *sessionOutputRow, capBytes int64) (int64, []Gap, error) {
	var dropped int64
	var evicted []Gap
	for row.byteLen > capBytes {
		var at, n int64
		err := tx.QueryRowContext(ctx,
			`SELECT byte_offset, length(body) FROM session_output_chunks
			  WHERE session_id = ? AND byte_offset >= ? ORDER BY byte_offset LIMIT 1`,
			sessionID, row.headEnd).Scan(&at, &n)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return 0, nil, fmt.Errorf("content: session output: find the oldest chunk: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM session_output_chunks WHERE session_id = ? AND byte_offset = ?`,
			sessionID, at); err != nil {
			return 0, nil, fmt.Errorf("content: session output: drop the oldest chunk: %w", err)
		}
		row.byteLen -= n
		dropped += n
		evicted = appendSessionOutputGap(evicted, Gap{Start: at, End: at + n, Reason: GapReasonCap})
	}
	return dropped, evicted, nil
}

func decodeSessionOutputGaps(encoded string) ([]Gap, error) {
	if encoded == "[]" {
		return nil, nil
	}
	var gaps []Gap
	if err := json.Unmarshal([]byte(encoded), &gaps); err != nil {
		return nil, fmt.Errorf("content: session output: decode gaps: %w", err)
	}
	return gaps, nil
}

func appendSessionOutputGap(gaps []Gap, next Gap) []Gap {
	if n := len(gaps); n > 0 && gaps[n-1].End == next.Start && gaps[n-1].Reason == next.Reason {
		gaps[n-1].End = next.End
		return gaps
	}
	return append(gaps, next)
}

// Existing gaps and this transaction's removed chunks are each ordered and
// cannot overlap: the store did not hold any bytes in the existing gaps.
func mergeSessionOutputGaps(gaps, evicted []Gap) []Gap {
	if len(gaps) == 0 {
		return evicted
	}
	merged := make([]Gap, 0, len(gaps)+len(evicted))
	for _, next := range evicted {
		for len(gaps) > 0 && gaps[0].Start < next.Start {
			merged = appendSessionOutputGap(merged, gaps[0])
			gaps = gaps[1:]
		}
		merged = appendSessionOutputGap(merged, next)
	}
	for _, gap := range gaps {
		merged = appendSessionOutputGap(merged, gap)
	}
	return merged
}

func encodeSessionOutputGaps(gaps []Gap) (string, sql.NullString, error) {
	body, err := json.Marshal(gaps)
	if err != nil {
		return "", sql.NullString{}, err
	}
	// The cap takes precedence over a skip: it names the setting the user can change.
	trunc := TruncGap
	for _, gap := range gaps {
		if gap.Reason == GapReasonCap {
			trunc = TruncCap
			break
		}
	}
	return string(body), sql.NullString{String: string(trunc), Valid: true}, nil
}

// Read returns everything kept for a session, adjacent chunks joined into
// runs. An unknown session is an empty recording: nothing was produced, or
// all of it was dropped, and neither is a fault a caller can act on.
// RecoveryStatus reads only the row metadata that explains what a reclaim
// cannot recover from the replay ring. In particular, it never selects from
// session_output_chunks: the raw-byte reader is retired at the renderer cutover.
func (s *sqliteContent) RecoveryStatus(ctx context.Context, sessionID string) (SessionOutputRecoveryStatus, error) {
	out := SessionOutputRecoveryStatus{Gaps: []Gap{}}
	var next int64
	var gaps string
	err := s.conn(ctx).QueryRowContext(ctx,
		`SELECT next_offset, gaps FROM session_output WHERE session_id = ?`, sessionID).
		Scan(&next, &gaps)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return SessionOutputRecoveryStatus{}, fmt.Errorf("content: session output: read recovery status: %w", err)
	}
	out.Produced = uint64(next) //nolint:gosec // byte offsets are non-negative by schema
	if gaps != "" && gaps != "[]" {
		if decodeErr := json.Unmarshal([]byte(gaps), &out.Gaps); decodeErr != nil {
			return SessionOutputRecoveryStatus{}, fmt.Errorf("content: session output: decode recovery gaps: %w", decodeErr)
		}
	}
	return out, nil
}

func (s *sqliteContent) Read(ctx context.Context, sessionID string) (SessionOutputRecording, error) {
	out := SessionOutputRecording{SessionID: sessionID}
	var first, next, byteLen int64
	var truncated sql.NullString
	var gaps string
	err := s.conn(ctx).QueryRowContext(ctx,
		`SELECT first_offset, next_offset, byte_len, truncated, gaps
		   FROM session_output WHERE session_id = ?`, sessionID).
		Scan(&first, &next, &byteLen, &truncated, &gaps)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return SessionOutputRecording{}, fmt.Errorf("content: session output: read recording: %w", err)
	}
	out.Bytes = uint64(byteLen) //nolint:gosec // byte counts, never negative
	out.Produced = uint64(next) //nolint:gosec
	if truncated.Valid && truncated.String != "" {
		t := Truncation(truncated.String)
		out.Truncated = &t
	}
	if gaps != "" && gaps != "[]" {
		if decodeErr := json.Unmarshal([]byte(gaps), &out.Gaps); decodeErr != nil {
			return SessionOutputRecording{}, fmt.Errorf("content: session output: decode gaps: %w", decodeErr)
		}
	}

	rows, err := s.conn(ctx).QueryContext(ctx,
		`SELECT byte_offset, body FROM session_output_chunks
		  WHERE session_id = ? ORDER BY byte_offset`, sessionID)
	if err != nil {
		return SessionOutputRecording{}, fmt.Errorf("content: session output: read chunks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var at int64
		var body []byte
		if err := rows.Scan(&at, &body); err != nil {
			return SessionOutputRecording{}, fmt.Errorf("content: session output: scan chunk: %w", err)
		}
		// Adjacent chunks are ONE run. A run boundary in the returned slice
		// is a claim that the bytes are not adjacent, so it may appear only
		// where the stream really has a hole.
		if n := len(out.Runs); n > 0 {
			prev := &out.Runs[n-1]
			if prev.Offset+uint64(len(prev.Body)) == uint64(at) { //nolint:gosec
				prev.Body = append(prev.Body, body...)
				continue
			}
		}
		out.Runs = append(out.Runs, SessionOutputRun{Offset: uint64(at), Body: body}) //nolint:gosec
	}
	if err := rows.Err(); err != nil {
		return SessionOutputRecording{}, fmt.Errorf("content: session output: read chunks: %w", err)
	}
	return out, nil
}
