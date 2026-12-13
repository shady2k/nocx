package app

// The panel's binary is FOUND, not assumed: nocx installs nothing, so "there is
// no davish" is an ordinary state of a machine and one the panel has to be able
// to say (`davish not installed`) instead of framing nothing.
//
// An explicit NOCX_DAVISH_BIN that names no file is the same emptiness and not a
// path to pass on: a build pointed at a checkout that moved would otherwise
// start a child per tab, each of them failing at exec time with nothing a person
// can read.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/filesystem/helperfs"
	"github.com/shady2k/nocx/internal/filesystem/hostsvc"
	"github.com/shady2k/nocx/internal/filesystem/local"
	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/update"
)

func TestDavishBinary_AnExplicitPathThatIsNotThereIsNoBinary(t *testing.T) {
	got, reason := (serverpanel.Locator{Env: "/nonexistent/davish"}).Executable()
	if got != "" || reason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("Executable() = %q, %q; want empty path and davish not installed", got, reason)
	}
}

// The paired half: on a machine where the binary IS there, the same call has to
// find it. A test that only ever proved the missing case would go on passing if
// the lookup silently answered "" for everything — which is exactly the state
// the panel draws as "not installed" on every host.
//
// The stand-in is this test binary itself: an executable file that exists on
// every machine that can run the test, so nothing is written and no permission
// is invented (a written stand-in would need mode 0755, which the lint forbids).
func TestDavishBinary_AnExplicitPathThatIsThereIsFound(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("locate this test binary: %v", err)
	}
	// Compared by name, not by path: on macOS a temporary directory is reached
	// through a symlink and git answers the RESOLVED spelling (nocx-xn63t.1).
	got, reason := (serverpanel.Locator{Env: binary}).Executable()
	if got == "" || filepath.Base(got) != filepath.Base(binary) || reason != "" {
		t.Fatalf("Executable() = %q, %q; want the executable at %s", got, reason, binary)
	}
}

func TestPanelKeepsItsBootstrapHelper(t *testing.T) {
	for _, target := range []string{discovery.LocalTargetID, "ssh-connection"} {
		t.Run(target, func(t *testing.T) {
			for _, test := range []struct {
				name                  string
				listBeforeReplacement bool
			}{
				{name: "before first listing"},
				{name: "after first listing", listBeforeReplacement: true},
			} {
				t.Run(test.name, func(t *testing.T) {
					ctx := t.Context()
					a := &panelTestHelper{done: make(chan struct{}), name: "A"}
					b := &panelTestHelper{done: make(chan struct{}), name: "B"}
					serving, retire := context.WithCancel(ctx)
					defer retire()
					current := a
					factory := panelBridgeFactory{
						newEffects: func(serverpanel.Request) panelExecEffects { return testPanelEffects{} },
						local:      func(context.Context) (panelHelperClient, error) { return current, nil },
						far: func(_ context.Context, id string) (panelBridge, error) {
							if id != target {
								t.Fatalf("bound to %q, want %q", id, target)
							}
							return panelBridge{client: current, lifetime: serving}, nil
						},
					}
					old := factory.For(ctx, serverpanel.Request{ConnectionID: target, SessionID: "pane", Module: "logs"})
					if old == nil {
						t.Fatal("could not bootstrap with helper A")
					}
					select {
					case <-old.Done():
						t.Fatal("helper A already retired")
					default:
					}
					if test.listBeforeReplacement {
						if answer := old.Exec(ctx, serverpanel.ExecRequest{Argv: []string{"uptime"}}); string(answer.Stdout) != "A" || answer.Failure != "" {
							t.Fatalf("first listing = %+v, want A", answer)
						}
					}

					if target == discovery.LocalTargetID {
						close(a.done)
					} else {
						retire()
						serving = ctx
					}
					current = b
					select {
					case <-old.Done():
					default:
						t.Fatal("retiring helper A did not revoke the old frame")
					}
					if answer := old.Exec(ctx, serverpanel.ExecRequest{Argv: []string{"uptime"}}); answer.Failure != serverpanel.FailureDisconnected {
						t.Fatalf("old frame answered %+v after replacement", answer)
					}
					if b.calls != 0 {
						t.Fatal("the old frame called the replacement helper")
					}
					fresh := factory.For(ctx, serverpanel.Request{ConnectionID: target, SessionID: "pane", Module: "logs"})
					if fresh == nil {
						t.Fatal("could not bootstrap with helper B")
					}
					select {
					case <-fresh.Done():
						t.Fatal("retiring helper A also revoked helper B")
					default:
					}
					if answer := fresh.Exec(ctx, serverpanel.ExecRequest{Argv: []string{"uptime"}}); string(answer.Stdout) != "B" || answer.Failure != "" {
						t.Fatalf("new frame answered %+v, want B", answer)
					}
				})
			}
		})
	}
}

func TestPanelWriteRechecksTheBindingAfterApproval(t *testing.T) {
	sessionDone := make(chan struct{})
	peer := &panelTestHelper{done: make(chan struct{})}
	bridge := panelBridge{
		client: peer, lifetime: t.Context(), target: serverpanel.Request{SessionDone: sessionDone},
	}
	write := serverpanel.FileWriteRequest{Path: "/etc/panel.conf"}
	if _, err := bridge.WriteFile(t.Context(), write); !errors.Is(err, serverpanel.FailureDenied) {
		t.Fatalf("write without the effect owner = %v", err)
	}
	bridge.effects = approvingPanelEffects{approved: func() { close(sessionDone) }}
	if _, err := bridge.WriteFile(t.Context(), write); !errors.Is(err, serverpanel.FailureDisconnected) {
		t.Fatalf("write approved after the pane closed = %v", err)
	}
}

func TestPanelExecBindsApprovalToTheInvocationAndLiveSession(t *testing.T) {
	for _, name := range []string{"approved", "revoked during approval"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			_, logger := logtest.New(t)
			_, registry, err := assistant.NewClientAndRegistry(logger, content.Floor{})
			if err != nil {
				t.Fatal(err)
			}
			db, err := content.Open(ctx, content.Config{
				Path: filepath.Join(t.TempDir(), "content.db"), Key: make([]byte, 32), Logger: logger,
				Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: .8},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })

			sessionDone := make(chan struct{})
			target := serverpanel.Request{
				Owner: 1, SessionID: "test-pane", SessionDone: sessionDone,
				ConnectionID: discovery.LocalTargetID, Host: "local-host", Module: "logs",
			}
			request := serverpanel.ExecRequest{RequestID: 1, Line: "echo fixture", Stdin: []byte("fixture stdin")}
			approved := false
			effects := newPanelEffects(db.Ledger(), panelApproval(func(_ context.Context, q assistant.EffectQuestion) bool {
				var args struct{ Command, StdinSHA256 string }
				if err := json.Unmarshal(q.Arguments, &args); err != nil || args.Command != request.Line ||
					args.StdinSHA256 != fmt.Sprintf("%x", sha256.Sum256(request.Stdin)) ||
					q.Principal != assistant.ServerPanelPrincipal || q.Binding.Session != target.SessionID {
					t.Fatalf("approval did not bind the exact panel invocation: %+v, %v", q, err)
				}
				approved = true
				if name == "revoked during approval" {
					close(sessionDone)
				}
				return true
			}), registry, func() content.EffectPolicy { return content.EffectPolicy{} }, target)
			calls := 0
			effects.runExec = func(_ context.Context, _ panelHelperClient, got serverpanel.ExecRequest) serverpanel.BridgeAnswer {
				if !approved || got.Line != request.Line || string(got.Stdin) != string(request.Stdin) {
					t.Fatalf("dispatched an unapproved invocation: %+v", got)
				}
				calls++
				return serverpanel.BridgeAnswer{Exit: 7}
			}
			peer := &panelTestHelper{done: make(chan struct{})}
			result := effects.Exec(ctx, target, peer, request)
			if !approved {
				t.Fatal("the exact command did not reach approval")
			}
			if name == "revoked during approval" {
				if calls != 0 || result.Failure != serverpanel.FailureDisconnected {
					t.Fatalf("revoked invocation = %+v, provider calls = %d", result, calls)
				}
			} else if calls != 1 || result.Exit != 7 || result.Failure != "" {
				t.Fatalf("approved invocation = %+v, provider calls = %d", result, calls)
			}
		})
	}
}

func TestApprovedPanelWriteUsesTheVersionFromBeforeTheQuestion(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(root, "panel.conf")
	write := func(text string) {
		t.Helper()
		if writeErr := os.WriteFile(name, []byte(text), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	write("read before the question")
	peer := panelWritePeer(t, root)
	ctx := t.Context()
	files := helperfs.NewBoundFiles(peer).Versioned()
	_, version, err := files.ReadVersion(ctx, name, 1024)
	if err != nil {
		t.Fatal(err)
	}
	req := serverpanel.FileWriteRequest{
		RequestID: 1, Path: name, Data: []byte("approved update"), Expect: filesystem.Expect{Version: &version},
	}
	_, logger := logtest.New(t)
	db, err := content.Open(ctx, content.Config{
		Path: filepath.Join(t.TempDir(), "content.db"), Key: make([]byte, 32), Logger: logger,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: .8},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	target := serverpanel.Request{Owner: 1, SessionID: "test-pane", ConnectionID: discovery.LocalTargetID, Host: "local-host"}
	approve := func(_ context.Context, q assistant.EffectQuestion) bool {
		if q.Binding.Session != target.SessionID || q.Tool != "files.edit" || q.Principal != assistant.ServerPanelPrincipal {
			t.Fatalf("unexpected effect: %+v", q)
		}
		if req.RequestID == 1 {
			write("changed while the question was open")
		}
		return true
	}
	bridge := panelBridge{
		client: peer, lifetime: ctx, target: target,
		effects: newPanelEffects(db.Ledger(), panelApproval(approve), agenttools.Registry{}, func() content.EffectPolicy {
			return content.EffectPolicy{}
		}, target),
	}
	_, err = bridge.WriteFile(ctx, req)
	if _, stale := errors.AsType[*filesystem.ErrChangedSinceRead](err); !stale {
		t.Fatalf("stale write = %v", err)
	}
	bytes, current, err := files.ReadVersion(ctx, name, 1024)
	if err != nil || string(bytes) != "changed while the question was open" {
		t.Fatalf("read after refusal = %q, %v", bytes, err)
	}

	req.RequestID = 2
	req.Expect.Version = &current
	saved, err := bridge.WriteFile(ctx, req)
	if err != nil || saved.Version == current || saved.Metadata.Size != int64(len(req.Data)) {
		t.Fatalf("approved write = %+v, %v", saved, err)
	}
	bytes, actual, err := files.ReadVersion(ctx, name, 1024)
	if err != nil || string(bytes) != "approved update" || actual != saved.Version {
		t.Fatalf("read after install = %q, %+v, %v", bytes, actual, err)
	}
}

func panelWritePeer(t *testing.T, root string) *client.Client {
	t.Helper()
	svc, err := hostsvc.New(local.New(local.WithRoot(root)), hostsvc.JournalConfig{
		Root: t.TempDir(), Hostname: "panel-test", InstanceID: "0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := svc.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	agent, coordinator := net.Pipe()
	logger := logtest.Slog(t)
	h := host.New(agent, agent, "hash", "instance", logger)
	h.Register(svc)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.Serve(t.Context())
	}()
	t.Cleanup(func() {
		_ = coordinator.Close()
		_ = agent.Close()
		<-done
	})
	peer, err := client.Dial(t.Context(), client.Config{
		Exec: client.NewSocketConn(coordinator), ExpectHash: "hash", SentinelTTL: 5 * time.Second, Log: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	return peer
}

type approvingPanelEffects struct {
	testPanelEffects
	approved func()
}

func (e approvingPanelEffects) WriteFile(ctx context.Context, _ serverpanel.Request, _ serverpanel.FileWriteRequest,
	install func(context.Context) (serverpanel.FileWriteResult, error),
) (serverpanel.FileWriteResult, error) {
	e.approved()
	return install(ctx)
}

type panelTestHelper struct {
	done  chan struct{}
	name  string
	calls int
}

func (h *panelTestHelper) Done() <-chan struct{} { return h.done }

func (*panelTestHelper) Call(context.Context, string, string, any, any) error {
	panic("mutations must use the effect owner and a live binding")
}

type testPanelEffects struct{}

func (testPanelEffects) Exec(_ context.Context, target serverpanel.Request, peer panelHelperClient, _ serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	if target.Module != "logs" || target.SessionID != "pane" {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDenied}
	}
	helper, ok := peer.(*panelTestHelper)
	if !ok {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureFailed}
	}
	helper.calls++
	return serverpanel.BridgeAnswer{Stdout: []byte(helper.name)}
}

func (testPanelEffects) rootStream(context.Context, panelHelperClient, serverpanel.StreamRequest,
	func(context.Context, proto.PanelStreamParams) serverpanel.Failure,
) serverpanel.Failure {
	return serverpanel.FailureDenied
}

func (testPanelEffects) MutateFile(context.Context, uint32, string, any, func(context.Context) error) error {
	return serverpanel.FailureDenied
}

func (testPanelEffects) WriteFile(_ context.Context, _ serverpanel.Request, _ serverpanel.FileWriteRequest,
	_ func(context.Context) (serverpanel.FileWriteResult, error),
) (serverpanel.FileWriteResult, error) {
	return serverpanel.FileWriteResult{}, serverpanel.FailureDenied
}

// The delivery channel is WHOLE or ABSENT, never half.
//
// An address with no keyring installs nothing: the manifest would be verified
// against nothing, and `panelInstall` refuses to build an installer for it. A
// keyring with no address is the same half from the other side — the panel
// would launch a verified cache it can never fill. Both are states a build can
// be compiled into and only one of them is honest, so the pair is asserted
// rather than remembered: the two constants live in different packages, and
// the compile has no opinion about whether they agree.
//
// The question is about the two COMPILED constants, so the dev override is
// cleared first: `componentChannel()` lets NOCX_PANEL_COMPONENT_URL win, and a
// machine that happens to export it would otherwise decide what this test
// measures.
func TestTheComponentChannelIsWholeOrAbsent(t *testing.T) {
	// panelInstall asks the profile where a cache would live; a test that did
	// not own one would read the developer's.
	storagetest.Isolate(t)
	t.Setenv("NOCX_PANEL_COMPONENT_URL", "")
	keys, err := update.ComponentKeyring()
	if err != nil {
		t.Fatalf("the compiled component keyring does not decode: %v", err)
	}
	channel := componentChannelBaseURL
	install := panelInstall()
	switch {
	case channel == "" && len(keys) > 0:
		t.Fatalf("this build pins %d component key(s) but no channel: the panel could verify a copy it can never download", len(keys))
	case channel != "" && len(keys) == 0:
		t.Fatalf("this build names a component channel (%s) with no pinned key: the manifest would verify against nothing", channel)
	case channel == "":
		// Both are empty: a build with no delivery channel at all. That is a
		// state the constants document, so it is not a failure — but it must
		// not grow an installer, which is the only way "no channel" could
		// become "download from somewhere".
		if install != nil {
			t.Fatal("this build pins no channel and no key, yet offers an install")
		}
	case install == nil:
		t.Fatal("this build names a channel and pins a key, but offers no install")
	}
}

// THE LOCAL BRIDGE IS THE ONE THAT CAN ANSWER FOR ITS HOST (ALX-3419), and this
// asserts the fact that makes the gate honest at all: this machine's PATH is
// what decides, and a far host is not asked because nocx has never learned its
// operating system (`internal/transport/ws_agent.go`).
//
// Both ends are exercised through the PRODUCT's own bridge type rather than a
// constant: a program every machine that can run a test has, and a name nothing
// installs.
func TestTheLocalBridgeAnswersForThisMachinesOwnPath(t *testing.T) {
	t.Parallel()
	bridge := localBridge{lookPath: exec.LookPath}
	if !bridge.HasTool(context.Background(), "sh") {
		t.Fatal("this machine has no sh on PATH; the local bridge cannot be trusted to answer")
	}
	if bridge.HasTool(context.Background(), "nocx-no-such-program-exists") {
		t.Fatal("a program nothing installs was reported present")
	}
}

// The same two answers when the bridge carries no lookPath at all: the product
// default is exec.LookPath, so a zero value is THIS machine rather than "nothing
// is installed" — which would refuse every module on every host.
func TestTheLocalBridgeWithoutAnInjectedLookupIsStillThisMachine(t *testing.T) {
	t.Parallel()
	var bridge localBridge
	if !bridge.HasTool(context.Background(), "sh") {
		t.Fatal("a local bridge built without a lookup must fall back to this machine's PATH")
	}
}

func TestTheFarBridgeDoesNotClaimToKnowItsHostsTools(t *testing.T) {
	t.Parallel()
	var far serverpanel.Bridge = panelBridge{client: &panelTestHelper{done: make(chan struct{}), name: "far"}}
	if _, ok := far.(serverpanel.HostTools); ok {
		t.Fatal("a far bridge answered for a host whose OS nocx has never learned")
	}
	local := panelBridgeFactory{
		local: func(context.Context) (panelHelperClient, error) {
			return &panelTestHelper{done: make(chan struct{}), name: "local"}, nil
		},
	}
	var localBridgeResult serverpanel.Bridge = local.For(context.Background(), serverpanel.Request{ConnectionID: discovery.LocalTargetID})
	if _, ok := localBridgeResult.(serverpanel.HostTools); !ok {
		t.Fatal("the local bridge cannot answer what this machine has installed")
	}
}

func TestPanelExecRefusesWithoutAnEffectOwner(t *testing.T) {
	factory := panelBridgeFactory{
		local: func(context.Context) (panelHelperClient, error) {
			return &panelTestHelper{done: make(chan struct{})}, nil
		},
	}
	target := serverpanel.Request{ConnectionID: discovery.LocalTargetID, SessionID: "pane", Module: "logs"}
	bridge := factory.For(t.Context(), target)
	if got := bridge.Exec(t.Context(), serverpanel.ExecRequest{Argv: []string{"uptime"}}); got.Failure != serverpanel.FailureDenied {
		t.Fatalf("exec = %+v, want a policy refusal", got)
	}
}

func TestPanelUploadStreamsThroughTheHelperAndKeepsTheVersionFence(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(root, "panel-upload.bin")
	data := bytes.Repeat([]byte("ALX-3802"), 1<<18)
	sum := sha256.Sum256(data)
	payloadDigest := hex.EncodeToString(sum[:])
	ctx := t.Context()
	peer := panelWritePeer(t, root)
	write := func(content []byte) {
		t.Helper()
		if writeErr := os.WriteFile(name, content, 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	bridge := panelBridge{
		client: peer, lifetime: ctx,
		effects: approvingPanelEffects{approved: func() {}},
	}
	if uploadErr := bridge.UploadFile(ctx, 1, name, int64(len(data)), payloadDigest, bytes.NewReader(data)); uploadErr != nil {
		t.Fatalf("upload through helper: %v", uploadErr)
	}
	first, err := os.ReadFile(name)
	if err != nil || len(first) != len(data) || sha256.Sum256(first) != sum {
		t.Fatalf("first committed upload: got %d bytes, err = %v", len(first), err)
	}
	external := []byte("changed while approval was open")
	bridge.effects = approvingPanelEffects{approved: func() { write(external) }}
	err = bridge.UploadFile(ctx, 2, name, int64(len(data)), payloadDigest, bytes.NewReader(data))
	if _, stale := errors.AsType[*filesystem.ErrChangedSinceRead](err); !stale {
		t.Fatalf("a concurrent host edit must refuse the replacement: %v", err)
	}
	if current, err := os.ReadFile(name); err != nil || !bytes.Equal(current, external) {
		t.Fatalf("external edit was changed: %q, %v", current, err)
	}
}
