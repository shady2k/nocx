package client_test

// The services.list wire contract, in the checks contracts/README.md names for
// the helper ABI: the DTO against the schema, and the REAL answer off a REAL
// socket for the half a test-built payload cannot prove — that `units` is `[]`
// and never `null` on the wire, which is the difference between "this host runs
// no services" and "no answer" for the panel that renders it.

import (
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	serviceshostsvc "github.com/shady2k/nocx/internal/helper/servicessvc"
	"github.com/shady2k/nocx/internal/portsprobe"
)

const servicesFixture = `[{"unit":"sshd.service","load":"loaded","active":"active","description":"OpenSSH server"}]`

func TestServicesListDTOConformsToContract(t *testing.T) {
	schema := loadHelperSchema(t, "services.list.schema.json")
	params := loadHelperSchema(t, "services.list.params.schema.json")

	if err := validateHelperJSON(params, mustMarshal(t, proto.ServicesListParams{})); err != nil {
		t.Fatalf("the list's params do not satisfy their contract: %v", err)
	}

	for _, tc := range []struct {
		name string
		in   proto.ServicesListResult
	}{
		{"a host with units", proto.ServicesListResult{
			State: proto.ServicesStateAvailable,
			Units: []proto.ServiceUnit{{Unit: "sshd.service", Load: "loaded", Active: "active", Description: "OpenSSH server"}},
		}},
		{"a host that runs none", proto.ServicesListResult{
			State: proto.ServicesStateAvailable,
			Units: []proto.ServiceUnit{},
		}},
		{"a host with no service manager this product reads", proto.ServicesListResult{
			State:  proto.ServicesStateUnavailable,
			Units:  []proto.ServiceUnit{},
			Detail: "systemctl is not on this host",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateHelperJSON(schema, mustMarshal(t, tc.in)); err != nil {
				t.Fatalf("the DTO does not satisfy services.list: %v", err)
			}
		})
	}

	for _, tc := range []struct{ name, body string }{
		{"units missing", `{"state":"available"}`},
		{"a state the service never answers", `{"state":"pending","units":[]}`},
		{"an unknown field", `{"state":"available","units":[],"probe":"ss"}`},
	} {
		if err := validateHelperJSON(schema, []byte(tc.body)); err == nil {
			t.Errorf("%s was accepted by the services.list contract", tc.name)
		}
	}
}

func TestServicesListOverTheWireConformsToContract(t *testing.T) {
	for _, tc := range []struct {
		name    string
		runner  oneToolRunner
		state   string
		wantRaw []string
	}{
		{
			name:    "a host whose systemctl answers",
			runner:  oneToolRunner{program: "systemctl", result: &portsprobe.Result{Stdout: []byte(servicesFixture)}},
			state:   proto.ServicesStateAvailable,
			wantRaw: []string{`"unit":"sshd.service"`},
		},
		{
			name:   "a host with no systemctl",
			runner: oneToolRunner{program: "nothing-installed"},
			state:  proto.ServicesStateUnavailable,
			// The whole point: the list is [] on the wire, never null, so the
			// panel never has to tell "none" from "no answer".
			wantRaw: []string{`"units":[]`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := loadHelperSchema(t, "services.list.schema.json")
			c, raw := dialServicesHelper(t, tc.runner)

			var got proto.ServicesListResult
			if err := c.Call(context.Background(), proto.ServiceServices, proto.OpServicesList, proto.ServicesListParams{}, &got); err != nil {
				t.Fatalf("%s.%s: %v", proto.ServiceServices, proto.OpServicesList, err)
			}
			if got.State != tc.state {
				t.Fatalf("state = %q (%s), want %q", got.State, got.Detail, tc.state)
			}
			if err := validateHelperJSON(schema, mustMarshal(t, got)); err != nil {
				t.Fatalf("the answer off the socket does not satisfy services.list: %v", err)
			}
			for _, want := range tc.wantRaw {
				if !strings.Contains(raw.captured(), want) {
					t.Fatalf("the frame on the wire %s does not carry %s", raw.captured(), want)
				}
			}
		})
	}
}

// dialServicesHelper stands up one real helper with the services service on it
// and dials it with the real client.
func dialServicesHelper(t *testing.T, runner portsprobe.Runner) (*client.Client, *frameRecorder) {
	t.Helper()
	helperEnd, coordEnd := net.Pipe()
	rec := &frameRecorder{w: helperEnd}
	h := host.New(helperEnd, rec, "testhash", "instance-1", slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.Register(serviceshostsvc.New(runner))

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
