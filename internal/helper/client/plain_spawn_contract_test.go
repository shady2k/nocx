//go:build nocx_local_ssh

package client_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
)

type frameCapture struct{ decoder *proto.Decoder }

func (c frameCapture) Write(p []byte) (int, error) {
	return len(p), c.decoder.Feed(p)
}

func TestLocalPlainSSHSpawnRequestOverTheWireConformsToContract(t *testing.T) {
	bin := t.TempDir()
	if err := os.Symlink("/bin/true", filepath.Join(bin, "ssh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	requests := make(chan json.RawMessage, 1)
	decoder := proto.NewDecoder(func(ty proto.FrameType, _, _ uint32, payload []byte) {
		var req proto.Request
		if ty == proto.TypeRequest && json.Unmarshal(payload, &req) == nil &&
			req.Service == proto.ServiceSession && req.Op == proto.OpSpawn {
			requests <- req.Params
		}
	}, nil)
	c := hostedSessionsInspecting(t, func(in io.Reader) io.Reader {
		return io.TeeReader(in, frameCapture{decoder: decoder})
	})
	lines := uint64(1000)
	_, err := c.Spawn(t.Context(), proto.SpawnParams{
		Cols: 80, Rows: 24, ScrollbackLines: &lines,
		PlainSSH: &proto.PlainSSHLaunch{
			Alias: "work-alias", IdentityFile: "/test/key",
			HostKeyCheck: &proto.PlainSSHHostKeyCheck{Host: "work.example", User: "ops", Port: 2222},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	select {
	case raw = <-requests:
	default:
		t.Fatal("the helper never received the serialized spawn")
	}
	schema := loadHelperSchema(t, "session.spawn.params.schema.json")
	if err := validateHelperJSON(schema, raw); err != nil {
		t.Fatalf("spawn on the wire does not satisfy its contract: %v", err)
	}
	var request map[string]any
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"env", "argv", "command", "lifecycle", "agents"} {
		request[field] = map[string]string{}
		if err := validateHelperJSON(schema, mustMarshal(t, request)); err == nil {
			t.Errorf("plain spawn accepted %q", field)
		}
		delete(request, field)
	}
}
