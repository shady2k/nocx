package client_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/helper/systemd"
	"github.com/shady2k/nocx/internal/portsprobe"
)

func TestSystemdListUnitsDTOConformsToContract(t *testing.T) {
	params := loadHelperSchema(t, "systemd.list-units.params.schema.json")
	for _, format := range []string{"json", "plain"} {
		if err := validateHelperJSON(params, mustMarshal(t, proto.SystemdListUnitsParams{Format: format})); err != nil {
			t.Fatal(err)
		}
	}
	result := loadHelperSchema(t, "systemd.list-units.schema.json")
	if err := validateHelperJSON(result, mustMarshal(t, proto.ProbeExecResult{})); err != nil {
		t.Fatal(err)
	}
}

func TestSystemdListUnitsOverTheWireConformsToContract(t *testing.T) {
	c, _ := dialSystemdHelper(t, oneToolRunner{
		program: "systemctl",
		result:  &portsprobe.Result{ExitStatus: 1, Stdout: []byte("raw output"), Stderr: []byte("raw error")},
	})
	var raw json.RawMessage
	if err := c.Call(context.Background(), proto.ServiceSystemd, proto.OpSystemdListUnits,
		proto.SystemdListUnitsParams{Format: "json"}, &raw); err != nil {
		t.Fatal(err)
	}
	if err := validateHelperJSON(loadHelperSchema(t, "systemd.list-units.schema.json"), raw); err != nil {
		t.Fatal(err)
	}
	var got proto.ProbeExecResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.ExitStatus != 1 || string(got.Stdout) != "raw output" || string(got.Stderr) != "raw error" || got.Truncated {
		t.Fatalf("systemd answer = %+v", got)
	}
}

// dialSystemdHelper stands up one real helper with the systemd service on it
// and dials it with the real client.
func dialSystemdHelper(t *testing.T, runner portsprobe.Runner) (*client.Client, *frameRecorder) {
	t.Helper()
	helperEnd, coordEnd := net.Pipe()
	rec := &frameRecorder{w: helperEnd}
	h := host.New(helperEnd, rec, "testhash", "instance-1", slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.Register(systemd.New(runner))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = h.Serve(ctx) }()

	c, err := client.Dial(ctx, client.Config{
		Exec:        client.NewSocketConn(coordEnd),
		ExpectHash:  "testhash",
		SentinelTTL: 5 * time.Second,
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("client.Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, rec
}
