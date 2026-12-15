package transport

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
)

type visibilitySink chan bool

func (sink visibilitySink) SetScreenVisible(_ context.Context, _ string, visible bool) error {
	sink <- visible
	return nil
}

func TestSessionVisibility_DTOConformsToContract(t *testing.T) {
	validateJSON(t, loadSchema(t, "session.visibility.schema.json"), mustMarshal(visibilityResult{}), "visibility")
}

func TestSessionVisibility_OverTheWireConformsToContract(t *testing.T) {
	ctx, logger := logtest.New(t)
	sink := make(visibilitySink, 3)
	ws := NewWSServer(logger, newRegWithStub(logger), WithScreenVisibility(sink))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Stop(context.Background()) }()
	owner, other := connectWS(t, ws), connectWS(t, ws)
	defer func() { _ = owner.Close(); _ = other.Close() }()
	sid := openSessionOnConn(t, ws, owner, 1)
	for i, visible := range []bool{false, true, true} {
		conn := owner
		if i == 1 {
			conn = other
		}
		sendControl(t, conn, "session.visibility", map[string]any{"sessionId": sid, "visible": visible}, i+2)
		result := resultOf(t, readResponseFor(t, conn, i+2, wantWithin))
		validateJSON(t, loadSchema(t, "session.visibility.schema.json"), result, "session.visibility")
		if string(result) != string(mustMarshal(visibilityResult{Applied: conn == owner})) {
			t.Fatalf("report %d: %s", i, result)
		}
	}
	if len(sink) != 2 || <-sink || !<-sink {
		t.Fatal("only the subscriber's hide and reveal should reach the helper")
	}
}
