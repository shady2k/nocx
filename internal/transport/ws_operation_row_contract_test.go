package transport

// The background row's wire contract (contracts/operation.row.schema.json):
// every variant the producer can send validates, a shape it cannot send is
// refused, and the real notification off the real socket is what is checked —
// a payload the test built proves the struct is well-formed, not that the
// server sends it (contracts/README.md).

import (
	"bytes"
	"testing"
	"time"
)

func TestOperationRow_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "operation.row.schema.json")
	row := sampleRow("row-one", 2, 20)
	for name, frame := range map[string][]byte{
		"started":  row.startedFrame(),
		"progress": row.progressFrame(),
		"ended":    operationRowEndedFrame("row-one"),
		// A stage whose progress is not measurable is a legitimate frame.
		"checking": OperationRow{OperationID: "row-two", Revision: 1, Kind: "install", Title: "Installing the helper on this host", Machine: "u@host", Stage: "checking"}.startedFrame(),
	} {
		t.Run(name, func(t *testing.T) {
			validateJSON(t, schema, frame, "operation.row "+name)
		})
	}
}

func TestOperationRow_ContractRefusesAShapeTheProducerCannotSend(t *testing.T) {
	schema := loadSchema(t, "operation.row.schema.json")
	for name, raw := range map[string]string{
		"unknown event":            `{"event":"ticked","operationId":"row-one"}`,
		"a path on the row":        `{"event":"started","operationId":"row-one","revision":1,"kind":"install","title":"Installing the helper on this host","machine":"u@host","stage":"copying","done":0,"total":1,"path":"/home/u/.nocx"}`,
		"ended carrying a stage":   `{"event":"ended","operationId":"row-one","stage":"copying"}`,
		"started with no revision": `{"event":"started","operationId":"row-one","kind":"install","title":"Installing the helper on this host","machine":"u@host","stage":"copying","done":0,"total":1}`,
		"a total below zero":       `{"event":"progress","operationId":"row-one","revision":2,"kind":"install","title":"Installing the helper on this host","machine":"u@host","stage":"copying","done":-1,"total":100}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateJSONErr(schema, []byte(raw)); err == nil {
				t.Fatalf("the contract accepted %s", raw)
			}
		})
	}
}

func TestOperationRow_OverTheWireConformsToContract(t *testing.T) {
	schema := loadSchema(t, "operation.row.schema.json")
	ws := newOperationRowEnv(t)
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })

	ws.operationRows.Started(sampleRow("row-one", 1, 10))
	started := readNotification(t, conn, "operation.row", 5*time.Second)
	validateJSON(t, schema, started, "operation.row started notification")
	// The install directory is the one thing a row must never carry, and a
	// test that only validates cannot see a value smuggled into a field that
	// accepts any string. The bytes are checked.
	if bytes.Contains(started, []byte("/.nocx")) || bytes.Contains(started, []byte("/home/")) {
		t.Fatalf("a path crossed the wire on the row: %s", started)
	}

	ws.operationRows.Progress(sampleRow("row-one", 2, 20))
	validateJSON(t, schema, readNotification(t, conn, "operation.row", 5*time.Second), "operation.row progress notification")

	ws.operationRows.Ended("row-one")
	validateJSON(t, schema, readNotification(t, conn, "operation.row", 5*time.Second), "operation.row ended notification")
}

// A row that no producer should ever send must not reach a socket even if the
// hub were handed one: the empty identity is refused at the table, which is
// the only field the transport itself decides.
func TestOperationRowsRefusesAnEmptyIdentity(t *testing.T) {
	ws := newOperationRowEnv(t)
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	ws.operationRows.Started(OperationRow{Revision: 1, Kind: "install"})
	ws.operationRows.Progress(OperationRow{Revision: 2, Kind: "install"})
	ws.operationRows.Ended("")
	awaitNoNotification(t, conn, "operation.row", 200*time.Millisecond)
}
