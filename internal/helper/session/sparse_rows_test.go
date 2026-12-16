package session

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
)

// One PTY read can contain thousands of lines. Splitting the input here
// would let the packer run between admissions and hide the failure.
func TestWideTerminalRecordsOneBurstOfShortLines(t *testing.T) {
	const cols, height = 278, 75
	hs, rt, live := rowsBridgeSession(t, cols, height)
	waves := &departureWaves{rowBridge: &rowBridge{hs: hs}}
	rt.SetRowStream(waves)
	var input strings.Builder
	input.WriteString("\r\n\x1b[31m界e\u0301\x1b[m \x1b[44m\x1b[3X\x1b[m\r\n")
	input.WriteString(strings.Repeat("x", cols+3) + "\r\n")
	for i := range 4000 {
		fmt.Fprintf(&input, "%d\r\n", i)
	}
	if input.Len() > pageSize {
		t.Fatalf("input exceeds one helper read: %d", input.Len())
	}
	if err := rt.Ingest([]byte(input.String())); err != nil {
		t.Fatal(err)
	}
	rows := waves.rows
	if len(rows) < 3900 || retainedBatchBytes(rows) <= DefaultRowBufferBytes {
		t.Fatalf("expected a burst larger than the default pool, got %d rows", len(rows))
	}
	waves.rowBridge.OutputRows(0, rows, 0)
	<-hs.requestRowsDrain()
	if hs.rowBufferOverflows.Load() != 0 {
		t.Fatal("a single read of short lines ended the command incomplete")
	}
	assertOrderedRowPayloads(t, live.rowFrames(), 0, rows)
	const ack = 1
	if err := hs.confirmRows(live, "coord-1", ack); err != nil {
		t.Fatal(err)
	}
	hs.mu.Lock()
	delete(hs.subs, "coord-1")
	hs.mu.Unlock()
	replay := newRowsSink()
	const reader = proto.SubscriberID("22222222222222222222222222222222")
	rowsAttachReader(t, hs, reader, replay)
	replay.waitFor(1, 0, 0)
	<-hs.requestRowsDrain()
	assertOrderedRowPayloads(t, replay.rowFrames(), ack, rows)
	if err := hs.confirmRows(replay, reader, rt.DepartedRowCount()); err != nil {
		t.Fatal(err)
	}
	if got := poolBytes(t, hs); got != 0 {
		t.Fatalf("full ACK left %d bytes charged", got)
	}
}
