package content

// The SQLite half of restart reconciliation (nocx-k6p18.5). Read reconcile.go
// first: it carries the decision, this file carries the statements.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

// pendingSession is one carried-over session as this incarnation holds it. The
// durable half (id, start, bytes, open blocks) is read once at `Open`; sinceMs is
// the instant this incarnation marked the session unreconciled.
//
// The cause is the only field a verdict writes, and it is memory-only because it
// describes THIS incarnation's attempts and means nothing to the next one.
type pendingSession struct {
	id string
	// sessionExists is the inventory's answer to the host-session question;
	// it does not clear the lifecycle-unreconciled marker.
	sessionExists       bool
	lifecycleReconciled bool
	host                string
	account             string
	generation          string
	// The route back, read off the same payload the binding wrote
	// (nocx-k6p18.30). Empty means no route was recorded and the session
	// cannot be taken back — never that it may be reached some other way.
	paneID        string
	profileID     string
	helperCommand string
	route         *SessionRoute
	fingerprint   string
	// claimGeneration is the install generation a durable spawn claim was
	// written under (nocx-oalo1.8.7). Empty on a binding and on a claim whose
	// coordinator could name none.
	claimGeneration string
	// lifecycleApplied is the binding's stored lifecycle cursor (ADR-0077);
	// nil when the binding never recorded one.
	lifecycleApplied *uint64
	sinceMs          int64
	bytes            uint64
	openRows         int
	cause            UnreconciledCause
	detail           string
}

// carryOver reads the set of sessions a previous incarnation left behind. It
// runs on `Open`'s creation connection, after the schema and before the store
// is handed out, which is what makes it exact: nothing this incarnation writes
// exists yet, so every row it sees is a previous one's. sinceMs is captured
// once by `Open`, because retention measures the outage from that mark rather
// than the remote command's age.
//
// The set is the UNION of two tables, because the two can legitimately
// disagree. A `sessions` row without a recording is a session that printed
// nothing; a recording without a `sessions` row is every recording written
// today, since the row needs a workspace and nothing mints one yet
// (ws_ledger.go says so in as many words). Judging only one of them would
// leave the other unbounded.
func carryOver(ctx context.Context, conn *sql.Conn, sinceMs int64) (map[string]*pendingSession, error) {
	out := map[string]*pendingSession{}

	rows, err := conn.QueryContext(ctx, `SELECT id, started_at, payload FROM sessions`)
	if err != nil {
		return nil, fmt.Errorf("content: carry-over sessions: %w", err)
	}
	for rows.Next() {
		var id, payload string
		var started int64
		if scanErr := rows.Scan(&id, &started, &payload); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("content: carry-over sessions: %w", scanErr)
		}
		var metadata struct {
			Generation    string `json:"generation"`
			Host          string `json:"host"`
			Account       string `json:"account"`
			Pane          string `json:"pane"`
			Profile       string `json:"profile"`
			HelperCommand string `json:"helperCommand"`
			Fingerprint   string `json:"fingerprint"`
			// ClaimGeneration is the generation a durable spawn claim names
			// (nocx-oalo1.8.7); absent on every row that is a binding.
			ClaimGeneration string        `json:"claimGeneration"`
			Route           *SessionRoute `json:"route"`
			// LifecycleApplied is ADR-0077's cursor; a pointer so a binding
			// that never recorded one reads as absent rather than as 0.
			LifecycleApplied *uint64 `json:"lifecycleApplied"`
		}
		if decodeErr := json.Unmarshal([]byte(payload), &metadata); decodeErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("content: carry-over session metadata: %w", decodeErr)
		}
		out[id] = &pendingSession{
			id: id, host: metadata.Host, account: metadata.Account,
			generation: metadata.Generation, paneID: metadata.Pane,
			profileID: metadata.Profile, helperCommand: metadata.HelperCommand,
			route:            metadata.Route,
			fingerprint:      metadata.Fingerprint,
			claimGeneration:  metadata.ClaimGeneration,
			lifecycleApplied: metadata.LifecycleApplied,
			sinceMs:          sinceMs, cause: CauseNotYetAsked,
		}
	}
	if closeErr := errors.Join(rows.Err(), rows.Close()); closeErr != nil {
		return nil, fmt.Errorf("content: carry-over sessions: %w", closeErr)
	}

	recs, err := conn.QueryContext(ctx, `SELECT session_id, started_at, byte_len FROM session_output`)
	if err != nil {
		return nil, fmt.Errorf("content: carry-over recordings: %w", err)
	}
	for recs.Next() {
		var id string
		var started, byteLen int64
		if scanErr := recs.Scan(&id, &started, &byteLen); scanErr != nil {
			_ = recs.Close()
			return nil, fmt.Errorf("content: carry-over recordings: %w", scanErr)
		}
		p, ok := out[id]
		if !ok {
			p = &pendingSession{id: id, sinceMs: sinceMs, cause: CauseNotYetAsked}
			out[id] = p
		}
		if byteLen > 0 {
			p.bytes = uint64(byteLen) //nolint:gosec // byte_len is a length, never negative
		}
	}
	if closeErr := errors.Join(recs.Err(), recs.Close()); closeErr != nil {
		return nil, fmt.Errorf("content: carry-over recordings: %w", closeErr)
	}

	// How many blocks are hanging on each answer. Counted here rather than
	// per read: it is a fact about the carried-over state, and it stops
	// changing the moment reconciliation starts closing entries.
	open, err := conn.QueryContext(ctx,
		`SELECT session_id, COUNT(*) FROM entries
		  WHERE phase != 'closed' AND session_id IS NOT NULL GROUP BY session_id`)
	if err != nil {
		return nil, fmt.Errorf("content: carry-over open entries: %w", err)
	}
	for open.Next() {
		var id string
		var n int
		if scanErr := open.Scan(&id, &n); scanErr != nil {
			_ = open.Close()
			return nil, fmt.Errorf("content: carry-over open entries: %w", scanErr)
		}
		if p, ok := out[id]; ok {
			p.openRows = n
		}
	}
	if closeErr := errors.Join(open.Err(), open.Close()); closeErr != nil {
		return nil, fmt.Errorf("content: carry-over open entries: %w", closeErr)
	}
	return out, nil
}

// Reconcile returns the store's own reconciler. One owner, and it is the store
// itself: the carried-over set and the rows it names are the same fact.
func (s *sqliteContent) Reconcile() SessionReconciler { return s }

func (s *sqliteContent) Pending(_ context.Context) ([]PendingSession, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	s.pendingMu.Lock()
	out := make([]PendingSession, 0, len(s.pending))
	for _, p := range s.pending {
		out = append(out, PendingSession{
			SessionID:        p.id,
			SessionExists:    p.sessionExists,
			Host:             p.host,
			Account:          p.account,
			Generation:       p.generation,
			PaneID:           p.paneID,
			ProfileID:        p.profileID,
			HelperCommand:    p.helperCommand,
			Route:            p.route,
			Fingerprint:      p.fingerprint,
			ClaimGeneration:  p.claimGeneration,
			LifecycleApplied: p.lifecycleApplied,
			Since:            time.UnixMilli(p.sinceMs),
			Cause:            p.cause,
			Detail:           p.detail,
			OpenEntries:      p.openRows,
			RecordedBytes:    p.bytes,
		})
	}
	s.pendingMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Since.Equal(out[j].Since) {
			return out[i].SessionID < out[j].SessionID
		}
		return out[i].Since.Before(out[j].Since)
	})
	return out, nil
}

func (s *sqliteContent) Apply(ctx context.Context, j SessionJudgement) error {
	s.pendingMu.Lock()
	p, ok := s.pending[j.SessionID]
	s.pendingMu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotPending, j.SessionID)
	}

	switch j.Verdict {
	case VerdictUnknown:
		// Nothing is written and nothing is judged. The cause is recorded so
		// the product can say why, and since when.
		s.pendingMu.Lock()
		p.cause = j.Cause
		if p.cause == "" {
			p.cause = CauseNotYetAsked
		}
		p.detail = j.Detail
		s.pendingMu.Unlock()
		return nil
	case VerdictLive:
		// Inventory answers only whether the host session exists. The open
		// attempt still needs replay evidence, so keep the pending marker and
		// leave the block out of the running presentation unless the readopt's
		// lifecycle stream already replayed through the retained head.
		s.pendingMu.Lock()
		p.sessionExists = true
		p.cause = CauseNotYetAsked
		p.detail = ""
		reconciled := p.lifecycleReconciled
		s.pendingMu.Unlock()
		if reconciled {
			s.forget(j.SessionID)
		}
		return nil
	case VerdictAbsent:
		if err := s.run(ctx, func(ctx context.Context) error {
			return sweepAbsentSession(ctx, s.db, j.SessionID)
		}); err != nil {
			// The session stays pending, so the next pass repeats exactly
			// what this one could not finish. A verdict that failed to land
			// is not a verdict that was reached.
			return err
		}
		s.forget(j.SessionID)
		if s.log != nil {
			s.log.Info("content: a host reported this session gone; its recording and provenance are ended",
				"session", j.SessionID)
		}
		return nil
	default:
		return fmt.Errorf("content: unknown session verdict %q", j.Verdict)
	}
}

// LifecycleCursor reads one binding's stored lifecycle cursor, and answers
// absent for a row that records none.
//
// ABSENT IS THE ERROR-FREE MISS, deliberately: a binding whose lifecycle leg
// never started has no offset to resume at, and answering 0 would claim a
// stream that begins at its start. json_type rather than json_extract because
// a NULL there would scan into a uint64 and read as a real 0.
func (s *sqliteContent) LifecycleCursor(ctx context.Context, id string) (uint64, bool, error) {
	var kind sql.NullString
	if err := s.conn(ctx).QueryRowContext(ctx,
		`SELECT json_type(payload, '$.lifecycleApplied') FROM sessions WHERE id = ?`, id).Scan(&kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if !kind.Valid || kind.String != "integer" {
		return 0, false, nil
	}
	var cursor uint64
	if err := s.conn(ctx).QueryRowContext(ctx,
		`SELECT json_extract(payload, '$.lifecycleApplied') FROM sessions WHERE id = ?`, id).Scan(&cursor); err != nil {
		return 0, false, err
	}
	return cursor, true, nil
}

// SessionRoute reads the route a binding's open recorded, and answers absent
// for a row that records none. The route is stored under the payload's own
// key rather than in columns, like every other binding fact, and a NULL there
// is "no route" rather than an empty one.
func (s *sqliteContent) SessionRoute(ctx context.Context, id string) (*SessionRoute, bool, error) {
	var raw sql.NullString
	if err := s.conn(ctx).QueryRowContext(ctx,
		`SELECT json_extract(payload, '$.route') FROM sessions WHERE id = ?`, id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if !raw.Valid || raw.String == "" || raw.String == "null" {
		return nil, false, nil
	}
	var route SessionRoute
	if err := json.Unmarshal([]byte(raw.String), &route); err != nil {
		return nil, false, fmt.Errorf("content: decode the session's route: %w", err)
	}
	if route.Host == "" {
		return nil, false, nil
	}
	return &route, true, nil
}

// LifecycleReconciled ends the unknown interval once re-adoption has replayed
// every lifecycle frame the helper retained. The pending marker is memory-only
// and applies only to this incarnation, so removing it changes no durable fact.
func (s *sqliteContent) LifecycleReconciled(_ context.Context, id string) error {
	if s.closed.Load() {
		return ErrClosed
	}
	s.pendingMu.Lock()
	if p, ok := s.pending[id]; ok {
		p.lifecycleReconciled = true
		if p.sessionExists {
			delete(s.pending, id)
		}
	}
	s.pendingMu.Unlock()
	return nil
}

func (s *sqliteContent) forget(id string) {
	s.pendingMu.Lock()
	delete(s.pending, id)
	s.pendingMu.Unlock()
}

// sweepAbsentSession is what `Open` used to do to every session, applied to
// ONE, in ONE transaction.
//
// The transaction boundary is `closeOpenEntries`'s own reason for being one,
// kept: the interval it guards has one closing event — the session that ended
// also interrupted the run and closed the entry that asked — and a reader
// between two commits would see an inconsistency that never existed in any
// running process.
//
// `pane_id` appears nowhere in it. The anchor is untouched: a block whose
// session is gone is still a command that ran, in the pane it ran in.
func sweepAbsentSession(ctx context.Context, db *sql.DB, sessionID string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("content: reconcile absent session: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`UPDATE entries SET phase = 'closed', status =
		   CASE WHEN kind = 'ask' THEN 'interrupted' ELSE 'unknown' END
		 WHERE phase != 'closed' AND session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("content: reconcile absent session: close entries: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE executions SET state = 'interrupted', termination_reason = 'interrupted', ended_at = ?
		  WHERE state IS NOT NULL AND state NOT IN ('completed','cancelled','failed','interrupted')
		    AND entry_id IN (SELECT id FROM entries WHERE session_id = ?)`,
		time.Now().UnixMilli(), sessionID); err != nil {
		return fmt.Errorf("content: reconcile absent session: interrupt runs: %w", err)
	}
	// The recording goes before the row, because deleting the row is what
	// nulls the provenance the recording is keyed against — order the two the
	// other way and a crash between them leaves a recording nothing names.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_output WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("content: reconcile absent session: drop recording: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID); err != nil {
		return fmt.Errorf("content: reconcile absent session: drop session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("content: reconcile absent session: %w", err)
	}
	return nil
}

// DropSpawnClaim removes one durable spawn claim the helper has settled
// (nocx-oalo1.8.7). The WHERE clause is the whole of its safety:
//
//   - `generation` absent means the row is still a CLAIM. A spawn that answered
//     replaced this row with a binding in one transaction (BindSpawnedSession),
//     and a binding is somebody's session — the helper's "the request is over"
//     was about the claim it named, not about a session that now exists under
//     the same id only in the strange case of a reused key, which the row's
//     payload tells apart for free.
//   - a row that is already gone is not an error. A close that raced another
//     closer, or a claim whose spawn never wrote anything, both leave the
//     caller with the same true statement: the request is over.
func (s *sqliteContent) DropSpawnClaim(ctx context.Context, id string) error {
	if s.closed.Load() {
		return ErrClosed
	}
	if id == "" {
		return nil
	}
	removed := false
	if err := s.run(ctx, func(ctx context.Context) error {
		res, err := s.conn(ctx).ExecContext(ctx,
			`DELETE FROM sessions WHERE id = ? AND json_type(payload, '$.generation') IS NULL`, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		removed = n > 0
		return nil
	}); err != nil {
		return err
	}
	// THE PENDING MARKER GOES ONLY WITH THE ROW. Forgetting it on a no-op would
	// hide a binding from the one set reconciliation reads for the rest of the
	// process — the row would survive and nothing would ever judge it.
	if removed {
		s.forget(id)
	}
	return nil
}

func (s *sqliteContent) SweepStale(ctx context.Context, age time.Duration) (int, error) {
	if s.closed.Load() {
		return 0, ErrClosed
	}
	cutoff := s.cfg.Clock().Add(-age).UnixMilli()

	s.pendingMu.Lock()
	stale := make([]string, 0, len(s.pending))
	for id, p := range s.pending {
		if p.sinceMs <= cutoff {
			stale = append(stale, id)
		}
	}
	s.pendingMu.Unlock()
	sort.Strings(stale)

	swept := 0
	for _, id := range stale {
		if err := s.run(ctx, func(ctx context.Context) error {
			return boundStaleRecording(ctx, s.db, id, s.cfg.Clock().UnixMilli())
		}); err != nil {
			return swept, err
		}
		// The transaction closes the entry before removing its session, so
		// forgetting this pending marker cannot make the block render running.
		s.forget(id)
		swept++
	}
	if swept > 0 && s.log != nil {
		s.log.Info("content: recordings of hosts that never became reachable were bounded by age",
			"sessions", swept, "age", age.String())
	}
	return swept, nil
}

// boundStaleRecording removes the recording and session row, then closes open
// entries in the same transaction. The retention bound is not an `absent`
// verdict: the host was never reachable again, so ordinary entries become
// `unknown` and asks become `interrupted`. Their pane anchor is untouched.
func boundStaleRecording(ctx context.Context, db *sql.DB, sessionID string, endedAt int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("content: bound stale recording: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`UPDATE entries SET phase = 'closed', status =
		   CASE WHEN kind = 'ask' THEN 'interrupted' ELSE 'unknown' END
		 WHERE phase != 'closed' AND session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("content: bound stale recording: close entries: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE executions SET state = 'interrupted', termination_reason = 'interrupted', ended_at = ?
		  WHERE state IS NOT NULL AND state NOT IN ('completed','cancelled','failed','interrupted')
		    AND entry_id IN (SELECT id FROM entries WHERE session_id = ?)`,
		endedAt, sessionID); err != nil {
		return fmt.Errorf("content: bound stale recording: interrupt runs: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_output WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("content: bound stale recording: drop recording: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID); err != nil {
		return fmt.Errorf("content: bound stale recording: drop session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("content: bound stale recording: %w", err)
	}
	return nil
}

// markUnreconciled stamps the third state onto a page of rows: an entry whose
// session is still awaiting a verdict is neither running nor finished, and the
// cause says why nobody could be asked.
//
// It is a read-time derivation and not a column. The pending set belongs to
// THIS incarnation — its attempts, its causes — so writing it onto the row
// would make the next start inherit an answer it must reach for itself. This
// is also the one place a surface can learn the fact: `Open` no longer forces
// these rows closed, so without it a restored block would render as RUNNING,
// which is the same lie as `closed/unknown` told from the other end.
func (s *sqliteContent) markUnreconciled(rows []LedgerEntrySummary) {
	for i := range rows {
		rows[i].Unreconciled = s.unreconciledCause(rows[i].SessionID)
	}
}

// unreconciledCause is the derivation itself, for ONE row, and it is where
// both readers of the third state come: the page (markUnreconciled) and the
// detail read (Entry). Two surfaces answering "is this row awaiting a verdict"
// from two derivations would agree everywhere anyone looked and disagree the
// first time either changed — which is the defect AD-8 states as a habit.
func (s *sqliteContent) unreconciledCause(sessionID *string) *UnreconciledCause {
	if sessionID == nil {
		return nil
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	p, ok := s.pending[*sessionID]
	if !ok {
		return nil
	}
	cause := p.cause
	return &cause
}
