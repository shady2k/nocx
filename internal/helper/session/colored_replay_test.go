package session

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
)

// Exercise real emulator departures, a partial durable prefix inside a
// batch, and replay after the original reader disappears. Keep the original
// grids as an independent wire oracle, not a decode of the live frames.
func TestDenseColorReplayAfterPartialConfirmation(t *testing.T) {
	hs, rt, live := rowsBridgeSession(t, 80, 24)
	waves := &departureWaves{rowBridge: &rowBridge{hs: hs}}
	rt.SetRowStream(waves)
	for y := range 120 {
		var line strings.Builder
		for x := range 79 {
			fmt.Fprintf(&line, "\x1b[38;2;%d;%d;255;48;2;255;%d;%dme\u0301", x, y, 255-x, 255-y)
		}
		line.WriteString("\x1b[m\r\n")
		if err := rt.Ingest([]byte(line.String())); err != nil {
			t.Fatal(err)
		}
	}
	rows := waves.rows
	if len(rows) != 97 {
		t.Fatalf("got %d departures, want 97", len(rows))
	}
	waves.rowBridge.OutputRows(0, rows, 0)
	<-hs.requestRowsDrain()
	assertOrderedRowPayloads(t, live.rowFrames(), 0, rows)
	if held := poolBytes(t, hs); held <= 0 || held >= retainedBatchBytes(rows)/2 {
		t.Fatalf("unconfirmed color rows retained %d bytes, raw %d", held, retainedBatchBytes(rows))
	}
	const ack = 17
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
	if held := poolBytes(t, hs); held != 0 {
		t.Fatalf("full confirmation left %d bytes charged", held)
	}
}
