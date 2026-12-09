package main

import (
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestTheHelperServesSystemdThroughOneOperation(t *testing.T) {
	seam, err := holdSSHClient(discardLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seam.release)
	c := standUpHelper(t, seam)
	var output proto.ProbeExecResult
	params := proto.SystemdListUnitsParams{Format: "json"}
	if err := c.Call(t.Context(), proto.ServiceSystemd, proto.OpSystemdListUnits, params, &output); err != nil {
		t.Fatalf("the named list operation is not wired: %v", err)
	}
	if output.ExitStatus != 127 {
		t.Fatalf("systemctl absent: exit %d, want 127", output.ExitStatus)
	}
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
