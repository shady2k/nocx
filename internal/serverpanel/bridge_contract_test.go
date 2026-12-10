package serverpanel

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestExecReplyPreservesBytes(t *testing.T) {
	t.Parallel()
	raw := []byte{0xff, 0, 0x80}
	wire, err := json.Marshal(replyFor(7, BridgeAnswer{Stdout: raw}))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		ID     uint32 `json:"id"`
		Stdout string `json:"stdout"`
	}
	if err := json.Unmarshal(wire, &result); err != nil {
		t.Fatal(err)
	}
	if result.ID != 7 || result.Stdout != base64.StdEncoding.EncodeToString(raw) {
		t.Fatalf("exec reply = %s, want request 7 and bytes %x", wire, raw)
	}
}

func TestExecRefusesOperationsBeforeDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		module string
		action string
		args   string
		want   Failure
	}{
		{"files", "systemd.status", `{"unit":"ssh.service"}`, FailureUnsupported},
		{ModuleServices, "systemd.status", `{"unit":"--help.service"}`, FailureUnsupported},
		{ModuleServices, "systemd.status", `{"unit":"ssh.service","argv":["sh"]}`, FailureUnsupported},
		{ModuleServices, "systemd.status", `{"unit":"ssh.service","unit":"other.service"}`, FailureUnsupported},
		{ModuleServices, "systemd.act", `{"unit":"ssh.service","action":"restart"}`, FailureDenied},
	} {
		got := runBridgeCommand(t.Context(), nil, tc.module, execFrame{Action: tc.action, Args: []byte(tc.args)})
		if got.Failure != tc.want {
			t.Errorf("%s %s %s = %q, want %q", tc.module, tc.action, tc.args, got.Failure, tc.want)
		}
	}
}

func TestBridgeDTOConformsToContract(t *testing.T) {
	schema, err := jsonschema.NewCompiler().Compile(filepath.Join("..", "..", "contracts", "serverpanel", "bridge.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range []any{
		helloReply{Op: bridgeOpHello, Version: bridgeVersion, HostKind: "ssh"},
		replyFor(1, BridgeAnswer{Exit: 255, Stderr: []byte("command failed")}),
		replyFor(1, BridgeAnswer{Failure: FailureCancelled}),
		replyFor(1, BridgeAnswer{Failure: FailureDisconnected}),
		replyFor(1, BridgeAnswer{Failure: FailureDenied}),
		replyFor(1, BridgeAnswer{Failure: FailureUnsupported}),
		replyFor(1, BridgeAnswer{Failure: FailureTruncated}),
		replyFor(1, BridgeAnswer{Failure: FailureFailed}),
		replyFor(1, BridgeAnswer{Failure: Failure("unknown")}),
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
