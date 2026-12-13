package transport

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/diagnostics"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
)

type probeThenRefuseOpener struct {
	probeErr error
	err      error
}

func (o probeThenRefuseOpener) OpenHosted(ctx context.Context, _ session.Config, _ string) (HostedSessionOpen, bool, error) {
	diagnostics.Stage(ctx, diagnostics.StageProbe)(o.probeErr)
	return HostedSessionOpen{}, true, o.err
}

func TestHelperProbeRefusalSendsTheReasonToThePane(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"rejected without text", &ssh.ErrAuthRejected{}, "the SSH server rejected the sign-in"},
		{"rejected with text", &ssh.ErrAuthRejected{Reason: "the SSH server refused the saved key"}, "the SSH server refused the saved key"},
		{"unclassified without text", errors.New(" "), "The session could not be opened. Try again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, logger := logtest.New(t)
			ws := newSSHTestServer(logger, session.New(logger, nil),
				WithHelperSessionOpener(probeThenRefuseOpener{probeErr: tc.err, err: tc.err}),
				WithProfileResolver(&fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
					return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
				}}))
			if err := ws.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ws.Stop(ctx) }()
			conn := connectWS(t, ws)
			defer func() { _ = conn.Close() }()
			raw := jsonrpcCall(t, conn, "open", map[string]any{
				"kind": "ssh", "profileId": "saved", "cols": 80, "rows": 24, "paneId": helperOpenPane,
			})
			var reply jsonrpcResponse
			if err := json.Unmarshal(raw, &reply); err != nil {
				t.Fatalf("decode open response: %v (%s)", err, raw)
			}
			if reply.Error == nil || reply.Error.Message != tc.want {
				t.Fatalf("open response = %s, want error message %q", raw, tc.want)
			}
		})
	}
}

func TestOpenRefusalAfterSuccessfulProbeRecordsDialDetail(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"helper consent", NewHelperConsentNeeded("saved", "private.example", "SHA256:private", nil), "permission to use the SSH helper is required"},
		{"local network", RefuseLocalNetworkUnreachable(), "the SSH host could not be reached on the local network"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, logger := logtest.New(t)
			rec := diagnostics.NewRecorder()
			ws := newSSHTestServer(logger, session.New(logger, nil),
				WithDiagnostics(rec, stubDiagnosticsProvider{}),
				WithHelperSessionOpener(probeThenRefuseOpener{err: tc.err}),
				WithProfileResolver(&fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
					return "private.example", &ssh.ConnectConfig{User: "alice"}, nil
				}}))
			if err := ws.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ws.Stop(ctx) }()
			conn := connectWS(t, ws)
			defer func() { _ = conn.Close() }()
			jsonrpcCall(t, conn, "open", map[string]any{
				"kind": "ssh", "profileId": "saved", "cols": 80, "rows": 24, "paneId": helperOpenPane,
			})

			recent := rec.Snapshot().Recent
			if len(recent) != 1 || recent[0].Detail != tc.want {
				t.Errorf("open record = %+v, want detail %q", recent, tc.want)
			}
			if !logtest.WaitFor(ctx, time.Second, func(record logtest.Record) bool {
				if record.Message != "open failed" {
					return false
				}
				fields := make(map[string]string)
				for _, attr := range record.Attrs {
					fields[attr.Key] = attr.Value.String()
				}
				return fields["last_stage"] == "dial" && fields["detail"] == tc.want
			}) {
				t.Errorf("missing open failed log with last_stage=dial and detail=%q", tc.want)
			}
		})
	}
}

// The three refusals `open` answers before anything is dialed had no test at
// all, which is how a refactor of this handler silently turns a sentence a
// user can act on — "SSH sessions not available" — into "Internal error".
//
// They are asserted over the WIRE and not against the handler, for the reason
// contract tests exist: what a person sees is the frame, and a test that
// validated a payload it built itself would prove the string is well-formed
// rather than that the server sends it.
//
// This is written BEFORE the open path is extracted (nocx-dkawo.6), so the
// extraction has something to be measured against. Each case is a state a
// person genuinely reaches: an ssh profile in a build with no resolver wired,
// an ssh alias with no ~/.ssh/config resolver, and an ssh open naming neither
// a profile nor a host.
func TestOpenRefusesBeforeDialingWithAReasonAUserCanAct(t *testing.T) {
	// A real UUIDv7: the transport validates the pane's shape before
	// anything is spawned, so an invalid one would refuse for the wrong
	// reason and the test would pass while proving nothing.
	const pane = "0198f2b0-0000-7000-8000-0000000000c1"

	for _, tc := range []struct {
		name    string
		params  map[string]any
		code    int
		message string
	}{
		{
			name:    "an ssh profile in a build with no profile resolver",
			params:  map[string]any{"kind": "ssh", "profileId": "p", "cols": 80, "rows": 24, "paneId": pane},
			code:    -32603,
			message: "SSH sessions not available (no profile resolver wired)",
		},
		{
			// The transport no longer resolves a direct-host destination itself
			// (nocx-u0yy1) — the one resolution is the helper's, where the dial
			// target is built — so "this build has no config resolver" is not a
			// fact this layer can refuse on. What a server with no helper says
			// is the route's own refusal, and that is what a person meets.
			name:    "an ssh alias in a build with no helper to dial it",
			params:  map[string]any{"kind": "ssh", "host": "myhost", "cols": 80, "rows": 24, "paneId": pane},
			code:    -32603,
			message: "SSH sessions are opened by this machine's helper (no helper opener is wired)",
		},
		{
			// A FAR LOGIN SHELL CANNOT BE MOVED (nocx-ouru5.1.4): the renderer
			// names a starting directory for a LOCAL pane only, and an ssh
			// open carrying one is refused here rather than one hop later by
			// the helper's own wire, which would answer a caller that never
			// knew it had sent anything unusual.
			name:    "an ssh open naming a starting directory",
			params:  map[string]any{"kind": "ssh", "profileId": "p", "host": "myhost", "cols": 80, "rows": 24, "cwd": "/tmp"},
			code:    -32602,
			message: "Invalid params: cwd cannot be named for an ssh session",
		},
		{
			// Answered by validateOpenRaw, which runs before the handler.
			// Writing this test found that the handler carries a SECOND
			// answer to the same question — an else-branch replying
			// "Invalid params: profileId or host required for ssh session"
			// — that nothing can reach, because the validator refuses the
			// request first. Two answers to one question is what AD-8
			// forbids, and the unreachable one is deleted rather than left
			// to be maintained; this case is what proves which one speaks.
			name:    "an ssh open naming neither a profile nor a host",
			params:  map[string]any{"kind": "ssh", "cols": 80, "rows": 24, "paneId": pane},
			code:    -32602,
			message: "Invalid params: profileId or host is required for an ssh session",
		},
		{
			// The port matrix's refusal reaches the wire before the opener is
			// asked (nocx-u0yy1): a saved connection's port is the
			// connection's, and the KEY is what says which branch the caller
			// took.
			name:    "a port beside a saved connection",
			params:  map[string]any{"kind": "ssh", "profileId": "p", "host": "myhost", "port": 22, "cols": 80, "rows": 24, "paneId": pane},
			code:    -32602,
			message: "Invalid params: port is only meaningful for a direct-host ssh open",
		},
		{
			name:    "a port on a local session",
			params:  map[string]any{"kind": "local", "port": 22, "cols": 80, "rows": 24, "paneId": pane},
			code:    -32602,
			message: "Invalid params: port is only meaningful for a direct-host ssh open",
		},
		{
			// "22.0" is not a string and not a fraction: it is the port 22, on
			// the wire and in the contract, and this case proves the wire
			// reads the whole JSON number rather than refusing it as a Go int
			// would.
			name:    "a port written as a whole JSON number",
			params:  map[string]any{"kind": "local", "port": 22.0, "cols": 80, "rows": 24, "paneId": pane},
			code:    -32602,
			message: "Invalid params: port is only meaningful for a direct-host ssh open",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			ws := newSSHTestServer(log.NewSlogAdapter(nil), newRegWithStub(log.NewSlogAdapter(nil)))
			if err := ws.Start(ctx); err != nil {
				t.Fatalf("start: %v", err)
			}
			defer func() { _ = ws.Stop(ctx) }()
			conn := connectWS(t, ws)
			defer func() { _ = conn.Close() }()

			raw := jsonrpcCall(t, conn, "open", tc.params)
			var resp struct {
				Error *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
				Result json.RawMessage `json:"result"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				t.Fatalf("unmarshal response: %v (%s)", err, raw)
			}
			if resp.Error == nil {
				t.Fatalf("open succeeded where it must refuse: %s", raw)
			}
			if resp.Error.Code != tc.code {
				t.Fatalf("code = %d, want %d (%s)", resp.Error.Code, tc.code, raw)
			}
			if resp.Error.Message != tc.message {
				t.Fatalf("message = %q, want %q", resp.Error.Message, tc.message)
			}
		})
	}
}

// A refusal before the dial must leave nothing behind: no session in the
// registry, and therefore no shell, no channel and nothing for a later
// reconciliation to judge. This is the same property the handler's own comment
// claims for the workspace resolution — "a request that cannot be satisfied
// must not cost the user a shell or an ssh handshake" — asserted rather than
// stated.
func TestARefusedOpenLeavesNoSession(t *testing.T) {
	ctx := context.Background()
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := newSSHTestServer(log.NewSlogAdapter(nil), reg)
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	before := len(reg.List())
	jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "cols": 80, "rows": 24,
		"paneId": "0198f2b0-0000-7000-8000-0000000000c2",
	})
	if after := len(reg.List()); after != before {
		t.Fatalf("a refused open left %d session(s) behind", after-before)
	}
}

// The second caller (nocx-dkawo.6): the backend opens a session with no
// renderer connected at all.
//
// This is the property the worker record needs and the thing the old handler
// could not do, because every step of it was written against a request id and
// a connection. It is asserted with no WebSocket open — not merely with the
// connection unused — since a test that dialed one first would pass even if
// the path still depended on it.
func TestTheBackendOpensASessionWithNoClientAttached(t *testing.T) {
	ctx := context.Background()
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	opened, err := ws.OpenSession(ctx, OpenSpec{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	if opened.Session == nil {
		t.Fatalf("no session")
	}
	if opened.Session.ID() == "" {
		t.Fatalf("the session has no id")
	}
	// The workspace is the backend's own conclusion, not something the
	// caller was asked to supply.
	if opened.WorkspaceID == "" {
		t.Fatalf("no workspace resolved")
	}
	// And it is a real session in the registry, which is what makes it
	// something a later attach can pick up.
	if _, err := reg.Get(opened.Session.ID()); err != nil {
		t.Fatalf("the opened session is not in the registry: %v", err)
	}
}

// The backend caller meets the SAME refusals, because it runs the same path.
// If it did not, the two callers would have diverged at the first branch and
// the extraction would have bought nothing.
func TestTheBackendCallerMeetsTheSameRefusals(t *testing.T) {
	ctx := context.Background()
	ws := newSSHTestServer(log.NewSlogAdapter(nil), newRegWithStub(log.NewSlogAdapter(nil)))
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	for _, tc := range []struct {
		name string
		spec OpenSpec
		want string
	}{
		{
			name: "an ssh profile in a build with no profile resolver",
			spec: OpenSpec{Kind: "ssh", ProfileID: "p", Cols: 80, Rows: 24},
			want: "SSH sessions not available (no profile resolver wired)",
		},
		{
			// The transport no longer resolves a direct-host destination itself
			// (nocx-u0yy1): the one resolution is the helper's, and a build with
			// no config resolver is a build whose helper has none — not a
			// special case this layer can speak about. What a server without a
			// helper answers is the route's own refusal.
			name: "an ssh alias in a build with no helper to dial it",
			spec: OpenSpec{Kind: "ssh", Host: "myhost", Cols: 80, Rows: 24},
			want: "SSH sessions are opened by this machine's helper (no helper opener is wired)",
		},
		{
			// Unreachable from the wire, because validateOpenRaw refuses it
			// first. A backend caller does not pass through that validator,
			// which is exactly why the branch exists rather than being
			// deleted as dead.
			name: "an ssh open naming neither a profile nor a host",
			spec: OpenSpec{Kind: "ssh", Cols: 80, Rows: 24},
			want: "Invalid params: profileId or host is required for an ssh session",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ws.OpenSession(ctx, tc.spec)
			if err == nil {
				t.Fatalf("the backend caller was not refused")
			}
			var refusal *openRefusal
			if !errors.As(err, &refusal) {
				t.Fatalf("err = %v, want an openRefusal", err)
			}
			if refusal.message != tc.want {
				t.Fatalf("message = %q, want %q", refusal.message, tc.want)
			}
		})
	}
}

// The opener is ready as soon as the server is constructed, which is what a
// composition root needs: it wires the worker record before anything serves.
func TestTheBackendCallerIsReadyBeforeTheServerServes(t *testing.T) {
	ws := NewWSServer(log.NewSlogAdapter(nil), newRegWithStub(log.NewSlogAdapter(nil)))
	opened, err := ws.OpenSession(context.Background(), OpenSpec{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("open before Start: %v", err)
	}
	if opened.Session == nil {
		t.Fatalf("no session")
	}
}

// A LOCAL OPEN MAY NAME THE DIRECTORIES ITS PROGRAM STARTS IN (nocx-ouru5.1.4):
// the tab menu's Duplicate copies the directory the source pane's own shell
// reported, and the validator is where a caller learns that a local open can
// say so at all — the refusal beside it is the half that says an ssh open
// cannot.
func TestOpenAcceptsAStartingDirectoryForALocalSession(t *testing.T) {
	if msg := validateOpenRaw(json.RawMessage(`{"cols":80,"rows":24,"cwd":"/tmp/one"}`)); msg != "" {
		t.Fatalf("a local open naming a directory was refused: %s", msg)
	}
	if msg := validateOpenRaw(json.RawMessage(`{"cols":80,"rows":24,"kind":"local","cwd":"/tmp/one"}`)); msg != "" {
		t.Fatalf("an explicit local open naming a directory was refused: %s", msg)
	}
	if msg := validateOpenRaw(json.RawMessage(`{"cols":80,"rows":24,"cwd":""}`)); msg != "" {
		t.Fatalf("an empty directory is the ordinary answer and was refused: %s", msg)
	}
}
