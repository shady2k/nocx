package main

import (
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestTheHelperDoesNotExposeLegacySystemdOperations(t *testing.T) {
	seam, err := holdSSHClient(discardLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seam.release)
	c := standUpHelper(t, seam)
	for _, old := range []struct{ service, op string }{
		{"services", "list"},
		{"systemd", "list-units"},
		{"systemd", "exec"},
	} {
		err := c.Call(t.Context(), old.service, old.op, map[string]string{"format": "json"}, nil)
		var refusal *client.RefusalError
		if !errors.As(err, &refusal) || refusal.Code != proto.ErrCodeUnknownService {
			t.Fatalf("%s.%s: got %v, want %s", old.service, old.op, err, proto.ErrCodeUnknownService)
		}
	}
}
