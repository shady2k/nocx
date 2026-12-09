package content

// The recorded account of one TOOL step, in the shape a row shows before
// anybody opens it (nocx-imadt.1.1, ALX-2838).
//
// ONE SUMMARY, TWO READERS. A live turn gets it the moment the attempt that
// produced it closes, and a restored turn gets the same object off the same
// rows in the batched causal read — because a second derivation is a second
// answer, and the whole point of this feature is that a step says the same
// thing before and after a restart. Everything here is therefore READ rather
// than remembered: the outcome is the entry's own recorded status, the
// interval is the attempt's own recorded start and end, and the preview is a
// bounded prefix of the body the durable path already masked and kept.

import (
	"context"
	"strings"
)

// StepPreviewRunes bounds a step's one-line preview, in Unicode code points.
// It is deliberately NOT the width the block-subject cap uses (transport's
// maxBlockSubjectRunes): the two want opposite things from one line of one
// column. A block subject is drawn whole, so the wire has to cut it before a
// banner grows a second line. A step's preview is drawn by the row itself —
// `overflow: hidden; text-overflow: ellipsis; white-space: nowrap` — and CSS
// can only draw the ellipsis where the text is WIDER than the box. At 96 code
// points the preview was shorter than a desktop row, so nothing overflowed:
// the box ended at the 96th character, mid-word and with empty space beside
// it, and the row never got the chance to cut (nocx-gqsk9.1). The wire's
// bound therefore only has to exceed the widest row; where the text really
// ends is the row's decision, and the renderer may still cut further.
const StepPreviewRunes = 256

// summaryPrefixBytes is how much of a retained body one preview read asks
// for. A code point is at most 4 bytes, so StepPreviewRunes cannot need more
// than four times itself; the read asks for that many bytes so the cap is
// applied to TEXT rather than to bytes cut mid-glyph, and still asks for a
// bounded prefix rather than the body. A body longer than this loses nothing
// a row shows.
const summaryPrefixBytes = 4 * StepPreviewRunes

// ActionSummary is what a step says about itself before it is opened: how it
// ended, when, for how long, and a bounded one-line preview of what it
// returned.
//
// ORDER OF TRUTH. Outcome is the recorded status of the ACTION entry, and it
// is independent of the preview: a call that succeeded and left no readable
// body is a success with nothing to show, and a body that cannot be read is
// not a failed call. Preview and Truncated are the RETAINED body's facts, so
// an evicted body keeps the outcome and the truncation marker it was stored
// with and shows no text.
type ActionSummary struct {
	// Outcome is one of success, failure, interrupted or unknown — the
	// closed set the wire names. An entry that never reached a terminal
	// status is `unknown`: an unsettled record is not evidence that the
	// call is still running.
	Outcome EntryStatus
	// StartedAt is the recorded start of the attempt that produced the
	// outcome, when the store has one. Nil is "not recorded", never zero.
	StartedAt *int64
	// DurationMs is the recorded interval of that same attempt, when both
	// ends exist and form a valid interval. A real zero is preserved; an
	// unknown interval is nil, because a client timer or the entry's
	// submission time would be a second answer to a question the store
	// already answers.
	DurationMs *int64
	// Preview is the first StepPreviewRunes code points of the retained,
	// masked, one-line result. Empty when there is no retained text to
	// show — never a placeholder sentence, which the renderer owns.
	Preview string
	// Truncated is the artifact's own incompleteness marker, when one was
	// recorded. It survives eviction: it says the body was already
	// incomplete, which retention cannot make less true.
	Truncated *Truncation
}

// summaryOutcome maps a recorded entry status onto the closed outcome set.
// `pending` and `running` are the two statuses that mean the record has not
// settled, and both answer `unknown`: a row that spins on a record nobody
// closed is the indefinite spinner the acceptance criteria forbid.
func summaryOutcome(status EntryStatus) EntryStatus {
	switch status {
	case EntrySuccess, EntryFailure, EntryInterrupted:
		return status
	default:
		return EntryUnknown
	}
}

// OneLinePrefix flattens text to one line and returns at most max code
// points of it. Flattening is `strings.Fields`, which collapses every run of
// whitespace — a command's output arrives with newlines, and a row is one
// line. It is deliberately NOT a truncation-with-ellipsis: an ellipsis is a
// display fact, and the wire's job is to say what is there.
func OneLinePrefix(text string, max int) string {
	if max <= 0 {
		return ""
	}
	flat := strings.Join(strings.Fields(text), " ")
	r := []rune(flat)
	if len(r) > max {
		return string(r[:max])
	}
	return flat
}

// buildActionSummary is shared by the single step and the turn readers.
func buildActionSummary(status EntryStatus, startedAt, endedAt *int64, truncated *Truncation, prefix string) ActionSummary {
	s := ActionSummary{Outcome: summaryOutcome(status), StartedAt: startedAt, Truncated: truncated}
	if startedAt != nil && endedAt != nil && *endedAt >= *startedAt {
		d := *endedAt - *startedAt
		s.DurationMs = &d
	}
	s.Preview = OneLinePrefix(strings.ToValidUTF8(prefix, ""), StepPreviewRunes)
	return s
}

// Both the close receipt and replay read the same capture from the same
// execution. Retention may remove text between those reads.
const actionCaptureJoin = `
   LEFT JOIN artifacts a ON a.id = (
     SELECT b.id FROM artifacts b WHERE b.entry_id = x.entry_id AND b.execution_id = x.id
       AND b.media_type = 'text/plain' AND b.capture_method = 'raw-output'
     ORDER BY b.id DESC LIMIT 1
   )`

var actionCaptureColumns = `a.truncated,
 CASE WHEN a.id IS NOT NULL AND NOT ` + bodyEvictedExpr("a") + `
   THEN (SELECT substr(c.body, 1, ?) FROM artifact_chunks c
          WHERE c.artifact_id = a.id AND c.seq = 1)
 END`

// actionSummaries uses the same projection from one committed snapshot for
// both readers. Only the latest attempt's own raw capture can contribute text.
// The turn reader adds one statement regardless of the number of children.
func (s *sqliteContent) actionSummaries(ctx context.Context, parentID string) (map[string]ActionSummary, error) {
	rows, err := s.conn(ctx).QueryContext(ctx,
		`SELECT e.id, e.status, x.started_at, x.ended_at, `+actionCaptureColumns+`
		   FROM entries e
		   LEFT JOIN executions x ON x.id = (
		     SELECT y.id FROM executions y WHERE y.entry_id = e.id
		     ORDER BY y.attempt DESC, y.id DESC LIMIT 1
		   )`+actionCaptureJoin+`
		   WHERE e.parent_id = ? AND e.kind = 'action'
		     AND COALESCE(json_extract(e.payload, '$.opensBlock'), 0) = 0`, summaryPrefixBytes, parentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]ActionSummary)
	for rows.Next() {
		var entryID string
		var status EntryStatus
		var startedAt, endedAt *int64
		var truncated *Truncation
		var prefix []byte
		if err := rows.Scan(&entryID, &status, &startedAt, &endedAt, &truncated, &prefix); err != nil {
			return nil, err
		}
		out[entryID] = buildActionSummary(status, startedAt, endedAt, truncated, string(prefix))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
