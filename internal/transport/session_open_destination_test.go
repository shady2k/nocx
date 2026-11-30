package transport

// AN OPEN BY HOST OR ALIAS NAMES THE DESTINATION THE PERSON CHOSE (nocx-u0yy1).
//
// Two facts used to be lost between the wire and the helper that dials:
//
//   - the PORT. `open`'s params carried host and user and no port at all, so a
//     Quick Connect line with a non-default port opened the SAME host on 22 —
//     the initial authentication the person watched succeed went to the port
//     they typed, and the pane's own shell went to 22 (ALX-999/ALX-1005).
//   - the NAME. `resolveRemote` resolved the host through ssh -G for the direct
//     branch, then overwrote `cfg.Host` with the resolved HostName, so the
//     helper's own (single, correct) resolution downstream asked ssh -G about
//     the address instead of the alias — and an alias's Port, IdentityFile and
//     IdentitiesOnly ceased to exist at the only moment they mattered.
//
// What is asserted here is the seam the helper receives: the config a session
// is built from. Its Port is the destination's port and its Host is the name
// the person used, never a resolved answer to a question they did not ask. The
// ONE ssh -G — and that it is asked about the alias — is
// internal/app's `TestAnAliasOpenResolvesOnceThroughTheHelper`.

import (
	"context"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
)

// recordingHelperOpener answers as this machine's helper does and keeps the
// config it was handed, which is what a dial is built from.
type recordingHelperOpener struct {
	reg *session.Reg
	id  session.ID

	mu      sync.Mutex
	configs []session.Config
}

func (o *recordingHelperOpener) OpenHosted(ctx context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	o.mu.Lock()
	o.configs = append(o.configs, cfg)
	o.mu.Unlock()
	sess, err := o.reg.Adopt(ctx, cfg, o.id, &helperOpenTestChannel{done: make(chan struct{})})
	if err != nil {
		return HostedSessionOpen{}, true, err
	}
	return HostedSessionOpen{Session: sess, Host: cfg.Host, Generation: "gen-test"}, true, nil
}

func (o *recordingHelperOpener) opened() []session.Config {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]session.Config(nil), o.configs...)
}

// askingConfigResolver records every question a transport asks the resolver.
type askingConfigResolver struct {
	mu   sync.Mutex
	asks []string
}

func (r *askingConfigResolver) record(host string) {
	r.mu.Lock()
	r.asks = append(r.asks, host)
	r.mu.Unlock()
}

func (r *askingConfigResolver) asked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asks...)
}

func (r *askingConfigResolver) ResolveHost(_ context.Context, host string) (string, error) {
	r.record(host)
	return host, nil
}

func (r *askingConfigResolver) ResolveConfig(_ context.Context, host string) (*ssh.HostConfig, error) {
	r.record(host)
	return &ssh.HostConfig{HostName: "10.0.0.9", User: "pi", Port: 22}, nil
}

func (r *askingConfigResolver) ResolveArgv(_ context.Context, argv []string) (*ssh.HostConfig, error) {
	if len(argv) > 0 {
		r.record(argv[len(argv)-1])
	}
	return &ssh.HostConfig{HostName: "10.0.0.9", User: "pi", Port: 22}, nil
}

// directHostStand is one server whose ssh opens reach its own recording
// helper, with a resolver that answers nothing but records the question.
func directHostStand(t *testing.T, logger log.Logger) (*WSServer, *recordingHelperOpener, *askingConfigResolver) {
	t.Helper()
	reg := newRegWithStub(logger)
	opener := &recordingHelperOpener{reg: reg, id: session.ID("0123456789abcdef0123456789abcdea")}
	resolver := &askingConfigResolver{}
	ws := newSSHTestServer(logger, reg,
		WithHelperSessionOpener(opener),
		WithSSHConfigResolver(resolver, t.TempDir()+"/config"),
	)
	return ws, opener, resolver
}

// TestADirectHostOpenCarriesTheChosenPortToTheHelper is the wire's own half of
// nocx-u0yy1: a host typed with a port opens ON that port, not on 22.
func TestADirectHostOpenCarriesTheChosenPortToTheHelper(t *testing.T) {
	ctx, logger := logtest.New(t)
	ws, opener, _ := directHostStand(t, logger)
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "host": "srv-01", "user": "pi", "port": 2222, "cols": 80, "rows": 24,
	})
	var opened struct {
		SessionID string `json:"sessionId"`
	}
	decodeJSONRPCResult(t, resp, &opened)

	configs := opener.opened()
	if len(configs) != 1 {
		t.Fatalf("the helper was asked for %d sessions, want 1", len(configs))
	}
	cfg := configs[0]
	if cfg.Remote == nil {
		t.Fatalf("the helper received a remote session with no destination")
	}
	if cfg.Remote.Port != 2222 {
		t.Fatalf("the helper's destination port = %d, want 2222 — the port the person typed is the "+
			"port the pane dials (ALX-999/ALX-1005)", cfg.Remote.Port)
	}
	if cfg.Host != "srv-01" {
		t.Fatalf("the helper's destination host = %q, want the typed %q", cfg.Host, "srv-01")
	}
	if got := cfg.Remote.User; got != "pi" {
		t.Fatalf("the helper's destination user = %q, want the typed %q", got, "pi")
	}
}

// TestADirectHostOpenWithoutAPortLeavesTheDestinationToChoose is the paired
// case: nothing chosen means nothing claimed. The port the pane opens on is
// then the destination's own answer (22 when neither an alias nor a profile
// names one), and inventing 22 here would outrank an ~/.ssh/config Port.
func TestADirectHostOpenWithoutAPortLeavesTheDestinationToChoose(t *testing.T) {
	ctx, logger := logtest.New(t)
	ws, opener, _ := directHostStand(t, logger)
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "host": "srv-01", "cols": 80, "rows": 24,
	})
	decodeJSONRPCResult(t, resp, &struct {
		SessionID string `json:"sessionId"`
	}{})

	configs := opener.opened()
	if len(configs) != 1 || configs[0].Remote == nil {
		t.Fatalf("the helper was not handed one remote destination: %+v", configs)
	}
	if got := configs[0].Remote.Port; got != 0 {
		t.Fatalf("the helper's destination port = %d, want 0 (nothing chosen) — a port written here "+
			"would outrank the destination's own Port directive", got)
	}
}

// TestTheTransportDoesNotResolveADirectHostItself is the second half of the
// double resolution: the transport asks ssh -G NOTHING for a direct-host open,
// because the one resolution is the one that builds the dial target
// (`ssh.RealClient.ResolveTarget`, through the helper that dials). A second
// answer here was the defect: it resolved the alias, then handed the resolved
// HostName to the real resolution, which then asked about the address.
func TestTheTransportDoesNotResolveADirectHostItself(t *testing.T) {
	ctx, logger := logtest.New(t)
	ws, opener, resolver := directHostStand(t, logger)
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "host": "workbox", "cols": 80, "rows": 24,
	})
	decodeJSONRPCResult(t, resp, &struct {
		SessionID string `json:"sessionId"`
	}{})

	if asks := resolver.asked(); len(asks) != 0 {
		t.Fatalf("the transport asked ssh -G about %v; the alias must reach the ONE resolution "+
			"with its own name, not be resolved here and passed on as an address", asks)
	}
	configs := opener.opened()
	if len(configs) != 1 || configs[0].Host != "workbox" {
		t.Fatalf("the helper was handed host %q, want the alias the person used, %q",
			configs[0].Host, "workbox")
	}
}
