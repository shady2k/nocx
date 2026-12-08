package serverpanel

import (
	"bufio"
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestBridgeDTOConformsToContract(t *testing.T) {
	schema, err := jsonschema.NewCompiler().Compile(filepath.Join("..", "..", "contracts", "serverpanel", "bridge.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range []any{
		helloReply{Op: bridgeOpHello, Version: bridgeVersion},
		replyFor(BridgeAnswer{Exit: 255, Stderr: "command failed"}),
		replyFor(BridgeAnswer{Failure: FailureCancelled}),
		replyFor(BridgeAnswer{Failure: FailureDeadline}),
		replyFor(BridgeAnswer{Failure: FailureDisconnected}),
		replyFor(BridgeAnswer{Failure: FailureDenied}),
		replyFor(BridgeAnswer{Failure: FailureUnsupported}),
		replyFor(BridgeAnswer{Failure: FailureTruncated}),
		replyFor(BridgeAnswer{Failure: FailureFailed}),
		replyFor(BridgeAnswer{Failure: Failure("unknown")}),
	} {
		var wire bytes.Buffer
		if err := writeFrame(bufio.NewWriter(&wire), frame); err != nil {
			t.Fatal(err)
		}
		var instance any
		if err := json.Unmarshal(wire.Bytes(), &instance); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(instance); err != nil {
			t.Fatalf("frame %s: %v", wire.Bytes(), err)
		}
	}
}
