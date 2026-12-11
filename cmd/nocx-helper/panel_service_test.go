package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestPanelHelperExecReportsOutputAndExitIndependently(t *testing.T) {
	c := panelTestClient(t)
	var result proto.PanelExecResult
	params := proto.PanelExecParams{
		Line: "cat && printf stderr >&2 && exit 7", Stdin: []byte("stdin"),
	}
	var raw json.RawMessage
	if err := c.CallCancellableRead(t.Context(), proto.ServicePanel, proto.OpPanelExec, params, &raw); err != nil {
		t.Fatal(err)
	}
	schema, err := jsonschema.NewCompiler().Compile(filepath.Join("..", "..", "contracts", "helper", "panel.exec.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wire any
	if decodeErr := json.Unmarshal(raw, &wire); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if validationErr := schema.Validate(wire); validationErr != nil {
		t.Fatalf("panel.exec wire response %s: %v", raw, validationErr)
	}
	err = json.Unmarshal(raw, &result)
	if err != nil || string(result.Stdout) != "stdin" || string(result.Stderr) != "stderr" || result.Exit != 7 {
		t.Fatalf("panel.exec = %+v, %v", result, err)
	}
	params = proto.PanelExecParams{Argv: []string{"printf", "%s", "$HOME; false"}}
	err = c.CallCancellableRead(t.Context(), proto.ServicePanel, proto.OpPanelExec, params, &result)
	if err != nil || string(result.Stdout) != "$HOME; false" || result.Exit != 0 {
		t.Fatalf("panel.exec argv = %+v, %v", result, err)
	}
	for _, params := range []any{
		proto.PanelExecParams{Line: "exit 0", Argv: []string{"true"}},
		map[string]string{"line": "exit 0", "principal": "server-panel"},
	} {
		err = c.CallCancellableRead(t.Context(), proto.ServicePanel, proto.OpPanelExec, params, &result)
		var refusal *client.RefusalError
		if !errors.As(err, &refusal) || refusal.Code != proto.ErrCodeBadParams {
			t.Fatalf("malformed request got %v", err)
		}
	}
}

func TestPanelHelperCancelsAnExecutingCommand(t *testing.T) {
	c := panelTestClient(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := filepath.Join(t.TempDir(), "started")
	result := make(chan error, 1)
	go func() {
		result <- c.CallCancellableRead(ctx, proto.ServicePanel, proto.OpPanelExec,
			proto.PanelExecParams{Argv: []string{"/bin/sh", "-c", "touch -- \"$1\"; exec sleep 600", "sh", started}}, nil)
	}()
	waittest.WaitFor(t, "command startup", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
}

func TestPanelHelperFollowsAndCancelsAFile(t *testing.T) {
	c := panelTestClient(t)
	file := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(file, []byte("first log line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got strings.Builder
	_, err := c.OpenPanelStream(ctx, proto.PanelStreamParams{Kind: "logs.follow", Source: "file", Target: file}, func(p []byte) bool {
		got.Write(p)
		return !strings.Contains(got.String(), "first log line\n")
	})
	if !errors.Is(err, context.Canceled) || got.String() != "first log line\n" {
		t.Fatalf("file follow: %q, %v", got.String(), err)
	}
}

func TestPanelHelperStreamsLinuxMonitorSnapshot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the helper collector reads Linux procfs")
	}
	c := panelTestClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var output strings.Builder
	_, err := c.OpenPanelStream(ctx, proto.PanelStreamParams{Kind: "monitor.sample"}, func(p []byte) bool {
		output.Write(p)
		return !strings.Contains(output.String(), "@@end\n")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("monitor cancellation = %v", err)
	}
	for _, section := range []string{"@@stat\ncpu", "@@meminfo\nMemTotal:", "@@netdev\n", "@@end\n"} {
		if !strings.Contains(output.String(), section) {
			t.Errorf("monitor did not send %q", section)
		}
	}
}

func panelTestClient(t *testing.T) *client.Client {
	t.Helper()
	seam, err := holdSSHClient(discardLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seam.release)
	return standUpHelper(t, seam)
}
