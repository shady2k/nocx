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
