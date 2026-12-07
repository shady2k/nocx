package session

import (
	"bytes"
	"encoding/json"
	"sync"
	"testing"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/sessionruntime"
	"github.com/shady2k/nocx/internal/waittest"
)

// The gate parks a real sender after encoding, without holding a bridge lock.
// Every other sink method, including the replacement reader's output mark,
// records the same frames as the ordinary bridge fixture.
type gatedRowsSink struct {
	*rowsSink
	once    sync.Once
	entered chan struct{}
	proceed chan struct{}
	release func()
}

func blockFirstRows(t *testing.T, sink *rowsSink) *gatedRowsSink {
	t.Helper()
	g := &gatedRowsSink{rowsSink: sink, entered: make(chan struct{}), proceed: make(chan struct{})}
	g.release = sync.OnceFunc(func() { close(g.proceed) })
	t.Cleanup(g.release)
	return g
}

func (g *gatedRowsSink) SendOutputRows(f proto.OutputRowsFrame) error {
	g.once.Do(func() {
		close(g.entered)
		<-g.proceed
	})
	return g.rowsSink.SendOutputRows(f)
}

// Collect the actual departed grids so that the waves and the budget can be
// chosen before admission. The runtime's count and the expected wire rows
// thus come from the same real screen, without depending on its feed splits.
type departureWaves struct {
	*rowBridge
	rows []emulator.Row
}

func (w *departureWaves) OutputRows(_ uint64, rows []emulator.Row, _ uint64) {
	w.rows = append(w.rows, rows...)
}

func assertOrderedRowPayloads(t *testing.T, frames []proto.OutputRowsFrame, from int, rows []emulator.Row) {
	t.Helper()
	for _, frame := range frames {
		var doc proto.OutputRowsDoc
		if err := json.Unmarshal(frame.Payload, &doc); err != nil {
			t.Fatal(err)
		}
		if frame.FromRow != uint64(from) || doc.FromRow != frame.FromRow || doc.Incomplete || doc.LostRows != 0 || doc.LostCause != "" { //nolint:gosec // from is a slice index
			t.Fatalf("expected continuous output at row %d, got frame at %d: %s", from, frame.FromRow, frame.Payload)
		}
		var batch []json.RawMessage
		if err := json.Unmarshal(doc.Rows, &batch); err != nil {
			t.Fatal(err)
		}
		end := from + len(batch)
		if len(batch) == 0 || len(batch) > rowsPerFrame || end > len(rows) {
			t.Fatalf("unexpected frame [%d,%d) for %d rows", from, end, len(rows))
		}
		want, err := sessionruntime.EncodeRows(rows[from:end])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(doc.Rows, want) {
			t.Fatalf("rows [%d,%d) changed on the wire:\n got %s\nwant %s", from, end, doc.Rows, want)
		}
		from = end
	}
	if from != len(rows) {
		t.Fatalf("stream ended at row %d, want %d", from, len(rows))
	}
}

func TestBlockedWriterAdmitsNextWaveAndReplaysTheExactSuffix(t *testing.T) {
	hs, rt, live := rowsBridgeSession(t, 80, 24)
	gate := blockFirstRows(t, live)
	hs.mu.Lock()
	hs.subs["coord-1"].sink = gate
	hs.mu.Unlock()
	bridge := &rowBridge{hs: hs}
	waves := &departureWaves{rowBridge: bridge}
	rt.SetRowStream(waves)
	rowsFeed(t, rt, 0, 3)
	if err := rt.Ingest([]byte("\x1b[1;3;38;2;8;17;200m<界>e\u0301 &\x1b[m\r\n")); err != nil {
		t.Fatal(err)
	}
	rowsFeed(t, rt, 4, 72)
	rows := waves.rows
	if len(rows) <= rowsPerFrame+8 || uint64(len(rows)) != rt.DepartedRowCount() { //nolint:gosec // len is non-negative
		t.Fatalf("need a multi-frame body; got %d grids for %d departures", len(rows), rt.DepartedRowCount())
	}
	const ack = 2 // an interior index of the second batch; the styled row follows it
	end := len(rows) - 6
	head, body, tail := rows[:1], rows[1:end], rows[end:]
	bridge.OutputStartRow(0)
	live.waitForOutputStarts(1)
	<-hs.requestRowsDrain()
	const fifo = int64(unsafe.Sizeof(rowEmission{}))
	capacity := retainedBatchBytes(head) + retainedBatchBytes(body) + 2*fifo
	hs.rowMu.Lock()
	hs.rowBufferBytes = capacity + hs.rowPool.markerReserve
	hs.rowMu.Unlock()
	bridge.OutputRows(0, head, 0)
	<-gate.entered
	bridge.OutputRows(1, body, 0)

	// The head's write is still blocked and no ACK has been issued. The
	// remaining wave needs more than even a completely freed head; only
	// independent preparation of the queued body can admit it.
	tailCharge := retainedBatchBytes(tail) + fifo
	if tailCharge <= retainedBatchBytes(head)+fifo {
		t.Fatal("fixture tail fits without preparation of the queued rows")
	}
	waittest.WaitFor(t, "the blocked sender's queue to make room for the final wave", func() bool {
		return poolBytes(t, hs)+tailCharge <= capacity
	})
	bridge.OutputRows(uint64(end), tail, 0) //nolint:gosec // end is a slice index
	gate.release()
	<-hs.requestRowsDrain()
	assertOrderedRowPayloads(t, live.rowFrames(), 0, rows)
	if err := hs.confirmRows(gate, "coord-1", ack); err != nil {
		t.Fatal(err)
	}
	hs.mu.Lock()
	delete(hs.subs, "coord-1")
	hs.mu.Unlock()
	replay := blockFirstRows(t, newRowsSink())
	const reader = proto.SubscriberID("22222222222222222222222222222222")
	rowsAttachReader(t, hs, reader, replay)
	<-replay.entered
	// An ACK can arrive while the writer still uses its replay snapshot.
	// The window gives up its rows, but the snapshot must stay charged.
	if err := hs.confirmRows(replay, reader, rt.DepartedRowCount()); err != nil {
		t.Fatal(err)
	}
	if got := poolBytes(t, hs); got == 0 {
		t.Fatal("full ACK refunded an in-flight replay")
	}
	replay.release()
	<-hs.requestRowsDrain()
	assertOrderedRowPayloads(t, replay.rowFrames(), ack, rows)
	replay.mu.Lock()
	defer replay.mu.Unlock()
	if len(replay.events) < 2 || replay.events[0] != "output-start" || replay.events[1] != "rows" || len(replay.outputStarts) != 1 || replay.outputStarts[0].FromRow != 0 {
		t.Fatalf("replacement reader did not get the original output mark before its rows: %v", replay.events)
	}
	if got := poolBytes(t, hs); got != 0 {
		t.Fatalf("ACKed replay left %d bytes charged after its final write", got)
	}
}

func TestACKAndStopWhileRowPreparationIsPending(t *testing.T) {
	gate := blockFirstRows(t, newRowsSink())
	hs, rt := stopTestSession(t, gate)
	bridge := &rowBridge{hs: hs}
	waves := &departureWaves{rowBridge: bridge}
	rt.SetRowStream(waves)
	rowsFeed(t, rt, 0, 28)
	rows := waves.rows
	if len(rows) < 4 {
		t.Fatalf("need at least four departed rows, got %d", len(rows))
	}
	bridge.OutputRows(0, rows[:1], 0)
	<-gate.entered
	first := poolBytes(t, hs)

	// Exercise the instant after the worker's running slot is reserved but
	// before its goroutine gets CPU. No production hook, wall-clock window,
	// or global scheduling change is needed to order ACK and close here.
	waittest.WaitFor(t, "the first preparation worker to become idle", func() bool {
		hs.rowMu.Lock()
		defer hs.rowMu.Unlock()
		if hs.packing.running {
			return false
		}
		hs.packing.running = true
		return true
	})
	resumeWorker := sync.OnceFunc(func() { go hs.packRows() })
	defer resumeWorker()
	body := rows[1:3]
	bodyCharge := retainedBatchBytes(body) + int64(unsafe.Sizeof(rowEmission{}))
	hs.rowMu.Lock()
	hs.rowBufferBytes = first + bodyCharge + hs.rowPool.markerReserve
	hs.rowMu.Unlock()
	bridge.OutputRows(1, body, 0)
	hs.mu.Lock()
	reader := hs.subscribersLocked()[0].id
	hs.mu.Unlock()
	for _, upTo := range []uint64{2, 3} {
		if err := hs.confirmRows(gate, reader, upTo); err != nil {
			t.Fatal(err)
		}
		if got := poolBytes(t, hs); got != first+bodyCharge {
			t.Fatalf("ACK %d while the send and preparation are pinned: charge %d, want %d", upTo, got, first+bodyCharge)
		}
	}
	bridge.OutputRows(3, rows[3:4], 0)
	if hs.rowBufferOverflows.Load() != 1 {
		t.Fatal("an ACK or an uncommitted saving admitted rows beyond the buffer")
	}

	stopped := make(chan struct{})
	go func() {
		hs.stop()
		close(stopped)
	}()
	waittest.WaitFor(t, "stop to close preparation", func() bool {
		hs.rowMu.Lock()
		defer hs.rowMu.Unlock()
		return hs.packing.closed
	})
	select {
	case <-stopped:
		t.Fatal("stop returned without joining preparation")
	default:
	}
	resumeWorker()
	<-stopped
	if got := hs.rowsIncomplete.Load(); got != 3 {
		t.Fatalf("shutdown losses = %d, want the overflow, the queued batch and the in-flight send", got)
	}
	if got := poolBytes(t, hs); got != first {
		t.Fatalf("abandoned queue and worker left %d bytes charged, want only the blocked send's %d", got, first)
	}
	gate.release()
	waittest.WaitFor(t, "the delayed sender to return the last charge", func() bool { return poolBytes(t, hs) == 0 })
	assertOrderedRowPayloads(t, gate.rowFrames(), 0, rows[:1])
}

func TestAbandonedDrainSendKeepsACKedRowsChargedUntilWriteReturns(t *testing.T) {
	gate := blockFirstRows(t, newRowsSink())
	hs := newBridgeOnlySession(t, gate)
	rows := []emulator.Row{textRow("row whose writer outlives its drain")}
	(&rowBridge{hs: hs}).OutputRows(0, rows, 0)
	hs.waitPacked(hs.rowQueue[0].hold)
	writeCharge := poolBytes(t, hs)
	if got := hs.reclaimRetainedPrefix(1); got != 1 {
		t.Fatalf("reclaimed prefix=%d, want 1", got)
	}

	// Unlike the pre-stop writer, a drain-time writer runs on a separate
	// goroutine. The pump gives up at the grace deadline; the goroutine
	// still owns the emission and its backing rows until the write returns.
	drained := hs.requestRowsDrain()
	go hs.serveRows()
	t.Cleanup(func() { close(hs.rowsDone) })
	<-gate.entered
	<-drained
	if got := poolBytes(t, hs); got != writeCharge || got == 0 {
		t.Fatalf("drained with %d bytes charged, want the unresolved write's %d", got, writeCharge)
	}
	gate.release()
	waittest.WaitFor(t, "the abandoned write to release its rows", func() bool { return poolBytes(t, hs) == 0 })
	assertOrderedRowPayloads(t, gate.rowFrames(), 0, rows)
}
