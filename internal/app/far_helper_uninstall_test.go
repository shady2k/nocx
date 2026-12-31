package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/consent"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
)

type uninstallSessionService struct {
	inventories  atomic.Int32
	sessionClose chan struct{}
	ack          chan struct{}
	refuse       bool
}

func (*uninstallSessionService) Name() string { return proto.ServiceSession }
func (*uninstallSessionService) Ops() []string {
	return []string{proto.OpSessions, proto.OpCloseSession}
}

func (*uninstallSessionService) ParamsSchema(op string) *host.Schema {
	if op == proto.OpSessions {
		return host.SchemaFor(proto.SessionsParams{})
	}
	return host.SchemaFor(proto.CloseSessionParams{})
}

func (s *uninstallSessionService) Call(ctx context.Context, op string, _ json.RawMessage) (any, error) {
	if op == proto.OpSessions {
		s.inventories.Add(1)
		return proto.SessionsResult{Sessions: []proto.SessionEntry{{Session: proto.HostSessionID{Generation: proto.GenerationID(syntheticArtifactHash), Session: "aabbccddeeff00112233445566778899"}}}}, nil
	}
	close(s.sessionClose)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.ack:
	}
	if s.refuse {
		return nil, errors.New("session did not stop")
	}
	return struct{}{}, nil
}

func TestUninstallGenerationChecksTheRecordedHelperWithoutFileInventory(t *testing.T) {
	service := &inventoryOnlyFS{}
	dial := dialThroughALane(t, t.Context(), logtest.Slog(t), service)
	resolver, err := ssh.NewReal(farHelperTestLogger(t), ssh.WithConfigResolver(ssh.NewSSHConfigResolver(
		farHelperTestLogger(t), t.TempDir()+"/config", "",
	)))
	if err != nil {
		t.Fatal(err)
	}
	dial.over.resolve = resolver
	route := transport.HelperUninstallRoute{Host: "far.example", Options: []ssh.ConnectOption{
		ssh.WithUser("dev"), ssh.WithCredentials(nil, credential.SecretID("fixture")),
	}}
	peer, err := dial.over.probeUninstallGeneration(t.Context(), "SHA256:test-host",
		route, consent.Install{
			Identity: "dev@far.example:22", Path: "/helper", Hash: "far-generation",
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	if got := peer.BuildHash(); got != "far-generation" {
		t.Errorf("checked generation = %q, want far-generation", got)
	}
	if got := service.asked.Load(); got != 0 {
		t.Errorf("uninstall probe made %d file inventory requests", got)
	}
}

type fixedTargetResolver struct {
	target ssh.DialTarget
}

func (r fixedTargetResolver) ResolveTarget(_ context.Context, _ string, _ ...ssh.ConnectOption) (ssh.DialTarget, error) {
	return r.target, nil
}

func TestUninstallGenerationMatchesCanonicalIdentityForIPv6AndEmptyUser(t *testing.T) {
	realResolver, err := ssh.NewReal(farHelperTestLogger(t), ssh.WithConfigResolver(ssh.NewSSHConfigResolver(
		farHelperTestLogger(t), t.TempDir()+"/config", "",
	)))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		resolver sshTargetResolver
		route    transport.HelperUninstallRoute
		identity string
	}{
		{
			name:     "ipv6",
			resolver: realResolver,
			route: transport.HelperUninstallRoute{
				Host: "2001:db8::1",
				Options: []ssh.ConnectOption{
					ssh.WithUser("pi"),
					ssh.WithPort(2222),
					ssh.WithCredentials(nil, credential.SecretID("fixture")),
				},
			},
			identity: "pi@[2001:db8::1]:2222",
		},
		{
			name:     "empty user",
			resolver: fixedTargetResolver{target: ssh.DialTarget{DialEndpoint: ssh.DialEndpoint{Host: "db.example", Port: 22}}},
			route: transport.HelperUninstallRoute{
				Host: "db.example",
				Options: []ssh.ConnectOption{
					ssh.WithPort(22),
					ssh.WithCredentials(nil, credential.SecretID("fixture")),
				},
			},
			identity: "db.example:22",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service := &inventoryOnlyFS{}
			dial := dialThroughALane(t, t.Context(), logtest.Slog(t), service)
			dial.over.resolve = tc.resolver
			peer, err := dial.over.probeUninstallGeneration(t.Context(), "SHA256:test-host",
				tc.route, consent.Install{
					Identity: tc.identity, Path: "/helper", Hash: "far-generation",
				})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = peer.Close() })
			if got := peer.BuildHash(); got != "far-generation" {
				t.Errorf("checked generation = %q, want far-generation", got)
			}
			if got := service.asked.Load(); got != 0 {
				t.Errorf("uninstall probe made %d file inventory requests", got)
			}
		})
	}
}

func TestFarHelperDialKeepsProofThatNoHelperIsServing(t *testing.T) {
	err := classifyFarHelperDial(helperclient.ErrHelperNotServing)
	if !errors.Is(err, helperclient.ErrHelperNotServing) || !errors.Is(err, farhelper.ErrExecForbidden) {
		t.Fatalf("dial classification = %v, want both no serving helper and exec refusal", err)
	}
}

func TestFarHelperCloserRefusesUncheckableRecordedGenerationWithoutClients(t *testing.T) {
	const fp = "SHA256:test-host"
	_, installs := testConsentStoresFor(t, fp)
	install := consent.Install{Fingerprint: fp, Identity: "dev@host:22", Path: "/helper", Hash: syntheticArtifactHash}
	if err := installs.Record(install); err != nil {
		t.Fatal(err)
	}
	reg := &helperRegistry{}
	unreachable := errors.New("host has gone away")
	calls := 0
	closer := farHelperCloser{reg: reg, installs: installs, probe: func(_ context.Context, candidate string, route transport.HelperUninstallRoute, got consent.Install) (*helperclient.Client, error) {
		calls++
		if candidate != fp || route.Host != "host" || got.Path != install.Path || got.Hash != install.Hash {
			t.Errorf("probe fingerprint=%q host=%q record=%+v", candidate, route.Host, got)
		}
		return nil, unreachable
	}}
	if err := closer.CloseHelpersFor(t.Context(), fp, transport.HelperUninstallRoute{Host: "host"}); !errors.Is(err, unreachable) {
		t.Fatalf("uninstall proof = %v, want refusal", err)
	}
	if calls != 1 {
		t.Fatalf("known generation was checked %d times", calls)
	}
	if release, err := reg.admitHelper(fp); err != nil {
		t.Fatal("uninstall did not release gate:", err)
	} else {
		release()
	}
}

func TestFarHelperCloserReservesBothOwnersUntilSessionAndLaneAcknowledged(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		name := "success"
		if refuse {
			name = "session close refused"
		}
		t.Run(name, func(t *testing.T) {
			const fp = "SHA256:test-host"
			svc := &uninstallSessionService{sessionClose: make(chan struct{}), ack: make(chan struct{}), refuse: refuse}
			peer := func(in io.Reader, out io.Writer) int {
				h := host.New(in, out, syntheticArtifactHash, "same-daemon", discardLogger(t))
				h.Register(svc)
				if err := h.Serve(t.Context()); err != nil {
					return 1
				}
				return 0
			}
			seams := &gitFarSeams{t: t, peer: peer}
			far, _, _ := gitFarStandWithSeams(t, hostmode.Helper, seams, true)
			serving, ok := far.Serving("conn")
			if !ok {
				t.Fatal("far helper not serving")
			}
			lane := newFakeLaneConn(t.Name(), peer)
			defer func() { _ = lane.Close(); <-lane.exited }()
			c, dialErr := helperclient.Dial(t.Context(), helperclient.Config{Exec: lane, ExpectHash: syntheticArtifactHash, Log: discardLogger(t)})
			if dialErr != nil {
				t.Fatal(dialErr)
			}
			provider := &fakeLaneProvider{owner: t.Name(), peer: peer, fingerprint: fp}
			reg := newTestRegistry(t, provider, seedGrantedDocument(t, t.TempDir(), fp))
			mustRecordHostMode(t, reg.modes, fp, hostmode.Helper)
			reg.far = far
			sid := session.NewID()
			reg.hosts[sid] = &hostedShellCarrier{client: c, f: &hostedShellBinding{reg: reg, sid: sid, fp: fp, install: installedHelper{generation: syntheticArtifactHash}}}
			closer := farHelperCloser{far: far, reg: reg}
			release, admitErr := reg.admitHelper(fp)
			if admitErr != nil {
				t.Fatal(admitErr)
			}
			if err := closer.CloseHelpersFor(t.Context(), fp, transport.HelperUninstallRoute{}); err == nil {
				t.Fatal("uninstall crossed prior admission")
			}
			if svc.inventories.Load() != 0 {
				t.Fatal("prior admission did not prevent inventory")
			}
			release()
			result := make(chan error, 1)
			go func() { result <- closer.CloseHelpersFor(t.Context(), fp, transport.HelperUninstallRoute{}) }()
			select {
			case <-svc.sessionClose:
			case <-time.After(time.Second):
				t.Fatal("uninstall did not request session close")
			}
			select {
			case <-serving.Ctx.Done():
			default:
				t.Error("far lease was not revoked")
			}
			openCtx := context.WithValue(t.Context(), sshPaneBindingKey{}, sshPaneBinding{connectionID: "conn"})
			if opened, selected, err := reg.OpenHosted(openCtx, remoteConfigFor(), "claim"); !selected || err == nil || opened.Session != nil {
				t.Errorf("uninstall did not refuse the new hosted open: selected=%v, %v", selected, err)
			}
			if got := provider.laneCount(); got != 0 {
				t.Errorf("refused hosted open started %d helper lanes", got)
			}
			lane.mu.Lock()
			n := lane.closed
			lane.mu.Unlock()
			if n != 0 {
				t.Error("hosted lane closed before matching session was acknowledged")
			}
			select {
			case err := <-result:
				t.Errorf("uninstall returned before session acknowledgement: %v", err)
			default:
			}
			close(svc.ack)
			select {
			case err := <-result:
				if (err != nil) != refuse {
					t.Fatalf("close barrier = %v, refuse %v", err, refuse)
				}
			case <-time.After(time.Second):
				t.Fatal("uninstall did not settle after session acknowledgement")
			}
			if svc.inventories.Load() != 1 {
				t.Fatalf("same daemon was inventoried %d times", svc.inventories.Load())
			}
			lane.mu.Lock()
			n = lane.closed
			lane.mu.Unlock()
			if refuse {
				if n != 0 {
					t.Error("unacknowledged session caused its lane to close")
				}
			} else {
				if n != 1 {
					t.Error("uninstall acknowledged without closing the hosted lane")
				}
				closer.FinishHelpersFor(fp, true)
			}
			rel, err := reg.admitHelper(fp)
			if err != nil {
				t.Fatal("uninstall failed to release hosted admission:", err)
			}
			rel()
		})
	}
}
