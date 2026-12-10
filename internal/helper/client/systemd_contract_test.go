package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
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

func TestSystemdDetailsOverTheWireConformToContract(t *testing.T) {
	for _, tc := range []struct {
		op, program string
		params      any
	}{
		{proto.OpSystemdStatus, "systemctl", proto.SystemdUnitParams{Unit: "sshd.service"}},
		{proto.OpSystemdJournal, "journalctl", proto.SystemdUnitParams{Unit: "sshd.service"}},
		{proto.OpSystemdUptime, "cat", struct{}{}},
	} {
		t.Run(tc.op, func(t *testing.T) {
			prefix := "systemd." + tc.op
			params := loadHelperSchema(t, prefix+".params.schema.json")
			if err := validateHelperJSON(params, mustMarshal(t, tc.params)); err != nil {
				t.Fatal(err)
			}
			c, _ := dialSystemdHelper(t, oneToolRunner{
				program: tc.program,
				result:  &portsprobe.Result{ExitStatus: 1, Stderr: []byte("read refused by host")},
			})
			var raw json.RawMessage
			if err := c.Call(t.Context(), proto.ServiceSystemd, tc.op, tc.params, &raw); err != nil {
				t.Fatal(err)
			}
			if err := validateHelperJSON(loadHelperSchema(t, prefix+".schema.json"), raw); err != nil {
				t.Fatal(err)
			}
			var got proto.ProbeExecResult
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.ExitStatus != 1 || string(got.Stderr) != "read refused by host" {
				t.Fatalf("helper answer = %+v", got)
			}
		})
	}
}

func TestSystemdUnitCannotBeAnOption(t *testing.T) {
	c, _ := dialSystemdHelper(t, oneToolRunner{program: "systemctl", result: &portsprobe.Result{}})
	var got proto.ProbeExecResult
	err := c.Call(t.Context(), proto.ServiceSystemd, proto.OpSystemdStatus, proto.SystemdUnitParams{Unit: "--help.service"}, &got)
	var refusal *client.RefusalError
	if !errors.As(err, &refusal) || refusal.Code != proto.ErrCodeBadParams {
		t.Fatalf("invalid unit answered %+v, %v, want bad params", got, err)
	}
}

func TestSystemdJournalCapturesLargeResponsesWithinTheHelperFrame(t *testing.T) {
	dir := t.TempDir()
	journal := "#!/bin/sh\nhead -c \"$NOCX_TEST_JOURNAL_BYTES\" /dev/zero\nhead -c \"$NOCX_TEST_JOURNAL_BYTES\" /dev/zero >&2\n"
	if err := os.WriteFile(filepath.Join(dir, "journalctl"), []byte(journal), 0o700); err != nil { //nolint:gosec // test-only executable in a private directory
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name      string
		size      int
		truncated bool
	}{
		{"fits", proto.SystemdJournalOutputCap, false},
		{"exceeds_limit", proto.SystemdJournalOutputCap + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NOCX_TEST_JOURNAL_BYTES", strconv.Itoa(tc.size))
			c, _ := dialSystemdHelper(t, portsprobe.NewExecRunner())
			var got proto.ProbeExecResult
			params := proto.SystemdUnitParams{Unit: "postgresql@16.service"}
			if err := c.Call(t.Context(), proto.ServiceSystemd, proto.OpSystemdJournal, params, &got); err != nil {
				t.Fatal(err)
			}
			if got.Truncated != tc.truncated || len(got.Stdout) != proto.SystemdJournalOutputCap {
				t.Fatalf("journal stdout length = %d, truncated = %t", len(got.Stdout), got.Truncated)
			}
			if !tc.truncated && (got.ExitStatus != 0 || len(got.Stderr) != tc.size) {
				t.Fatalf("journal stderr length = %d, exit = %d", len(got.Stderr), got.ExitStatus)
			}
		})
	}
}

func TestSystemdMissingProgramIsDistinctFromProcessExit(t *testing.T) {
	params := proto.SystemdUnitParams{Unit: "sshd.service"}
	missing, _ := dialSystemdHelper(t, oneToolRunner{program: "other"})
	var got proto.ProbeExecResult
	err := missing.Call(t.Context(), proto.ServiceSystemd, proto.OpSystemdJournal, params, &got)
	var refusal *client.RefusalError
	if !errors.As(err, &refusal) || refusal.Code != proto.ErrCodeSystemdUtilityUnavailable {
		t.Fatalf("missing journalctl answered %+v, %v", got, err)
	}
	present, _ := dialSystemdHelper(t, oneToolRunner{
		program: "journalctl",
		result:  &portsprobe.Result{ExitStatus: 127},
	})
	if err := present.Call(t.Context(), proto.ServiceSystemd, proto.OpSystemdJournal, params, &got); err != nil || got.ExitStatus != 127 {
		t.Fatalf("process exit answered %+v, %v", got, err)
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
