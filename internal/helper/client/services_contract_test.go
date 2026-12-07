package client_test

// The services.list wire contract, in the checks contracts/README.md names for
// the helper ABI: the DTO against the schema, and the REAL answer off a REAL
// socket. What matters on the wire is that the answer carries the command's own
// text and exit status — the consumer parses it, and a shape of ours would make
// this side a second owner of systemd's format (ALX-3108).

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
	for _, format := range []string{"", "json", "plain"} {
		if err := validateHelperJSON(params, mustMarshal(t, proto.ServicesListParams{Format: format})); err != nil {
			t.Fatalf("format %q does not satisfy the params contract: %v", format, err)
		}
	}

	for _, tc := range []struct {
		name string
		in   proto.ServicesListResult
	}{
		{"a host whose command answered", proto.ServicesListResult{
			State: proto.ServicesStateAvailable, Exit: 0, Stdout: servicesFixture,
		}},
		{"a host with no such tool", proto.ServicesListResult{
			State: proto.ServicesStateUnavailable, Detail: "systemctl is not on this host",
		}},
		{"a truncated pass", proto.ServicesListResult{
			State: proto.ServicesStateFailedTransiently, Detail: "the listing was longer than the capture bound",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateHelperJSON(schema, mustMarshal(t, tc.in)); err != nil {
				t.Fatalf("the DTO does not satisfy services.list: %v", err)
			}
		})
	}

	for _, tc := range []struct{ name, body string }{
		{"stdout missing", `{"state":"available","exit":0}`},
		{"a state the service never answers", `{"state":"pending","exit":0,"stdout":""}`},
		{"an unknown field", `{"state":"available","exit":0,"stdout":"","units":[]}`},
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
		format  string
		state   string
		wantRaw []string
	}{
		{
			name:    "a host whose systemctl answers",
			runner:  oneToolRunner{program: "systemctl", result: &portsprobe.Result{Stdout: []byte(servicesFixture)}},
			format:  "json",
			state:   proto.ServicesStateAvailable,
			wantRaw: []string{`"stdout":"[{\"unit\":\"sshd.service\"`},
		},
		{
			// A host without systemctl ANSWERS: `ok`, exit 127, no text — the
			// shape docs/panel.md and ADR-5pfm5ste §5 fix for it, and the shape
			// `systemctl` itself gives for a missing program. `unavailable` is
			// this connection being unable to ask at all, which is a different
			// fact and a different thing to draw.
			name:    "a host with no systemctl",
			runner:  oneToolRunner{program: "nothing-installed"},
			format:  "json",
			state:   proto.ServicesStateAvailable,
			wantRaw: []string{`"exit":127`, `"stdout":""`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := loadHelperSchema(t, "services.list.schema.json")
			c, raw := dialServicesHelper(t, tc.runner)

			var got proto.ServicesListResult
			if err := c.Call(context.Background(), proto.ServiceServices, proto.OpServicesList, proto.ServicesListParams{Format: tc.format}, &got); err != nil {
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
