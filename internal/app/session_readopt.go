package app

// Taking a helper-hosted session back after this coordinator replaced the one
// that opened it (nocx-k6p18.30) — the composition root's half.
//
// READ session_reconcile.go FIRST. This file adds a step to the pass that file
// describes; it does not add a second pass. The two are the same reader of the
// same durable binding, and splitting them would put two answers to "does this
// session still exist" in one process — which is the shape AD-8 forbids and
// the shape that would let a re-adoption succeed while a verdict said absent.
//
// WHAT IT ADDS. Reconciliation reaches a verdict by asking an inventory that
// this coordinator already holds. On a COLD start it holds none: helper
// channels are opened by `OpenHosted`, so a process that has opened no tab has
// no helper, and every carried-over session was `unknown/noInventory` for ever.
// The step below is what turns the binding into a helper connection: it dials
// the generation the binding names, asks it once for its sessions, and — when
// the session is there and this coordinator may have it — attaches to the
// EXISTING host session rather than spawning a second shell.
//
// A FAILURE IS STILL NEVER A VERDICT, and that rule is what shapes every
// return here. Every way this can fail returns an ERROR, which reconcile turns
// into `unknown` with the cause it failed for, exactly as a failed
// `LiveSessions` already does. The one path to `absent` is unchanged: an
// inventory that owns the id space was asked, ANSWERED, and does not report
// the session. A re-adoption that fails after the helper has answered "it is
// live" still reports live — the session exists; this coordinator merely could
// not take it — because `absent` deletes a recording and "I could not attach"
// is not evidence that a build stopped.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
)

// sessionReadopter is the step reconcileSessions consults for a carried-over
// session no inventory it already holds can judge.
//
// THREE ANSWERS, AND THEY ARE NOT THREE VERDICTS:
//
//	(inv, nil)  the helper the binding names answered. The caller judges with
//	            it, exactly as it judges with an inventory it already had.
//	(nil, nil)  no route was recorded, so nobody may be asked. The caller's
//	            own `noInventory` stands, which is the behaviour that existed
//	            before this file.
//	(nil, err)  the helper could not be reached, or must not be. The caller
//	            turns the error into `unknown` with its cause.
//
// Whether the session was actually TAKEN BACK is deliberately not one of the
// answers. Re-adoption is a side effect of asking, and a verdict must not
// depend on it: a session the helper reports live is live whether or not this
// coordinator managed to attach to it.
type sessionReadopter interface {
	Readopt(ctx context.Context, p content.PendingSession) (sessionInventory, error)
}

// hostRouteResolver resolves a saved connection into the host and connect
// options that reach it. It is transport.ProfileResolver's shape, declared
// here as the narrow seam this file needs: re-adoption may resolve a stored
// connection and may do nothing else with the profile store.
type hostRouteResolver interface {
	Resolve(profileID string) (host string, cfg *ssh.ConnectConfig, err error)
}

// localHelperRoute reaches THIS machine's own daemon (nocx-ie23r.2, extended by
// nocx-ie23r.5). It is a seam of its own rather than a second method on
// hostRouteResolver because the two have nothing in common but the generation:
// a remote route is a saved connection and an ssh dial, a local one is a socket
// in the person's own home, and folding one into the other would put a profile
// lookup on a path that has no profile. helper_local.go's localHelperOpener is
// the only implementation.
//
// IT IS ALSO THE CARRIER, and that composition is the point rather than
// convenience: the connection this route asks about a generation is not the
// connection an attachment rides (the ask may not start a daemon; an attachment
// is an open-shaped act on this machine's daemon), and the object that owns
// both is the one that owns this machine's route. See helper_local.go for the
// two dial rules.
type localHelperRoute interface {
	LocalSessions(ctx context.Context, generation string) ([]client.SessionEntry, error)
	hostedCarrier
	// Release gives up the connection this route opened for ONE session that
	// did not come back. It exists because the connection is opened before the
	// attach can succeed (the lifecycle question comes first, on the same
	// connection) and cannot be opened twice without breaking that pairing —
	// so the outcome the route cannot see is told to it. A refused attach is
	// not exotic: it is what a second coordinator meets on every session
	// another one holds, and a socket per refusal kept until the process ends
	// is a cost nobody would choose.
	Release(sid string)
	// noteHeld records that this daemon holds a session, which is the fact
	// paneScreen.owner routes by (nocx-50w7p.5). A RE-ADOPTION is one of the
	// two moments a session enters that set — the other is OpenHosted — so it
	// is here rather than left to a caller to remember: a pane taken back is a
	// pane this daemon is holding, and the scan the screen read does must say
	// so.
	noteHeld(sid session.ID)
	// forgetHeld is the other end of the same interval, for the outcome where
	// the daemon answered and does not hold the session: it is the only path to
	// `absent`, and a pane that leaves this set must leave it here or the owner
	// would keep routing to a terminal that is gone.
	forgetHeld(sid session.ID)
}

// hostedCarrier is the connection a re-attachment is made over: it takes the
// attachment a re-adopted pane's output and keystrokes ride, and it answers the
// one other question the pass asks about a session it is taking back — the
// lifecycle identity its shell is still speaking with (nocx-k6p18.31).
//
// ONE INTERFACE RATHER THAN TWO CALLBACKS, because on each route both are
// properties of ONE connection and the choice of connection is the whole of
// what differs: remotely the helper channel's client, which the registry owns,
// and locally the coordinator's own connection to this machine's daemon, which
// the opener owns. *client.Client satisfies it; so does localHelperOpener, by
// forwarding both to the connection it holds.
type hostedCarrier interface {
	Attach(ctx context.Context, params proto.AttachParams, opts ...client.AttachOption) (*client.AttachedSession, error)
	AdoptLifecycle(ctx context.Context, id client.HostSessionID) (*proto.LifecycleLaunch, error)
	// LifecycleComplete carries one already-authenticated completion DOWN to
	// the helper session it names (owner decision 2026-09-19) — the third
	// property of the ONE connection a re-attachment is made over. The
	// replacement kernel authenticates the shell's completions exactly as the
	// coordinator that opened the pane did, and the authenticated half has to
	// travel down the same connection the adoption was made on; a carrier
	// that could not say this would re-adopt a pane whose blocks stop
	// reaching the runtime that owns it.
	LifecycleComplete(ctx context.Context, params proto.LifecycleCompleteParams) error
	// LifecycleEntered is LifecycleComplete's sibling for an authenticated
	// environment entry (nocx-2v80t.3.21) — the same connection, the same
	// reason: a re-adopted pane's completions and its environment entries
	// both have to keep reaching the runtime that owns it.
	LifecycleEntered(ctx context.Context, params proto.LifecycleEnteredParams) error
}

// sessionAdopter installs the transport-owned half of a re-adopted session:
// the replay ring at the offset the recording ends at, the hole observer, the
// output pump and the exit monitor. HoldSessionEndFor arms the per-session
// end hold (nocx-zg3k3.5.11 Round 4): the session's shell exit waits the
// given drain — the attachment's lifecycle cursor reaching the window's
// head — before its teardown may unregister the replay's lane.
// *transport.WSServer satisfies it; the interface exists so this pass is
// testable without a WebSocket server, and so the composition root keeps
// naming the direction of the dependency.
type sessionAdopter interface {
	ReadoptHostedSession(ctx context.Context, sid session.ID, reattach transport.HostedSessionReattach) error
	HoldSessionEndFor(sid session.ID, drained <-chan struct{})
}

// readoptPass is the collaborator reconcileSessions calls. It holds the
// helper registry (which owns helper channels), the connection resolver, the
// transport half, and the consent store's own resolver factory.
type readoptPass struct {
	registry *helperRegistry
	routes   hostRouteResolver
	adopter  sessionAdopter
	// local is this machine's own route (nocx-ie23r.2, extended by
	// nocx-ie23r.5). It is a separate collaborator because it needs neither
	// of the two above: a local binding names no saved connection, so there
	// is nothing to resolve, and its daemon is reached over a socket in the
	// person's own home rather than over an ssh exec lane. Nil is a
	// legitimate wiring — a composition root that has no endpoint directory —
	// and makes a local binding answer exactly as it did before this existed:
	// `noInventory`.
	local localHelperRoute
	// timeout bounds one attempt; zero means readoptAttemptTimeout. It is a
	// field rather than only a constant so the bound can be DRIVEN — a guard
	// whose failure path no test can reach is a guard nobody has seen work.
	timeout time.Duration
	// publishScreen is the screen plane's transport half, the same seam the
	// fresh-open path carries: a restored pane's runtime is still publishing
	// snapshots, and without this registration they would land at a client
	// that forwards them nowhere. Nil is a legitimate wiring.
	publishScreen func(sid session.ID, revision uint64, doc []byte) bool
	publishEffect func(sid session.ID, effect proto.EffectFrame) bool
	// blockRows is the streamed block output's transport half, the same seam
	// the fresh-open path carries: a restored pane's runtime goes on streaming
	// the rows that leave its screen (helper_block_rows.go). Nil wires nothing.
	blockRows blockRowsSink
}

var _ sessionReadopter = (*readoptPass)(nil)

// pipeOpenedAt answers when the session's pipe was really opened, from the
// helper's own session record -- the daemon's spawn moment, carried on the
// inventory's startedAt (RFC3339Nano). A re-adopted session is THE SAME
// session, so this -- not the adoption, and not the recording's persist
// time -- is the opened-at its pane-scoped floors must use
// (nocx-zg3k3.5.3, REVIEW-1). A record without a readable moment falls
// back to the carried-over mark.
func pipeOpenedAt(mine *client.SessionEntry, fallback time.Time) time.Time {
	if mine == nil || mine.StartedAt == "" {
		return fallback
	}
	opened, err := time.Parse(time.RFC3339Nano, mine.StartedAt)
	if err != nil {
		return fallback
	}
	return opened
}

// readoptAttemptTimeout bounds ONE session's attempt.
//
// THE PASS IS SYNCHRONOUS AND THE BOUND IS WHY IT CAN BE. It runs before the
// WebSocket server listens, deliberately: a client that asked `sessions.live`
// while the pass was still running would be told the coordinator holds nothing
// and would open a fresh shell beside the one still running — the exact defect
// this bead was filed for, reintroduced as a race. So the pass must finish
// first, and the only thing that makes "finish first" safe is that it cannot
// take forever. A host that is switched off must cost this much and not a
// startup that never completes.
//
// Per ATTEMPT rather than per pass: with one budget for the whole pass, one
// unreachable host would spend it and every session after it would be reported
// timed out without ever having been asked, which is a false statement about
// hosts that were fine.
const readoptAttemptTimeout = 15 * time.Second

// readoptConsentRefusal reports only the machine's consent decision. The
// host's integration method governs new openings and helper panels, not a live
// shell being re-adopted (ADR-727g63tr §1).
func readoptConsentRefusal(outcome Outcome, host string) string {
	if outcome == ConsentRequired {
		return "nocx has not been told whether it may use its helper on " + host +
			" — reconnect that connection to be asked"
	}
	return "this machine no longer consents to the nocx helper"
}

// readoptMachineConsent is shared by staging and live re-adoption so they make
// the same machine-keyed decision. Empty fingerprints retain the existing
// behavior: there is no machine consent lookup to perform.
func readoptMachineConsent(reg *helperRegistry, p content.PendingSession) string {
	if reg == nil || reg.consent == nil || p.Fingerprint == "" {
		return ""
	}
	resolver := newResolver(withStore(reg.consent), withHelperArtifactAvailable(true))
	if got := resolver.forMachine(Machine{Fingerprint: p.Fingerprint}); got != DesiredHelper {
		return readoptConsentRefusal(got, p.Host)
	}
	return ""
}

// resumable answers whether a carried-over row is a shell this coordinator may
// take back: one that records the pane it was the pipe of.
//
// A SESSION NOBODY SHOWED IS NOT RESUMED (design §5.2, nocx-oalo1.8.3). A row
// with no pane is either a hidden candidate of an open order that died, or a
// shell a quiet swap replaced; neither was ever a pane's shell, and taking one
// back would recreate a race nobody is running — two sessions for one pane,
// one of them with no surface. The pane's own winner is the row that carries
// it, and that one IS restored with its cursor. Answering no inventory for the
// rest leaves their verdict `unknown`, which is honest: nobody has decided
// their fate, and the age bound is what eventually removes them.
//
// A CLAIM IS NOT A SESSION. A durable spawn claim records the pane it is about
// but no generation, because it names a request rather than an id space; nobody
// can be asked whether it exists, so it is never resumed.
func resumable(p content.PendingSession) bool { return p.PaneID != "" && p.Generation != "" }

// Readopt is one attempt for one carried-over session.
// stageReadopt prepares the registry-owned remote helper channel for one pending
// session after the vault readiness poll can reach its credentials. Readopt
// consumes this exact helper; errors leave no staged channel behind.
func (rp *readoptPass) stageReadopt(ctx context.Context, p content.PendingSession) error {
	if rp == nil || rp.registry == nil || rp.routes == nil || p.SessionID == "" || p.Generation == "" || p.Host == "" || p.ProfileID == "" || p.HelperCommand == "" {
		return errors.New("incomplete remote readopt binding")
	}
	host, cfg, err := rp.routes.Resolve(p.ProfileID)
	if err != nil {
		return fmt.Errorf("resolve the connection this session was opened on: %w", err)
	}
	if cfg == nil {
		return errors.New("the connection this session was opened on resolved to nothing")
	}
	opts := session.SSHOptionsFromConfig(cfg)
	if account := accountFromOptions(opts); host != p.Host || account != p.Account {
		return fmt.Errorf("the saved connection no longer resolves to the host and account holding this session")
	}
	if refusal := readoptMachineConsent(rp.registry, p); refusal != "" {
		return errors.New(refusal)
	}
	f := &hostedShellBinding{
		reg: rp.registry, sid: session.ID(p.SessionID), host: p.Host, account: p.Account, fp: p.Fingerprint,
		opts:    append(opts, ssh.WithHostKeyPin(p.Fingerprint)),
		install: installedHelper{dir: path.Dir(p.HelperCommand), generation: p.Generation, command: p.HelperCommand},
	}
	return rp.registry.stageReadoptHelper(ctx, f)
}

// CloseClaimedSession asks this machine's daemon whether the request a durable
// claim recorded is over, at the generation the claim named (nocx-oalo1.8.7,
// design §5.2).
//
// IT IS AN OPTIONAL HALF OF THE READOPTER rather than a fourth answer on it:
// the readopter answers questions about SESSIONS, and a claim is the row that
// exists because no session id was ever learned. A readopter with no local
// route has nothing to ask on this machine's behalf and says so with unknown,
// which leaves the claim standing — the same conservative answer every other
// failure produces.
func (rp *readoptPass) CloseClaimedSession(ctx context.Context, p content.PendingSession) (client.ClaimOutcome, error) {
	if rp == nil {
		return client.ClaimUnknown, nil
	}
	// WHICH MACHINE RUNS THE REQUEST (ALX-2174). A local claim names this
	// machine's helper and no installed command; a far claim carries the
	// command the bridge execs there. The row is the only fact that can tell
	// them apart at a restart, and asking the wrong one would judge somebody
	// else's id space.
	if p.HelperCommand == "" {
		return rp.closeLocalClaim(ctx, p)
	}
	return rp.closeFarClaim(ctx, p)
}

func (rp *readoptPass) closeFarClaim(ctx context.Context, p content.PendingSession) (client.ClaimOutcome, error) {
	if rp.registry == nil || p.ClaimGeneration == "" {
		return client.ClaimUnknown, nil
	}
	// THE SAME PINNED ROUTE, NO INSTALL AND NO SPAWN (ALX-2174). The claim is
	// settled by the helper that would have run the request: its installed
	// binary, on the host and account the row recorded, with the host key the
	// open verified. An install here would write to somebody's machine to ask
	// a question about a request that may already be over.
	host, cfg, err := rp.routeFor(p)
	if err != nil {
		return client.ClaimUnknown, err
	}
	opts := session.SSHOptionsFromConfig(cfg)
	if p.Fingerprint != "" {
		opts = append(opts, ssh.WithHostKeyPin(p.Fingerprint))
	}
	installed := installedHelper{
		dir:        path.Dir(p.HelperCommand),
		generation: p.ClaimGeneration,
		command:    p.HelperCommand,
	}
	f := &hostedShellBinding{
		reg: rp.registry, sid: session.NewID(), host: host,
		account: cfg.User, fp: p.Fingerprint, opts: opts, install: installed,
	}
	h := &hostedShellCarrier{f: f, lanes: rp.registry.lanes, log: rp.registry.log}
	c, outcome, cerr := h.connectLocked(ctx)
	if cerr != nil {
		return client.ClaimUnknown, cerr
	}
	if outcome.State != "" {
		return client.ClaimUnknown, errors.New(outcome.Message)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.closeLocked()
	return c.CloseClaimedSession(ctx, p.ClaimGeneration, p.SessionID)
}

func (rp *readoptPass) closeLocalClaim(ctx context.Context, p content.PendingSession) (client.ClaimOutcome, error) {
	if rp.local == nil {
		return client.ClaimUnknown, nil
	}
	closer, ok := rp.local.(interface {
		CloseClaimedSession(context.Context, string, string) (client.ClaimOutcome, error)
	})
	if !ok {
		return client.ClaimUnknown, nil
	}
	return closer.CloseClaimedSession(ctx, p.ClaimGeneration, p.SessionID)
}

func (rp *readoptPass) Readopt(ctx context.Context, p content.PendingSession) (sessionInventory, error) {
	if rp == nil {
		return nil, nil
	}
	if !resumable(p) {
		// A LOCAL BINDING NOBODY SHOWED IS STILL A QUESTION (nocx-oalo1.8.7,
		// correcting the gate .8.3.1 introduced). A row with a generation and
		// no pane is a hidden candidate of a race that died or a shell a quiet
		// swap replaced: it must never be TAKEN BACK, and it is not — the
		// local half stops before the adoption when the row records no pane —
		// but its daemon can still say whether the session exists, and that
		// answer is what turns the recording's `unknown` into the truth. The
		// alternative, answering noInventory for every pane-less local row,
		// tells a person a command may still be running while nobody was ever
		// asked.
		if rp.local == nil || !isLocalBinding(p) {
			return nil, nil
		}
		inv, _, err := rp.readoptLocal(ctx, p)
		if err != nil && !errors.Is(err, errLocalReattachRefused) {
			return inv, err
		}
		return inv, nil
	}
	// THIS MACHINE'S OWN SESSIONS ARE ASKED OVER A SOCKET (nocx-ie23r.2), and
	// the branch comes FIRST because everything below it would refuse this
	// binding for the wrong reason. The route requirements further down —
	// Host, ProfileID, HelperCommand — are what an ssh exec lane needs, and a
	// local session has none of them by design: its daemon is reached by
	// dialling a socket named after its generation, and its route back is a
	// generation plus the pane it was the pipe of (helper_local.go's
	// OpenHosted says so at the field it leaves empty). Falling through would
	// keep answering `noInventory` for every local session, which is the
	// false "may still be running" this bead was filed to end.
	if isLocalBinding(p) {
		inv, _, err := rp.readoptLocal(ctx, p)
		// A REFUSED ATTACH IS A LIVE SESSION (the daemon just said so). The
		// error is the pane's own refusal to take it; a verdict is a different
		// question, and answering `unknown` here would say a shell that
		// answered is unreachable.
		if err != nil && !errors.Is(err, errLocalReattachRefused) {
			return inv, err
		}
		return inv, nil
	}
	if rp.registry == nil || rp.routes == nil || rp.adopter == nil {
		return nil, nil
	}
	bound := rp.timeout
	if bound <= 0 {
		bound = readoptAttemptTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	release, err := rp.registry.admitHelper(p.Fingerprint)
	if err != nil {
		return nil, err
	}
	defer release()
	defer func() {
		if p.SessionID != "" {
			rp.registry.discardReadoptHelper(session.ID(p.SessionID))
		}
	}()
	// THE ROUTE IS REQUIRED IN FULL, and a partial one is refused rather than
	// completed by inference. Deriving a host from a session id, or a
	// generation from a host, is exactly what nocx-k6p18.15's ordering exists
	// to forbid: it turns one helper's truthful "I do not hold that" about
	// somebody else's id into a deletion of live work.
	//
	// A SAVED CONNECTION IS NO LONGER THE ONLY ROUTE (design §5.4). The
	// binding carries the complete route its open resolved, so a typed host —
	// one no profile names — is asked again by the same host and the same
	// account. Without it every unsaved session was declared unreachable by
	// the first coordinator that restarted.
	if p.SessionID == "" || p.Generation == "" || p.Host == "" ||
		p.HelperCommand == "" || p.PaneID == "" ||
		(p.ProfileID == "" && p.Route == nil) {
		return nil, nil
	}

	_, cfg, err := rp.routeFor(p)
	if err != nil {
		// A sealed vault arrives here, and it is the one cause on the
		// unreconciled list a person clears in one gesture. causeFor already
		// classifies it; this only has to not swallow it.
		return nil, err
	}
	opts := session.SSHOptionsFromConfig(cfg)
	// CONSENT IS RE-ASKED, never assumed to have survived. Opening a helper
	// channel to a machine is the act consent governs (ADR-0034, ADR-0068),
	// and a person who withdrew it between two runs must not have one
	// opened silently.
	if refusal := readoptMachineConsent(rp.registry, p); refusal != "" {
		return nil, fmt.Errorf("%s, so %s was not asked about its sessions", refusal, p.Host)
	}

	// The install is rebuilt from the two facts the durable route KEPT —
	// the binary's path and the generation — and the directory is the path's
	// parent, which is the install's own identity in this level
	// (consent.Install.Path records the same directory). Nothing here
	// re-derives the install layout: a lane is opened with the directory the
	// helper was installed into, whatever a later layout calls it.
	f := &hostedShellBinding{
		reg: rp.registry, sid: session.ID(p.SessionID), host: p.Host,
		account: p.Account, fp: p.Fingerprint, opts: append(opts, ssh.WithHostKeyPin(p.Fingerprint)),
		install: installedHelper{
			dir:        path.Dir(p.HelperCommand),
			generation: p.Generation,
			command:    p.HelperCommand,
		},
	}
	h := rp.registry.takeReadoptHelper(session.ID(p.SessionID))
	if h == nil {
		// The readiness poll reaches this production seam only after the
		// vault route resolves. Stage the handshake in the registry, then
		// transfer that exact client into this readopt attempt.
		if stageErr := rp.registry.stageReadoptHelper(ctx, f); stageErr != nil {
			return nil, fmt.Errorf("stage helper for readopt: %w", stageErr)
		}
		h = rp.registry.takeReadoptHelper(session.ID(p.SessionID))
		if h == nil {
			return nil, errors.New("staged helper disappeared before readopt")
		}
	}
	h.mu.Lock()
	c, outcome, connectErr := h.connectLocked(ctx)
	h.mu.Unlock()
	if connectErr != nil {
		// nocx-73aln: this is the ONLY place a re-adoption's own connect
		// failure reached a log line before — `unknown`'s cause and detail
		// went to the store and nowhere else, so a re-adoption that failed at
		// startup, for any reason, was invisible until a person opened a UI
		// surface that reads unreconciled sessions. Warn, not Debug: the
		// session this binding names is still running somewhere and this
		// coordinator just failed to reach it.
		rp.registry.log.Warn("re-adopting a session across a restart: could not reach its helper",
			"session_id", p.SessionID, "generation", p.Generation, "host", p.Host, "error", connectErr)
		h.mu.Lock()
		h.closeLocked()
		h.mu.Unlock()
		return nil, fmt.Errorf("connect the helper holding this session: %w", connectErr)
	}
	if outcome.State != "" {
		rp.registry.log.Warn("re-adopting a session across a restart: the helper refused",
			"session_id", p.SessionID, "generation", p.Generation, "host", p.Host,
			"state", outcome.State, "message", outcome.Message)
		// A §6 refusal — a version or content mismatch, an exec the host
		// refused, no helper serving that generation any more. Each is a
		// reason nobody could be ASKED, so each is `unknown`. In particular
		// "the generation that held this session is gone" must never read as
		// "the session is gone": nothing answered.
		h.mu.Lock()
		h.closeLocked()
		h.mu.Unlock()
		return nil, errors.New(outcome.Message)
	}

	entries, err := c.Sessions(ctx)
	if err != nil {
		h.mu.Lock()
		h.closeLocked()
		h.mu.Unlock()
		return nil, fmt.Errorf("ask the helper holding this session what it holds: %w", err)
	}
	rp.registry.log.Debug("re-adopting a session across a restart: the helper's inventory",
		"want_generation", p.Generation, "want_session", p.SessionID, "entries", entrySummaries(entries))

	// THE ANSWER IS CAPTURED, not re-asked. The inventory handed back answers
	// from the entries this one call returned, so the fact a verdict is
	// reached on is the fact the re-adoption below acted on. Asking twice
	// would let the two disagree, and the disagreement that matters is the one
	// where the second ask fails and a session already taken back is judged
	// unknown.
	inv := &readoptedInventory{
		generation: p.Generation, host: p.Host, account: p.Account,
		live: make(map[string]struct{}, len(entries)),
	}
	var mine *client.SessionEntry
	for i := range entries {
		if entries[i].HostSessionID.Generation != p.Generation {
			continue
		}
		inv.live[entries[i].HostSessionID.Session] = struct{}{}
		if entries[i].HostSessionID.Session == p.SessionID {
			mine = &entries[i]
		}
	}
	if mine == nil {
		// The helper answered and does not hold it. That is the ONE path to
		// absent and it belongs to the caller; this side only has to stop
		// holding a channel nobody needs.
		h.mu.Lock()
		h.closeLocked()
		h.mu.Unlock()
		return inv, nil
	}

	if _, err := rp.readopt(ctx, p, session.Config{
		Kind: session.KindRemote, Host: p.Host,
		// The cwd is the HELPER's, read off the launch record it has kept
		// since the shell started. The alternative is the pane's stored
		// cwd, which is where the pane was opened and not where the shell
		// is now, and a tab named after a directory the process left is a
		// statement that used to be true.
		Cwd:       launchCwd(mine),
		PaneID:    p.PaneID,
		ProfileID: p.ProfileID,
		// THE SAME SESSION (nocx-zg3k3.5.3, REVIEW-1): the re-adopted
		// session opens when its pipe really opened -- the helper's own
		// spawn moment -- so the pane-scoped floors read the blocks
		// recorded before the restart instead of hiding them below the
		// adoption.
		OpenedAt: pipeOpenedAt(mine, p.Since),
		// No size: nothing here measured a viewport. The registry's own
		// default stands until the client that claims this session
		// resizes it, which it does on attach.
		Remote:       cfg,
		CredentialID: cfg.CredentialID,
	}, h, c, *mine); err != nil {
		// The session is LIVE and this coordinator could not take it. Said out
		// loud, because a pane that quietly opened a second shell to the same
		// host is the failure this bead exists to end, and the only trace of
		// it would otherwise be the absence of a row.
		rp.registry.log.Warn("a session that is still running on its host could not be taken back; its pane will open a new shell instead",
			"session_id", p.SessionID, "host", p.Host, "error", err)
		h.mu.Lock()
		h.closeLocked()
		h.mu.Unlock()
	}
	return inv, nil
}

// routeFor answers the host and connect configuration a binding's route
// resolves to today, and refuses a route that no longer leads where it led.
//
// TWO ROUTES, ONE CHECK (design §5.4). A saved connection is resolved by its
// profile id, and the profile is EDITABLE: the host, the port or the account
// behind one id can change between the open and the re-adoption, and asking
// THAT machine about this session's id space would be asking a stranger about
// somebody else's ids. A typed host has no profile at all: its route is the
// one the binding recorded, and the only thing that can move is the host's own
// ssh configuration, which is the same reference the person's `ssh` uses.
//
// The refusal is the point in both cases, and it names the fact rather than a
// verdict: "now resolves to X and this session is on Y, so its host was not
// asked" is true even when the shell is long gone, and the caller states it as
// the shell being out of reach.
func (rp *readoptPass) routeFor(p content.PendingSession) (string, *ssh.ConnectConfig, error) {
	if p.ProfileID == "" {
		// A ROUTE WITH NO PROFILE. Its facts are the binding's own; the
		// identity is whatever `ssh` offers for that host, resolved again
		// exactly as the typed open resolved it.
		route := p.Route
		if route == nil || route.Host == "" {
			return "", nil, errors.New("this session has no route recorded, so no host can be asked about it")
		}
		return route.Host, &ssh.ConnectConfig{
			User:     route.User,
			Port:     route.Port,
			JumpHost: route.JumpHost,
			JumpPort: route.JumpPort,
			JumpUser: route.JumpUser,
		}, nil
	}
	if rp.routes == nil {
		return "", nil, fmt.Errorf("resolve the connection this session was opened on: no route resolver is wired")
	}
	host, cfg, err := rp.routes.Resolve(p.ProfileID)
	if err != nil {
		return "", nil, fmt.Errorf("resolve the connection this session was opened on: %w", err)
	}
	if cfg == nil {
		return "", nil, errors.New("the connection this session was opened on resolved to nothing")
	}
	if err := checkRecordedRoute(p, host, cfg); err != nil {
		return "", nil, err
	}
	return host, cfg, nil
}

func checkRecordedRoute(p content.PendingSession, host string, cfg *ssh.ConnectConfig) error {
	// THE ROUTE MUST STILL LEAD WHERE IT LED. Host and account are compared to
	// the binding, and the port to the route the binding recorded — a profile
	// edited from port 22 to 2222 is a different endpoint on the same
	// hostname, and it is exactly the edit a host-only comparison lets through.
	if host != p.Host || cfg.User != p.Account {
		return fmt.Errorf(
			"re-adopt the session on %s: the saved connection now resolves to %s@%s, and this session is on %s@%s — refusing to adopt it against a destination nobody recorded, so its host was not asked",
			p.Host, cfg.User, host, p.Account, p.Host)
	}
	if p.Route != nil && (p.Route.Port != 0 || cfg.Port != 0) && effectiveSSHPort(cfg.Port) != effectiveSSHPort(p.Route.Port) {
		return fmt.Errorf(
			"the saved connection now resolves to port %d and this session was opened on port %d, so its host was not asked",
			effectiveSSHPort(cfg.Port), effectiveSSHPort(p.Route.Port))
	}
	if p.Route != nil && (cfg.JumpHost != p.Route.JumpHost ||
		(p.Route.JumpHost != "" && (effectiveSSHPort(cfg.JumpPort) != effectiveSSHPort(p.Route.JumpPort) ||
			(p.Route.JumpUser != "" && cfg.JumpUser != "" && cfg.JumpUser != p.Route.JumpUser)))) {
		return fmt.Errorf(
			"the saved connection now resolves through jump %q and this session was opened through %q, so its host was not asked",
			cfg.JumpHost, p.Route.JumpHost)
	}
	return nil
}

// errLocalReattachRefused marks the one local failure that is NOT a failed ask:
// the daemon answered and holds the session, but this coordinator could not
// take it (another nocx holds its keyboard, the attach was refused). The
// verdict is `live` — the shell exists — and a PANE's reconnect must refuse
// rather than replace, so the two callers read this one fact differently.
var errLocalReattachRefused = errors.New("this coordinator could not take the session back")

// readoptTook is what a successful local re-adoption produced: the session it
// adopted, and the config the registry adopted it under. The cold path needs
// neither (it has already decided what the session is); a PANE's reconnect
// needs both, because the open that follows builds its answer from them.
type readoptTook struct {
	Open   transport.HostedSessionOpen
	Config session.Config
}

// readoptLocal is the local half of the same step: ask this machine's daemon
// the ONE question, and — when it still holds the session — take it back.
//
// IT IS THE REMOTE HALF, ONE CARRIER OVER, and that is the whole of what this
// function adds. The ask, the capture of the answer, the judge's rule and the
// attach-and-adopt step are each a single behaviour that already exists; what
// differs is that the route to the daemon is a socket in this person's own
// home, the session's config names no host and no connection, and the
// connection the attachment rides is the coordinator's own rather than one
// helper channel per session (AGENTS.md, "look for the existing answer" — the
// alternative was a second re-attach path that would have agreed with this one
// until the first of them moved).
//
// EVERY FAILURE IS AN ERROR, so every failure is `unknown` with a cause. There
// is no branch of this function that can produce `absent`: that verdict needs
// an ACCOUNT that was asked and did not report the session, and a machine
// whose helper did not answer has told nobody anything. A daemon that ANSWERS
// and does not hold the session is the one path to `absent`, and it belongs to
// the caller — this side only has to stop holding a connection nobody needs.
//
// A REFUSED ATTACH IS NOT `absent` EITHER, and it is not a lost session: the
// daemon has just said the shell is there. The verdict is `live` — the session
// exists; this coordinator merely could not take it — and the warn line says
// why the pane will show up as a new shell instead.
// THE ADOPTED OPEN IS RETURNED BESIDE THE INVENTORY (nocx-oalo1.7.2): the
// reconnect path takes a shell back for a PANE, and a verdict alone would leave
// it with a session nobody can attach. The cold path ignores the second value;
// both are consequences of the ONE answer this function captured.
func (rp *readoptPass) readoptLocal(ctx context.Context, p content.PendingSession) (sessionInventory, *readoptTook, error) {
	return rp.readoptLocalWithMode(ctx, p, false, nil)
}

func (rp *readoptPass) readoptLocalWithMode(ctx context.Context, p content.PendingSession, liveOnly bool, prepared *session.Config) (sessionInventory, *readoptTook, error) {
	if rp.local == nil {
		// No local route is wired. The caller's own `noInventory` stands, and
		// the session is not deleted on the strength of a missing collaborator.
		return nil, nil, nil
	}
	bound := rp.timeout
	if bound <= 0 {
		bound = readoptAttemptTimeout
	}
	// The bound is the same one the remote attempt carries and for the same
	// reason: a daemon that accepts a connection and then stops talking must
	// cost a start this much and not a start that never finishes. The pass is
	// SYNCHRONOUS before the server listens, so an unbounded ask here is a
	// backend that never serves.
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	asked, err := rp.local.LocalSessions(ctx, p.Generation)
	if err != nil {
		return nil, nil, fmt.Errorf("ask this machine's helper what it holds: %w", err)
	}
	if asked == nil {
		// No route was recorded for this binding. Nobody may be asked, which
		// is the answer that stood before the local route existed. A daemon
		// that ANSWERED with an empty list is a different thing and is judged
		// `absent` below, which is why the two are not the same value.
		return nil, nil, nil
	}
	// THE ANSWER IS CAPTURED, not re-asked — the same rule and the same type
	// the remote half uses, because the verdict and the re-adoption must be
	// two consequences of ONE answer. Host and Account are empty here and that
	// is exact rather than an omission: a local binding has neither, and an
	// inventory that filled them in with this machine's name would be claiming
	// a target the binding never named.
	inv := &readoptedInventory{
		generation: p.Generation,
		live:       make(map[string]struct{}, len(asked)),
	}
	var mine *client.SessionEntry
	for i := range asked {
		if asked[i].HostSessionID.Generation != p.Generation {
			continue
		}
		inv.live[asked[i].HostSessionID.Session] = struct{}{}
		if asked[i].HostSessionID.Session == p.SessionID {
			mine = &asked[i]
		}
	}
	if liveOnly && mine != nil && mine.Exit != nil {
		// On a live pane reconnect, a session the daemon already marked exited
		// is confirmed gone rather than a live shell to take back.
		mine = nil
	}
	if mine == nil {
		// THE DAEMON ANSWERED AND DOES NOT HOLD IT — the one path to `absent`.
		// A pane that leaves this daemon leaves its set HERE, or the owner
		// would go on routing the pane to a terminal that is gone and the
		// refusal a person reads would name the wrong helper.
		rp.local.forgetHeld(session.ID(p.SessionID))
	}
	if p.PaneID == "" {
		// JUDGED, NEVER ADOPTED (design §5.2). The row records no pane, so no
		// pane may own it: the open order's loser and a replaced plain shell
		// are both sessions whose recording still needs a verdict, and taking
		// one back would recreate a race nobody is running.
		return inv, nil, nil
	}
	if mine == nil || rp.adopter == nil || rp.registry == nil || rp.registry.registry == nil {
		// Either the daemon answered and does not hold it — the one path to
		// `absent`, which is the caller's to apply — or this coordinator has
		// no transport to adopt into. Both answer with the inventory and
		// nothing else: the ask released its own connection, so there is
		// nothing here that could be left holding a socket.
		return inv, nil, nil
	}
	// THE CONFIG CARRIES THE DESTINATION, WHICH IS NOT ALWAYS LOCAL
	// (nocx-50w7p.5). Being routed here says the CARRIER is this machine's
	// daemon; it says nothing about where the session's shell runs, and a pane
	// this bead moved onto the local daemon has a shell on somebody else's
	// host. The destination therefore comes off the BINDING, and the carrier
	// stays rp.local whatever it says: the attachment is this daemon's.
	cfg := session.Config{
		Kind: session.KindLocal,
		// The cwd is the HELPER's, exactly as on the remote route: the launch
		// record the daemon has kept since the shell started, not the pane's
		// stored cwd, which is where the pane was opened. The union is read the
		// same way here as there, because a local CARRIER says nothing about
		// which branch the destination's record is on: an ssh pane this
		// machine's daemon opened has no directory on THIS machine to report.
		Cwd:    launchCwd(mine),
		PaneID: p.PaneID,
		// THE SAME SESSION, the local half of the carried opened-at above:
		// the helper's own spawn moment.
		OpenedAt: pipeOpenedAt(mine, p.Since),
	}
	if p.Host != "" {
		// A remote destination, carried locally. Its remote half resolves the
		// way the remote route resolves one, because the registry adopts a
		// KindRemote session against a ConnectConfig.
		var rerr error
		if prepared != nil && prepared.Remote != nil && prepared.Remote.HostConfigSnapshot != nil {
			cfg.Host, cfg.Remote, cfg.ProfileID = prepared.Host, prepared.Remote, prepared.ProfileID
			rerr = checkRecordedRoute(p, cfg.Host, cfg.Remote)
		} else {
			cfg.Host, cfg.Remote, rerr = rp.routeFor(p)
			cfg.ProfileID = p.ProfileID
		}
		if rerr != nil {
			return nil, nil, rerr
		}
		cfg.Kind = session.KindRemote
	}
	if mine.Launch != nil && p.Route != nil {
		// A locally forked system SSH process still belongs to the saved SSH
		// pane. The daemon owns its PTY and there is no far shell to resolve.
		cfg.Kind = session.KindRemote
		cfg.Host = p.Route.Host
		cfg.ProfileID = p.Route.ProfileID
		cfg.AdoptedPlainSSH = mine.Launch.PlainSSH
	}
	taken, err := rp.readopt(ctx, p, cfg, nil, rp.local, *mine)
	if err != nil {
		if liveOnly && isNoSuchSession(err) {
			// The session finished closing between LocalSessions and Attach:
			// confirmed absent, so the pane may open a replacement shell.
			rp.local.Release(p.SessionID)
			rp.local.forgetHeld(session.ID(p.SessionID))
			return inv, nil, nil
		}
		// The session is LIVE and this coordinator could not take it. Said out
		// loud, because the pane will otherwise open a second shell beside the
		// one still running, and the only trace of it would be the absence of
		// a row.
		rp.registry.log.Warn("a local session that is still running could not be taken back; its pane will open a new shell instead",
			"session_id", p.SessionID, "error", err)
		rp.local.Release(p.SessionID)
		// THE ERROR IS RETURNED BESIDE THE VERDICT, MARKED. The cold path
		// keeps the `live` verdict it just earned and words the cause itself; a
		// PANE's reconnect must not open a replacement over a shell that
		// answered, so it needs the refusal rather than a verdict it would have
		// to re-derive.
		return inv, nil, fmt.Errorf("%w: %v", errLocalReattachRefused, err)
	} else {
		// THE SESSION ENTERS THIS DAEMON'S SET ON RE-ADOPTION TOO
		// (nocx-50w7p.5), and it is the same interval open uses: taken back is
		// held. Without this a pane recovered after a restart would be in no
		// helper's set, and the screen read — which asks the opener rather
		// than the session's kind — would refuse a terminal this daemon is
		// holding.
		rp.local.noteHeld(session.ID(p.SessionID))
	}
	return inv, &readoptTook{Open: taken, Config: cfg}, nil
}

// isLocalBinding reports whether this session's CARRIER is this machine's
// daemon — a different question from where its DESTINATION is (nocx-50w7p.5).
//
// The two were one question until a remote destination could be carried by the
// local daemon. A pane whose shell lives on somebody else's host, opened as a
// channel by the daemon on THIS machine, carries Host and ProfileID; the old
// test — "Host and ProfileID are empty" — therefore answered "remote" for it
// and sent it down the route that demands a far-host HelperCommand it does not
// have, so every such pane stayed unadopted across a restart.
//
// The discriminator is HelperCommand, and it is not a proxy for the carrier: it
// is where the helper BINARY lives on the far host, which the bridge on that
// host execs. A daemon reached over a socket on this machine has no such path,
// and the remote route refuses to proceed without one (its own required-field
// check above). So an empty value means the carrier is local as a matter of
// what the value IS, not of what it happens to be empty of — the difference
// between reading a fact the tree already carries and inventing a second field
// to say it again.
//
// An id space no generation qualifies is still nobody's: a row without one is
// refused here and left to a route that cannot judge it either.
func isLocalBinding(p content.PendingSession) bool {
	return p.Generation != "" && p.HelperCommand == ""
}

// lifecycleResumePoint is where a re-adopt asks the helper's lifecycle stream
// to resume, and whether the asker holds no lifecycle state of its own
// (ADR-0077). The binding's stored cursor is the answer whenever there is one:
// the offset one past the last frame the previous coordinator applied. A
// binding with no cursor is a coordinator that kept no record of what it
// applied, and the one resume that re-delivers nothing is the window's head —
// ADR-0024's answer, which stands exactly where nothing better is known.
func lifecycleResumePoint(p content.PendingSession, entry client.SessionEntry) (proto.StreamOffset, bool) {
	if p.LifecycleApplied != nil {
		return proto.StreamOffset(*p.LifecycleApplied), false
	}
	return proto.StreamOffset(entry.LifecycleWindow.Written), true
}

// lifecycleRangeLostSink is the transport's settle for a lifecycle range the
// helper no longer holds (WSServer.LifecycleRangeLost, ADR-0077): an optional
// capability of the block rows seam, the same shape the confirmation sink has.
type lifecycleRangeLostSink interface {
	LifecycleRangeLost(sid session.ID)
}

// entrySummaries is nocx-73aln's diagnostic: one line per entry a helper's
// `sessions` op answered with, so a mismatch between what a binding names and
// what the helper actually holds is a measurement rather than a guess.
func entrySummaries(entries []client.SessionEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, fmt.Sprintf("generation=%s session=%s exited=%t",
			e.HostSessionID.Generation, e.HostSessionID.Session, e.Exit != nil))
	}
	return out
}

// readopt is the attach-and-adopt half, and it is deliberately the same half
// OpenHosted runs: attach, adopt into the registry, register the helper
// channel, hand the transport its ring and its pump. What differs is exactly
// two things and no more — the attachment is not Fresh, and it resumes at the
// offset this machine's recording ends at rather than at the window's base.
//
// IT IS ONE FUNCTION FOR TWO CARRIERS (nocx-ie23r.5). `cfg` is the config the
// registry adopts under, so the remote route hands in a KindRemote config with
// the ssh connection and the saved profile, and the local route hands in a
// KindLocal one with neither; `h` is the remote route's helper channel, which
// the registry indexes by session so an inventory can answer for it on a cold
// start, and is nil locally because a local daemon's channel IS this
// attachment (there is no second thing to reach through it). Everything else —
// the lifecycle leg, the offset, the write lease, the rollback on every
// failure — is the same act and must not have two copies.
//
// `carrier` IS THE ONE DIFFERENCE THAT IS A CONNECTION RATHER THAN A DECISION,
// and it is a parameter because a CONNECTION has an owner on each route and
// this function is not it. Remotely it is the helper channel's client, owned
// by the registry entry `h` above; locally it is the coordinator's own
// connection to this machine's daemon, owned by the opener that dialled it.
// The alternative — passing a client and closing it here — would give this
// function a lifetime it cannot see the end of, because the attachment lives
// ON that client: a caller that closed it after the attach returned would
// detach the session it had just recovered.
func (rp *readoptPass) readopt(
	ctx context.Context,
	p content.PendingSession,
	cfg session.Config,
	h *hostedShellCarrier,
	carrier hostedCarrier,
	entry client.SessionEntry,
) (transport.HostedSessionOpen, error) {
	sid := session.ID(p.SessionID)
	// THE PANE'S BINDING, AS IT STANDS BEFORE THIS READOPT DOES ANYTHING
	// (nocx-btsii). Everything below is asynchronous — an inventory, an attach,
	// a dial, a helper's answer — and a new open can take the pane while it
	// runs. Captured here rather than at the write, because the generation at
	// the write is the one this attempt produced, and the question is whether
	// the pane is still the one it found.
	restoredFrom := rp.paneGeneration(cfg.PaneID)
	// adopted names the interval this function has to be able to undo: it opens
	// when Adopt puts the session in the registry and closes either when the
	// transport half returns nil — the session is now the transport's to tear
	// down — or here, on the error path. Without it a transport that refused
	// AFTER the adopt would leave a session in `sessions.live` with no ring, no
	// pump and nothing reading it: a row a restored pane would claim and then
	// find silent.
	adopted := false
	var taken transport.HostedSessionOpen
	var adoptedSession session.Session
	var replayCursor *lifecycleCursor
	var reconciledThrough proto.StreamOffset
	err := rp.adopter.ReadoptHostedSession(ctx, sid, func(ctx context.Context, from uint64) (transport.HostedSessionOpen, error) {
		var subscriberRaw [16]byte
		if _, randErr := rand.Read(subscriberRaw[:]); randErr != nil {
			return transport.HostedSessionOpen{}, randErr
		}
		// THE LIFECYCLE LEG IS RE-ESTABLISHED BEFORE THE ATTACH, because
		// the attach has to carry the offset the adoption implies and
		// because a refusal here must cost nothing: no attachment, no
		// adapter, no half-adopted domain. What comes back is either the
		// launch to adopt, "this session is conventional", or a reason the
		// product will state (nocx-k6p18.31).
		adoption := rp.adoptLifecycle(ctx, carrier, entry)
		replayCursor = adoption.cursor
		reconciledThrough = proto.StreamOffset(entry.LifecycleWindow.Written)
		lifecycleFrom, lifecycleFresh := lifecycleResumePoint(p, entry)
		nocxlog.From(ctx).Debug("re-adopt: the lifecycle stream resumes",
			"session", p.SessionID, "offset", uint64(lifecycleFrom), "storedCursor", !lifecycleFresh,
			"windowBase", entry.LifecycleWindow.Base, "windowHead", entry.LifecycleWindow.Written)
		// THE ROWS PLANE IS HELD FROM THE FIRST FRAME (nocx-zg3k3.5.11):
		// the helper sends the rows this coordinator is owed as soon as the
		// subscriber exists, before it answers, and the stream is bound only
		// below (heldRows).
		holdOpt, held := holdRowsBeforeAttach(rp.blockRows)
		attached, err := carrier.Attach(ctx, proto.AttachParams{
			Subscriber: proto.SubscriberID(hex.EncodeToString(subscriberRaw[:])),
			Session: proto.HostSessionID{
				Generation: proto.GenerationID(entry.HostSessionID.Generation),
				Session:    entry.HostSessionID.Session,
			},
			// FRESH IS FALSE AND THE OFFSET IS OURS. `Fresh` says the caller
			// has no render state; this caller has a RECORDING, and the whole
			// point of resuming at its end is that the two stretches of one
			// stream share a coordinate. The helper answers `resumed` when
			// that offset is still inside its window and `reset` — with the
			// range it lost — when the host out-produced the window while
			// nobody was listening, which is the case this epic is about.
			Offset: proto.StreamOffset(from), Fresh: false,
			// THE LIFECYCLE STREAM RESUMES AT THIS MACHINE'S OWN CURSOR
			// (ADR-0077, lifecycleResumePoint): one past the last frame the
			// coordinator that is gone applied and stored. Nothing before it
			// is offered again — those frames carry a capability the adopted
			// domain still honours, which is ADR-0024's reason for never
			// replaying the window from its base — and nothing after it is
			// skipped: a command's end the shell spoke while nobody was
			// attached reaches the replacing kernel exactly once (ADR-0076
			// decision 4).
			LifecycleOffset: lifecycleFrom,
			LifecycleFresh:  lifecycleFresh,
			RequestWrite:    true,
		}, holdOpt)
		if err != nil {
			adoption.abort()
			return transport.HostedSessionOpen{}, fmt.Errorf("attach to the session still running on %s: %w", reattachTarget(p), err)
		}
		// THE END HOLD IS ARMED BEFORE ANYTHING SETTLES (nocx-zg3k3.5.11
		// Round 4). The window the helper retained is the replay this
		// attachment is about to deliver, and the shell's exit carry —
		// AdoptExitStatus above, once the pane's own output drains — must
		// not tear the lane down ahead of it. Armed only when a window
		// exists, so a conventional session arms nothing and its end
		// proceeds exactly as it always did.
		//
		// The drain is the leg's APPLIED cursor reaching the window's head
		// (ADR-0077), not its ingest cursor: bytes the bridge has read are
		// not yet frames the kernel has applied, and a teardown that ran in
		// between unregistered the lane under the replay (the loaded
		// shell-exit acceptance, nocx-zg3k3.5.11). A session whose leg was
		// not adopted has no applied cursor and keeps the ingest drain.
		if adoption.cursor != nil {
			adoption.cursor.bind(p.SessionID, attached.LifecycleIngested())
		}
		// The same drain gates the rows plane (heldRows.bindAfter): the
		// read-back the helper sends at the attach may belong to a block
		// only the replayed window's start frame opens.
		var replayed <-chan struct{}
		if entry.LifecycleWindow.Written > 0 {
			head := proto.StreamOffset(entry.LifecycleWindow.Written)
			drained := attached.LifecycleDrained(head)
			if adoption.cursor != nil {
				drained = adoption.cursor.reached(head)
			}
			rp.adopter.HoldSessionEndFor(sid, drained)
			replayed = drained
		}
		// THE STORED CURSOR IS NO LONGER IN THE HELPER'S WINDOW: the helper
		// answered from its base, and every frame between the cursor and the
		// base is gone. The block those frames could have settled is marked
		// from the helper's own statement of the loss, before the stream
		// re-binds it, never left running (ADR-0077).
		if p.LifecycleApplied != nil && uint64(attached.LifecycleIngested()) > *p.LifecycleApplied {
			nocxlog.From(ctx).Warn("the helper no longer holds the lifecycle stream from this coordinator's cursor; the frames between are lost",
				"session", p.SessionID, "cursor", *p.LifecycleApplied, "resumedAt", uint64(attached.LifecycleIngested()))
			if lost, ok := rp.blockRows.(lifecycleRangeLostSink); ok {
				lost.LifecycleRangeLost(sid)
			}
		}
		// THE HOST'S OWN VERDICT ON A SHELL THAT ENDED WHILE WE WERE AWAY.
		// The helper's exit notification fired once, at the moment the process
		// died, to whichever coordinator was bound then — and that was the one
		// that is gone. Without carrying it here the attachment below would
		// read the rest of the window, reach EOF, and the product would say
		// "was interrupted" about a build whose real status the helper has
		// been holding all along (nocx-k6p18.23). Carried BEFORE the adopt so
		// the session can never be observed without it.
		// THE SCREEN DRAIN'S PUBLISH, restored-pane half (nocx-zg3k3.2.2):
		// the runtime behind this attachment never stopped publishing while
		// the coordinator was away, and the subscriber it names is THIS
		// attach. The carrier's losses are logged with their named reasons,
		// the same telling the fresh-open path gives.
		if rp.publishScreen != nil {
			attached.OnScreenFrame(func(revision uint64, doc []byte) {
				rp.publishScreen(sid, revision, doc)
			})
			attached.OnScreenLost(func(reason string) {
				nocxlog.From(ctx).Warn("screen assembly lost on the carrier",
					"session", string(sid), "reason", reason)
			})
		}
		if rp.publishEffect != nil {
			attached.OnEffect(func(effect proto.EffectFrame) { rp.publishEffect(sid, effect) })
		}
		if entry.Exit != nil {
			// The window frontier travels WITH the exit status (nocx-isjh4):
			// entry.Window.Written is the offset this stream can never
			// advance past now that the shell that would have advanced it is
			// gone, and it is what lets this attachment reach EOF/Done on
			// its own once it has actually read that far, instead of
			// hanging forever waiting for bytes that will never come.
			// And the lifecycle window with it (nocx-zg3k3.5.11): an adopted
			// leg is owed the replay up to the window's head — the command's
			// completion among it — and the attachment's end would otherwise
			// close the leg's reader before that replay arrives.
			if adoption.cursor != nil && entry.LifecycleWindow.Written > 0 {
				attached.ExitAfterLifecycle(proto.StreamOffset(entry.LifecycleWindow.Written))
			}
			attached.AdoptExitStatus(*entry.Exit, proto.StreamOffset(entry.Window.Written))
		}
		if !attached.WriteGranted() {
			// Another coordinator is holding this session's one write
			// capability (D12 serves a second coordinator rather than refusing
			// it; nocx-k6p18.16 binds the lease to the connection that holds
			// it). Adopting it here would put a pane on screen whose
			// keystrokes go nowhere. Declined, and the session stays LIVE —
			// the other coordinator owns it, and nothing here may delete its
			// recording.
			_ = attached.Close()
			adoption.abort()
			return transport.HostedSessionOpen{}, fmt.Errorf(
				"another nocx already holds the keyboard of this session on %s", reattachTarget(p))
		}
		// THE STREAMED BLOCK OUTPUT, restored-pane half (nocx-2v80t.3.7):
		// registered before the adopt, like the screen drain above — and
		// after the lost-range settle, so the re-bind finds the store as the
		// settle left it; what the helper sent meanwhile was held.
		stopBlockRows := bindHeldBlockRowsAfter(ctx, rp.blockRows, sid, attached, held, replayed)
		sess, err := rp.registry.registry.Adopt(ctx, cfg, sid, attached)
		if err != nil {
			stopBlockRows()
			_ = attached.Close()
			adoption.abort()
			return transport.HostedSessionOpen{}, fmt.Errorf("adopt the re-attached session: %w", err)
		}
		// THE SESSION IS THE LIFETIME'S OWNER from here: the pane exists
		// again, and the downlink the adoption built ends when it does.
		adoption.endWithSession(sess)
		bindBlockEndToSession(sess, attached, rp.blockRows, sid, stopBlockRows)
		// THE FINGERPRINT IS RECORDED HERE TOO, exactly as a fresh open
		// records it (helper_git.go's openFarHelper, helper_local.go's
		// OpenHosted) — and it must be, because a re-adopted session's own
		// channel is AttachedSession, which HostKeyFingerprint()'s own doc
		// says "has no handshake of its own to have observed". Skipping this
		// call left every re-adopted session answering "" forever (set-once,
		// never set): a caller that consults the fingerprint to decide
		// something — git.open's resolver, for the auto+consent-store branch
		// — silently fails that lookup and refuses gracefully. A caller
		// whose mode is an explicit answer (DesiredHelper) never reaches that
		// lookup at all and finds nothing to warn it the session it is about
		// to re-probe is one this coordinator cannot yet name by fingerprint
		// (nocx-xn63t.6.5: measured driving git.open against a reconciled
		// session immediately after a restart). p.Fingerprint is the same
		// value recordHostedBinding already wrote to this session's durable
		// row at open time, so this is not a new fact — only the first time
		// it reaches the re-adopted, in-memory session object a live caller
		// can actually read.
		if p.Fingerprint != "" {
			if rerr := rp.registry.registry.RecordHostKeyFingerprint(sid, p.Fingerprint); rerr != nil {
				rp.registry.log.Warn("re-adopted session: its durable fingerprint could not be recorded",
					"session_id", p.SessionID, "error", rerr)
			}
		}
		// The registry entry is what makes `sessions.inventory` answer for
		// this generation on a cold start, and it is written only now — after
		// the attach and the adopt, so nothing claims a helper for a session
		// this coordinator does not hold. A LOCAL re-attachment has no such
		// entry to write and says so by passing no helper: its channel is this
		// attachment, and there is nothing else it could be reached through.
		if h != nil {
			h.mu.Lock()
			h.attachedClient, _ = carrier.(*client.Client)
			h.mu.Unlock()
			rp.registry.mu.Lock()
			rp.registry.hosts[sid] = h
			rp.registry.mu.Unlock()
		} else {
			rp.rearmLocal(sess, entry)
		}
		adopted = true
		adoptedSession = sess
		open := transport.HostedSessionOpen{
			Session: sess, Host: p.Host, Account: p.Account,
			Generation: p.Generation, HelperCommand: p.HelperCommand,
			Fingerprint:        p.Fingerprint,
			ObserveOutputHoles: attached.OnOutputHole,
			// The integration axis is the product's own sentence about this
			// pane, and it is filled in on BOTH arms: a lifecycle channel
			// that was re-established says starting (the kernel's published
			// fact turns it into integrated), and one that could not be says
			// conventional with the reason. A re-adopted pane that said
			// nothing at all is what this bead was filed for — absence on
			// this axis means "conventional by design", and a shell that was
			// integrated five minutes ago is not that.
			// THE LOCAL BRANCH ALONE, exactly as an open fills it
			// (helper_local.go's OpenHosted): a pane whose process is a shell
			// channel on somebody else's host has no shell on this machine to
			// integrate, and empty on this axis is "do not register" rather
			// than a gap. A record of zeros here would have claimed a shell
			// named "" instead.
			IntegrationShell:  localShell(&entry),
			IntegrationStatus: adoption.status,
			IntegrationReason: adoption.reason,
		}
		adoption.attachTo(&open, attached)
		taken = open
		return open, nil
	})
	// THE PANE'S CONNECTION FACT IS RESTORED ON BOTH SSH ARMS (nocx-btsii),
	// and the DAEMON'S LAUNCH RECORD decides which arm this is: a plain launch
	// is the person's own ssh process, which this coordinator never dialled and
	// whose destination is never re-dialled here, while our own transport is
	// re-bound through the same resolution an open uses. A shell that comes back
	// but publishes nothing leaves the head above it claiming a dial for as long
	// as the tab lives.
	//
	// THE FENCE IS THE CAPTURE ABOVE, checked by the driver under its own lock
	// with the write it guards: a pane a newer open has bound is not this
	// attempt's, and a late result may not replace the shell somebody is using.
	if err == nil && adopted && adoptedSession != nil && (cfg.AdoptedPlainSSH || cfg.Remote != nil) {
		switch {
		case cfg.AdoptedPlainSSH:
			if binder, ok := rp.local.(interface {
				readoptPlainSession(context.Context, session.Config, string, string, content.SessionRoute, uint64) error
			}); ok {
				var route content.SessionRoute
				if p.Route != nil {
					route = *p.Route
				}
				if bindErr := binder.readoptPlainSession(ctx, cfg,
					string(adoptedSession.ID()), string(adoptedSession.Identity().InstanceID),
					route, restoredFrom); bindErr != nil && !errors.Is(bindErr, errPaneMovedOn) {
					nocxlog.From(ctx).Warn("re-adopted system ssh pane could not publish its connection; the shell remains available",
						"session_id", p.SessionID, "pane_id", p.PaneID, "error", bindErr)
					rp.markTransportUnverified(cfg.PaneID, adoptedSession, restoredFrom)
				}
			}
		default:
			if binder, ok := rp.local.(interface {
				restoreReadoptedSSH(context.Context, session.Config, session.Session, string, uint64, func(ssh.DialTarget, uint64))
			}); ok {
				var onBound func(ssh.DialTarget, uint64)
				if recorder, ok := rp.adopter.(interface {
					NoteReadoptedPaneSSH(paneID string, sid session.ID, target ssh.DialTarget, generation uint64)
				}); ok {
					onBound = func(target ssh.DialTarget, generation uint64) {
						recorder.NoteReadoptedPaneSSH(cfg.PaneID, adoptedSession.ID(), target, generation)
					}
				}
				// WHICH DAEMON HOLDS THE TRANSPORT (nocx-j5e11). A local
				// binding's shell rides a connection its OWN daemon keeps, and
				// after an update that daemon is the PREVIOUS generation while
				// `connect` reaches the installed one. Naming it here is what
				// lets the bind be confirmed by the party that has the fact;
				// empty means a far helper's shell, whose ssh connection is
				// this build's own daemon as it always was.
				localGeneration := ""
				if isLocalBinding(p) {
					localGeneration = p.Generation
				}
				binder.restoreReadoptedSSH(ctx, cfg, adoptedSession, localGeneration, restoredFrom, onBound)
			}
		}
	}
	if err == nil && adopted && replayCursor != nil && p.LifecycleApplied != nil {
		// Inventory alone says only that the helper still holds the session.
		// The stale notice is cleared after the retained lifecycle window has
		// been applied, which settles completed commands and leaves live ones
		// open. A replay the leg ITSELF ended keeps the honest unknown state
		// (appliedThrough says which of the two happened).
		//
		// THE WAIT HAS A BUDGET OF ITS OWN (nocx-j5e11). It used to spend
		// whatever the ATTEMPT had left, and that budget is shared with the
		// connection bind above — a bind that cannot succeed burns five
		// seconds of it, and a replay of a busy tab can then be cut off with
		// nothing to retry it: the pane keeps `nocx has not been able to
		// check this host since it restarted` over a session the daemon
		// answered for and this coordinator is holding. The bound exists so
		// the pre-listen pass finishes; it was never meant to be a verdict
		// about the replay, so it starts when the wait does.
		rp.settleReplayedSession(ctx, sid, replayCursor, reconciledThrough)
	}
	if err != nil && adopted {
		// The transport refused a session the registry already holds. Closing
		// it here rather than leaving it is the whole of the interval above:
		// this returns an error, the caller closes the helper channel, and
		// nothing anywhere is left claiming to hold this session.
		_ = rp.registry.registry.Close(sid)
	}
	return taken, err
}

// replaySettleTimeout bounds how long one adopted session's restart notice
// waits for its own replay before the pass goes on. It is a bound on the
// PASS, not a verdict: a leg that ends before delivering what it owes is what
// keeps the honest unknown state, and that is decided by appliedThrough, never
// by this clock (nocx-j5e11).
//
// Ten seconds is the startup cost one busy tab may add, and it is spent only
// when a replay is genuinely slower than that. Everything else — the window a
// shell produced while nobody was listening — is small enough to be applied in
// milliseconds, which is why the ordinary case never reaches it.
var replaySettleTimeout = 10 * time.Second

// settleReplayedSession clears the restart-unknown marker once the lifecycle
// replay has actually settled the session's recorded commands.
//
// IT IS DETACHED FROM THE ATTEMPT'S REMAINING BUDGET, deliberately, and the
// reason is the one `readoptAttemptTimeout` itself states: that budget bounds a
// host that is switched off, while this waits for a replay already arriving on
// a connection this coordinator holds. The two were one clock, and a slow
// connection bind spent it first — the defect a live tab showed as commands
// "neither running nor finished" under a shell that had been taken back
// (nocx-j5e11). Its values (the logger, the trace) are kept; its deadline is
// the one thing this wait may not inherit.
func (rp *readoptPass) settleReplayedSession(ctx context.Context, sid session.ID, cursor *lifecycleCursor, through proto.StreamOffset) {
	if rp == nil || rp.registry == nil || cursor == nil {
		return
	}
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replaySettleTimeout)
	defer cancel()
	select {
	case <-cursor.reached(through):
		if !cursor.appliedThrough(through) {
			// The leg ended before it applied every frame it was owed. That is
			// the interrupted replay the notice is for; clearing it here would
			// claim a settle that never happened.
			return
		}
		store := rp.registry.lifecycleCursors
		if store == nil {
			return
		}
		if clearErr := store.LifecycleReconciled(context.WithoutCancel(settleCtx), string(sid)); clearErr != nil {
			nocxlog.From(ctx).Warn("re-adopted lifecycle replay could not settle the restart notice",
				"session", string(sid), "error", clearErr)
		}
	case <-settleCtx.Done():
	}
}

// paneGeneration is the pane's binding generation before this readopt does any
// work, or zero when the pane has none. A route that cannot answer has no pane
// driver at all, and then there is no capture to fence against.
func (rp *readoptPass) paneGeneration(paneID string) uint64 {
	if rp == nil || rp.local == nil || paneID == "" {
		return 0
	}
	if driver, ok := rp.local.(interface{ PaneLifetime(string) uint64 }); ok {
		return driver.PaneLifetime(paneID)
	}
	return 0
}

// markTransportUnverified publishes that a re-adopted shell is alive while this
// backend could not restore an authoritative fact about its transport.
func (rp *readoptPass) markTransportUnverified(paneID string, sess session.Session, captured uint64) {
	if rp == nil || rp.local == nil || paneID == "" || sess == nil {
		return
	}
	if driver, ok := rp.local.(interface {
		markTransportUnverified(string, session.Session, uint64) bool
	}); ok {
		driver.markTransportUnverified(paneID, sess, captured)
	}
}

// restoreReadoptedSSH binds a registered session before startup completes when
// possible. If the binding cannot be verified, the driver keeps recovering the
// same shell within its own lifetime after this startup attempt ends.
func (o *localHelperOpener) restoreReadoptedSSH(ctx context.Context, cfg session.Config, sess session.Session, localGeneration string, captured uint64, onBound func(ssh.DialTarget, uint64)) {
	driver := o.paneConnections()
	if driver == nil || cfg.PaneID == "" {
		return
	}
	prepared, preparedOK := ctx.Value(openSSHTargetKey{}).(openSSHTarget)
	rebind := func(ctx context.Context, lifetime uint64) error {
		// An in-process reattach can carry the target of this exact shell.
		// Keep it through recovery when the request context has ended.
		if preparedOK {
			ctx = withOpenSSHTarget(ctx, prepared.host, prepared.target)
		}
		err := o.readoptSSHConnection(ctx, cfg, sess, localGeneration, lifetime, onBound)
		if err != nil && !errors.Is(err, errPaneMovedOn) {
			nocxlog.From(ctx).Warn("re-adopted session could not bind its pane connection; the shell remains available",
				"session_id", sess.ID(), "pane_id", cfg.PaneID, "error", err)
		}
		return err
	}
	attempt, cancel := panedriver.WithReadoptAttemptTimeout(ctx)
	defer cancel()
	if err := rebind(attempt, captured); err != nil && !errors.Is(err, errPaneMovedOn) {
		driver.RecoverReadoptTransport(cfg.PaneID, string(sess.ID()), string(sess.Identity().InstanceID), captured, sess.Done(), rebind)
	}
}

// readoptSSHConnection restores the same pane binding as an ordinary open.
// Binding is deliberately after adoption: a failure to name the connection
// may refuse panels, but must never cost the shell that survived the restart.
func (o *localHelperOpener) readoptSSHConnection(ctx context.Context, cfg session.Config, sess session.Session, localGeneration string, captured uint64, onBound func(ssh.DialTarget, uint64)) error {
	if cfg.PaneID == "" || o.paneConnections() == nil {
		return nil
	}
	if cfg.Remote == nil {
		return errors.New("re-adopted ssh pane carries no destination")
	}
	ctx = withReadoptFence(ctx, readoptFence{
		lifetime: captured, sessionID: string(sess.ID()), requireFact: true, done: sess.Done(),
	})
	target, err := o.resolvePaneTarget(ctx, cfg)
	if err != nil {
		return err
	}
	client, err := o.readoptTransportClient(ctx, sess, localGeneration)
	if err != nil {
		return err
	}
	binding, err := o.bindSSHConnection(ctx, cfg, client, target)
	if err != nil {
		return err
	}
	if onBound != nil {
		onBound(target, binding.generation)
	}
	return nil
}

// readoptTransportClient answers the helper connection that holds a restored
// pane's SSH transport, and publishes the connection facts THAT daemon already
// has (nocx-j5e11).
//
// IT IS THE DAEMON THAT HOLDS THE SHELL, NOT THE INSTALLED ONE. A local
// binding's shell rides a connection kept by the generation the binding names,
// and after an update that generation is the previous one while `connect`
// answers the installed one. The installed daemon has never dialled this
// destination, so it can name a connection and nothing else — which is exactly
// what `RebindReadopt`'s requireFact refuses, five attempts in a row, under a
// band reading `Failed · could not restore the SSH connection` over a terminal
// that is still drawing. Asking the daemon that holds the shell is the one way
// to get the authoritative fact, and `Connections` is its own documented seam
// for a coordinator that replaces another: "before it re-binds any pane".
//
// A FAR HELPER'S SHELL IS UNCHANGED: its ssh connection was dialled by this
// machine's daemon, so the installed generation is the holder there and the
// empty generation means exactly that.
func (o *localHelperOpener) readoptTransportClient(ctx context.Context, sess session.Session, localGeneration string) (*client.Client, error) {
	if localGeneration == "" {
		client, _, err := o.connect(ctx)
		return client, err
	}
	client, err := o.sessionConn(ctx, proto.GenerationID(localGeneration), string(sess.ID()))
	if err != nil {
		return nil, err
	}
	o.publishHeldConnectionFacts(ctx, client)
	return client, nil
}

// publishHeldConnectionFacts folds the holding daemon's own connection table
// into the driver, so a re-adopted pane can be bound against a fact that exists
// rather than against silence.
//
// A FAILURE IS SAID AND NOT FATAL: the bind that follows is refused the same
// way it was before this existed, and the driver's own recovery is what a
// person ends up with. Nothing is invented from a table nobody answered — the
// driver applies only the observations the daemon reported, under the source
// fence every other observation passes.
func (o *localHelperOpener) publishHeldConnectionFacts(ctx context.Context, c *client.Client) {
	driver := o.paneConnections()
	if driver == nil || c == nil {
		return
	}
	summaries, err := c.Connections(ctx)
	if err != nil {
		nocxlog.From(ctx).Warn("the daemon holding a restored shell could not name its connections; the pane keeps recovering its transport from later observations",
			"error", err)
		return
	}
	source := c.InstanceID()
	for _, summary := range summaries {
		if summary.Connection.ConnectionID == "" {
			continue
		}
		driver.ApplyFrom(source, summary.Connection)
		if o.farConnections != nil {
			o.farConnections.Apply(source, summary.Connection)
		}
	}
}

// readoptPlainSession republishes the process fact of a pane whose shell is the
// person's own ssh, taken back across a restart (nocx-btsii).
//
// IT IS THE READOPT HALF OF SelectPlain. The open path selects the plain route
// under the order's generation; here there is no order, only a process the
// daemon kept. The cause travels with the durable route because it is the only
// place that recorded it — this coordinator never resolved the destination —
// and a row that recorded none leaves the cause out rather than inventing one.
//
// A REFUSAL IS THE FENCE'S (errPaneMovedOn): another open bound this pane while
// the recovery ran, so nothing here is this attempt's to say.
func (o *localHelperOpener) readoptPlainSession(_ context.Context, cfg session.Config, sessionID, instanceID string, route content.SessionRoute, captured uint64) error {
	driver := o.paneConnections()
	if driver == nil || cfg.PaneID == "" {
		return nil
	}
	if sessionID == "" {
		return errors.New("re-adopted system ssh pane names no session")
	}
	// THE REASON IS WHAT THE DURABLE ROUTE RECORDED, and an empty one is a
	// real answer: a row written before the cause was recorded says nobody
	// recorded why. `plain` admits that absence — the daemon's launch record
	// proves the process — so the fact is still published and the head stops
	// claiming a dial. A coordinator may not refuse to say what it knows
	// because it does not know everything.
	if !driver.AdoptPlainSession(cfg.PaneID, sessionID, instanceID,
		hostconn.PlainReason(route.PlainReason), captured) {
		return errPaneMovedOn
	}
	return nil
}

// launchCwd is the directory the HELPER recorded for a session, read off
// whichever branch of the launch union its entry carries (nocx-s8mfn).
//
// ONE DERIVATION FOR BOTH ROUTES, and that is why it is a function: the far
// route and this machine's route both re-adopt against the directory the
// daemon has kept since the shell started, and the union is the same question
// on both. A session taken back off a far helper is normally the PTY that host
// forked — the local branch — but the same id space may hold a shell channel
// it dialed, whose directory is the far side's answer and is empty in this
// generation; and a local CARRIER says nothing about which branch applies,
// since an ssh pane carried by this machine's daemon has no directory here to
// report. Reading the local branch unconditionally would be reading a record
// such a session does not have.
//
// Absent entries answer "" — the honest value, and the same one the wire's own
// absence means. It is not a fallback to the pane's stored cwd, which is where
// the pane was opened rather than where the shell is.
func launchCwd(entry *client.SessionEntry) string {
	switch {
	case entry == nil:
		return ""
	case entry.Launch != nil:
		return entry.Launch.Cwd
	case entry.RemoteLaunch != nil:
		return entry.RemoteLaunch.Cwd
	default:
		return ""
	}
}

// localShell is the shell the helper FORKED on its own machine, or "" when
// this session's process is not on it. It is the IntegrationShell an open
// records (helper_local.go's OpenHosted), for the same reason: the
// integration axis is about a shell on THIS machine, and a session on somebody
// else's host has none to integrate.
func localShell(entry *client.SessionEntry) string {
	if entry == nil || entry.Launch == nil {
		return ""
	}
	return entry.Launch.Shell
}

// reattachTarget names where a session is being taken back from, for the two
// errors in readopt a person reads. A remote binding carries a host; a local
// one carries none by construction (isLocalBinding), and "the session still
// running on " with nothing after it is not a sentence.
func reattachTarget(p content.PendingSession) string {
	if p.Host != "" {
		return p.Host
	}
	return "this machine"
}

// rearmLocal completes a LOCAL re-attachment with the one fact an open records
// that an attach cannot.
//
// It is reached only for a local session (readopt's `h == nil`), and the split
// is not cosmetic: the remote route's helper channel is registered in the
// registry because an inventory answers through it on a cold start, while a
// local session's connection belongs to the opener that opened it — the same
// owner the pane's screen read asks, so a registry entry here would be a second
// answer to a question that already has one.
func (rp *readoptPass) rearmLocal(sess session.Session, entry client.SessionEntry) {
	// THE PROCESS THE DAEMON STARTED is recorded exactly as an open records
	// it (helper_local.go's OpenHosted), because two decisions read that fact:
	// worker admission's root-pid check and agent approval's "this pane is
	// ours". A re-attached pane that left it unknown would refuse both, which
	// is the feature silently going away across a restart.
	// AND ONLY WHEN THERE IS ONE, which is the union's answer: a pane whose
	// process is a shell channel on a far host has no pid on this machine, and
	// its entry carries no local branch at all (nocx-s8mfn).
	if entry.Launch != nil && entry.Launch.Pid > 0 {
		if err := rp.registry.registry.RecordOwnedProcessPID(sess.ID(), entry.Launch.Pid); err != nil {
			rp.registry.log.Warn("a re-attached local pane's launch pid was not recorded",
				"session_id", string(sess.ID()), "error", err)
		}
	}
}

// readoptedInventory answers for one generation from the entries a single
// `sessions` call returned — over an ssh lane for a remote session, over this
// machine's own socket for a local one.
//
// It answers from a captured set rather than by calling again, and that is the
// point rather than an optimisation: the verdict and the re-adoption are then
// two consequences of ONE answer. A second call could disagree with the first,
// and the disagreement that costs something is the one where it fails and a
// session already taken back is judged on an error.
//
// Host and Account are EMPTY for a local answer, and that is exact rather than
// an omission: a local binding names no host, and an inventory that filled one
// in with this machine's name would claim a target reconciliation could then
// match against — which is the shape that turns a truthful "I do not hold
// that" about somebody else's id into a deletion of live work.
type readoptedInventory struct {
	generation string
	host       string
	account    string
	live       map[string]struct{}
}

func (i *readoptedInventory) Generation() string { return i.generation }
func (i *readoptedInventory) Host() string       { return i.host }
func (i *readoptedInventory) Account() string    { return i.account }

// Owns is the same rule helperSessionInventory applies: a generation is an id
// space, and an inventory with no generation owns none. The host and account
// are matched by the caller before this is asked.
func (i *readoptedInventory) Owns(_ string) bool { return i.generation != "" }

func (i *readoptedInventory) LiveSessions(_ context.Context) (map[string]struct{}, error) {
	return i.live, nil
}

var _ sessionInventory = (*readoptedInventory)(nil)
