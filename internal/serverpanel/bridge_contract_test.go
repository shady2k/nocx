package serverpanel

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/shady2k/nocx/internal/helper/proto"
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

func TestExecValidatesTheExactInvocationBeforeDispatch(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{}`, `{"argv":[]}`, `{"argv":["","x"]}`, `{"argv":["x", null]}`,
		`{"argv":["x"],"line":"y"}`, `{"line":""}`, `{"line":"x","line":"y"}`,
		`{"line":"x","asRoot":true}`, `{"line":"x\u0000y"}`, `{"line":"x","stdin":"!"}`,
	} {
		if got := runBridgeCommand(t.Context(), nil, execFrame{Args: []byte(raw)}); got.Failure != FailureUnsupported {
			t.Errorf("%s = %q, want %q", raw, got.Failure, FailureUnsupported)
		}
	}
	req, valid := decodeExec([]byte(`{"line":"printf hello","stdin":"eA=="}`))
	if !valid || req.Line != "printf hello" || string(req.Stdin) != "x" || len(req.Argv) != 0 {
		t.Fatalf("line invocation = %+v, %t", req, valid)
	}
}

func TestPrivilegedExecDecodesOnlyAnAllowedLiteralInvocation(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"line":"systemctl restart demo.service","privilege":"systemd-unit"}`,
		`{"argv":["systemctl","restart","demo.service"],"privilege":"unknown"}`,
		`{"argv":["systemctl","restart","demo.service"],"privilege":""}`,
		`{"argv":["systemctl","restart","demo.service"],"privilege":null}`,
		`{"argv":["systemctl","restart","demo.service"],"privilege":"systemd-unit","sudo":{"operationId":"foreign","attempt":"foreign"}}`,
		`{"argv":["systemctl","restart","demo.service"],"privilege":"systemd-unit","privilege":"systemd-unit"}`,
		`{"argv":["systemctl","restart","--help"],"privilege":"systemd-unit"}`,
		`{"argv":["systemctl","restart","demo.service"],"privilege":"systemd-unit","stdin":"eA=="}`,
		`{"argv":["crontab","-u","root","-"],"privilege":"systemd-unit"}`,
		`{"argv":["sh","-c","crontab -u root -"],"privilege":"root-crontab"}`,
	} {
		if _, valid := decodeExec([]byte(raw)); valid {
			t.Errorf("accepted invalid privileged exec %s", raw)
		}
	}
	raw := []byte(`{"argv":["crontab","-u","root","-"],"privilege":"root-crontab","stdin":"eA=="}`)
	req, valid := decodeExec(raw)
	if !valid || req.Privilege != proto.PanelRootCrontab || string(req.Stdin) != "x" {
		t.Fatalf("privileged exec = %+v, valid = %v", req, valid)
	}
	wire, err := json.Marshal(execFrame{Op: bridgeOpExec, ID: 7, Args: raw})
	if err != nil {
		t.Fatal(err)
	}
	var frame any
	if err := json.Unmarshal(wire, &frame); err != nil {
		t.Fatal(err)
	}
	if err := BridgeSchemaForTest(t).Validate(frame); err != nil {
		t.Fatalf("privileged exec frame breaks the bridge contract: %v", err)
	}
}

func TestBridgeDTOConformsToContract(t *testing.T) {
	schema := BridgeSchemaForTest(t)
	for _, frame := range []any{
		helloReply{Op: bridgeOpHello, Version: bridgeVersion, HostKind: "ssh"},
		replyFor(1, BridgeAnswer{Exit: 255, Stderr: []byte("command failed")}),
		replyFor(1, BridgeAnswer{Failure: FailureCancelled}),
		replyFor(1, BridgeAnswer{Failure: FailureDisconnected}),
		replyFor(1, BridgeAnswer{Failure: FailureDenied}),
		replyFor(1, BridgeAnswer{Failure: FailureUnsupported}),
		replyFor(1, BridgeAnswer{Failure: FailureTruncated}),
		replyFor(1, BridgeAnswer{Failure: FailureFailed}),
		replyFor(1, BridgeAnswer{Failure: FailureUtilityUnavailable}),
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

func TestJournalStreamTargetsConformToContract(t *testing.T) {
	t.Parallel()
	schema := BridgeSchemaForTest(t)
	for _, tc := range []struct {
		target string
		valid  bool
	}{
		{"postgresql@16.service", true},
		{"getty@tty1.service", true},
		{"getty\x00.service", false},
	} {
		frame := map[string]any{
			"op": "stream.open", "id": float64(1), "kind": "logs.follow",
			"args": map[string]any{"kind": "journal", "target": tc.target, "asRoot": false},
		}
		if err := schema.Validate(frame); (err == nil) != tc.valid {
			t.Errorf("journal target %q (want valid = %t): %v", tc.target, tc.valid, err)
		}
	}
}

// BridgeSchemaForTest loads the canonical schema for both DTO and socket tests.
func BridgeSchemaForTest(t *testing.T) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.UseRegexpEngine(func(pattern string) (jsonschema.Regexp, error) {
		// JSON Schema's ECMA-262 NUL escape is written as \x00 in Go.
		return regexp.Compile(strings.ReplaceAll(pattern, `\u0000`, `\x00`))
	})
	schema, err := compiler.Compile(filepath.Join("..", "..", "contracts", "serverpanel", "bridge.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestFileMutations_DTOConformsToContract(t *testing.T) {
	schema := BridgeSchemaForTest(t)
	for _, tc := range []struct {
		op   string
		args any
	}{
		{"file.mkdir", mkdirArgs{Path: "/parent/folder"}},
		{"file.rename", renameArgs{From: "/parent/source", To: "/parent/destination"}},
	} {
		t.Run(tc.op, func(t *testing.T) {
			args, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			for _, dto := range []any{
				fileCall{Op: tc.op, ID: 1, Args: args},
				fileReply{Op: tc.op, ID: 1, Value: true},
				fileReply{Op: tc.op, ID: 1, Error: FailureDenied},
			} {
				wire, err := json.Marshal(dto)
				if err != nil {
					t.Fatal(err)
				}
				var instance any
				if err := json.Unmarshal(wire, &instance); err != nil {
					t.Fatal(err)
				}
				if err := schema.Validate(instance); err != nil {
					t.Fatalf("%s: %v", wire, err)
				}
			}
		})
	}
}
