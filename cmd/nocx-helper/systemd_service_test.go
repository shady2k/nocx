package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/portsprobe"
)

func TestTheHelperServesSystemdThroughItsNamedOperations(t *testing.T) {
	seam, err := holdSSHClient(discardLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seam.release)
	c := standUpHelper(t, seam)
	params := proto.SystemdListUnitsParams{Format: "json"}
	t.Run("systemctl absent", func(t *testing.T) {
		// A missing program never started, so it has no process exit status.
		var output proto.ProbeExecResult
		err := c.Call(t.Context(), proto.ServiceSystemd, proto.OpSystemdListUnits, params, &output)
		var refusal *client.RefusalError
		if !errors.As(err, &refusal) || refusal.Code != proto.ErrCodeSystemdUtilityUnavailable {
			t.Fatalf("list-units: got %+v, %v, want %s", output, err, proto.ErrCodeSystemdUtilityUnavailable)
		}
	})
	t.Run("systemctl present", func(t *testing.T) {
		present := standUpHelperWithSystemd(t, seam, availableSystemctl{})
		var output proto.ProbeExecResult
		if err := present.Call(t.Context(), proto.ServiceSystemd, proto.OpSystemdListUnits, params, &output); err != nil {
			t.Fatal(err)
		}
		want := proto.ProbeExecResult{Stdout: []byte("[]\n")}
		if !reflect.DeepEqual(output, want) {
			t.Fatalf("list-units: got %+v, want %+v", output, want)
		}
	})
	for _, old := range []struct {
		service string
		op      string
		code    string
	}{
		{"services", "list", proto.ErrCodeUnknownService},
		{proto.ServiceSystemd, "exec", proto.ErrCodeUnknownOp},
	} {
		err := c.Call(t.Context(), old.service, old.op, params, nil)
		var refusal *client.RefusalError
		if !errors.As(err, &refusal) || refusal.Code != old.code {
			t.Fatalf("%s.%s: got %v, want %s", old.service, old.op, err, old.code)
		}
	}
}

type availableSystemctl struct{}

func (availableSystemctl) Run(_ context.Context, command portsprobe.Command) (*portsprobe.Result, error) {
	if command.Argv[0] != "systemctl" {
		return nil, portsprobe.ErrCommandAbsent
	}
	return &portsprobe.Result{Stdout: []byte("[]\n")}, nil
}
