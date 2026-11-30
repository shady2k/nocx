package transport

// Behaviour of the background operation row: one row, one event per change,
// a snapshot once per socket, and a table that never leaves a row behind.
//
// The writes here go through the server's own table and are read off the real
// socket, which is the only place the contract's "the server sends it" claim
// can be tested (contracts/README.md). The shapes are validated in
// ws_operation_row_contract_test.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/transport/outbound"
)

// newOperationRowEnv starts a server with no client: a test subscribes the
// sockets it means to observe, and nothing else can fill a queue.
func newOperationRowEnv(t *testing.T) *WSServer {
	t.Helper()
	logger := log.NewSlogAdapter(nil)
	ws := NewWSServer(logger, newRegWithStub(logger))
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	return ws
}

func rowFrame(t *testing.T, params []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatalf("unmarshal operation.row: %v\nraw: %s", err, params)
	}
	return got
}

func assertRow(t *testing.T, params []byte, event, id string) map[string]any {
	t.Helper()
	got := rowFrame(t, params)
	if got["event"] != event {
		t.Fatalf("operation.row event = %v, want %s (%s)", got["event"], event, params)
	}
	if got["operationId"] != id {
		t.Fatalf("operation.row operationId = %v, want %s (%s)", got["operationId"], id, params)
	}
	return got
}

// sampleRow builds one row. done is explicit rather than derived from the
// revision: a uint64-to-int64 conversion on an unbounded counter is exactly
// what gosec's G115 refuses, and the pair the contract sees is the test's
// choice anyway, not a fact of the revision.
func sampleRow(id string, revision uint64, done int64) OperationRow {
	return OperationRow{
		OperationID: id,
		Revision:    revision,
		Kind:        "install",
		Title:       "Installing the helper on this host",
		Machine:     "dev@build-01",
		Stage:       "copying",
		Done:        done,
		Total:       100,
	}
}

func TestAnOperationRowIsStartedProgressedAndEndedOverTheWire(t *testing.T) {
	ws := newOperationRowEnv(t)
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })

	ws.operationRows.Started(sampleRow("row-one", 1, 10))
	started := assertRow(t, readNotification(t, conn, "operation.row", 5*time.Second), "started", "row-one")
	if started["kind"] != "install" || started["machine"] != "dev@build-01" || started["stage"] != "copying" {
		t.Fatalf("the started frame lost a field: %v", started)
	}

	ws.operationRows.Progress(sampleRow("row-one", 2, 20))
	progressed := assertRow(t, readNotification(t, conn, "operation.row", 5*time.Second), "progress", "row-one")
	if progressed["revision"] != float64(2) {
		t.Fatalf("the progress revision is %v, want 2", progressed["revision"])
	}

	ws.operationRows.Ended("row-one")
	ended := assertRow(t, readNotification(t, conn, "operation.row", 5*time.Second), "ended", "row-one")
	if len(ended) != 2 {
		t.Fatalf("the ended frame carries more than its identity: %v", ended)
	}
}

func TestAnUnknownOrStaleRowProgressIsNotDrawn(t *testing.T) {
	ws := newOperationRowEnv(t)
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })

	// No row was started: nothing may be drawn.
	ws.operationRows.Progress(sampleRow("ghost", 1, 10))

	ws.operationRows.Started(sampleRow("row-one", 3, 30))
	assertRow(t, readNotification(t, conn, "operation.row", 5*time.Second), "started", "row-one")
	// A frame no newer than the one held is stale.
	ws.operationRows.Progress(sampleRow("row-one", 2, 20))
	ws.operationRows.Progress(sampleRow("row-one", 3, 30))
	// The next frame the socket sees is the one that is genuinely newer.
	ws.operationRows.Progress(sampleRow("row-one", 4, 40))
	next := assertRow(t, readNotification(t, conn, "operation.row", 5*time.Second), "progress", "row-one")
	if next["revision"] != float64(4) {
		t.Fatalf("a stale progress frame was drawn: %v", next)
	}
}

func TestAReconnectReplaysTheLiveRowWithoutAProgressFrame(t *testing.T) {
	ws := newOperationRowEnv(t)
	first := connectWS(t, ws)
	ws.operationRows.Started(sampleRow("row-one", 1, 10))
	assertRow(t, readNotification(t, first, "operation.row", 5*time.Second), "started", "row-one")
	ws.operationRows.Progress(sampleRow("row-one", 2, 20))
	assertRow(t, readNotification(t, first, "operation.row", 5*time.Second), "progress", "row-one")
	if err := first.Close(); err != nil {
		t.Fatalf("close the first socket: %v", err)
	}

	// The install sends nothing more; the reconnect alone must bring the row.
	reconnected := connectWS(t, ws)
	t.Cleanup(func() { _ = reconnected.Close() })
	replayed := assertRow(t, readNotification(t, reconnected, "operation.row", 5*time.Second), "started", "row-one")
	if replayed["revision"] != float64(2) || replayed["done"] != float64(20) {
		t.Fatalf("the replayed row is not its current state: %v", replayed)
	}
}

func TestEverySocketIsReconciledOnceAndOneRowIsOneRow(t *testing.T) {
	ws := newOperationRowEnv(t)
	first := connectWS(t, ws)
	t.Cleanup(func() { _ = first.Close() })
	second := connectWS(t, ws)
	t.Cleanup(func() { _ = second.Close() })

	ws.operationRows.Started(sampleRow("row-one", 1, 10))
	assertRow(t, readNotification(t, first, "operation.row", 5*time.Second), "started", "row-one")
	assertRow(t, readNotification(t, second, "operation.row", 5*time.Second), "started", "row-one")

	// A socket that joins later sees the same ONE row, not a second attempt.
	third := connectWS(t, ws)
	t.Cleanup(func() { _ = third.Close() })
	replay := assertRow(t, readNotification(t, third, "operation.row", 5*time.Second), "started", "row-one")
	if replay["operationId"] != "row-one" {
		t.Fatalf("a third socket was told about a different attempt: %v", replay)
	}
}

func TestALargeSnapshotIsDeliveredOneRowAtATime(t *testing.T) {
	ws := newOperationRowEnv(t)
	// More rows than the reserved queue's depth: enqueueing a whole snapshot
	// at once would close the connection, so delivery is proven by all of them
	// arriving, in order, on one socket.
	const rows = 100
	for i := 0; i < rows; i++ {
		ws.operationRows.Started(sampleRow(fmt.Sprintf("row-%03d", i), 1, 10))
	}

	snapshot := connectWS(t, ws)
	t.Cleanup(func() { _ = snapshot.Close() })
	for i := 0; i < rows; i++ {
		want := fmt.Sprintf("row-%03d", i)
		got := assertRow(t, readNotification(t, snapshot, "operation.row", 10*time.Second), "started", want)
		if got["operationId"] != want {
			t.Fatalf("snapshot order broke at %d: got %v, want %s", i, got["operationId"], want)
		}
	}
	// And a frame published after the snapshot is not lost.
	ws.operationRows.Started(sampleRow("row-after", 1, 10))
	assertRow(t, readNotification(t, snapshot, "operation.row", 10*time.Second), "started", "row-after")
}

func TestAnEndedRowIsNotReplayedAndNoRowStaysBehind(t *testing.T) {
	ws := newOperationRowEnv(t)
	reader := connectWS(t, ws)
	t.Cleanup(func() { _ = reader.Close() })

	ws.operationRows.Started(sampleRow("row-one", 1, 10))
	assertRow(t, readNotification(t, reader, "operation.row", 5*time.Second), "started", "row-one")
	ws.operationRows.Ended("row-one")
	assertRow(t, readNotification(t, reader, "operation.row", 5*time.Second), "ended", "row-one")

	// Replay AND end race, in the order the table decides: the row ended
	// before the socket registered, so its snapshot is empty.
	late := connectWS(t, ws)
	t.Cleanup(func() { _ = late.Close() })
	awaitNoNotification(t, late, "operation.row", 200*time.Millisecond)

	// The other order: a live row replayed, then ended — and a third socket
	// after that sees nothing, so no row was left behind.
	ws.operationRows.Started(sampleRow("row-two", 1, 10))
	replay := connectWS(t, ws)
	t.Cleanup(func() { _ = replay.Close() })
	assertRow(t, readNotification(t, replay, "operation.row", 5*time.Second), "started", "row-two")
	assertRow(t, readNotification(t, reader, "operation.row", 5*time.Second), "started", "row-two")
	ws.operationRows.Ended("row-two")
	assertRow(t, readNotification(t, replay, "operation.row", 5*time.Second), "ended", "row-two")
	assertRow(t, readNotification(t, reader, "operation.row", 5*time.Second), "ended", "row-two")

	after := connectWS(t, ws)
	t.Cleanup(func() { _ = after.Close() })
	awaitNoNotification(t, after, "operation.row", 200*time.Millisecond)
}

// TestARowSnapshotNeverBlocksTheInstaller is the shape the rule asks for: the
// snapshot is delivered on its own goroutine, one frame at a time, and the
// party publishing a row — the install — never waits for a socket write. A
// stuck renderer can cost its own connection, never the copy.
func TestARowSnapshotNeverBlocksTheInstaller(t *testing.T) {
	rows := NewOperationRows()
	sock := &blockingSocket{writeStarted: make(chan struct{}), released: make(chan struct{})}
	wc := &wsConn{out: outbound.New(sock, outbound.Config{})}
	t.Cleanup(func() {
		close(sock.released)
		wc.out.Close()
	})

	rows.Started(sampleRow("row-one", 1, 10))
	rows.subscribe(wc)
	select {
	case <-sock.writeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the snapshot never reached the socket write")
	}

	// The snapshot's first frame is held in the socket write above. Everything
	// the install does now must return without waiting for it.
	done := make(chan struct{})
	go func() {
		rows.Started(sampleRow("row-two", 1, 10))
		rows.Progress(sampleRow("row-two", 2, 20))
		rows.Ended("row-two")
		rows.Ended("row-one")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a blocked socket write blocked the publisher")
	}
}

// awaitNoNotification is the negative of readNotification: it waits out the
// window and fails if the method arrives. It is used only where the claim IS
// "nothing is sent" — the window is the test's bound on that claim, and no
// positive assertion depends on it.
func awaitNoNotification(t *testing.T, conn *websocket.Conn, method string, d time.Duration) {
	t.Helper()
	if params, err := awaitNotification(conn, method, d); err == nil {
		t.Fatalf("unexpected %s notification: %s", method, params)
	}
}
