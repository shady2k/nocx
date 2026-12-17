package content_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	sqlite3 "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log/logtest"
)

func TestSessionOutput_MissingRangesMatchStoredBytesAfterEachMutation(t *testing.T) {
	const sid = "session-output-ranges"
	ctx := context.Background()
	policy := content.NewPolicy()
	policy.SetOutputCapBytes(16_000)
	db, dir := newRecordingStore(t, policy)
	repo := db.SessionOutput()
	stream := streamOf(64_000)
	skips := make([]string, len(stream))
	var offset uint64
	check := func() {
		t.Helper()
		rec, err := repo.Read(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		if len(rec.Runs) != 0 {
			assertMatchesStreamByOffset(t, rec, stream[:offset])
		}
		retained := make([]bool, offset)
		var kept uint64
		for _, run := range rec.Runs {
			for n := run.Offset; n < run.Offset+uint64(len(run.Body)); n++ {
				retained[n] = true
			}
			kept += uint64(len(run.Body))
		}
		var want []content.Gap
		for n, keep := range retained {
			if keep {
				if skips[n] != "" {
					t.Fatalf("skipped byte %d became retained", n)
				}
				continue
			}
			reason := skips[n]
			if reason == "" {
				reason = content.GapReasonCap
			}
			if last := len(want) - 1; last >= 0 && want[last].End == int64(n) && want[last].Reason == reason {
				want[last].End++
			} else {
				want = append(want, content.Gap{Start: int64(n), End: int64(n + 1), Reason: reason})
			}
		}
		status, err := repo.RecoveryStatus(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Produced != offset || status.Produced != rec.Produced || kept != rec.Bytes ||
			!slices.Equal(rec.Gaps, want) || !slices.Equal(status.Gaps, want) {
			t.Fatalf("offset %d: recording/status produced %d/%d, bytes %d want %d, gaps %+v/%+v want %+v",
				offset, rec.Produced, status.Produced, rec.Bytes, kept, rec.Gaps, status.Gaps, want)
		}
		var trunc content.Truncation
		if len(want) != 0 {
			trunc = content.TruncGap
			for _, g := range want {
				if g.Reason == content.GapReasonCap {
					trunc = content.TruncCap
					break
				}
			}
		}
		if (rec.Truncated == nil && trunc != "") || (rec.Truncated != nil && *rec.Truncated != trunc) {
			t.Fatalf("offset %d: incorrect truncation cause, want %q (gaps %+v)", offset, trunc, want)
		}
		// Every byte ever offered below the original head boundary stays pinned,
		// even when the current cap is smaller than the head or grows again.
		for n := range retained[:min(400+8_000, len(retained))] {
			if retained[n] != (skips[n] == "") {
				t.Fatalf("offset %d: original head at byte %d changed", offset, n)
			}
		}
	}
	appendBytes := func(n uint64) content.SessionOutputAppend {
		t.Helper()
		in := content.SessionOutputAppend{SessionID: sid, Offset: offset, Body: stream[offset : offset+n]}
		if got, err := repo.Append(ctx, in); err != nil || !got.Kept {
			t.Fatalf("append %d at %d: %+v %v", n, offset, got, err)
		}
		offset += n
		check()
		return in
	}
	skip := func(n uint64, reason string) {
		t.Helper()
		end := offset + n
		if got, err := repo.Skip(ctx, sid, end, reason); err != nil || !got.Kept {
			t.Fatalf("skip %d at %d: %+v %v", n, offset, got, err)
		}
		for i := offset; i < end; i++ {
			skips[i] = reason
		}
		offset = end
		check()
	}
	skip(400, content.GapReasonUnrecorded)
	appendBytes(3_000)
	skip(23, content.GapReasonHostWindow)
	skip(49, content.GapReasonHostWindow)
	appendBytes(1_000)
	skip(37, content.GapReasonUnrecorded)
	appendBytes(5_000) // Crosses the protected head boundary.
	for range 10 {
		appendBytes(800)
		skip(19, content.GapReasonHostWindow)
		appendBytes(128)
		skip(15, content.GapReasonUnrecorded)
		appendBytes(32)
	}
	policy.SetOutputCapBytes(1_024) // Leave only the original protected head.
	last := appendBytes(5_000)
	if got, err := repo.Append(ctx, last); err != nil || !got.Kept || got.Dropped != 0 {
		t.Fatalf("retry: %+v %v", got, err)
	}
	check()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	repo = openRecordingStore(t, dir, policy).SessionOutput()
	check()
	policy.SetOutputCapBytes(0) // Reinstate the default without changing the protected head.
	appendBytes(32)
	if _, err := repo.Append(ctx, content.SessionOutputAppend{SessionID: sid, Offset: offset + 1, Body: []byte("x")}); !errors.Is(err, content.ErrSessionOutputDiscontinuous) {
		t.Fatalf("discontinuous append: %v", err)
	}
	check()
}

func TestSessionOutput_RollsBackChunksAndGapsOnMetadataFailure(t *testing.T) {
	const sid = "recording-rollback"
	ctx := context.Background()
	policy := content.NewPolicy()
	policy.SetOutputCapBytes(4_096)
	db, dir := newRecordingStore(t, policy)
	repo := db.SessionOutput()
	stream := streamOf(5_120)
	appendAll(t, repo, sid, stream[:4_096], 1_024)
	inject := func(stmt string) {
		t.Helper()
		if err := rawLedger(t, filepath.Join(dir, "content.db"), hex.EncodeToString(testKey()), stmt); err != nil {
			t.Fatal(err)
		}
	}
	inject(`CREATE TRIGGER recording_metadata_failure BEFORE UPDATE OF next_offset ON session_output
		BEGIN SELECT RAISE(ABORT, 'recording metadata refused'); END`)
	in := content.SessionOutputAppend{SessionID: sid, Offset: 4_096, Body: stream[4_096:]}
	if _, err := repo.Append(ctx, in); err == nil {
		t.Fatal("append succeeded despite the metadata failure")
	}
	if _, err := repo.Skip(ctx, sid, 6_000, content.GapReasonHostWindow); err == nil {
		t.Fatal("skip succeeded despite the metadata failure")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	repo = openRecordingStore(t, dir, policy).SessionOutput()
	rec, err := repo.Read(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Produced != 4_096 || rec.Bytes != 4_096 || len(rec.Gaps) != 0 || rec.Truncated != nil ||
		len(rec.Runs) != 1 || rec.Runs[0].Offset != 0 || !bytes.Equal(rec.Runs[0].Body, stream[:4_096]) {
		t.Fatalf("failed writes changed the recording: produced=%d bytes=%d gaps=%v runs=%d", rec.Produced, rec.Bytes, rec.Gaps, len(rec.Runs))
	}
	inject(`DROP TRIGGER recording_metadata_failure`)
	if got, appendErr := repo.Append(ctx, in); appendErr != nil || !got.Kept || got.Dropped != 1_024 {
		t.Fatalf("retry after reopen: %+v %v", got, appendErr)
	}
	status, err := repo.RecoveryStatus(ctx, sid)
	if want := (content.Gap{Start: 2_048, End: 3_072, Reason: content.GapReasonCap}); err != nil || status.Produced != 5_120 || !slices.Equal(status.Gaps, []content.Gap{want}) {
		t.Fatalf("retry status: %+v %v", status, err)
	}
}

func BenchmarkSessionOutputAppendAtCap(b *testing.B) {
	for _, capKiB := range []int{256, 1_024, 4_096} {
		b.Run(fmt.Sprintf("%dKiB", capKiB), func(b *testing.B) {
			ctx, logger := logtest.New(b)
			policy := content.NewPolicy()
			capBytes := capKiB << 10
			policy.SetOutputCapBytes(capBytes)
			db, err := content.Open(ctx, content.Config{
				Path: filepath.Join(b.TempDir(), "content.db"), Key: testKey(), Budget: testBudget,
				Policy: policy, Logger: logger,
			})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = db.Close() })
			repo := db.SessionOutput()
			in := content.SessionOutputAppend{SessionID: "recording-bench", Body: streamOf(800)}
			appendNext := func() uint64 {
				got, err := repo.Append(ctx, in)
				if err != nil || !got.Kept {
					b.Fatalf("append at %d: %+v %v", in.Offset, got, err)
				}
				in.Offset += uint64(len(in.Body))
				return got.Dropped
			}
			for i := 0; i < capBytes; i += len(in.Body) {
				appendNext()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if appendNext() == 0 {
					b.Fatal("measured append did not evict")
				}
			}
		})
	}
}

type chunkRowSnapshot struct {
	offset int64
	length int64
	head   int
}

func readChunkRowsAfterClose(t *testing.T, dbPath, sid string) []chunkRowSnapshot {
	t.Helper()
	conn, err := driver.Open("file:"+dbPath+"?vfs=adiantum", func(c *sqlite3.Conn) error {
		return c.Exec("PRAGMA hexkey='" + hex.EncodeToString(testKey()) + "'")
	})
	if err != nil {
		t.Fatalf("open keyed conn: %v", err)
	}
	defer func() { _ = conn.Close() }()

	rows, err := conn.QueryContext(context.Background(),
		`SELECT byte_offset, length(body), head FROM session_output_chunks WHERE session_id = ? ORDER BY byte_offset`,
		sid)
	if err != nil {
		t.Fatalf("query chunk rows: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var out []chunkRowSnapshot
	for rows.Next() {
		var row chunkRowSnapshot
		if scanErr := rows.Scan(&row.offset, &row.length, &row.head); scanErr != nil {
			t.Fatalf("scan chunk row: %v", scanErr)
		}
		out = append(out, row)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatalf("iterate chunk rows: %v", rowsErr)
	}
	return out
}

// Small continuous fragments at the output cap must coalesce into bounded tail
// chunks rather than inserting one row per 512 B fragment and evicting every
// other pass, while preserving exact retained bytes, offsets, head_end and gaps.
func TestSessionOutput_SmallFragmentsCoalesceTailChunksWithoutCorruptingOracle(t *testing.T) {
	const (
		sid      = "small-frag-cap"
		capBytes = content.DefaultOutputCapBytes
		headEnd  = int64(capBytes / 2)
		fragSize = 512
		tailOps  = 160
	)
	ctx := context.Background()
	policy := content.NewPolicy()
	policy.SetOutputCapBytes(capBytes)
	db, dir := newRecordingStore(t, policy)
	repo := db.SessionOutput()

	const totalBytes = capBytes + tailOps*fragSize
	stream := streamOf(totalBytes)
	var offset uint64
	for offset < capBytes {
		res, err := repo.Append(ctx, content.SessionOutputAppend{
			SessionID: sid,
			Offset:    offset,
			Body:      stream[offset : offset+1024],
		})
		if err != nil || !res.Kept {
			t.Fatalf("fill at %d: %+v %v", offset, res, err)
		}
		if res.Dropped != 0 {
			t.Fatalf("fill at %d dropped %d bytes before cap", offset, res.Dropped)
		}
		offset += 1024
	}

	evictPasses := 0
	var droppedTotal uint64
	for i := range tailOps {
		res, err := repo.Append(ctx, content.SessionOutputAppend{
			SessionID: sid,
			Offset:    offset,
			Body:      stream[offset : offset+fragSize],
		})
		if err != nil || !res.Kept {
			t.Fatalf("tail append %d at %d: %+v %v", i, offset, res, err)
		}
		if res.Dropped > 0 {
			evictPasses++
			droppedTotal += res.Dropped
		}
		offset += fragSize
	}

	rec, err := repo.Read(ctx, sid)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	status, err := repo.RecoveryStatus(ctx, sid)
	if err != nil {
		t.Fatalf("RecoveryStatus: %v", err)
	}
	if rec.Produced != totalBytes || status.Produced != totalBytes {
		t.Fatalf("produced = (%d, %d), want %d", rec.Produced, status.Produced, totalBytes)
	}
	if rec.Bytes > capBytes || rec.Bytes+droppedTotal != totalBytes {
		t.Fatalf("kept %d + dropped %d != produced %d (cap %d)", rec.Bytes, droppedTotal, totalBytes, capBytes)
	}
	if rec.Truncated == nil || *rec.Truncated != content.TruncCap {
		t.Fatalf("truncated = %v, want cap", rec.Truncated)
	}
	if len(rec.Runs) != 2 {
		t.Fatalf("runs = %d, want 2 (head and tail)", len(rec.Runs))
	}
	if rec.Runs[0].Offset != 0 || rec.Runs[0].Offset+uint64(len(rec.Runs[0].Body)) != uint64(headEnd) {
		t.Fatalf("head run = [%d, %d), want [0, %d)", rec.Runs[0].Offset, rec.Runs[0].Offset+uint64(len(rec.Runs[0].Body)), headEnd)
	}
	wantGap := content.Gap{Start: headEnd, End: headEnd + int64(droppedTotal), Reason: content.GapReasonCap}
	if !slices.Equal(rec.Gaps, []content.Gap{wantGap}) || !slices.Equal(status.Gaps, []content.Gap{wantGap}) {
		t.Fatalf("gaps = (%+v, %+v), want [%+v]", rec.Gaps, status.Gaps, wantGap)
	}
	assertMatchesStreamByOffset(t, rec, stream)

	if closeErr := db.Close(); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}
	chunks := readChunkRowsAfterClose(t, filepath.Join(dir, "content.db"), sid)
	if len(chunks) > 80 {
		t.Fatalf("stored %d chunk rows for %d KiB cap (evictPasses=%d); expected coalesced chunks <= 80",
			len(chunks), capBytes>>10, evictPasses)
	}
	if evictPasses > 25 {
		t.Fatalf("evictPasses = %d over 160x512B appends; expected <= 25 with coalesced chunks", evictPasses)
	}
	for _, c := range chunks {
		if c.head == 1 && c.offset+c.length > headEnd {
			t.Fatalf("head chunk [%d, %d) crosses head_end %d", c.offset, c.offset+c.length, headEnd)
		}
		if c.head == 0 && c.offset < headEnd {
			t.Fatalf("droppable chunk [%d, %d) lies inside head_end %d", c.offset, c.offset+c.length, headEnd)
		}
	}
}

// Coalescing must stop cleanly at head_end and Skip boundaries, handle large
// writes after a small tail, stay idempotent on retry, and roll back cleanly.
func TestSessionOutput_CoalescedTailPreservesBoundariesAndRollback(t *testing.T) {
	const (
		sid      = "coalesce-boundaries"
		capBytes = 128 << 10
		headEnd  = int64(capBytes / 2)
	)
	ctx := context.Background()
	policy := content.NewPolicy()
	policy.SetOutputCapBytes(capBytes)
	db, dir := newRecordingStore(t, policy)
	repo := db.SessionOutput()

	stream := streamOf(110 << 10)
	var offset uint64
	appendSlice := func(n uint64) content.SessionOutputAppend {
		t.Helper()
		in := content.SessionOutputAppend{SessionID: sid, Offset: offset, Body: stream[offset : offset+n]}
		res, err := repo.Append(ctx, in)
		if err != nil || !res.Kept {
			t.Fatalf("append %d at %d: %+v %v", n, offset, res, err)
		}
		offset += n
		return in
	}

	// Small appends crossing head_end must split into head=1 and head=0 rows.
	appendSlice(uint64(headEnd - 1500))
	appendSlice(1300) // stays inside head (200 B left)
	lastHeadCross := appendSlice(600)
	// Retry of an append that crossed head_end after coalescing must be a no-op.
	if res, err := repo.Append(ctx, lastHeadCross); err != nil || !res.Kept || res.Dropped != 0 {
		t.Fatalf("retry cross-head append: %+v %v", res, err)
	}

	// Skip creates a hole; the next small append must not coalesce across it.
	appendSlice(500)
	skipFrom := offset
	skipTo := offset + 250
	if res, err := repo.Skip(ctx, sid, skipTo, content.GapReasonHostWindow); err != nil || !res.Kept {
		t.Fatalf("skip: %+v %v", res, err)
	}
	offset = skipTo
	appendSlice(500)

	// Large append (> 16 KiB) after a small tail chunk must coalesce cleanly and
	// split the remainder into bounded chunks without corrupting offsets.
	lastLarge := appendSlice(32 << 10)
	if res, err := repo.Append(ctx, lastLarge); err != nil || !res.Kept || res.Dropped != 0 {
		t.Fatalf("retry large append: %+v %v", res, err)
	}

	// Metadata trigger failure must roll back an in-place tail chunk update too.
	dbPath := filepath.Join(dir, "content.db")
	if err := rawLedger(t, dbPath, hex.EncodeToString(testKey()),
		`CREATE TRIGGER coalesce_fail BEFORE UPDATE OF next_offset ON session_output
		 BEGIN SELECT RAISE(ABORT, 'abort metadata'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Append(ctx, content.SessionOutputAppend{
		SessionID: sid, Offset: offset, Body: stream[offset : offset+400],
	}); err == nil {
		t.Fatal("append succeeded despite metadata failure")
	}
	if err := rawLedger(t, dbPath, hex.EncodeToString(testKey()), `DROP TRIGGER coalesce_fail`); err != nil {
		t.Fatal(err)
	}

	rec, err := repo.Read(ctx, sid)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if rec.Produced != offset || len(rec.Runs) != 2 {
		t.Fatalf("after rollback: produced=%d want %d, runs=%d want 2", rec.Produced, offset, len(rec.Runs))
	}
	wantGap := content.Gap{Start: int64(skipFrom), End: int64(skipTo), Reason: content.GapReasonHostWindow}
	if !slices.Equal(rec.Gaps, []content.Gap{wantGap}) {
		t.Fatalf("gaps = %+v, want [%+v]", rec.Gaps, wantGap)
	}
	assertMatchesStreamByOffset(t, rec, stream[:offset])

	if closeErr := db.Close(); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}
	chunks := readChunkRowsAfterClose(t, dbPath, sid)
	for _, c := range chunks {
		if c.head == 1 && c.offset+c.length > headEnd {
			t.Fatalf("head chunk [%d, %d) crossed head_end %d", c.offset, c.offset+c.length, headEnd)
		}
		if c.head == 0 && c.offset < headEnd {
			t.Fatalf("droppable chunk [%d, %d) crossed below head_end %d", c.offset, c.offset+c.length, headEnd)
		}
		if c.offset < int64(skipTo) && c.offset+c.length > int64(skipFrom) {
			t.Fatalf("chunk [%d, %d) bridged skip gap [%d, %d)", c.offset, c.offset+c.length, skipFrom, skipTo)
		}
	}
}
