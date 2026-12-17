package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
)

type helperOpenTestChannel struct {
	done chan struct{}
	once sync.Once
}

func (c *helperOpenTestChannel) Read([]byte) (int, error)    { return 0, io.EOF }
func (c *helperOpenTestChannel) Write(p []byte) (int, error) { return len(p), nil }
func (c *helperOpenTestChannel) Close() error                { c.once.Do(func() { close(c.done) }); return nil }

func (c *helperOpenTestChannel) Resize(context.Context, uint16, uint16, uint16, uint16) error {
	return nil
}
func (c *helperOpenTestChannel) Done() <-chan struct{} { return c.done }

// helperOpenPane is the pane the helper-hosted tab is the pipe of. A real
// UUIDv7, because the transport validates the shape before anything is spawned.
const helperOpenPane = "0198f2b0-0000-7000-8000-0000000000b7"

type helperOpenTestOpener struct {
	reg    *session.Reg
	id     session.ID
	called bool
	onOpen func(session.Config)
}

func (o *helperOpenTestOpener) OpenHosted(_ context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	o.called = true
	if o.onOpen != nil {
		o.onOpen(cfg)
	}
	sess, err := o.reg.Adopt(context.Background(), cfg, o.id, &helperOpenTestChannel{done: make(chan struct{})})
	if err != nil {
		return HostedSessionOpen{}, false, err
	}

	return HostedSessionOpen{
		Session: sess, Host: cfg.Host, Account: "alice", Generation: "gen-test",
		ConventionalInput: cfg.ShellInput,
		// The rest of the route back, as the install learned it
		// (nocx-k6p18.30).
		HelperCommand: "/home/alice/.nocx/helper/gen-test/nocx-helper",
		Fingerprint:   "SHA256:remote-example",
	}, true, nil
}

type helperOpenTestInventory struct {
	sessionID  string
	host       string
	account    string
	generation string
}

func (i helperOpenTestInventory) Owns(id string) bool { return id == i.sessionID }
func (i helperOpenTestInventory) Generation() string  { return i.generation }
func (i helperOpenTestInventory) Host() string        { return i.host }
func (i helperOpenTestInventory) Account() string     { return i.account }
func (i helperOpenTestInventory) LiveSessions(context.Context) (map[string]struct{}, error) {
	return map[string]struct{}{i.sessionID: {}}, nil
}

type earlyLossHelperOpenTestOpener struct {
	reg  *session.Reg
	ws   *WSServer
	id   session.ID
	lane lifecycle.LaneID
}

func (o *earlyLossHelperOpenTestOpener) OpenHosted(ctx context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	// The helper's adapter can report timeout before the spawn result has
	// supplied a session id. This is the same reservation/loss seam used by
	// hostedSpawn; handleOpen must carry it through its actual open path.
	o.ws.BeginLifecycleLane(o.lane)
	o.ws.NoteIntegrationLoss(o.lane, LossCauseHelloTimeout)
	sess, err := o.reg.Adopt(ctx, cfg, o.id, &helperOpenTestChannel{done: make(chan struct{})})
	if err != nil {
		return HostedSessionOpen{}, true, err
	}
	return HostedSessionOpen{
		Session: sess, LifecycleLane: o.lane,
		IntegrationShell: "/bin/bash", IntegrationStatus: IntegrationStarting,
		StartLifecycle: func() {},
	}, true, nil
}

func TestEarlyHelperHelloTimeoutIsNotifiedByTheShippedOpenPath(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	helperID := session.ID("0123456789abcdef0123456789abcdee")
	opener := &earlyLossHelperOpenTestOpener{
		reg: reg, id: helperID, lane: lifecycle.LaneID("lane-early-hello-timeout"),
	}
	ws := newSSHTestServer(log.NewSlogAdapter(nil), reg,
		WithProfileResolver(&fakeResolver{
			resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
				return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
			},
		}),
		WithHelperSessionOpener(opener),
	)
	opener.ws = ws
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "p", "cols": 80, "rows": 24, "paneId": helperOpenPane,
	})
	var opened struct {
		SessionID         string `json:"sessionId"`
		AwaitsIntegration bool   `json:"awaitsIntegration"`
	}
	decodeJSONRPCResult(t, resp, &opened)
	if opened.SessionID != string(helperID) {
		t.Fatalf("open sessionId = %q, want helper-minted %q", opened.SessionID, helperID)
	}
	if opened.AwaitsIntegration {
		t.Fatal("open ack says integration is still pending after the early hello timeout")
	}
	awaitSubscriber(t, ws, helperID)
	_, got := readIntegrationWhere(t, conn, string(helperID), "the early hello-timeout failure notice", func(f integrationChangedParams) bool {
		return f.Status == IntegrationConventional
	})
	if got.Reason != string(ssh.ReasonHandshakeTimeout) {
		t.Fatalf("integration reason = %q, want %q", got.Reason, ssh.ReasonHandshakeTimeout)
	}
}

type fishRefusalHelperOpener struct {
	helperOpenTestOpener
	version string
	ws      *WSServer
	lane    lifecycle.LaneID
}

func (o *fishRefusalHelperOpener) OpenHosted(ctx context.Context, cfg session.Config, route string) (HostedSessionOpen, bool, error) {
	// A reserved lifecycle lane can time out while the helper is discovering
	// compatibility. That generic loss must not replace its explicit refusal.
	o.ws.BeginLifecycleLane(o.lane)
	o.ws.NoteIntegrationLoss(o.lane, LossCauseHelloTimeout)
	out, handled, err := o.helperOpenTestOpener.OpenHosted(ctx, cfg, route)
	out.IntegrationShell = "/usr/bin/fish"
	out.IntegrationShellVersion = o.version
	out.IntegrationStatus = IntegrationConventional
	out.IntegrationReason = ssh.ReasonUnsupportedFishStartup
	out.LifecycleLane = o.lane
	return out, handled, err
}

func TestHostedFishStartupRefusalReachesTheVisibleStatusWire(t *testing.T) {
	for _, version := range []string{"4.0.0-1-g1e069b0ff", ""} {
		t.Run("version="+version, func(t *testing.T) {
			ctx, logger := logtest.New(t)
			reg := newRegWithStub(logger)
			id := session.ID("0123456789abcdef0123456789abcdef")
			opener := &fishRefusalHelperOpener{
				helperOpenTestOpener: helperOpenTestOpener{reg: reg, id: id},
				version:              version,
				lane:                 lifecycle.LaneID("fish-refusal-lane"),
			}
			ws := NewWSServer(logger, reg, WithHelperSessionOpener(opener))
			opener.ws = ws
			if err := ws.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ws.Stop(ctx) }()
			conn := connectWS(t, ws)
			defer func() { _ = conn.Close() }()
			resp := jsonrpcCall(t, conn, "open", map[string]any{
				"cols": 80, "rows": 24, "paneId": helperOpenPane,
			})
			var opened struct {
				SessionID         string `json:"sessionId"`
				AwaitsIntegration bool   `json:"awaitsIntegration"`
			}
			decodeJSONRPCResult(t, resp, &opened)
			if opened.SessionID != string(id) || opened.AwaitsIntegration {
				t.Fatalf("conventional Fish open is not immediately usable: %+v", opened)
			}
			raw, got := readIntegrationWhere(t, conn, string(id), "Fish compatibility refusal", integrationConcluded)
			validateJSON(t, loadSchema(t, "session.integrationChanged.schema.json"), raw, "Fish compatibility status")
			if got.Status != IntegrationConventional || got.Reason != "unsupported-fish-startup" ||
				got.Shell != "/usr/bin/fish" || got.ShellVersion != version {
				t.Fatalf("visible status lost the helper's Fish compatibility decision: %+v", got)
			}
			if version == "" {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				if _, present := fields["shellVersion"]; present {
					t.Fatal("an unavailable version was sent as an empty version")
				}
			}
			ws.NoteIntegrationLoss(opener.lane, LossCauseHelloTimeout)
			outcome, err := ws.AwaitIntegration(ctx, id)
			if err != nil || outcome.Status != IntegrationConventional || outcome.Reason != ssh.ReasonUnsupportedFishStartup {
				t.Fatalf("a late hello timeout replaced the explicit startup refusal: %+v, %v", outcome, err)
			}
		})
	}
}

func TestShippedOpenUsesHelperMintedSessionID(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	helperID := session.ID("0123456789abcdef0123456789abcdef")
	opener := &helperOpenTestOpener{reg: reg, id: helperID}
	ws := newSSHTestServer(log.NewSlogAdapter(nil), reg,
		WithProfileResolver(&fakeResolver{
			resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
				return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
			},
		}),
		WithHelperSessionOpener(opener),
	)
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "p", "cols": 80, "rows": 24, "paneId": helperOpenPane,
	})
	var result struct {
		SessionID string `json:"sessionId"`
	}
	decodeJSONRPCResult(t, resp, &result)
	if !opener.called {
		t.Fatal("shipped coordinator did not ask the helper opener")
	}
	if result.SessionID != string(helperID) {
		t.Fatalf("open sessionId = %q, want helper-minted %q", result.SessionID, helperID)
	}
}

func TestShippedHelperOpenPersistsBindingForReconciliation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	db, err := content.Open(ctx, content.Config{
		Path:   filepath.Join(dir, "content.db"),
		Key:    key,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(nil),
	})
	if err != nil {
		t.Fatalf("content.Open: %v", err)
	}
	if _, err = db.Layout().CreateWorkspace(ctx,
		content.Workspace{ID: "workspace:default", Name: "default"},
		content.Tab{ID: "tab-default", WorkspaceID: "workspace:default", Layout: content.LayoutRow},
		content.Pane{ID: helperOpenPane, TabID: "tab-default", Cwd: "/", Kind: content.PaneSSH, SizeShare: 1},
	); err != nil {
		_ = db.Close()
		t.Fatalf("CreateWorkspace: %v", err)
	}

	reg := newRegWithStub(log.NewSlogAdapter(nil))
	helperID := session.ID("fedcba9876543210fedcba9876543210")
	opener := &helperOpenTestOpener{reg: reg, id: helperID}
	ws := newSSHTestServer(log.NewSlogAdapter(nil), reg,
		WithContentDB(db),
		WithProfileResolver(&fakeResolver{
			resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
				return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
			},
		}),
		WithHelperSessionOpener(opener),
	)
	if err = ws.Start(ctx); err != nil {
		_ = db.Close()
		t.Fatalf("Start: %v", err)
	}
	conn := connectWS(t, ws)
	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "p", "cols": 80, "rows": 24, "paneId": helperOpenPane,
	})
	var result struct {
		SessionID string `json:"sessionId"`
	}
	decodeJSONRPCResult(t, resp, &result)
	if result.SessionID != string(helperID) {
		t.Fatalf("open sessionId = %q, want helper-minted %q", result.SessionID, helperID)
	}
	_ = conn.Close()
	if err = ws.Stop(ctx); err != nil {
		_ = db.Close()
		t.Fatalf("Stop: %v", err)
	}
	if err = db.Close(); err != nil {
		t.Fatalf("close content db: %v", err)
	}

	reopened, err := content.Open(ctx, content.Config{
		Path:   filepath.Join(dir, "content.db"),
		Key:    key,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(nil),
	})
	if err != nil {
		t.Fatalf("reopen content db: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	pending, err := reopened.Reconcile().Pending(ctx)
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("the session opened through the shipped path carries no generation, so no inventory may judge it: pending=%+v", pending)
	}
	got := pending[0]
	if got.SessionID != string(helperID) || got.Host != "remote.example" ||
		got.Account != "alice" || got.Generation != "gen-test" {
		t.Fatalf("pending binding = %+v, want %s at alice@remote.example generation gen-test", got, helperID)
	}
	// AND THE ROUTE BACK (nocx-k6p18.30). The three facts above say which
	// helper may JUDGE this session; these say how a later coordinator reaches
	// it and which pane it belongs to. Asserted over the reopened store on the
	// shipped open path, because that is the only place they can be shown to be
	// written — the shape nocx-1u0am was filed for was a writer nothing read.
	if got.PaneID != helperOpenPane {
		t.Fatalf("pane = %q, want the pane the tab opened in — read off the config the registry accepted, not "+
			"echoed from the params", got.PaneID)
	}
	if got.ProfileID != "p" {
		t.Fatalf("profile = %q, want p — without it a later coordinator has no route to the host", got.ProfileID)
	}
	if got.HelperCommand != "/home/alice/.nocx/helper/gen-test/nocx-helper" {
		t.Fatalf("helper command = %q, want the path the install recorded", got.HelperCommand)
	}
	if got.Fingerprint != "SHA256:remote-example" {
		t.Fatalf("fingerprint = %q, want the consent key of the machine this session runs on", got.Fingerprint)
	}
	inventory := helperOpenTestInventory{
		sessionID: string(helperID), host: got.Host, account: got.Account, generation: got.Generation,
	}
	if inventory.Host() != got.Host || inventory.Account() != got.Account ||
		inventory.Generation() != got.Generation || !inventory.Owns(got.SessionID) {
		t.Fatalf("matching inventory does not own %q with the persisted binding", got.SessionID)
	}
	live, err := inventory.LiveSessions(ctx)
	if err != nil {
		t.Fatalf("matching inventory: %v", err)
	}
	verdict := content.VerdictAbsent
	if _, ok := live[got.SessionID]; ok {
		verdict = content.VerdictLive
	}
	if verdict == content.VerdictUnknown {
		t.Fatalf("matching inventory produced unknown for %q", got.SessionID)
	}
	if err = reopened.Reconcile().Apply(ctx, content.SessionJudgement{
		SessionID: got.SessionID, Verdict: verdict,
	}); err != nil {
		t.Fatalf("Apply(%s): %v", verdict, err)
	}
	after, err := reopened.Reconcile().Pending(ctx)
	if err != nil {
		t.Fatalf("Pending after live inventory answer: %v", err)
	}
	if len(after) != 1 || !after[0].SessionExists {
		t.Fatalf("reconciliation left the real session unknown after matching inventory: %+v", after)
	}
}

func TestShippedHelperOpenRefusesUnpersistedBinding(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	real, err := content.Open(ctx, content.Config{
		Path:   filepath.Join(dir, "content.db"),
		Key:    key,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(nil),
	})
	if err != nil {
		t.Fatalf("content.Open: %v", err)
	}
	if _, err = real.Layout().CreateWorkspace(ctx,
		content.Workspace{ID: "workspace:default", Name: "default"},
		content.Tab{ID: "tab-default", WorkspaceID: "workspace:default", Layout: content.LayoutRow},
		content.Pane{ID: "pane-default", TabID: "tab-default", Cwd: "/", Kind: content.PaneLocal, SizeShare: 1},
	); err != nil {
		_ = real.Close()
		t.Fatalf("CreateWorkspace: %v", err)
	}

	reg := newRegWithStub(log.NewSlogAdapter(nil))
	helperID := session.ID("abcdef0123456789abcdef0123456789")
	opener := &helperOpenTestOpener{reg: reg, id: helperID}
	db := &failingLedgerDB{
		ContentDB: real, failOn: "CreateSession", err: errors.New("binding store unavailable"),
	}
	ws := newSSHTestServer(log.NewSlogAdapter(nil), reg,
		WithContentDB(db),
		WithProfileResolver(&fakeResolver{
			resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
				return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
			},
		}),
		WithHelperSessionOpener(opener),
	)
	if err := ws.Start(ctx); err != nil {
		_ = real.Close()
		t.Fatalf("Start: %v", err)
	}
	conn := connectWS(t, ws)
	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "p", "cols": 80, "rows": 24, "paneId": helperOpenPane,
	})
	_ = conn.Close()
	var envelope struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(resp, &envelope); err != nil {
		t.Fatalf("decode open response: %v", err)
	}
	if envelope.Error == nil {
		t.Fatal("helper open succeeded after its durable binding write failed")
	}
	if _, err := reg.Get(helperID); err == nil {
		t.Fatal("helper session remained registered after its binding write failed")
	}
	if err := ws.Stop(ctx); err != nil {
		_ = real.Close()
		t.Fatalf("Stop: %v", err)
	}
	if err := real.Close(); err != nil {
		t.Fatalf("close content db: %v", err)
	}
}

func decodeJSONRPCResult(t *testing.T, raw []byte, out any) {
	t.Helper()
	var envelope struct {
		Result json.RawMessage  `json:"result"`
		Error  *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if envelope.Error != nil {
		t.Fatalf("open returned error: %+v", envelope.Error)
	}
	if err := json.Unmarshal(envelope.Result, out); err != nil {
		t.Fatalf("decode result: %v", err)
	}
}
