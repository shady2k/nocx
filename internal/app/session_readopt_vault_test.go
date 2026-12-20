package app

// The pre-listen reconciliation pass must not wait on a person it has not
// let connect, and a session that needed one must still be taken back once a
// client IS there to answer (nocx-xn63t.6.10, round 2).
//
// ROUND 1 of this bead made a re-adoption's credential fetch SUSPEND on a
// sealed vault instead of refusing at once (a since-reverted
// WSServer.PrimePresence), which fixed the observed CI failure but
// introduced a worse one nobody had measured: reconcileSessions runs every
// pending session's readoptPass.Readopt SEQUENTIALLY, each bounded by
// readoptAttemptTimeout — and Transport.Start, the only thing that lets a
// client attach, does not run until reconcileSessions returns (App.Start,
// nocx-73aln). A suspend inside that pass cannot be answered by anything: no
// client can attach until the pass gives up, so every password-authenticated
// session pending across a restart would cost its own attempt bound before
// Start ever finishes — for the "eight restored ssh panes" case
// internal/vault/presence.go's own comment names, minutes before the app is
// reachable at all.
//
// TestReconcileSessions_PreListenPassRefusesPromptlyEvenWithNPendingSessions
// is the measurement the coordinator asked for: it proves the pass returns
// quickly with N sealed-vault sessions pending and no client, and its sibling
// TestReconcileSessions_IfPresenceIsPrimedTooEarlyEachSessionCostsItsBound
// pins the SHAPE of the mistake round 1 made, so nothing reintroduces it by
// priming presence ahead of this pass again.
//
// TestReconcileSessions_ASessionLeftPendingIsTakenBackOnceAttachedAndUnsealed
// is the other half: the session the pre-listen pass could not judge is not
// abandoned. App.Start now runs reconcileSessions a second time, once
// Transport.Start has returned — by which point a client CAN attach and
// unseal — and that second pass is what this test drives directly, proving
// the retry (not a suspend inside the first pass) is what takes the session
// back.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/vault"
	vaultfile "github.com/shady2k/nocx/internal/vault/file"
	"github.com/shady2k/nocx/internal/waittest"
)

// refusingUnlockRequester is the production answer for zero connected
// clients (transport.WSServer.RequestUnlock, unlock_requester.go's
// broadcastAsk: "if len(conns) == 0 { return noClientErr }"), reproduced
// here without a real WebSocket because what is under test is
// Vault.EnsureUnsealed's own decision of whether to call this at all, not
// the socket underneath it.
type refusingUnlockRequester struct{}

func (refusingUnlockRequester) RequestUnlock(context.Context, string) error {
	return vault.ErrNoUnlockClient
}

// sealedVaultForReadopt builds a real, sealed, file-backed vault — the same
// provider a build with no OS keystore uses (internal/app/app.go's file.New)
// — with an UnlockRequester wired the way App.New wires the transport, so
// EnsureUnsealed takes the SAME branch production does rather than the
// early "nobody is watching" return a nil requester would give it.
func sealedVaultForReadopt(t *testing.T) *vault.Vault {
	t.Helper()
	store := storage.NewDocumentStore(t.TempDir())
	fileProv := vaultfile.New(store, "vault-file.json")
	reg, err := vault.NewRegistry(fileProv)
	if err != nil {
		t.Fatalf("vault.NewRegistry: %v", err)
	}
	v, err := vault.New(store, reg, discardLogger(t))
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	t.Cleanup(v.Close)
	if _, err := v.Setup(context.Background(), vault.SetupRequest{Passphrase: "hunter2"}); err != nil {
		t.Fatalf("vault.Setup: %v", err)
	}
	v.SetUnlockRequester(refusingUnlockRequester{})
	v.Seal()
	if v.State() != vault.StateSealed {
		t.Fatalf("vault state = %v, want sealed", v.State())
	}
	return v
}

// freshlySetUpVaultForReadopt is sealedVaultForReadopt's other half: a real
// vault that is set up and, like a vault the instant after Setup runs,
// UNSEALED — for the one caller that needs to do real vault-backed work
// (opening a session, in this file) before sealing it itself to model the
// restart under test.
func freshlySetUpVaultForReadopt(t *testing.T) *vault.Vault {
	t.Helper()
	store := storage.NewDocumentStore(t.TempDir())
	fileProv := vaultfile.New(store, "vault-file.json")
	reg, err := vault.NewRegistry(fileProv)
	if err != nil {
		t.Fatalf("vault.NewRegistry: %v", err)
	}
	v, err := vault.New(store, reg, discardLogger(t))
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	t.Cleanup(v.Close)
	if _, err := v.Setup(context.Background(), vault.SetupRequest{Passphrase: "hunter2"}); err != nil {
		t.Fatalf("vault.Setup: %v", err)
	}
	v.SetUnlockRequester(refusingUnlockRequester{})
	if v.State() != vault.StateUnsealed {
		t.Fatalf("vault state = %v, want unsealed straight after Setup", v.State())
	}
	return v
}

// vaultGatedLaneProvider stands in for the whole path a real re-adoption's
// LaneConn takes through this machine's own ssh auth ladder to the
// credential a helper must present: sshOverHelper.LaneConn resolves the
// target, opens a lane, and the far side's reverse ssh.secret ask reaches
// credential.Resolver's Operation stance, which reaches
// Vault.EnsureUnsealed (internal/app/helper_sshchan.go, helper_reverse.go,
// internal/credential/resolver.go). What is under test is EnsureUnsealed's
// own timing decision, not the four layers above it, so this seam collapses
// them to the one call that matters and delegates everything else — the
// connection material a re-adopted session needs — to the SAME
// fakeLaneProvider every other test in this file already drives once the
// vault has answered.
type vaultGatedLaneProvider struct {
	v      *vault.Vault
	reason string
	inner  laneProvider
}

func (p *vaultGatedLaneProvider) LaneConn(
	ctx context.Context, host string, machine proto.Machine, generation proto.GenerationID,
	opts ...ssh.ConnectOption,
) (helperclient.HelperConn, ssh.DialTarget, error) {
	if err := p.v.EnsureUnsealed(ctx, p.reason); err != nil {
		return nil, ssh.DialTarget{}, err
	}
	return p.inner.LaneConn(ctx, host, machine, generation, opts...)
}

// passwordPendingSessions builds n distinct PendingSession rows for one
// remote/helper connection — matching how nocx's own carried-over binding
// looks for a saved password host (session_readopt.go's field list: every
// one of SessionID, Generation, Host, ProfileID, HelperCommand and PaneID
// must be non-empty or Readopt refuses the binding before it ever reaches a
// carrier). n distinct ids on ONE host, because the measurement below is
// about the SEQUENTIAL cost the reconcile loop pays per pending row, not
// about n distinct hosts.
func passwordPendingSessions(n int) []content.PendingSession {
	out := make([]content.PendingSession, 0, n)
	for i := range n {
		out = append(out, content.PendingSession{
			SessionID:     "sess-" + string(rune('a'+i)),
			PaneID:        "pane-" + string(rune('a'+i)),
			Host:          "host.example",
			Account:       "u",
			ProfileID:     "profile-1",
			Generation:    syntheticArtifactHash,
			HelperCommand: "/fake/nocx-helper",
		})
	}
	return out
}

// The measurement the coordinator asked for: does reconcileSessions scale
// with N when every pending session's own credential fetch meets a sealed
// vault and nobody to ask?
//
// It must not: at this point in App.Start, Transport.Start has not run, so
// no client has attached and none can — clientsKnown is still at its zero
// value (nothing has called Vault.ClientsAttached, ever) and EnsureUnsealed
// answers from the "vault nobody reports presence to" branch
// (internal/vault/unlock.go's own name for it), which is the SAME branch a
// package that builds a vault of its own is always in — one raise,
// ErrNoUnlockClient, no suspension. Three pending sessions must therefore
// cost about what one does, not three times as much.
func TestReconcileSessions_PreListenPassRefusesPromptlyEvenWithNPendingSessions(t *testing.T) {
	const n = 3
	svc := sharedHelperService(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}
	coord := newCoordinator(t, provider)

	v := sealedVaultForReadopt(t)
	coord.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}

	pending := passwordPendingSessions(n)
	routes := &stubRoutes{host: "host.example", cfg: helperConnection("u")}
	pass := readoptFixture(t, coord, routes, &stubAdopter{})
	// A bound short enough that the test is fast, long enough that a
	// suspend and an instant refusal are unmistakably different durations.
	pass.timeout = 300 * time.Millisecond

	rec := &recordingReconciler{pending: pending}
	start := time.Now()
	reconcileSessions(context.Background(), rec, coord.reg.inventories(), pass, time.Hour, quietLogger(t))
	elapsed := time.Since(start)

	if len(rec.applied) != n {
		t.Fatalf("judgements = %d, want %d (one per pending session)", len(rec.applied), n)
	}
	for _, j := range rec.applied {
		if j.Verdict != content.VerdictUnknown {
			t.Fatalf("session %s verdict = %q, want unknown — nobody could be asked yet", j.SessionID, j.Verdict)
		}
	}
	// Half of ONE session's own bound: an instant refusal costs
	// microseconds, so this is generous headroom for a loaded machine while
	// still catching the defect, which costs at minimum the full bound —
	// and n of them, sequentially, at least n times that.
	if budget := pass.timeout / 2; elapsed > budget {
		t.Fatalf("reconcileSessions took %s for %d pending sessions (budget %s) — "+
			"it is waiting on a client that cannot attach until it returns", elapsed, n, budget)
	}
}

// The mistake round 1 made, pinned so nothing reintroduces it: if ANYTHING
// tells the vault presence is being tracked before this pass runs — round
// 1's WSServer.PrimePresence did it by calling the same ClientsAttached(0)
// this test calls directly — EnsureUnsealed stops refusing and starts
// suspending (internal/vault/presence.go's awaitClient, tracked branch), and
// since nothing can attach before the pass returns, every session pays its
// own bound in full. This is why PrimePresence was removed rather than kept:
// it did not fix anything at the point it ran, it only made the same failure
// slower.
func TestReconcileSessions_IfPresenceIsPrimedTooEarlyEachSessionCostsItsBound(t *testing.T) {
	const n = 3
	svc := sharedHelperService(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}
	coord := newCoordinator(t, provider)

	v := sealedVaultForReadopt(t)
	v.ClientsAttached(0) // the exact call PrimePresence made, this early
	coord.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}

	pending := passwordPendingSessions(n)
	routes := &stubRoutes{host: "host.example", cfg: helperConnection("u")}
	pass := readoptFixture(t, coord, routes, &stubAdopter{})
	pass.timeout = 80 * time.Millisecond

	rec := &recordingReconciler{pending: pending}
	start := time.Now()
	reconcileSessions(context.Background(), rec, coord.reg.inventories(), pass, time.Hour, quietLogger(t))
	elapsed := time.Since(start)

	// (n-1)*bound rather than n*bound: the vault coalesces one prompt per
	// pending state (internal/unlock.go's own "one raise, one answer"), and
	// a session whose own EnsureUnsealed call lands in the narrow window
	// between the previous one's abandon() and its cleanup joins that
	// ALREADY-ending prompt instead of raising a fresh one — costing it
	// microseconds rather than the full bound. That is real vault behaviour
	// under this test's own back-to-back calls, not the defect under test,
	// so the threshold allows for exactly one session finishing that way
	// and still requires every OTHER one to have paid its bound in full.
	want := time.Duration(n-1) * pass.timeout
	if elapsed < want-pass.timeout/2 {
		t.Fatalf("elapsed = %s, want at least close to (n-1)*bound (%s) — "+
			"priming presence before the pass no longer stalls it the way this test documents", elapsed, want)
	}
}

// The other half: a session the pre-listen pass could not judge is not
// abandoned. This drives the SAME retry App.Start now runs once
// Transport.Start has returned (a second reconcileSessions call, not a
// suspend inside the first) directly, because building a real Transport and
// a real client attach for this one fact would test the WebSocket rather
// than the retry.
func TestReconcileSessions_ASessionLeftPendingIsTakenBackOnceAttachedAndUnsealed(t *testing.T) {
	svc := sharedHelperService(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}

	// A REAL session, opened while the vault is unsealed (a person is
	// present, exactly as they were when they first connected this saved
	// password host) — the shell this whole test is about taking back.
	v := freshlySetUpVaultForReadopt(t)
	first := newCoordinator(t, provider)
	first.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
	binding := openHostedFixture(t, first, "pane-1")
	first.quit()

	// The restart: a fresh coordinator over the SAME far helper (sharedHelperPeer
	// keeps one session service for every lane, matching what the bridge
	// actually does), and the vault reseals — a fresh process, same as a
	// real restart's file-backed vault answers "sealed" until the passphrase
	// is entered again.
	v.Seal()
	if v.State() != vault.StateSealed {
		t.Fatalf("vault state = %v, want sealed after the simulated restart", v.State())
	}
	second := newCoordinator(t, provider)
	second.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
	pass := readoptFixture(t, second, routesFor(binding), &stubAdopter{})
	pass.timeout = 300 * time.Millisecond
	pending := []content.PendingSession{binding}

	// PASS ONE: the pre-listen pass. No client, sealed vault — refused
	// promptly, exactly like the test above, and left pending rather than
	// deleted (VerdictUnknown never sweeps the row).
	firstPass := &recordingReconciler{pending: pending}
	reconcileSessions(context.Background(), firstPass, second.reg.inventories(), pass, time.Hour, quietLogger(t))
	if len(firstPass.applied) != 1 || firstPass.applied[0].Verdict != content.VerdictUnknown {
		t.Fatalf("first pass = %+v, want exactly one unknown verdict", firstPass.applied)
	}

	// A client has now attached (Transport.Start's own trailing
	// notePresence, and then the real connection — neither reproduced here,
	// since what matters is only their effect: presence is known) and
	// unsealed the vault (the person's one gesture).
	v.ClientsAttached(1)
	if err := v.Unseal(context.Background(), vault.UnsealRequest{Passphrase: "hunter2"}); err != nil {
		t.Fatalf("Unseal: %v", err)
	}

	// PASS TWO: App.Start's retry, run exactly as Start runs it — the same
	// reconciler is asked again (session_reconcile.go's own contract:
	// idempotent, and a session that stayed pending is repeated), and this
	// time EnsureUnsealed's first branch answers before ever reaching a
	// requester: the vault is simply unsealed now.
	secondPass := &recordingReconciler{pending: pending}
	reconcileSessions(context.Background(), secondPass, second.reg.inventories(), pass, time.Hour, quietLogger(t))

	if len(secondPass.applied) != 1 || secondPass.applied[0].Verdict != content.VerdictLive {
		t.Fatalf("retry pass = %+v, want exactly one live verdict", secondPass.applied)
	}
	sid := session.ID(binding.SessionID)
	if _, err := second.sess.Get(sid); err != nil {
		t.Fatalf("the retried session is not in the registry sessions.live reads: %v", err)
	}
}

// suspendingUnlockRequester is an ask nobody answers: the prompt goes out to
// the client that is attached, the person never types into it, and
// RequestUnlock blocks until the attempt that raised the ask ends — the
// transport's RequestUnlock with a notification left unresolved.
type suspendingUnlockRequester struct {
	// raised receives one value per ask, the instant the ask is on the wire.
	// It is the observable a test waits on to know an attempt is SUSPENDED on
	// a prompt rather than refused at once (refusingUnlockRequester) or
	// answered by a fast path — the condition this test exists for, made a
	// fact instead of a bet on which goroutine runs first.
	raised chan struct{}
}

func (r *suspendingUnlockRequester) RequestUnlock(ctx context.Context, _ string) error {
	select {
	case r.raised <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

// The poll App.retryVaultSealedSessions runs (short, repeated attempts rather
// than one long suspend) is what takes a session back when an attempt met a
// sealed vault, lost to its own bound, and the vault was opened some OTHER
// way in the meantime. This drives that shape directly.
//
// WHAT nocx-1ebrs.28 REPAIRED HERE. This test's requester used to call
// Vault.Unseal from inside RequestUnlock, and it relied on an Unseal that
// resolved NO pending ask to leave that attempt hanging until its own bound:
// the attempt was lost, and the test proved the poll catches what it missed.
// nocx-1ebrs.7 makes an unseal retire the ask it answered, so that requester
// is released the instant it unseals — the attempt is ANSWERED instead of
// lost, and a test named for a missed attempt passed without one.
//
// THE STATE ITSELF IS NOT GONE, which is why this test is repaired rather
// than retired. The poll's attempts carry a short bound and a person cannot
// type a passphrase inside it, so an attempt is lost to its own bound with
// the ask still on the wire, and only a LATER attempt can take the session
// back once the vault is open. The requester above therefore answers nobody;
// the test waits for the ask to be on the wire, lets that attempt lose, and
// only then unseals. That is also the only order production can produce: the
// pre-listen pass runs before Transport.Start, so an unseal cannot land
// inside its attempts at all.
//
// The shape that was here — an unseal arriving WHILE an ask is on the wire —
// is not lost with it. internal/vault owns it where the seam to observe it
// lives: TestUnseal_RetiresAnAskAlreadyOnTheWire, and
// TestEnsureUnsealed_AnAskSuspendedWithNoClientIsNotRaisedAfterAnotherPathUnseals
// for the suspended half.
//
// WHY IT WAITS ON EVENTS, NEVER ON DURATIONS. An earlier version ran up to
// five 100ms attempts, betting that the leader goroutine EnsureUnsealed
// spawns (unlock.go's `go func(){ ... req.RequestUnlock ... }()`) would get
// scheduled and call Unseal within that wall-clock budget. On a loaded runner
// it sometimes was not: nothing here bounds how long the Go scheduler takes
// to run a freshly spawned goroutine, so counting attempts measured scheduler
// latency and mistook it for the retry mechanism failing to catch the unseal
// (mac4.log, ci-mac: "verdict after 5 short attempts = unknown, want live";
// nocx-8m3av). Every step below waits on an event instead: the ask on the
// wire, the attempt returned, the unseal done.
func TestReconcileSessions_APollOfShortAttemptsCatchesARawUnsealASuspendedOneMissed(t *testing.T) {
	svc := sharedHelperService(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}

	v := freshlySetUpVaultForReadopt(t)
	first := newCoordinator(t, provider)
	first.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
	binding := openHostedFixture(t, first, "pane-1")
	first.quit()

	v.Seal()
	requester := &suspendingUnlockRequester{raised: make(chan struct{}, 4)}
	v.SetUnlockRequester(requester)
	v.ClientsAttached(1) // a client IS attached, matching Transport.Start having already returned

	second := newCoordinator(t, provider)
	second.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
	pass := readoptFixture(t, second, routesFor(binding), &stubAdopter{})
	pass.timeout = 100 * time.Millisecond // vaultSealedRetryAttempt's own shape: short, so this is a poll
	pending := []content.PendingSession{binding}

	// ATTEMPT ONE raises the ask and nobody answers it: the attempt ends on
	// its own bound with the ask still up, which is the attempt this test is
	// named for missing.
	firstAttempt := &recordingReconciler{pending: pending}
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		reconcileSessions(context.Background(), firstAttempt, second.reg.inventories(), pass, time.Hour, quietLogger(t))
	}()
	select {
	case <-requester.raised:
	case <-time.After(10 * time.Second):
		t.Fatal("attempt one never raised an ask, so there was nothing suspended to miss")
	}
	select {
	case <-firstDone:
	case <-time.After(10 * time.Second):
		t.Fatal("attempt one never returned: its own bound did not end the suspended ask")
	}
	if len(firstAttempt.applied) != 1 {
		t.Fatalf("attempt one: judgements = %+v, want exactly one", firstAttempt.applied)
	}
	if got := firstAttempt.applied[0].Verdict; got != content.VerdictUnknown {
		t.Fatalf("attempt one verdict = %q, want unknown — an attempt this test needs LOST was answered, so nothing here is being missed", got)
	}

	// THE RAW UNSEAL, arriving between the attempts: what the container's
	// unsealIfSealed does, calling vault.unseal directly and never
	// vault.unlockResolved.
	if err := v.Unseal(context.Background(), vault.UnsealRequest{Passphrase: "hunter2"}); err != nil {
		t.Fatalf("the raw unseal: %v", err)
	}
	if got := v.State(); got != vault.StateUnsealed {
		t.Fatalf("vault state after the raw unseal = %v, want unsealed", got)
	}

	// Run the production post-Transport.Start retry pass end to end. It
	// stages remote helpers, reconciles, and discards any unconsumed stage.
	lanesBeforePoll := provider.laneCount()
	secondAttempt := &recordingReconciler{pending: pending}
	if _, keepGoing := retryVaultSealedPass(context.Background(), secondAttempt, map[string]struct{}{binding.SessionID: {}}, second.reg, pass, time.Hour, quietLogger(t)); !keepGoing {
		t.Fatal("production retry pass was canceled")
	}
	if got := provider.laneCount(); got != lanesBeforePoll+1 {
		t.Fatalf("production retry opened %d helper lanes; want exactly one staged lane reused by Readopt", got-lanesBeforePoll)
	}
	if got := len(second.reg.inventories()); got != 1 {
		t.Fatalf("after actual Readopt, inventories = %d, want one adopted helper", got)
	}
	second.reg.mu.Lock()
	pendingReadopts := len(second.reg.pendingReadopts)
	second.reg.mu.Unlock()
	if pendingReadopts != 0 {
		t.Fatalf("production retry left %d unconsumed staged helpers", pendingReadopts)
	}
	if got, ok := second.reg.hostFor(session.ID(binding.SessionID)); !ok || got.client == nil {
		t.Fatalf("Readopt did not register a connected helper: got=%p", got)
	}
	if len(secondAttempt.applied) != 1 || secondAttempt.applied[0].Verdict != content.VerdictLive {
		t.Fatalf("attempt two = %+v, want exactly one live verdict — the poll never caught the raw unseal", secondAttempt.applied)
	}
	if _, err := second.sess.Get(session.ID(binding.SessionID)); err != nil {
		t.Fatalf("poll readopt did not adopt the live session: %v", err)
	}
}

func TestCanceledReadoptReadinessDoesNotLeaveAStagedHelper(t *testing.T) {
	second := newCoordinatorWithoutFar(t, &fakeLaneProvider{owner: t.Name()})
	pass := &readoptPass{registry: second.reg, routes: &stubRoutes{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pending := []content.PendingSession{{SessionID: "session", Host: "host", ProfileID: "profile", Generation: "generation", HelperCommand: "/helper"}}
	if _, ok := stagePendingReadoptHelpersForPass(ctx, pass, pending, nil, vaultSealedRetryAttempt, quietLogger(t), nil); ok {
		t.Fatal("canceled readiness staging reported success")
	}
	second.reg.mu.Lock()
	got := len(second.reg.pendingReadopts)
	second.reg.mu.Unlock()
	if got != 0 {
		t.Fatalf("canceled readiness left %d staged helpers", got)
	}
}

func TestCoordinatorShutdownEndsAnUnclaimedReadoptLane(t *testing.T) {
	provider := &fakeLaneProvider{owner: t.Name(), peer: helperPeerWithoutSession(t)}
	coord := newCoordinatorWithoutFar(t, provider)
	sid := session.NewID()
	t.Cleanup(func() {
		coord.reg.discardReadoptHelper(sid)
		provider.awaitClosedPeers(t)
	})
	if err := coord.reg.stageReadoptHelper(t.Context(), &hostedShellBinding{
		reg: coord.reg, sid: sid, host: "host.example",
		install: installedHelper{generation: syntheticArtifactHash},
	}); err != nil {
		t.Fatalf("stage the helper for readoption: %v", err)
	}
	lane := provider.lane(0)
	coord.quit()
	select {
	case <-lane.Done():
	default:
		t.Fatal(lane.leakLine())
	}
}

func TestFailedReadoptDiscardsAnUnconsumedStagedHelper(t *testing.T) {
	second := newCoordinatorWithoutFar(t, &fakeLaneProvider{owner: t.Name()})
	sid := session.ID("session")
	second.reg.mu.Lock()
	second.reg.pendingReadopts[sid] = &hostedShellCarrier{f: &hostedShellBinding{reg: second.reg, sid: sid}, lanes: second.reg.lanes, log: second.reg.log}
	second.reg.mu.Unlock()
	pass := &readoptPass{registry: second.reg, routes: &stubRoutes{err: errors.New("route lookup failed")}, adopter: &stubAdopter{}}
	binding := content.PendingSession{SessionID: string(sid), Host: "host", Account: "account", ProfileID: "profile", Generation: "generation", HelperCommand: "/helper", PaneID: "pane"}
	if _, err := pass.Readopt(context.Background(), binding); err == nil {
		t.Fatal("incomplete binding unexpectedly readopted")
	}
	second.reg.mu.Lock()
	_, stillStaged := second.reg.pendingReadopts[sid]
	second.reg.mu.Unlock()
	if stillStaged {
		t.Fatal("failed Readopt left its staged helper in the registry")
	}
}

type ledgerPublishingAdopter struct {
	stubAdopter
	mu    sync.Mutex
	panes []string
}

func (a *ledgerPublishingAdopter) PublishLedgerReconciled(_ context.Context, paneID string) {
	a.mu.Lock()
	a.panes = append(a.panes, paneID)
	a.mu.Unlock()
}

func (a *ledgerPublishingAdopter) publishedPanes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.panes...)
}

// TestRetryVaultSealedPass_AttemptTimeoutDoesNotAbortLoopWhenParentAlive pins
// nocx-6ouza: a single staging attempt that outlives the short per-attempt
// timeout while the parent app context is still alive must NOT return false
// and kill retryVaultSealedSessions. Once the vault is unsealed on a later
// attempt, the session is reconciled and ledger.reconciled is published for
// its pane.
func TestRetryVaultSealedPass_AttemptTimeoutDoesNotAbortLoopWhenParentAlive(t *testing.T) {
	svc := sharedHelperService(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}

	v := freshlySetUpVaultForReadopt(t)
	first := newCoordinator(t, provider)
	first.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
	binding := openHostedFixture(t, first, "pane-vault-retry")
	first.quit()

	v.Seal()
	requester := &suspendingUnlockRequester{raised: make(chan struct{}, 4)}
	v.SetUnlockRequester(requester)
	v.ClientsAttached(1)

	second := newCoordinator(t, provider)
	second.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
	adopter := &ledgerPublishingAdopter{}
	pass := readoptFixture(t, second, routesFor(binding), &adopter.stubAdopter)
	pass.adopter = adopter

	// Cancel attempt one's per-session context deterministically as soon as the
	// unlock prompt is raised, rather than relying on wall-clock time.
	attemptCtxReady := make(chan context.CancelFunc, 1)
	pass.stageAttemptCtx = func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		c, cancel := context.WithCancel(parent)
		attemptCtxReady <- cancel
		return c, cancel
	}

	ids := map[string]struct{}{binding.SessionID: {}}
	attemptOne := &recordingReconciler{pending: []content.PendingSession{binding}}
	attemptOneDone := make(chan bool, 1)
	go func() {
		_, keepGoing := retryVaultSealedPass(context.Background(), attemptOne, ids, second.reg, pass, time.Hour, quietLogger(t))
		attemptOneDone <- keepGoing
	}()
	select {
	case <-requester.raised:
	case <-time.After(10 * time.Second):
		t.Fatal("attempt one never raised an unlock prompt")
	}
	cancelAttempt := <-attemptCtxReady
	cancelAttempt()
	select {
	case keepGoing := <-attemptOneDone:
		if !keepGoing {
			t.Fatal("retryVaultSealedPass returned false on a per-attempt staging expiry while the parent context is still alive")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("attempt one did not return after its per-attempt context was cancelled")
	}

	if err := v.Unseal(context.Background(), vault.UnsealRequest{Passphrase: "hunter2"}); err != nil {
		t.Fatalf("Unseal: %v", err)
	}
	pass.stageAttemptCtx = nil
	pass.timeout = readoptAttemptTimeout
	attemptTwo := &recordingReconciler{pending: []content.PendingSession{binding}}
	if _, keepGoing := retryVaultSealedPass(context.Background(), attemptTwo, ids, second.reg, pass, time.Hour, quietLogger(t)); !keepGoing {
		t.Fatal("retryVaultSealedPass returned false after vault unseal")
	}
	if len(attemptTwo.applied) != 1 || attemptTwo.applied[0].Verdict != content.VerdictLive {
		t.Fatalf("attempt two applied = %+v, want one live verdict", attemptTwo.applied)
	}
	if got := adopter.publishedPanes(); len(got) == 0 || got[0] != binding.PaneID {
		t.Fatalf("PublishLedgerReconciled panes = %v, want %q", got, binding.PaneID)
	}
}

type blockingFirstLaneProvider struct {
	slowHost    string
	slowStarted chan struct{}
	slowCalls   atomic.Int32
	inner       laneProvider
}

func (p *blockingFirstLaneProvider) LaneConn(
	ctx context.Context, host string, machine proto.Machine, generation proto.GenerationID,
	opts ...ssh.ConnectOption,
) (helperclient.HelperConn, ssh.DialTarget, error) {
	if host == p.slowHost {
		if p.slowCalls.Add(1) == 1 {
			close(p.slowStarted)
		}
		<-ctx.Done()
		return nil, ssh.DialTarget{}, ctx.Err()
	}
	return p.inner.LaneConn(ctx, host, machine, generation, opts...)
}

type multiHostRoutes struct {
	byProfile map[string]struct {
		host string
		cfg  *ssh.ConnectConfig
	}
}

func (r *multiHostRoutes) Resolve(profileID string) (string, *ssh.ConnectConfig, error) {
	entry, ok := r.byProfile[profileID]
	if !ok {
		return "", nil, errors.New("profile not found")
	}
	return entry.host, entry.cfg, nil
}

// TestRetryVaultSealedPass_SlowSessionDoesNotStarveNextSession pins nocx-6ouza
// review point 3: a slow/unreachable first session must get its own bounded
// per-session staging context and must not exhaust the pass or prevent a
// subsequent healthy session from being staged and reconciled in the same pass.
func TestRetryVaultSealedPass_SlowSessionDoesNotStarveNextSession(t *testing.T) {
	svc := sharedHelperService(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}

	first := newCoordinator(t, provider)
	fastBinding := openHostedFixture(t, first, "pane-fast")
	fastBinding.Cause = content.CauseVaultSealed
	first.quit()

	slowBinding := content.PendingSession{
		SessionID:     string(session.NewID()),
		Host:          "slow.example",
		Account:       "u",
		ProfileID:     "profile-slow",
		Generation:    syntheticArtifactHash,
		HelperCommand: "/opt/nocx/helper",
		PaneID:        "pane-slow",
		Cause:         content.CauseVaultSealed,
	}

	second := newCoordinator(t, provider)
	slowStarted := make(chan struct{})
	gated := &blockingFirstLaneProvider{
		slowHost:    slowBinding.Host,
		slowStarted: slowStarted,
		inner:       provider,
	}
	second.reg.lanes = gated
	adopter := &ledgerPublishingAdopter{}
	routes := &multiHostRoutes{
		byProfile: map[string]struct {
			host string
			cfg  *ssh.ConnectConfig
		}{
			slowBinding.ProfileID: {host: slowBinding.Host, cfg: helperConnection(slowBinding.Account)},
			fastBinding.ProfileID: {host: fastBinding.Host, cfg: helperConnection(fastBinding.Account)},
		},
	}
	t.Cleanup(adopter.endAdopted)
	pass := &readoptPass{registry: second.reg, routes: routes, adopter: adopter}

	var stageCall atomic.Int32
	slowCancelReady := make(chan context.CancelFunc, 1)
	pass.stageAttemptCtx = func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		if stageCall.Add(1) == 1 {
			c, cancel := context.WithCancel(parent)
			slowCancelReady <- cancel
			return c, cancel
		}
		return context.WithTimeout(parent, bound)
	}

	// Put slowBinding FIRST in Pending so any shared staging window would starve fastBinding.
	rec := &statefulPendingReconciler{pending: []content.PendingSession{slowBinding, fastBinding}}
	ids := map[string]struct{}{
		slowBinding.SessionID: {},
		fastBinding.SessionID: {},
	}
	done := make(chan bool, 1)
	go func() {
		_, keepGoing := retryVaultSealedPass(context.Background(), rec, ids, second.reg, pass, time.Hour, quietLogger(t))
		done <- keepGoing
	}()

	select {
	case <-slowStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("slow session staging never started")
	}
	cancelSlow := <-slowCancelReady
	cancelSlow()

	select {
	case keepGoing := <-done:
		if !keepGoing {
			t.Fatal("retryVaultSealedPass returned false while parent context is alive")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("retryVaultSealedPass hung after slow session attempt was cancelled")
	}

	pending, applied := rec.snapshot()
	if len(applied) != 1 || applied[0].SessionID != fastBinding.SessionID || applied[0].Verdict != content.VerdictLive {
		t.Fatalf("applied = %+v, want only fastBinding (%s) as live", applied, fastBinding.SessionID)
	}
	if len(pending) != 1 || pending[0].SessionID != slowBinding.SessionID {
		t.Fatalf("pending = %+v, want slowBinding kept pending for later retry", pending)
	}
	if got := gated.slowCalls.Load(); got != 1 {
		t.Fatalf("slow host Open calls = %d, want 1 (reconcileSessions must not re-dial failed stage)", got)
	}
	if got := adopter.publishedPanes(); len(got) != 1 || got[0] != fastBinding.PaneID {
		t.Fatalf("published panes = %v, want [%q]", got, fastBinding.PaneID)
	}
}

// TestVaultSealedReconcile_OverlapUnlockAndStartupPassSerializesSingleOwner
// pins nocx-6ouza review point 1: when Vault.Unseal fires while a startup poll
// pass is still in flight, the single worker serializes the queued unlock pass
// behind the in-flight startup pass instead of running two concurrent passes
// over shared helperRegistry.pendingReadopts.
func TestVaultSealedReconcile_OverlapUnlockAndStartupPassSerializesSingleOwner(t *testing.T) {
	svc := sharedHelperService(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}

	v := freshlySetUpVaultForReadopt(t)
	first := newCoordinator(t, provider)
	first.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
	binding := openHostedFixture(t, first, "pane-overlap")
	binding.Cause = content.CauseVaultSealed
	first.quit()

	v.Seal()
	requester := &suspendingUnlockRequester{raised: make(chan struct{}, 4)}
	v.SetUnlockRequester(requester)
	v.ClientsAttached(1)

	second := newCoordinator(t, provider)
	second.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
	adopter := &ledgerPublishingAdopter{}
	t.Cleanup(adopter.endAdopted)
	rec := &statefulPendingReconciler{pending: []content.PendingSession{binding}}

	var active, maxActive, calls atomic.Int32
	firstCancelReady := make(chan context.CancelFunc, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &App{
		helperRegistry:    second.reg,
		sessionReconciler: rec,
		sessionRoutes:     routesFor(binding),
		vaultState:        v,
		vaultRetryCtx:     ctx,
		vaultRetryCancel:  cancel,
		vaultRetryWake:    make(chan struct{}, 1),
		vaultSealedIDs:    map[string]struct{}{binding.SessionID: {}},
		vaultRetryAdopter: adopter,
		slogger:           quietLogger(t),
		vaultRetryStageAttemptCtx: func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			n := calls.Add(1)
			if n == 1 {
				c, cCancel := context.WithCancel(parent)
				wrapped := func() {
					cCancel()
				}
				firstCancelReady <- wrapped
				return c, func() {
					cCancel()
					active.Add(-1)
				}
			}
			c, cCancel := context.WithTimeout(parent, bound)
			return c, func() {
				cCancel()
				active.Add(-1)
			}
		},
	}
	v.SetOnUnsealed(func() { a.triggerVaultSealedReconcile("") })

	a.startVaultSealedRetry(map[string]struct{}{binding.SessionID: {}}, vaultSealedRetryBudget)

	// Wait until the startup pass is actively blocked inside staging.
	select {
	case <-requester.raised:
	case <-time.After(10 * time.Second):
		t.Fatal("startup pass never reached vault-gated staging")
	}
	cancelFirst := <-firstCancelReady

	// Unseal while the startup pass is STILL in flight.
	if err := v.Unseal(context.Background(), vault.UnsealRequest{Passphrase: "hunter2"}); err != nil {
		t.Fatalf("Unseal: %v", err)
	}
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("max concurrent staging passes while startup in flight = %d, want 1", got)
	}

	// Release the in-flight startup attempt; the same worker must immediately
	// run the queued unlock pass and reconcile the session cleanly.
	cancelFirst()

	waittest.WaitForTimeout(t, "serialized unlock pass after startup attempt", 10*time.Second, func() bool {
		pending, applied := rec.snapshot()
		return len(pending) == 0 && len(applied) > 0 && len(adopter.publishedPanes()) > 0
	})
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("max concurrent passes = %d, want 1 (single-flight owner violated)", got)
	}
	_, applied := rec.snapshot()
	if applied[0].Verdict != content.VerdictLive {
		t.Fatalf("verdict = %q, want live", applied[0].Verdict)
	}
	second.reg.mu.Lock()
	leftover := len(second.reg.pendingReadopts)
	second.reg.mu.Unlock()
	if leftover != 0 {
		t.Fatalf("leftover pendingReadopts = %d, want 0", leftover)
	}
}

type statefulPendingReconciler struct {
	mu      sync.Mutex
	pending []content.PendingSession
	applied []content.SessionJudgement
}

func (r *statefulPendingReconciler) Pending(context.Context) ([]content.PendingSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]content.PendingSession(nil), r.pending...), nil
}

func (r *statefulPendingReconciler) Apply(_ context.Context, j content.SessionJudgement) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.applied = append(r.applied, j)
	if j.Verdict == content.VerdictAbsent || j.Verdict == content.VerdictLive {
		out := r.pending[:0]
		for _, p := range r.pending {
			if p.SessionID != j.SessionID {
				out = append(out, p)
			}
		}
		r.pending = out
	} else if j.Verdict == content.VerdictUnknown {
		for i := range r.pending {
			if r.pending[i].SessionID == j.SessionID {
				r.pending[i].Cause = j.Cause
				r.pending[i].Detail = j.Detail
			}
		}
	}
	return nil
}

func (r *statefulPendingReconciler) SweepStale(context.Context, time.Duration) (int, error) {
	return 0, nil
}

func (r *statefulPendingReconciler) DropSpawnClaim(context.Context, string) error { return nil }

func (r *statefulPendingReconciler) snapshot() ([]content.PendingSession, []content.SessionJudgement) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]content.PendingSession(nil), r.pending...), append([]content.SessionJudgement(nil), r.applied...)
}

// TestVaultSealedReconcile_TriggersOnVaultUnsealAndLiveHostConnection pins
// nocx-6ouza: even after any startup poll has ended, unsealing the vault or
// establishing a live helper connection to the host triggers reconciliation for
// pending CauseVaultSealed sessions, clears pending, and publishes
// ledger.reconciled to the tab.
func TestVaultSealedReconcile_TriggersOnVaultUnsealAndLiveHostConnection(t *testing.T) {
	t.Run("vault unseal triggers reconcile and publishes ledger.reconciled", func(t *testing.T) {
		svc := sharedHelperService(t)
		provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}

		v := freshlySetUpVaultForReadopt(t)
		first := newCoordinator(t, provider)
		first.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
		binding := openHostedFixture(t, first, "pane-unseal-trigger")
		binding.Cause = content.CauseVaultSealed
		first.quit()

		v.Seal()

		second := newCoordinator(t, provider)
		second.reg.lanes = &vaultGatedLaneProvider{v: v, reason: "the ssh session needs its key", inner: provider}
		adopter := &ledgerPublishingAdopter{}
		t.Cleanup(adopter.endAdopted)
		rec := &statefulPendingReconciler{pending: []content.PendingSession{binding}}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := &App{
			helperRegistry:    second.reg,
			sessionReconciler: rec,
			sessionRoutes:     routesFor(binding),
			vaultState:        v,
			vaultRetryCtx:     ctx,
			vaultRetryCancel:  cancel,
			vaultRetryWake:    make(chan struct{}, 1),
			vaultSealedIDs:    map[string]struct{}{binding.SessionID: {}},
			vaultRetryAdopter: adopter,
			slogger:           quietLogger(t),
		}
		v.SetOnUnsealed(func() { a.triggerVaultSealedReconcile("") })

		if err := v.Unseal(context.Background(), vault.UnsealRequest{Passphrase: "hunter2"}); err != nil {
			t.Fatalf("Unseal: %v", err)
		}

		waittest.WaitForTimeout(t, "unseal-triggered reconcile and ledger.reconciled publication", 10*time.Second, func() bool {
			pending, applied := rec.snapshot()
			return len(pending) == 0 && len(applied) > 0 && len(adopter.publishedPanes()) > 0
		})
		_, applied := rec.snapshot()
		if applied[0].Verdict != content.VerdictLive {
			t.Fatalf("verdict = %q, want live", applied[0].Verdict)
		}
		if got := adopter.publishedPanes(); got[0] != binding.PaneID {
			t.Fatalf("published pane = %q, want %q", got[0], binding.PaneID)
		}
	})

	t.Run("live host connection via OpenHosted isolates hosts and prunes only confirmed verdicts", func(t *testing.T) {
		svc := sharedHelperService(t)
		provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}
		second := newCoordinator(t, provider)
		adopter := &ledgerPublishingAdopter{}
		t.Cleanup(adopter.endAdopted)

		bindingA := content.PendingSession{
			SessionID:     string(session.NewID()),
			Host:          "host-a.example",
			Account:       "u",
			ProfileID:     "profile-a",
			Generation:    syntheticArtifactHash,
			HelperCommand: "/opt/nocx/helper",
			PaneID:        "pane-host-a",
			Cause:         content.CauseVaultSealed,
		}
		bindingB := content.PendingSession{
			SessionID:     string(session.NewID()),
			Host:          "host.example",
			Account:       "u",
			ProfileID:     "profile-b",
			Generation:    syntheticArtifactHash,
			HelperCommand: "/opt/nocx/helper",
			PaneID:        "pane-host-b",
			Cause:         content.CauseVaultSealed,
		}
		rec := &statefulPendingReconciler{pending: []content.PendingSession{bindingA, bindingB}}
		routes := &multiHostRoutes{
			byProfile: map[string]struct {
				host string
				cfg  *ssh.ConnectConfig
			}{
				bindingA.ProfileID: {host: bindingA.Host, cfg: helperConnection(bindingA.Account)},
				bindingB.ProfileID: {host: bindingB.Host, cfg: helperConnection(bindingB.Account)},
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		wake := make(chan struct{}, 1)
		a := &App{
			helperRegistry:    second.reg,
			sessionReconciler: rec,
			sessionRoutes:     routes,
			vaultRetryCtx:     ctx,
			vaultRetryCancel:  cancel,
			vaultRetryWake:    wake,
			vaultSealedIDs: map[string]struct{}{
				bindingA.SessionID: {},
				bindingB.SessionID: {},
			},
			vaultRetryAdopter: adopter,
			slogger:           quietLogger(t),
		}
		second.reg.onHostConnected = func(host, _ string) { a.triggerVaultSealedReconcile(host) }

		// An event for an unrelated host must not wake the loop or start a pass.
		a.triggerVaultSealedReconcile("unrelated.example")
		if len(wake) != 0 {
			t.Fatal("unrelated host event signaled vaultRetryWake")
		}

		// Connect a real live helper to host.example via OpenHosted; its
		// registration fires onHostConnected("host.example", "u").
		openHostedFixture(t, second, "pane-live-host-b")

		waittest.WaitForTimeout(t, "host-connected reconcile and ledger.reconciled publication", 10*time.Second, func() bool {
			pending, applied := rec.snapshot()
			return len(pending) == 1 && len(applied) == 1 && len(adopter.publishedPanes()) == 1
		})
		pending, applied := rec.snapshot()
		if applied[0].SessionID != bindingB.SessionID || applied[0].Verdict != content.VerdictAbsent {
			t.Fatalf("applied = %+v, want bindingB (%s) absent", applied, bindingB.SessionID)
		}
		if pending[0].SessionID != bindingA.SessionID {
			t.Fatalf("remaining pending = %+v, want host-a bindingA untouched", pending)
		}
		if got := adopter.publishedPanes(); got[0] != bindingB.PaneID {
			t.Fatalf("published pane = %q, want %q", got[0], bindingB.PaneID)
		}
		a.vaultRetryMu.Lock()
		_, hasA := a.vaultSealedIDs[bindingA.SessionID]
		_, hasB := a.vaultSealedIDs[bindingB.SessionID]
		a.vaultRetryMu.Unlock()
		if !hasA {
			t.Fatal("host.example inventory falsely pruned host-a.example session from vaultSealedIDs")
		}
		if hasB {
			t.Fatal("resolved host.example session was not pruned from vaultSealedIDs")
		}
	})

	t.Run("ambiguous inventory does not prune vaultSealedIDs", func(t *testing.T) {
		svc := sharedHelperService(t)
		provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}
		second := newCoordinator(t, provider)

		// Two live tabs on the same host/account/generation produce two matching
		// inventories -> CauseAmbiguousInventory (VerdictUnknown).
		openHostedFixture(t, second, "pane-ambig-1")
		openHostedFixture(t, second, "pane-ambig-2")

		binding := content.PendingSession{
			SessionID:     string(session.NewID()),
			Host:          "host.example",
			Account:       "u",
			ProfileID:     "profile-1",
			Generation:    syntheticArtifactHash,
			HelperCommand: "/opt/nocx/helper",
			PaneID:        "pane-ambig-pending",
			Cause:         content.CauseVaultSealed,
		}
		rec := &statefulPendingReconciler{pending: []content.PendingSession{binding}}
		a := &App{
			helperRegistry:    second.reg,
			sessionReconciler: rec,
			sessionRoutes:     routesFor(binding),
			vaultSealedIDs:    map[string]struct{}{binding.SessionID: {}},
			slogger:           quietLogger(t),
		}
		pass := a.newVaultRetryPass(readoptAttemptTimeout)
		ids := map[string]struct{}{binding.SessionID: {}}
		if _, keepGoing := retryVaultSealedPass(context.Background(), rec, ids, second.reg, pass, time.Hour, quietLogger(t)); !keepGoing {
			t.Fatal("retryVaultSealedPass returned false")
		}
		a.pruneResolvedVaultSealedIDs(context.Background(), ids, nil)

		_, applied := rec.snapshot()
		if len(applied) != 1 || applied[0].Verdict != content.VerdictUnknown || applied[0].Cause != content.CauseAmbiguousInventory {
			t.Fatalf("applied = %+v, want unknown/ambiguousInventory", applied)
		}
		a.vaultRetryMu.Lock()
		_, stillTracked := a.vaultSealedIDs[binding.SessionID]
		a.vaultRetryMu.Unlock()
		if !stillTracked {
			t.Fatal("ambiguous inventory verdict falsely pruned session from vaultSealedIDs")
		}
	})
}

func canonicalHelperCmdForProtocol(protocol, hash string) string {
	return fmt.Sprintf("/home/u/.nocx/helper/%s-linux-amd64-%s/nocx-helper", protocol, hash)
}

// TestVaultSealedReconcile_IncompatibleGenerationsStopRetryingAndClearBanner
// pins nocx-xzi2t: pending CauseVaultSealed sessions belonging to incompatible
// canonical helper generations (57 and 58) must never dial or launch those
// binaries after Vault unlock, must move out of vaultSealed to an honest
// permanent cause (noInventory), must publish ledger.reconciled so an open tab
// updates its banner without reloading, and must be pruned from vaultSealedIDs
// so later passes never retry them while a compatible session still reconciles.
func TestVaultSealedReconcile_IncompatibleGenerationsStopRetryingAndClearBanner(t *testing.T) {
	svc := sharedHelperService(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}
	first := newCoordinator(t, provider)
	liveBinding := openHostedFixture(t, first, "pane-gen-59")
	liveBinding.Cause = content.CauseVaultSealed
	first.quit()

	v := freshlySetUpVaultForReadopt(t)
	second := newCoordinator(t, provider)
	adopter := &ledgerPublishingAdopter{}
	t.Cleanup(adopter.endAdopted)

	hash57 := "122bd08900000000000000000000000000000000000000000000000000000057"
	hash58 := "6f1765d400000000000000000000000000000000000000000000000000000058"
	binding57 := content.PendingSession{
		SessionID:     string(session.NewID()),
		Host:          "host.example",
		Account:       "u",
		ProfileID:     "profile-1",
		Generation:    hash57,
		HelperCommand: canonicalHelperCmdForProtocol("57", hash57),
		PaneID:        "pane-gen-57",
		Cause:         content.CauseVaultSealed,
	}
	binding58 := content.PendingSession{
		SessionID:     string(session.NewID()),
		Host:          "host.example",
		Account:       "u",
		ProfileID:     "profile-1",
		Generation:    hash58,
		HelperCommand: canonicalHelperCmdForProtocol("58", hash58),
		PaneID:        "pane-gen-58",
		Cause:         content.CauseVaultSealed,
	}
	rec := &statefulPendingReconciler{pending: []content.PendingSession{binding57, binding58, liveBinding}}
	routes := routesFor(liveBinding)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &App{
		helperRegistry:    second.reg,
		sessionReconciler: rec,
		sessionRoutes:     routes,
		vaultState:        v,
		vaultRetryCtx:     ctx,
		vaultRetryCancel:  cancel,
		vaultRetryWake:    make(chan struct{}, 1),
		vaultSealedIDs: map[string]struct{}{
			binding57.SessionID:   {},
			binding58.SessionID:   {},
			liveBinding.SessionID: {},
		},
		vaultRetryAdopter: adopter,
		slogger:           quietLogger(t),
	}

	lanesBefore := provider.laneCount()
	a.triggerVaultSealedReconcile("")

	waittest.WaitForTimeout(t, "incompatible generations settled and live session reconciled", 10*time.Second, func() bool {
		pending, applied := rec.snapshot()
		if len(applied) < 3 || len(pending) != 2 {
			return false
		}
		for _, p := range pending {
			if p.Cause == content.CauseVaultSealed {
				return false
			}
		}
		a.vaultRetryMu.Lock()
		done := len(a.vaultSealedIDs) == 0 && !a.vaultRetryRunning
		a.vaultRetryMu.Unlock()
		return done && len(adopter.publishedPanes()) == 3
	})

	// Only the compatible session may have opened an SSH lane; 57 and 58 must
	// have been rejected before dialing.
	if got := provider.laneCount() - lanesBefore; got != 1 {
		t.Fatalf("lanes opened = %d, want 1 (only compatible session)", got)
	}
	pending, applied := rec.snapshot()
	byID := make(map[string]content.PendingSession, len(pending))
	for _, p := range pending {
		byID[p.SessionID] = p
	}
	for _, old := range []content.PendingSession{binding57, binding58} {
		got, ok := byID[old.SessionID]
		if !ok {
			t.Fatalf("pending missing %s", old.SessionID)
		}
		if got.Cause != content.CauseNoInventory {
			t.Fatalf("session %s cause = %q, want %q", old.SessionID, got.Cause, content.CauseNoInventory)
		}
		if got.Detail == "" {
			t.Fatalf("session %s detail is empty", old.SessionID)
		}
	}
	foundLive := false
	for _, j := range applied {
		if j.SessionID == liveBinding.SessionID && j.Verdict == content.VerdictLive {
			foundLive = true
		}
	}
	if !foundLive {
		t.Fatalf("applied = %+v, want compatible session %s live", applied, liveBinding.SessionID)
	}
	panes := make(map[string]bool)
	for _, p := range adopter.publishedPanes() {
		panes[p] = true
	}
	for _, want := range []string{binding57.PaneID, binding58.PaneID, liveBinding.PaneID} {
		if !panes[want] {
			t.Fatalf("published panes = %v, missing %q", adopter.publishedPanes(), want)
		}
	}
	a.vaultRetryMu.Lock()
	remaining := len(a.vaultSealedIDs)
	a.vaultRetryMu.Unlock()
	if remaining != 0 {
		t.Fatalf("vaultSealedIDs remaining = %d, want 0", remaining)
	}

	// Re-triggering reconciliation must not dial or re-apply 57/58.
	appliedBefore := len(applied)
	lanesBefore = provider.laneCount()
	a.triggerVaultSealedReconcile("")
	_, appliedAfter := rec.snapshot()
	if len(appliedAfter) != appliedBefore {
		t.Fatalf("second trigger applied %d entries, want %d", len(appliedAfter), appliedBefore)
	}
	if got := provider.laneCount() - lanesBefore; got != 0 {
		t.Fatalf("second trigger opened %d lanes, want 0", got)
	}
}

type exitStatusOnlyLaneProvider struct {
	inner laneProvider
}

func (p *exitStatusOnlyLaneProvider) LaneConn(
	ctx context.Context, host string, machine proto.Machine, generation proto.GenerationID,
	opts ...ssh.ConnectOption,
) (helperclient.HelperConn, ssh.DialTarget, error) {
	conn, target, err := p.inner.LaneConn(ctx, host, machine, generation, opts...)
	if err != nil {
		return nil, target, err
	}
	return &exitStatusOnlyLaneConn{HelperConn: conn, neverLost: make(chan struct{})}, target, nil
}

// exitStatusOnlyLaneConn matches client.LaneConn.Done semantics: a remote
// process exiting with a status (such as ExitVersionMismatch) is reported via
// Wait rather than closing the transport-loss channel.
type exitStatusOnlyLaneConn struct {
	helperclient.HelperConn
	neverLost chan struct{}
}

func (c *exitStatusOnlyLaneConn) Done() <-chan struct{} { return c.neverLost }

// TestVaultSealedReconcile_HandshakeVersionMismatchPrunesWithoutRetry pins
// nocx-xzi2t for non-canonical paths (or a binary lying about its directory):
// after a single version-mismatch handshake, the lane is closed, the session
// moves from vaultSealed to noInventory, ledger.reconciled is published, and it
// is removed from vaultSealedIDs so no second attempt is made.
func TestVaultSealedReconcile_HandshakeVersionMismatchPrunesWithoutRetry(t *testing.T) {
	provider := &fakeLaneProvider{
		owner: t.Name(),
		peer: func(in io.Reader, _ io.Writer) int {
			var buf [1024]byte
			_, _ = in.Read(buf[:])
			return host.ExitVersionMismatch
		},
	}
	v := freshlySetUpVaultForReadopt(t)
	second := newCoordinatorWithoutFar(t, provider)
	second.reg.lanes = &exitStatusOnlyLaneProvider{inner: provider}
	adopter := &ledgerPublishingAdopter{}
	t.Cleanup(func() { provider.awaitClosedPeers(t) })

	binding := content.PendingSession{
		SessionID:     string(session.NewID()),
		Host:          "host.example",
		Account:       "u",
		ProfileID:     "profile-1",
		Generation:    syntheticArtifactHash,
		HelperCommand: "/opt/nocx/helper",
		PaneID:        "pane-handshake-mismatch",
		Cause:         content.CauseVaultSealed,
	}
	rec := &statefulPendingReconciler{pending: []content.PendingSession{binding}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &App{
		helperRegistry:    second.reg,
		sessionReconciler: rec,
		sessionRoutes:     routesFor(binding),
		vaultState:        v,
		vaultRetryCtx:     ctx,
		vaultRetryCancel:  cancel,
		vaultRetryWake:    make(chan struct{}, 1),
		vaultSealedIDs:    map[string]struct{}{binding.SessionID: {}},
		vaultRetryAdopter: adopter,
		slogger:           quietLogger(t),
	}

	a.triggerVaultSealedReconcile("")

	waittest.WaitForTimeout(t, "handshake mismatch pruned and published", 10*time.Second, func() bool {
		pending, _ := rec.snapshot()
		a.vaultRetryMu.Lock()
		done := len(a.vaultSealedIDs) == 0 && !a.vaultRetryRunning
		a.vaultRetryMu.Unlock()
		return done && len(pending) == 1 && pending[0].Cause == content.CauseNoInventory && len(adopter.publishedPanes()) == 1
	})

	if got := provider.laneCount(); got != 1 {
		t.Fatalf("lanes opened = %d, want 1", got)
	}
	lane := provider.lane(0)
	if got := lane.closeCount(); got != 1 {
		t.Fatalf("lane Close count = %d, want 1", got)
	}
	select {
	case <-lane.Done():
	default:
		t.Fatal(lane.leakLine())
	}
	a.vaultRetryMu.Lock()
	_, stillTracked := a.vaultSealedIDs[binding.SessionID]
	a.vaultRetryMu.Unlock()
	if stillTracked {
		t.Fatal("handshake mismatch session stayed in vaultSealedIDs")
	}

	a.triggerVaultSealedReconcile("")
	if got := provider.laneCount(); got != 1 {
		t.Fatalf("second trigger opened another lane: total = %d, want 1", got)
	}
}

type concurrencyTrackingLaneProvider struct {
	inner    laneProvider
	openNow  atomic.Int32
	peakOpen atomic.Int32
}

func (p *concurrencyTrackingLaneProvider) LaneConn(
	ctx context.Context, host string, machine proto.Machine, generation proto.GenerationID,
	opts ...ssh.ConnectOption,
) (helperclient.HelperConn, ssh.DialTarget, error) {
	conn, target, err := p.inner.LaneConn(ctx, host, machine, generation, opts...)
	if err != nil {
		return nil, target, err
	}
	cur := p.openNow.Add(1)
	for {
		prev := p.peakOpen.Load()
		if cur <= prev || p.peakOpen.CompareAndSwap(prev, cur) {
			break
		}
	}
	return &trackingCloseConn{HelperConn: conn, onClose: func() { p.openNow.Add(-1) }}, target, nil
}

type trackingCloseConn struct {
	helperclient.HelperConn
	once    sync.Once
	onClose func()
}

func (c *trackingCloseConn) Close() error {
	err := c.HelperConn.Close()
	c.once.Do(c.onClose)
	return err
}

// TestRetryVaultSealedPass_ReconcilesOneStagedLaneAtATime pins nocx-xzi2t:
// multiple compatible pending sessions on the same host must never hold N
// unconsumed staged SSH lanes open simultaneously.
func TestRetryVaultSealedPass_ReconcilesOneStagedLaneAtATime(t *testing.T) {
	svc := sharedHelperService(t)
	base := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}
	tracking := &concurrencyTrackingLaneProvider{inner: base}
	second := newCoordinator(t, base)
	second.reg.lanes = tracking
	t.Cleanup(func() { base.awaitClosedPeers(t) })

	var pending []content.PendingSession
	ids := make(map[string]struct{})
	for i := range 3 {
		b := content.PendingSession{
			SessionID:     string(session.NewID()),
			Host:          "host.example",
			Account:       "u",
			ProfileID:     "profile-1",
			Generation:    syntheticArtifactHash,
			HelperCommand: "/opt/nocx/helper",
			PaneID:        fmt.Sprintf("pane-seq-%d", i),
			Cause:         content.CauseVaultSealed,
		}
		pending = append(pending, b)
		ids[b.SessionID] = struct{}{}
	}
	rec := &statefulPendingReconciler{pending: pending}
	routes := &multiHostRoutes{
		byProfile: map[string]struct {
			host string
			cfg  *ssh.ConnectConfig
		}{
			"profile-1": {host: "host.example", cfg: helperConnection("u")},
		},
	}
	pass := &readoptPass{registry: second.reg, routes: routes, adopter: &stubAdopter{}, timeout: readoptAttemptTimeout}
	if _, keepGoing := retryVaultSealedPass(context.Background(), rec, ids, second.reg, pass, time.Hour, quietLogger(t)); !keepGoing {
		t.Fatal("retryVaultSealedPass returned false")
	}
	if got := tracking.peakOpen.Load(); got != 1 {
		t.Fatalf("peak concurrent open readopt lanes = %d, want 1", got)
	}
	if got := tracking.openNow.Load(); got != 0 {
		t.Fatalf("open readopt lanes after pass = %d, want 0", got)
	}
	leftPending, applied := rec.snapshot()
	if len(leftPending) != 0 || len(applied) != 3 {
		t.Fatalf("pending = %d applied = %d, want 0 and 3", len(leftPending), len(applied))
	}
}

// TestVaultSealedReconcile_NonVaultStageFailureClearsFalseVaultSealedBanner
// pins nocx-xzi2t: once Vault is unsealed and staging reaches a non-vault
// error (such as connection refused), the session must not keep showing
// vaultSealed to the user.
func TestVaultSealedReconcile_NonVaultStageFailureClearsFalseVaultSealedBanner(t *testing.T) {
	provider := &fakeLaneProvider{owner: t.Name(), laneErr: syscall.ECONNREFUSED}
	v := freshlySetUpVaultForReadopt(t)
	second := newCoordinator(t, provider)
	adopter := &ledgerPublishingAdopter{}

	binding := content.PendingSession{
		SessionID:     string(session.NewID()),
		Host:          "host.example",
		Account:       "u",
		ProfileID:     "profile-1",
		Generation:    syntheticArtifactHash,
		HelperCommand: "/opt/nocx/helper",
		PaneID:        "pane-refused",
		Cause:         content.CauseVaultSealed,
	}
	rec := &statefulPendingReconciler{pending: []content.PendingSession{binding}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &App{
		helperRegistry:    second.reg,
		sessionReconciler: rec,
		sessionRoutes:     routesFor(binding),
		vaultState:        v,
		vaultRetryCtx:     ctx,
		vaultRetryCancel:  cancel,
		vaultRetryWake:    make(chan struct{}, 1),
		vaultSealedIDs:    map[string]struct{}{binding.SessionID: {}},
		vaultRetryAdopter: adopter,
		slogger:           quietLogger(t),
	}

	a.triggerVaultSealedReconcile("")

	waittest.WaitForTimeout(t, "non-vault stage error replaces vaultSealed cause", 10*time.Second, func() bool {
		pending, _ := rec.snapshot()
		a.vaultRetryMu.Lock()
		idle := !a.vaultRetryRunning
		a.vaultRetryMu.Unlock()
		return idle && len(pending) == 1 && pending[0].Cause == content.CauseConnectionRefused && len(adopter.publishedPanes()) == 1
	})
	if got := adopter.publishedPanes()[0]; got != binding.PaneID {
		t.Fatalf("published pane = %q, want %q", got, binding.PaneID)
	}
}
