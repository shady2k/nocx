package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRPCFrameValidatesEnvelopeAndCorrelatesIDs(t *testing.T) {
	valid := []struct {
		name      string
		line      string
		kind      rpcKind
		key       string
		display   string
		method    string
		wantError bool
	}{
		{name: "result response", line: `{"jsonrpc":"2.0","id":"a","result":{"x":1}}`, kind: rpcResponse, key: "s:a", display: "a"},
		{name: "error response", line: `{"jsonrpc":"2.0","id":7,"error":{"code":-1,"message":"bad"}}`, kind: rpcResponse, key: "n:7", display: "7", wantError: true},
		{name: "notification", line: `{"jsonrpc":"2.0","method":"thread/started","params":{}}`, kind: rpcNotification, method: "thread/started"},
		{name: "server request", line: `{"jsonrpc":"2.0","id":"srv-1","method":"mcpServer/elicitation/request","params":{}}`, kind: rpcServerRequest, key: "s:srv-1", display: "srv-1", method: "mcpServer/elicitation/request"},
		{name: "null result is valid", line: `{"jsonrpc":"2.0","id":"n","result":null}`, kind: rpcResponse, key: "s:n", display: "n"},
		{name: "codex 0.180.0 omits version", line: `{"id":"codex","result":{}}`, kind: rpcResponse, key: "s:codex", display: "codex"},
	}
	for _, test := range valid {
		t.Run(test.name, func(t *testing.T) {
			frame, err := parseRPCFrame([]byte(test.line))
			if err != nil {
				t.Fatalf("parseRPCFrame: %v", err)
			}
			if frame.Kind != test.kind || frame.IDKey != test.key || frame.IDDisplay != test.display || frame.Method != test.method {
				t.Fatalf("frame = %+v", frame)
			}
			if (len(frame.Error) > 0) != test.wantError {
				t.Fatalf("error presence = %v, want %v (%s)", len(frame.Error) > 0, test.wantError, frame.Error)
			}
		})
	}

	invalid := []string{
		`{}`,
		`[]`,
		`null`,
		`{"jsonrpc":"1.0","id":"a","result":{}}`,
		`{"jsonrpc":"2.0","id":"a"}`,
		`{"jsonrpc":"2.0","id":"a","result":{},"error":{"code":1,"message":"no"}}`,
		`{"jsonrpc":"2.0","result":{}}`,
		`{"jsonrpc":"2.0","id":null,"result":{}}`,
		`{"jsonrpc":"2.0","id":true,"result":{}}`,
		`{"jsonrpc":"2.0","id":"a","error":"not an object"}`,
		`{"jsonrpc":"2.0","id":"a","error":{"message":"no code"}}`,
		`{"jsonrpc":"2.0","id":"a","error":{"code":1}}`,
		`{"jsonrpc":"2.0","id":"a","method":""}`,
		`{"jsonrpc":"2.0","id":"a","method":"m","result":{}}`,
		`{"jsonrpc":"2.0","method":"m","error":{"code":1,"message":"x"}}`,
	}
	for _, line := range invalid {
		if frame, err := parseRPCFrame([]byte(line)); err == nil {
			t.Fatalf("parseRPCFrame(%s) = %+v, want error", line, frame)
		}
	}
}

func TestRPCPeerWritesOneEnvelopeAndHandlesServerRequests(t *testing.T) {
	var stdin bytes.Buffer
	frames := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"turn/started","params":{"turn":{"id":"t1"}}}`,
		`{"jsonrpc":"2.0","id":"srv","method":"item/tool/requestUserInput","params":{}}`,
		`{"jsonrpc":"2.0","id":"want","result":{"ok":true}}`,
	}, "\n")
	scanner := bufio.NewScanner(strings.NewReader(frames))
	peer := newRPCPeer(&stdin, scanner)
	raw, err := rpcRequest("want", "model/list", map[string]any{"includeHidden": false})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(raw, []byte("\n")) || !strings.Contains(string(raw), `"jsonrpc":"2.0"`) || !strings.Contains(string(raw), `"id":"want"`) {
		t.Fatalf("request frame = %s", raw)
	}
	key := rpcKeyForString("want")
	peer.pending[key] = true
	result, err := peer.waitResponse(key, "want", func() string { return "stderr" })
	if err != nil {
		t.Fatalf("waitResponse: %v", err)
	}
	if string(result) != `{"ok":true}` {
		t.Fatalf("result = %s", result)
	}
	reply := strings.TrimSpace(stdin.String())
	frame, err := parseRPCFrame([]byte(reply))
	if err != nil {
		t.Fatalf("refusal reply %q: %v", reply, err)
	}
	if frame.Kind != rpcResponse || frame.IDDisplay != "srv" || !strings.Contains(string(frame.Error), "-32601") {
		t.Fatalf("refusal reply = %+v (%s)", frame, reply)
	}
}

func TestRPCPeerRejectsUnmatchedOrIncompleteResponse(t *testing.T) {
	for _, frames := range []string{
		`{"jsonrpc":"2.0","id":"other","result":{}}`,
		`{"jsonrpc":"2.0","id":"want"}`,
		`{"jsonrpc":"1.0","id":"want","result":{}}`,
		`{"jsonrpc":"2.0","id":"want","error":{"code":-1,"message":"bad"}}`,
	} {
		var stdin bytes.Buffer
		peer := newRPCPeer(&stdin, bufio.NewScanner(strings.NewReader(frames)))
		peer.pending[rpcKeyForString("want")] = true
		if _, err := peer.waitResponse(rpcKeyForString("want"), "want", func() string { return "stderr" }); err == nil {
			t.Fatalf("waitResponse(%s) succeeded, want error", frames)
		}
	}
}

func TestCodecDecodeRejectsInvalidEnvelopeVersionAndShape(t *testing.T) {
	c := &codec{openTools: map[string]string{}, deltaSeen: map[string]bool{}}
	for _, line := range []string{
		`{"jsonrpc":"1.0","id":"1","result":{}}`,
		`{"jsonrpc":"2.0","id":"1"}`,
		`{"jsonrpc":"2.0","id":"1","result":{},"error":{"code":1,"message":"both"}}`,
	} {
		if _, err := c.Decode([]byte(line)); err == nil {
			t.Fatalf("Decode(%s) succeeded, want error", line)
		}
	}
	decoded, err := c.Decode([]byte(`{"jsonrpc":"2.0","id":"1","result":{"model":"gpt-6.3-astra"}}`))
	if err != nil {
		t.Fatalf("Decode valid response: %v", err)
	}
	if decoded.Response == nil || decoded.Response.ID != "1" || decoded.Response.Error != "" {
		t.Fatalf("decoded response = %+v", decoded.Response)
	}
	var payload map[string]any
	raw, _ := json.Marshal(decoded.Response.Payload)
	if err = json.Unmarshal(raw, &payload); err != nil || payload["model"] != "gpt-6.3-astra" {
		t.Fatalf("payload = %#v err=%v", decoded.Response.Payload, err)
	}
}
