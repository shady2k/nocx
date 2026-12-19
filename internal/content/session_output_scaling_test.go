package content_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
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

// A full recording with small appends should be able to use the space the
// oldest chunks already occupy. Count logical WAL bytes from the real store
// below its auto-checkpoint threshold, where the WAL only grows.
func TestSessionOutput_SmallAppendsAtCapLimitWALGrowth(t *testing.T) {
	const (
		capBytes = 256 << 10
		headEnd  = capBytes / 2
		initial  = 1024
		fragment = 512
		passes   = 160
		sid      = "recording-small-appends-at-cap"
	)
	ctx := t.Context()
	policy := content.NewPolicy()
	policy.SetOutputCapBytes(capBytes)
	db, dir := newRecordingStore(t, policy)
	repo := db.SessionOutput()
	stream := streamOf(capBytes + passes*fragment)
	if dropped := appendAll(t, repo, sid, stream[:capBytes], initial); dropped != 0 {
		t.Fatalf("filling the cap dropped %d bytes", dropped)
	}

	path := filepath.Join(dir, "content.db")
	if err := rawLedger(t, path, hex.EncodeToString(testKey()), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	walSize := func() int64 {
		t.Helper()
		info, err := os.Stat(path + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	if size := walSize(); size != 0 {
		t.Fatalf("WAL at start = %d bytes, want an empty WAL", size)
	}

	var walBytes int64
	for pass := 0; pass < passes; pass++ {
		at := capBytes + pass*fragment
		got, err := repo.Append(ctx, content.SessionOutputAppend{
			SessionID: sid, Offset: uint64(at), Body: stream[at : at+fragment], //nolint:gosec // test offsets are positive
		})
		wantDrop := uint64(initial)
		if pass%2 != 0 {
			wantDrop = 0
		}
		if err != nil || !got.Kept || got.Dropped != wantDrop {
			t.Fatalf("append %d = %+v, %v; want %d dropped bytes", pass, got, err, wantDrop)
		}
		if size := walSize(); size <= walBytes {
			t.Fatalf("WAL stopped growing at append %d (%d → %d bytes); the fixture must stay below checkpoint reuse", pass, walBytes, size)
		} else {
			walBytes = size
		}
		if pass == 0 {
			status, err := repo.RecoveryStatus(ctx, sid)
			wantGap := content.Gap{Start: headEnd, End: headEnd + initial, Reason: content.GapReasonCap}
			if err != nil || status.Produced != capBytes+fragment || !slices.Equal(status.Gaps, []content.Gap{wantGap}) {
				t.Fatalf("first recovery status = %+v, %v; want gap %+v", status, err, wantGap)
			}
		}
	}

	rec, err := repo.Read(ctx, sid)
	const gapEnd = headEnd + passes/2*initial
	wantGap := content.Gap{Start: headEnd, End: gapEnd, Reason: content.GapReasonCap}
	if err != nil || rec.Produced != uint64(len(stream)) || !slices.Equal(rec.Gaps, []content.Gap{wantGap}) ||
		len(rec.Runs) != 2 || rec.Runs[0].Offset != 0 || !bytes.Equal(rec.Runs[0].Body, stream[:headEnd]) ||
		rec.Runs[1].Offset != gapEnd || !bytes.Equal(rec.Runs[1].Body, stream[gapEnd:]) {
		t.Fatalf("retained recording has produced=%d, gaps=%+v, runs=%d, error=%v", rec.Produced, rec.Gaps, len(rec.Runs), err)
	}

	// With the fixture below the checkpoint threshold, allow four frames
	// per append on average: the recording row, its chunk page, and two
	// index leaves. Include headers and rounding by the encrypted VFS.
	const maxWAL = (32 + (4096+24)*4*passes + 4095) / 4096 * 4096
	if walBytes > maxWAL {
		t.Fatalf("WAL retained %d bytes for %d small appends; want at most %d bytes", walBytes, passes, maxWAL)
	}
	t.Logf("WAL retained %d bytes for %d small appends (budget %d)", walBytes, passes, maxWAL)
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
