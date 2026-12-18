package transport

// One session-open path, two callers (nocx-dkawo.6).
//
// Opening a session used to exist only inside `open`'s JSON-RPC handler, and
// it was written for the only caller it had: a renderer that already created
// the pane row, that is waiting on a response frame, and that will be
// attached to the session's ring the moment it exists. None of those hold for
// the second caller. A worker participant is spawned by the BACKEND — there is
// no request id to answer, no connection to attach, and the pane is one the
// backend is creating rather than one it was handed.
//
// The wrong fix is a second open beside the first. The two would agree on the
// day they were written and disagree the first time either moved: the parent
// claim's admission, the workspace chain, the Enhanced default, the rule that
// a profile id is recorded only after the resolver accepted it, the helper's
// binding written before the ack, the compensation when that write fails.
// Every one of those is a decision with an argument behind it, and a copy
// carries the code without the argument.
//
// So the handler is split where its two jobs already meet. sessionOpener does
// what makes a SESSION — resolve the workspace, build the config, resolve ssh,
// dial, persist the helper binding — and knows nothing about a connection. The
// handler does what makes an ANSWER — the ring, the subscriber, the ack, the
// pumps — and is the only half that names a wsConn.
//
// The seam is not invented for this: `attach` already does the second half
// alone, for a session that exists with no client on it. A session outliving
// every WebSocket is AD-9, and a session that never had one is the same fact
// one step further.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/diagnostics"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/settings"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/workspace"
)

// OpenSpec is what to open, with no caller in it.
//
// It is deliberately not openParams. openParams is a WIRE shape — it carries
// what a renderer may say, validated by validateOpenRaw before anything here
// runs — and a backend caller that had to fill one in would be pretending to
// be a renderer. What survives the translation is only what makes a session.
type OpenSpec struct {
	// PaneID is the pane this session becomes the pipe of. Empty means the
	// default workspace, which is the ordinary case until every caller mints
	// panes.
	PaneID string
	// Kind is "", "local" or "ssh". The wire's closed set, unchanged: an
	// unrecognised kind is refused by validateOpenRaw before this, and a
	// backend caller that invents one gets a local session, which is what
	// the zero value has always meant.
	Kind string
	// Cols, Rows, XPixel and YPixel are the caller's REPORT of geometry. The
	// registry decides the size the channel opens at; nothing here may treat
	// these as the answer.
	Cols, Rows, XPixel, YPixel uint16
	// ProfileID or Host names an ssh destination. Exactly one, and the wire
	// validator has already refused neither.
	ProfileID string
	Host      string
	User      string
	// Port is the port the CALLER chose for a direct-host destination, and
	// zero means the caller chose none — the destination's own configuration
	// then answers (an ~/.ssh/config Port directive, or ssh's 22). It is a
	// number and not a pointer here because this struct is the opener's
	// vocabulary rather than the wire's, and "absent" has exactly one
	// meaning at this layer (nocx-u0yy1).
	//
	// It is the port the pane DIALS, never a hint: the person who typed
	// `host:2222` in Quick Connect authenticated on 2222 and the pane used to
	// open 22 (ALX-999/ALX-1005).
	Port int
	// Shell pins the far shell the launcher targets. Anything unrecognised
	// is ignored with a warn, never honoured.
	Shell string
	// Parent is the claimed edge, carried as a CLAIM: the registry is the
	// single owner of whether it may be recorded, and it refuses before
	// anything is spawned.
	Parent *session.Ref
	// Cwd is the directory the pane's program starts in. Empty means the
	// registry's own fallback, which is the user's home — the behaviour every
	// caller had before this field existed (nocx-ty5ks).
	//
	// It is a directory the CALLER already holds evidence for, never one
	// derived here: the renderer owns a verified cwd (AD-5, and
	// content.Layout.SetPaneCwd's own doc), and a backend caller opening a
	// pane beside an existing one reads it from that owner. This field
	// carries the answer; it does not decide it.
	Cwd string
	// Reattach names the helper-held shell this pane had before its transport
	// was lost, when this open is the reconnect that follows (§5.4, C16).
	// Nil turns the open into an ATTEMPT TO TAKE THAT EXACT SHELL BACK before
	// anything is spawned: the coordinator's reattacher asks the helper that
	// owned it whether it is still there, and only a confirmed absence falls
	// through to an ordinary open.
	//
	// It is a REQUEST and never a promise. The shell may be gone, the helper
	// may not answer, and the coordinator may no longer hold a route to it;
	// each of those is answered by the reattacher, and a nil here means
	// "nothing to take back" rather than "the same shell".
	Reattach *PaneShellRef
	// RequireReattach prohibits falling through to a new shell after a soft reconnect.
	RequireReattach bool
	// ResetRemoteBridge commits the planned detach after the reattacher has
	// verified the route and admits the new Attach after the old receiver drains.
	ResetRemoteBridge func(context.Context, func()) error
	// OpenPlain is set only by a press on the current failed observation.
	OpenPlain      bool
	FailedCause    string
	PreviousTarget *ssh.DialTarget
	StoredRoute    *content.SessionRoute
	Restore        bool
	TypedOptions   []string
	// Interactive pane opens follow the profile's completion choice. Backend
	// opens for workers use the lifecycle channel to submit commands and track
	// their execution.
	interactive bool
}

// SSHOpenPlan is the composition root's prepared answer for one SSH open.
type SSHOpenPlan struct {
	Host                  string
	ProfileID             string
	Config                *ssh.ConnectConfig
	HostConfig            *ssh.HostConfig
	Plain                 *proto.PlainSSHLaunch
	PlainReason           string
	ProfileMatchAmbiguous bool
}

// SetSSHOpenPreparer wires the composition root before the server starts.
func (s *WSServer) SetSSHOpenPreparer(prepare func(context.Context, OpenSpec) (SSHOpenPlan, error)) {
	s.opener.prepareSSHOpen = prepare
}

// OpenedSession is a session that exists, together with the facts a caller
// needs to finish its own half.
//
// Config is returned rather than re-derived because it holds what the open
// CONCLUDED — the resolved host, the profile id the resolver accepted, the
// remote config the discovery and forward replays key on — and a caller that
// rebuilt it from the spec would be rebuilding the renderer's claim instead of
// the backend's conclusion.
type OpenedSession struct {
	Session session.Session
	Config  session.Config
	Hosted  *HostedSessionOpen
	// OwnedProcessPID is the backend-owned launch pid, when this session was
	// opened through a local helper. Zero means the session has no process
	// owned by this backend; callers must not treat it as a valid pid.
	OwnedProcessPID int
	WorkspaceID     string
	// Reattached says this open TOOK BACK a shell that was already running
	// instead of making one (design §5.4, C16). The session id and pid are
	// the ones the helper kept; nothing was spawned.
	//
	// It rides the open result rather than a second notification because the
	// two answers describe the same moment: `pane.opened` says newShell false
	// for exactly this open, and a renderer that had to learn it separately
	// could draw the new-shell divider over a shell that never ended.
	Reattached bool
}

// openRefusal is an answer the open path produced ITSELF, as distinct from a
// failure a phase returned. The difference matters on the wire: a refusal
// carries a sentence a person can act on — "SSH sessions not available (no
// profile resolver wired)" — and routing it through the ssh error taxonomy
// would turn it into "Internal error", which is the shape a person cannot act
// on at all.
type openRefusal struct {
	code    int
	message string
	// cause, when set, is what the caller maps through rpcErrorFor instead of
	// message. It exists for the sealed vault: the renderer's unlock prompt
	// is raised off the REASON carried in the error data, so flattening it to
	// a sentence would replace an unlock dialog with an error.
	cause error
	// data, when set, rides the error frame's data field beside the sentence.
	// It is the machine-readable half of a refusal whose parts a surface keys
	// on instead of reading prose — today the local helper's reason and
	// action (RefuseLocalHelper), which are what a person is told to do.
	data any
}

func (e *openRefusal) Error() string {
	if e.cause != nil {
		return openFailureMessage(e.cause.Error())
	}
	return openFailureMessage(e.message)
}

func openFailureMessage(message string) string {
	if strings.TrimSpace(message) == "" {
		return "The session could not be opened. Try again."
	}
	return message
}

func (e *openRefusal) Unwrap() error { return e.cause }

func (e *openRefusal) Is(target error) bool {
	return target == diagnostics.ErrLocalNetworkUnreachable && e.code == localNetworkUnreachableCode
}

// refuse builds a refusal carrying a sentence.
func refuse(code int, message string) error {
	return &openRefusal{code: code, message: message}
}

// refuseWithCause builds a refusal whose wire shape comes from the error.
func refuseWithCause(code int, cause error) error {
	return &openRefusal{code: code, cause: cause}
}

// sessionOpener owns "a session comes into existence". Its fields are the
// seams the two phases need and nothing else: there is no Responder here, no
// connection and no request id, which is what makes the second caller
// possible rather than merely intended.
type sessionOpener struct {
	prepareSSHOpen func(context.Context, OpenSpec) (SSHOpenPlan, error)
	op             capability.OpenOperation
	launcher       ssh.RemoteLauncher
	// installer publishes the bundle over SFTP on the direct-host path,
	// which is the only thing that installs it now that the command carries
	// no payload.
	installer ssh.RemoteInstaller
	// lifecycle is the authenticated-channel seam (ADR-0024): the dial hands
	// it to the far side so the shell can hand its lifecycle back over a
	// channel that is not the terminal.
	lifecycle ssh.RemoteLifecycle
	// panes resolves pane → tab → workspace. nil when the content store is
	// not wired, which is a visible unavailable state and not a degrade.
	panes paneWorkspaces
	// ledger is the durable writer for the helper binding — the existing
	// content ledger seam, never a second session store.
	ledger   content.LedgerRepository
	helper   HelperSessionOpener
	settings *settings.Registry
	// laneRegistrar records the lifecycle lane a helper-hosted open returned.
	// It is a seam and not the whole machine because what this needs is one
	// statement: this lane belongs to this session.
	laneRegistrar lifecycleLaneRegistrar
	// paneOpened is told about every pane THIS opener successfully opened,
	// with the spec it was asked for — the one door both callers (a
	// renderer's `open` and the backend's OpenSession) already share
	// (nocx-xn63t.1.4). Nil is the ordinary shape for a server nobody wired
	// a note into; the open neither fails nor slows for its absence.
	paneOpened paneOpenedNote
	// reattacher is the coordinator's half of "take this pane's far shell
	// back" (design §5.4, C16). Nil is a legitimate wiring — a build with no
	// far helper at all — and then an open asked to reattach answers as it
	// always did: a new shell.
	reattacher PaneShellReattacher
	// passwordAsk raises the connection-password dialog for a DIRECT-HOST
	// open (nocx-1ebrs.44). A saved profile's config carries the connection
	// resolver's own asker (AskerFor, remember included); a hand-typed host
	// has no profile for a remember to bind to, so its ask is the bare wire
	// ask — the same one the resolver wraps — and it is use-once by
	// construction: the renderer shows no remember checkbox for an ask that
	// names no connection (ConnectionPasswordPrompt's own rule), so nothing
	// here decides storage and nothing here can silently drop a "remember".
	// Nil keeps the old shape — a direct-host dial with no rung to offer —
	// which is what every server and test built before this seam had.
	passwordAsk ssh.ConnectionPasswordRequester
}

// paneOpenedNote is what the open path tells the composition root about a
// pane that now exists: what it was asked to open, and the session it
// became. It is a note and not a callback — nothing here waits on it, reads
// from it, or fails because of it; the receiver owns whatever the fact is
// worth.
type paneOpenedNote func(spec OpenSpec, sid session.ID)

// lifecycleLaneRegistrar is the narrow view of "remember which session this
// lane speaks for" (AD-8).
type lifecycleLaneRegistrar interface {
	RegisterLifecycleLane(lifecycle.LaneID, session.ID)
}

// workspaceForOpen derives the workspace this session belongs to.
//
// THE CHAIN IS THE ANSWER, never a value the caller sent: a caller names a
// PANE — the durable identity it already owns — and the backend walks pane →
// tab → workspace itself. A paneId naming no pane is refused rather than
// defaulted, because "the pane you named does not exist" and "you named no
// pane" are different facts and answering both with the default would hide the
// first.
//
// No paneId is the second fact, and it is the ordinary one until every caller
// mints panes (nocx-isoph.4): the session is in the default workspace,
// resolved through internal/workspace.Default, which is the single owner of
// that decision (AD-7).
func (o *sessionOpener) workspaceForOpen(ctx context.Context, paneID string) (string, error) {
	if paneID == "" || o.panes == nil {
		return string(workspace.Default), nil
	}
	return o.panes.WorkspaceForPane(ctx, paneID)
}

// Open runs both phases and returns a live session.
//
// THE ORDER IS THE ROLLBACK, and each step names what is true if the next one
// fails. The workspace is resolved BEFORE anything is spawned or dialed,
// because a request that cannot be satisfied must not cost the caller a shell
// or an ssh handshake, and a refused open must leave nothing behind. The
// resolve runs under the [config, session] gates and touches stores only; both
// gates are released before anything is dialed, because a gate held across a
// network wait — and sometimes across a person, at a password prompt — is what
// refused every other pane's open with "the terminal is busy" while one tab
// was still connecting. The helper's binding is written before the session is
// returned, so reconciliation can never observe a live helper session without
// the generation that qualifies its id space; a failed write closes the
// session rather than exposing one no inventory may safely judge.
func (o *sessionOpener) Open(ctx context.Context, spec OpenSpec, onDial func(session.Session, bool), endFailedOpen func(session.Session)) (_ OpenedSession, err error) {
	// THE OPEN'S RECORD (nocx-3an1s.1.8). Begin is a no-op for a caller with
	// no dispatcher record (a backend open, a test), so this costs one nil
	// check there. The connection label is minted per destination and is the
	// only way the record's text names a destination at all.
	key := spec.ProfileID
	if key == "" {
		key = spec.Host
	}
	ctx, trace := diagnostics.BeginOpen(ctx, diagnostics.OpenInfo{Kind: spec.Kind, Key: key})
	defer func() { trace.Finish(err) }()

	workspaceID, wsErr := o.workspaceForOpen(ctx, spec.PaneID)
	if wsErr != nil {
		return OpenedSession{}, refuse(-32602, "Invalid params: "+wsErr.Error())
	}

	cfg := session.Config{
		Kind: session.KindLocal,
		// The caller's REPORT of its own geometry, carried through as a
		// measurement (nocx-eidfb.1). The registry decides the size the
		// channel is created at and the ack reports what it decided, so
		// nothing here may treat these four as the answer.
		Cols:   spec.Cols,
		Rows:   spec.Rows,
		XPixel: spec.XPixel,
		YPixel: spec.YPixel,
		// Every session asks to be integrated, and the ones that cannot be
		// fall back to an ordinary terminal (nocx-tr2n). This is not a policy
		// a caller may express: it arrived as an `enhanced` open parameter,
		// both ssh openers omitted it, and the result was a second — silent,
		// always-negative — answer to the question `desiredMode` already
		// answers per connection (AD-8).
		Enhanced: true,
		// The pane this session is the pipe of, recorded so the ledger can
		// anchor every block it records without the caller restating it per
		// event (nocx-rtg0.28).
		PaneID: spec.PaneID,
		// Where the program starts. Empty is the ordinary case and means the
		// registry's fallback; a backend caller opening a pane beside an
		// existing one names the directory it read from that pane's owner
		// (nocx-ty5ks).
		Cwd: spec.Cwd,
	}
	if spec.Restore && spec.Kind != "ssh" && cfg.Cwd != "" {
		// A saved directory may have disappeared between runs. Leave other
		// failures visible, and never redirect an explicit non-restore open.
		info, err := os.Stat(cfg.Cwd)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || (err == nil && !info.IsDir()) {
			cfg.Cwd = ""
		}
	}
	// The claimed parent edge (nocx-9hu9d). Carried into the registry as a
	// claim; the registry is the single owner of whether it may be recorded,
	// and it refuses before anything is spawned. Absent means a root session.
	if spec.Parent != nil {
		cfg.Parent = *spec.Parent
	}
	// ProfileID is deliberately NOT set here. It is recorded below, only once
	// the resolver has accepted it, because a local PTY has no profile and
	// setting it up front lets a caller attach any profile id to a local
	// session it opens. sessions.status would then report that profile live
	// and the connection list would draw a row as connected with nothing
	// behind it (nocx-uxs5.4).

	// L7 — THE PANE'S CLAIM IS DURABLE BEFORE THE SPAWN. Written here, before
	// either phase, because the point of it is to precede the first
	// irreversible effect and a resolve can already cost a password prompt.
	claim, durableClaim, claimErr := o.claimSpawn(ctx, spec, workspaceID)
	if claimErr != nil {
		return OpenedSession{}, claimErr
	}
	// THE CLAIM TRAVELS WITH THE OPEN'S CONTEXT so whichever carrier spends a
	// key writes its row immediately before the RPC, with its own generation.
	ctx = withDurableSpawnClaim(ctx, durableClaim)

	// PHASE ONE — resolve, under [config, session]. Store and vault reads
	// only.
	endAuth := diagnostics.Stage(ctx, diagnostics.StageAuth)
	prepareErr := o.op.Prepare(ctx, func(ctx context.Context, _ capability.OpenService) error {
		if spec.Kind != "ssh" {
			return nil
		}
		return o.prepareSSH(ctx, spec, &cfg)
	})
	endAuth(prepareErr)
	if prepareErr != nil {
		// THE CLAIM GOES WITH THE OPEN THAT NEVER SPAWNED. A remote open
		// resolves far enough to write its claim, and a refusal here is the
		// same interval-end the failed dial names below.
		o.releaseClaim(ctx, claim, durableClaim)
		return OpenedSession{}, prepareErr
	}

	// PHASE TWO — dial, with no domain gate held.
	var (
		sess       session.Session
		hosted     *HostedSessionOpen
		reattached bool
	)
	endDial := diagnostics.Stage(ctx, diagnostics.StageDial)
	dialErr := o.op.Dial(ctx, func(ctx context.Context, svc capability.OpenService) error {
		// A RECONNECT TRIES TO TAKE ITS OWN SHELL BACK FIRST (§5.4, C16), and
		// the order is the whole rule: the helper is asked BEFORE anything is
		// ended or spawned, so a helper that cannot answer costs the pane a
		// wait and never a second shell beside a live one.
		//
		// The three answers are deliberately not a boolean. "Taken back"
		// finishes this open with the shell that never exited; "answered and
		// does not hold it" falls through to the open below, which is the one
		// case that justifies a replacement; "nobody could be asked" refuses
		// the open entire, so nothing is ended, spawned or drawn.
		if cfg.PlainSSH == nil && spec.Reattach != nil && o.reattacher != nil {
			taken, took, rerr := o.reattacher.ReattachPaneShell(ctx, spec, cfg)
			if rerr != nil {
				return rerr
			}
			if took {
				if taken.Session == nil {
					return errors.New("re-attachment returned no session")
				}
				sess, hosted, reattached = taken.Session, &taken.Hosted, true
				return nil
			}
			if spec.RequireReattach {
				return errRequiredShellAbsent
			}
		}
		if spec.RequireReattach {
			return refuse(-32603, "The existing remote session cannot be reattached on this route")
		}
		// THE HELPER IS ASKED FIRST, for both kinds of destination.
		if o.helper != nil {
			if spec.interactive && cfg.PlainSSH == nil && o.settings != nil {
				mode, err := o.settings.GetSelect(settings.TerminalCompletionMode)
				cfg.ShellInput = err == nil && mode == settings.CompletionModeShell
			}
			openedHosted, selected, oerr := o.helper.OpenHosted(ctx, cfg, claim)
			if selected {
				if oerr != nil {
					return oerr
				}
				if openedHosted.Session == nil {
					return errors.New("helper session opener returned no session")
				}
				sess = openedHosted.Session
				hosted = &openedHosted
				return nil
			}
			if oerr != nil {
				return oerr
			}
		}
		// AN SSH DESTINATION IS A HELPER'S, OR IT IS A REFUSAL. There is no
		// fallback below this line for one: this used to dial the far host FROM
		// THIS PROCESS whenever no helper claimed the destination, and that is
		// the Tier A route ADR-0057 refuses by name (nocx-50w7p.5). The sentence
		// is the point rather than a nicety — reaching the old fallback was
		// indistinguishable to a user from a local copy of nocx behaving
		// differently.
		//
		// The kind check is what enforces it, and it is HERE rather than inside
		// the registry because the registry is a general one: its local arm
		// forks a process and is a seam tests legitimately use, while its remote
		// arm connects to a host and is the thing this bead deleted. One check
		// separates them, so a future caller cannot reach `r.ssh.Connect` by
		// arriving with the wrong config.
		if cfg.Kind == session.KindRemote {
			if o.helper == nil {
				return refuse(-32603, "SSH sessions are opened by this machine's helper (no helper opener is wired)")
			}
			return refuse(-32603, "SSH sessions are opened by this machine's helper, and no helper claimed this destination")
		}
		// A LOCAL destination in a build that wired no helper opener — the local
		// PTY seam (see OpenService.Open's own doc). It forks a process; it does
		// not connect to a host.
		var oerr error
		sess, oerr = svc.Open(ctx, cfg)
		return oerr
	})
	if dialErr != nil {
		// The spawn did not happen, or did not survive its own failure arm.
		// The claim goes with it: a key left standing would name a session
		// nothing produced, and the next open of this pane would replay it.
		endDial(dialErr)
		o.releaseClaim(ctx, claim, durableClaim)
		return OpenedSession{}, dialErr
	}
	endDial(nil)
	if onDial != nil {
		// THE SECOND ARGUMENT IS THE ROLLBACK'S OWN FACT (design §5.4, C16):
		// a shell this open took back ran before the open and must not be
		// ended by an open nobody accepted. The caller takes the claim here,
		// while the answer is still this open's.
		onDial(sess, reattached)
	}
	if hosted != nil {
		diagnostics.NotePublish(ctx, publishNote(hosted))
		diagnostics.NoteIntegration(ctx, hosted.IntegrationStatus)
	}

	// A RE-ATTACHED SHELL HAS ITS BINDING ALREADY. The row was written by the
	// open that spawned it, and the statement that writes it inserts; a second
	// write for the same id would fail the open it is meant to complete. What
	// the row still names is right — the session, its generation, its route —
	// because nothing about any of them changed: the same helper holds the same
	// process.
	if reattached {
		// A TAKEN-BACK SHELL NEEDS NO BINDING AND OWES NO CLAIM. The row was
		// written by the open that spawned it; the claim this open minted
		// before asking names a spawn that never happened.
		o.releaseClaim(ctx, claim, durableClaim)
	}
	if !reattached {
		if err := o.recordHostedBinding(ctx, sess, cfg, hosted, workspaceID, claim, durableClaim); err != nil {
			// The shell this open showed exists, and the open is refused. The
			// hidden candidate that may still be racing is the order's, and
			// nothing else would end it (see endOpenOrder).
			o.endOpenOrder(spec.PaneID, hosted.BindingGeneration)
			endFailedOpen(sess)
			return OpenedSession{}, err
		}
	}
	// Both renderer and backend opens leave here with handover armed,
	// before either caller can start pumping the lifecycle leg.
	armLifecycleDetach(hosted)

	// THE SAME STATEMENT session.Reg.Open's local-PTY path has always made on
	// success, restored for the branch that bypasses it. A helper-hosted open
	// — local or remote — never reaches Reg.Open (OpenHosted answers it
	// before svc.Open is ever asked, per the kind check above), so before
	// this line no ssh pane's open was observable in this process's own log
	// at all: an operator, or a test, reading for "a session opened" saw
	// nothing for the majority of sessions this coordinator serves. Logged
	// here rather than inside recordHostedBinding so it fires whether or not
	// a ledger is wired to bind against, matching Reg.Open's own
	// unconditional line.
	if hosted != nil {
		log.From(ctx).Info("session opened", "id", string(sess.ID()), "kind", hostedKindName(cfg.Kind), "profile_id", cfg.ProfileID)
	}

	if hosted != nil && hosted.LifecycleLane != "" && o.laneRegistrar != nil {
		o.laneRegistrar.RegisterLifecycleLane(hosted.LifecycleLane, sess.ID())
	}

	ownedPID := 0
	if lookup, ok := sess.(interface{ OwnedProcessPID() (int, bool) }); ok {
		if pid, known := lookup.OwnedProcessPID(); known {
			ownedPID = pid
		}
	}
	// The note rides SUCCESS and only success (nocx-xn63t.1.4): a pane nocx
	// failed to open is not a pane nocx has open, and no receiver should hear
	// that one does. A RE-ADOPTED shell is not a new one either: the pane was
	// open throughout, and telling its owner that a pane arrived would be news
	// about a thing that never left.
	if o.paneOpened != nil && !reattached {
		o.paneOpened(spec, sess.ID())
	}
	return OpenedSession{
		Session:         sess,
		Config:          cfg,
		Hosted:          hosted,
		OwnedProcessPID: ownedPID,
		WorkspaceID:     workspaceID,
		Reattached:      reattached,
	}, nil
}

// resolveRemote fills cfg's remote half. It is phase one's whole ssh body and
// it writes nothing outside cfg, so a refusal here has dialed nothing.
var errRequiredShellAbsent = refuse(-32603, "Could not reattach to the existing remote session")

func (o *sessionOpener) prepareSSH(ctx context.Context, spec OpenSpec, cfg *session.Config) error {
	if o.prepareSSHOpen == nil {
		return refuse(-32603, "SSH sessions not available (no connection resolver wired)")
	}
	if layout, ok := o.panes.(interface {
		SSHRouteForPane(context.Context, string) (*content.SessionRoute, error)
	}); ok && spec.PaneID != "" {
		route, err := layout.SSHRouteForPane(ctx, spec.PaneID)
		if err != nil {
			return refuseWithCause(-32603, err)
		}
		spec.StoredRoute = route
	}
	plan, err := o.prepareSSHOpen(ctx, spec)
	if err != nil {
		var failure *openRefusal
		if errors.As(err, &failure) {
			return err
		}
		return refuseWithCause(-32603, err)
	}
	cfg.Kind = session.KindRemote
	cfg.Host = plan.Host
	cfg.ProfileID = plan.ProfileID
	cfg.Remote = plan.Config
	cfg.PlainSSH = plan.Plain
	cfg.PlainSSHReason = plan.PlainReason
	cfg.ProfileMatchAmbiguous = plan.ProfileMatchAmbiguous
	if plan.Plain != nil {
		if spec.TypedOptions != nil && ctx.Value(paneReconnectOpenKey{}) == nil {
			return typedSSHPlain(plan.PlainReason)
		}
		cfg.PlainSSHHostConfig = plan.HostConfig
		if !spec.OpenPlain && ctx.Value(paneReconnectOpenKey{}) != nil {
			return refuse(-32603, "this destination needs system SSH; use Open with plain ssh or open a new tab")
		}
		cfg.Enhanced = false
		return nil
	}
	remote := plan.Config
	remote.HostConfigSnapshot = plan.HostConfig
	remote.RemoteLauncher = o.launcher
	remote.RemoteLifecycle = o.lifecycle
	if remote.ProfileID == "" && plan.ProfileID == "" {
		remote.RemoteInstaller = o.installer
		remote.PasswordRequester = o.passwordAsk
	}
	cfg.CredentialID = remote.CredentialID

	// Shell pin (nocx-pu4.1): the open may name the far shell the launcher
	// must target. A pin beats auto-detection — a user who knows their host
	// runs zsh can say so, and where detection is wrong they have an
	// override. Anything else is ignored with a warn, never honoured:
	// detection is the safe degrade for a meaningless pin, and the launcher
	// refuses unmapped kinds rather than guessing if one slips past.
	if spec.Shell != "" {
		switch ssh.ShellKind(spec.Shell) {
		case ssh.ShellBash, ssh.ShellZsh, ssh.ShellUnknown, ssh.ShellAuto:
			remote.Shell = ssh.ShellKind(spec.Shell)
		default:
			log.From(ctx).Warn("ignoring unknown shell pin", "profileId", spec.ProfileID, "shell", spec.Shell)
		}
	}
	return nil
}

// publishNote is the record's spelling of the bundle's delivery outcome: empty
// when nothing was attempted or it landed, "failed:<reason>" when it did not.
// It is the fact the owner needs to tell a WORKING open with a failed publish
// from a stuck one: "opened" plus "publish=failed:..." is a terminal a person
// can type into; "pending" is not.
func publishNote(hosted *HostedSessionOpen) string {
	if hosted == nil || hosted.PublishFailure == "" {
		return ""
	}
	return "failed:" + string(hosted.PublishFailure)
}

// endOpenOrder ends the open order the helper was racing for a pane.
//
// THE OPEN'S FAILURE IS THE ORDER'S END, and only this half knows both. The
// order outlives the open by design — a swap may arrive after the first shell
// was answered — so an open refused after its shell existed (a binding write
// the store would not take) must say so here, or a watcher would later adopt a
// shell onto a pane nobody accepted. The helper seam is optional because a
// build that wires no local helper (and every test opener) has no order to end.
func (o *sessionOpener) endOpenOrder(paneID string, generation uint64) {
	if o == nil || paneID == "" || generation == 0 || o.helper == nil {
		return
	}
	if ender, ok := o.helper.(interface{ EndOpenOrder(string, uint64) }); ok {
		ender.EndOpenOrder(paneID, generation)
	}
}

// recordHostedBinding persists the helper's authoritative id and binding facts
// before the session is handed back.
//
// The write comes first for a reason with both ends named: reconciliation may
// never observe a live helper session without the generation that qualifies
// its id space, so the interval in which that is possible must be empty. A
// failed write therefore REFUSES the open and closes the helper session,
// rather than returning a session no inventory may safely judge.
func (o *sessionOpener) recordHostedBinding(ctx context.Context, sess session.Session, cfg session.Config, hosted *HostedSessionOpen, workspaceID, claim string, durable *DurableSpawnClaim) error {
	if hosted == nil || o.ledger == nil {
		o.releaseClaim(ctx, claim, durable)
		return nil
	}
	// THE WINNER'S KEY, NOT THE OPEN'S (ALX-2174). An open that raced two
	// carriers wrote two rows, and the one this binding completes is the
	// attempt that became the pane's shell. Using the open's key would delete
	// the OTHER carrier's live claim and leave the winner's row standing.
	winnerClaim := claim
	if hosted.Claim != "" {
		winnerClaim = hosted.Claim
	}
	err := o.ledger.BindSpawnedSession(ctx, content.Session{
		ID:          string(sess.ID()),
		WorkspaceID: workspaceID,
		Host:        hosted.Host,
		Account:     hosted.Account,
		Generation:  hosted.Generation,
		// The route back, written in the same statement as the binding it
		// completes (nocx-k6p18.30). The pane and the profile come off the
		// config the registry has just accepted, never off the caller's
		// spec: a caller may name any pane it likes, and the session is what
		// records which one it actually became the pipe of. A direct-host
		// open carries no profile, writes none, and is therefore a session a
		// later coordinator cannot take back — which is stated by the empty
		// field rather than by a guess.
		PaneID:        cfg.PaneID,
		ProfileID:     cfg.ProfileID,
		HelperCommand: hosted.HelperCommand,
		Fingerprint:   hosted.Fingerprint,
		// THE COMPLETE ROUTE, in the same statement (design §5.4). The
		// profile id above says WHICH saved connection this session was
		// opened on; a typed host has none, and that is the route a cold
		// start could not take back at all until the route itself was
		// recorded.
		Route: SessionRouteOf(cfg),
		// THE LIFECYCLE CURSOR IS BORN WITH THE BINDING (ADR-0077), at 0:
		// the leg attaches at the stream's start and its bridge starts only
		// after this write, so no frame is applied yet. From here the
		// adapter's pump moves it forward, and a coordinator that takes the
		// session back resumes the helper's lifecycle stream exactly there.
		LifecycleApplied: new(uint64),
	}, winnerClaim)
	if err == nil {
		// THE WINNER'S CLAIM CLOSES WITH ITS ROW, in BindSpawnedSession's own
		// transaction. The other attempt's key is left alone: its helper is
		// still the party that settles it.
		return nil
	}
	// A FAILED WRITE IS NOT A CONFIRMED END. The row stays, and so does every
	// claim this open wrote: reconciliation asks the helper that would have
	// run the request. The shell this open made is the caller's rollback.
	if hosted.AbortLifecycle != nil {
		hosted.AbortLifecycle()
	}
	// The caller claims and ends this failed open; detaching it instead
	// would strand the helper's session budget (nocx-isjh4).
	return fmt.Errorf("recording the helper binding: %w", err)
}

// SessionRouteOf records the route an open actually dialled, as the resolver
// answered it (design §5.4). Nil for anything that is not a remote open, and
// nil for a remote open whose destination was never resolved — an empty route
// is never guessed at.
//
// IT HOLDS NO SECRET. Port, account and the first jump hop are the connection's
// own addressing; the material that authenticates it stays where it was — in
// the saved profile the route names, or in the ssh configuration and agent the
// typed host is resolved through again.
func SessionRouteOf(cfg session.Config) *content.SessionRoute {
	if cfg.Kind != session.KindRemote || cfg.Host == "" {
		return nil
	}
	route := &content.SessionRoute{Host: cfg.Host, ProfileID: cfg.ProfileID}
	if plain := cfg.PlainSSH; plain != nil {
		// WHY SYSTEM SSH OWNS THIS PANE travels with the route (nocx-btsii).
		// The pane's `plain` observation states this reason, and the coordinator
		// that re-adopts the process after a restart is a different one: without
		// the record it could only publish a reason it invented, which AD-1's
		// typed fact does not admit.
		route.PlainReason = cfg.PlainSSHReason
		// The live session keeps the alias. A profile's pane records the
		// address OpenSSH used for a new open after profile deletion.
		route.Port, route.User = plain.Port, plain.User
		if hc := cfg.PlainSSHHostConfig; hc != nil {
			route.EffectiveHost = hc.HostName
			if route.Port == 0 {
				route.Port = hc.Port
			}
			if route.User == "" {
				route.User = hc.User
			}
		}
		if len(plain.Jumps) > 0 {
			first := plain.Jumps[0]
			route.JumpHost, route.JumpPort, route.JumpUser = first.Host, first.Port, first.User
		}
	}
	if remote := cfg.Remote; remote != nil {
		if hc := remote.HostConfigSnapshot; hc != nil {
			route.EffectiveHost = hc.HostName
		}
		route.Port = remote.Port
		route.User = remote.User
		route.JumpHost = remote.JumpHost
		route.JumpPort = remote.JumpPort
		route.JumpUser = remote.JumpUser
	}
	return route
}

// ClaimGenerationNamer is the optional half of HelperSessionOpener: the
// install generation this machine's helper will spawn under, named BEFORE the
// spawn so the claim row can record it (nocx-oalo1.8.7, design §5.2).
//
// It is optional rather than a second method on the interface because the fact
// is only needed by the restart pass, and an opener that cannot name one still
// opens panes: its claims simply carry no generation and wait for the age
// bound, which is the same answer a claim written by an older build gets.
type ClaimGenerationNamer interface {
	ClaimGeneration() string
}

// claimSpawn writes the pane's durable claim on the spawn it is about to ask
// for, and answers with the idempotency key the spawn will carry (L7).
//
// THE COORDINATOR CANNOT RECORD WHAT IT IS ABOUT TO GET. The helper mints the
// session id, so there is no row to write naming a session that does not exist
// yet — only a row naming what was ASKED FOR. That is what the key is: a name
// for the SPAWN, minted here, written durably here, and carried into the
// helper, where a repeat with the same key answers with the session the first
// one made rather than forking a second shell (proto.SpawnParams.IdempotencyKey).
//
// The row's id IS the key, deliberately. A claim has no session id to be keyed
// by — that is the whole reason it exists — and a claim whose identity were a
// pane could not tell two spawns of one pane apart.
//
// AN OPEN THAT RUNS THE ORDER CLAIMS; ONE THAT DOES NOT, DOES NOT. A local
// open always runs one — it claims. So does an ssh open with a pane, because
// that is what runs the open order (design §5.2, nocx-oalo1.8.3): its two
// spawns are two irreversible effects on somebody else's machine, and the key
// is what makes a repeat of either answer with the shell it already made
// rather than fork a second one. An ssh open with no pane runs no order, has
// exactly the same hole between its spawn and its binding, and leaves it open
// as it always has (nocx-ie23r.3): the seam is the same one and the key
// travels the same way when that bead is taken.
//
// THE REQUEST'S KIND IS THE ANSWER, and it is read from the SPEC rather than
// from cfg: cfg.Kind is KindLocal until the resolve in phase one names the
// destination, so a check against it claimed every ssh open — the opposite of
// the paragraph above. That claim then reached the far route's rollback, which
// reads a non-empty claim as "this spawn may name a shell I did not make" and
// so never closed an unaccepted far shell (nocx-oalo1.8.2). The pane is read
// from the spec for the same reason: it is the request's, and cfg has not seen
// the resolve either.
func (o *sessionOpener) claimSpawn(ctx context.Context, spec OpenSpec, workspaceID string) (string, *DurableSpawnClaim, error) {
	if o.helper == nil || o.ledger == nil {
		return "", nil, nil
	}
	if spec.Kind == "ssh" && spec.PaneID == "" {
		return "", nil, nil
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, refuse(-32603, "the pane's claim on this session could not be minted: "+fmt.Sprint(err))
	}
	key := "spawn-" + hex.EncodeToString(raw[:])
	// ONE KEY, ONE WRITER, AND THE WRITER RUNS LATE (ALX-2174). The row is
	// written by the carrier immediately before the spawn that spends it, so
	// it records the generation of the helper that actually runs the request
	// and the route that reaches that helper. Writing both rows here, before
	// the destination is resolved, could only name the generation this build
	// installed — which is the wrong machine for a far helper.
	//
	// Host, Account and Generation are deliberately EMPTY on the row the
	// carrier writes: they say which helper owns an id space, and a claim names
	// a request. ClaimGeneration is the one generation a claim carries, and it
	// is the helper whose key table settles the request.
	claim := newDurableSpawnClaim(key, workspaceID, spec.PaneID, o.ledger.CreateSession, o.ledger.DeleteSession)
	return key, claim, nil
}

// hostedKindName spells cfg.Kind the way session.Reg.Open's own "session
// opened" line always has (session.go's unexported kindName). Restated here
// rather than exported from internal/session because the two log lines are
// each a whole sentence their own package owns; what must not drift is the
// two WORDS ("local", "ssh"), and a source-walking test pins that rather than
// a shared function pretending the sentences are one.
func hostedKindName(k session.Kind) string {
	switch k {
	case session.KindLocal:
		return "local"
	case session.KindRemote:
		return "ssh"
	default:
		return "unknown"
	}
}

// releaseClaim drops a claim that is over, either way. It is best-effort by
// construction: the claim's purpose is served the moment the binding exists,
// and a delete that fails leaves a row reconciliation already knows how to
// judge — one naming no session any inventory can report.
func (o *sessionOpener) releaseClaim(ctx context.Context, claim string, durable *DurableSpawnClaim) {
	if claim == "" || o.ledger == nil {
		return
	}
	// ONLY A KEY THAT NEVER REACHED A HELPER IS DELETED HERE (ALX-2174). A
	// written claim names a request whose helper may be running it, and the
	// party that must confirm the request is over is that helper — through
	// reconciliation, at the next start. Deleting it now would turn a live
	// shell into one nothing can settle.
	keys := []string{claim}
	if durable != nil {
		keys = []string{durable.Key(), durable.PlainKey()}
	}
	for _, key := range keys {
		if key == "" || (durable != nil && durable.Written(key)) {
			continue
		}
		if err := o.ledger.DeleteSession(ctx, key); err != nil {
			log.From(ctx).Warn("an unsent spawn claim could not be removed", "claim", key, "error", err)
		}
	}
}

// close ends a session the opener produced, through the open's own operation.
// It exists so a caller that could not finish its own half — a ring that could
// not be created because the server is shutting down — ends the session rather
// than leaking it, without holding the capability seam itself.
//
// EndSession, not Close (nocx-isjh4): the caller here always failed to
// finish adopting the session it just produced, so nobody will ever attach
// to it — a helper-hosted session left merely detached here would hold its
// window budget for no coordinator that is ever coming back.
//
// THE OPEN'S UNGATED PHASE, and not its gated one (nocx-oalo1.6.16). This runs
// as the rollback of an open whose answer never reached the wire, so the
// request that ordered it may already be withdrawn or cancelled: a gated phase
// takes that request's context, and its admission would then refuse the very
// close it exists to run — leaving a helper-hosted session nobody can ever
// adopt. Holding no [config, session] gate is right for the second reason too:
// the registry's end may wait on a helper's teardown, and a rollback must not
// exclude unrelated session work while it does — the same reason
// sessionEndOperation releases the session gate before its own teardown.
func (o *sessionOpener) close(ctx context.Context, id session.ID) {
	_ = o.op.Dial(ctx, func(_ context.Context, svc capability.OpenService) error {
		return svc.EndSession(id)
	})
}

// OpenSession is the backend's own way in (nocx-dkawo.6).
//
// It is the SAME path `open` takes and not a parallel one: the identical
// opener instance, the identical two-phase capability operation, the identical
// refusals. What a backend caller does not get is the second half — no ring,
// no subscriber, no ack — because it has no connection to attach and no
// request to answer. A client that later attaches picks the session up through
// `attach`, exactly as it does for a session whose client went away.
//
// The opener exists from construction, not from Start: the control plane —
// and with it the admission gates the two phases run under — is built by
// NewWSServer. That is what lets a composition root hand this to the worker
// record while it is still wiring, rather than having to wait for a server
// that is already serving. The nil guard is for a zero-value server, which is
// reachable only in-package and would otherwise panic inside the operation
// rather than say what is wrong.
func (s *WSServer) OpenSession(ctx context.Context, spec OpenSpec) (OpenedSession, error) {
	if s.opener == nil {
		return OpenedSession{}, errors.New("transport: the session opener is not running")
	}
	// A BACKEND OPEN IS SHUTDOWN WORK TOO. It reaches the same opener a
	// renderer's `open` does, and a helper session it spawns has the same
	// nobody to close it if Stop returns first. Registering it with the
	// in-flight set makes Stop cancel it and wait, before the registry it
	// would have adopted into is torn down.
	tctx, _, release, ok := s.inflight.begin(ctx)
	if !ok {
		return OpenedSession{}, errOpenShuttingDown
	}
	defer release()
	ctx = tctx
	opened, err := s.opener.Open(ctx, spec, nil, func(sess session.Session) {
		if s.claimClose(sess) {
			defer s.releaseClose(sess.ID())
			s.opener.close(ctx, sess.ID())
		}
	})
	if err != nil {
		return OpenedSession{}, err
	}
	// THE AXIS IS ENTERED HERE TOO, and until nocx-ui8q6.4 it was not: this
	// call started the lifecycle leg below but never called
	// registerOpenedIntegration, so a backend-opened pane's shell-integration
	// status was never written to s.integrations at all. Nothing noticed
	// because nothing before nocx-ui8q6.4 ever read that axis for a
	// backend-opened session — AwaitIntegration is the first reader. This
	// does not double-register anything: the handler's own call to
	// registerOpenedIntegration (ws_session_handlers.go) is for a SEPARATE
	// session, the one a renderer's own `session.open` produced, never this
	// one — the two callers each open a different session and each
	// registers its own, exactly once.
	s.registerOpenedIntegration(opened.Session, opened.Config, opened.Hosted)
	// AND SO IS THE BUNDLE'S DELIVERY OUTCOME (nocx-1kejz.4), for the reason
	// above spelled one fact along: a backend-opened pane is one a person
	// attaches to later, and a copy that did not land is a fact it must hear
	// when it does. Retained rather than emitted — there is no subscriber yet —
	// which is exactly what replayPublishFailure exists to answer. Same
	// once-only rule: the handler records the session ITSELF opened, and this
	// records the one this caller opened.
	if opened.Hosted != nil {
		s.recordPublishFailure(opened.Session.ID(), opened.Hosted.PublishFailure)
	}
	// THE LIFECYCLE LEG IS STARTED HERE, and this is the one place the two
	// callers legitimately differ in TIMING rather than in behaviour. The
	// handler starts it after the ack, because AD-7 requires every
	// session-scoped notification to follow the open result and the shell can
	// authenticate the moment the bridge is pumping. A backend caller has no
	// ack to order against, so there is nothing to wait for.
	//
	// It was missing entirely until nocx-ie23r.3, and it did not show: the
	// only backend-opened sessions were worker participants, and until this
	// machine's panes became helper sessions none of them was hosted. A
	// hosted session whose bridge is never pumped integrates never — its
	// shell says hello into a pipe nobody reads and the handshake bound
	// expires ten seconds later, which is a working terminal with the
	// integration silently off.
	//
	// SAID, and said in both directions (nocx-n14oo.7). A backend-opened pane
	// whose lifecycle leg is never pumped is a working terminal with the
	// integration silently off, and the log could not tell that apart from a
	// pane that was pumped and heard nothing back: the call left no trace at
	// all. The line names the lane, which is what joins it to the adapter's
	// own "established" and "lost".
	lg := log.From(ctx)
	switch {
	case opened.Hosted == nil:
		lg.Debug("backend open: the pane is not hosted, so it has no lifecycle leg",
			"pane_id", spec.PaneID)
	case opened.Hosted.StartLifecycle == nil:
		lg.Warn("backend open: a hosted pane came back with no lifecycle leg to start",
			"pane_id", spec.PaneID, "lane", string(opened.Hosted.LifecycleLane))
	default:
		opened.Hosted.StartLifecycle()
		lg.Info("backend open: the pane's lifecycle leg is pumping",
			"pane_id", spec.PaneID, "lane", string(opened.Hosted.LifecycleLane))
	}
	// THE DATA LEG IS STARTED HERE TOO, and until nocx-ui8q6.5 it was not
	// (found writing that bead's own check, which is what this comment
	// documents rather than a report written after the fact). session.Session
	// is a single-consumer stream — StartOutput may be called exactly once,
	// by whichever pump reads it — and the only caller that ever did was
	// handleOpen (ws_session_handlers.go), reached exclusively by a
	// RENDERER'S OWN `session.open`. A backend-opened session — every worker
	// participant, since workerSpawner is this method's only caller — got no
	// rx and no pump: its pty was never read, so no screen was ever derived
	// it, paneobserve could never classify it past its enrolled-but-blank
	// starting state, and internal/agenttyping's free_text gate could never
	// open. deliverTask's own awaitFreeText polls exactly that answer, so
	// nocx-66gd0's "type the task once the pane says it is ready" waited out
	// its whole deadline on every real spawn and failed the participant —
	// not silently: the compensation path undid the tab and the caller saw
	// "the pane never became typable". The same missing rx is also why a
	// renderer could never attach to a worker's own tab afterwards either:
	// handleAttach refuses when getRx answers nil, and getRx answers nil for
	// exactly the sessions this method opens.
	//
	// The fix starts the same two things handleOpen starts — the ring pump
	// and the exit monitor — unconditionally, for every session this method
	// opens. It cannot double a renderer's own pump: a renderer never calls
	// this method (its path is handleOpen, over session.open), and this
	// method's own session ids are freshly minted, so getOrCreateRx always
	// creates rather than joins here. What handleOpen additionally does —
	// deferring the pump past a JSON-RPC ack, replaying lifecycle facts to a
	// subscriber, installing a websocket subscriber — has no counterpart on
	// this path, because there is no ack to order against and no connection
	// subscribed yet; a renderer that later attaches does so through
	// handleAttach, which joins the SAME rx this call creates.
	//
	// Background is deliberate, the same class handleOpen's own pump is in.
	// Owner: the session and its replay ring, which outlive this call and
	// (AD-9) every WebSocket that ever attaches to them. Closing event:
	// session teardown — monitorExit below, started once per session, waits
	// on the session's own Done and ends the read pump StartOutput starts.
	if rx := s.getOrCreateRx(opened.Session); rx != nil {
		if opened.Hosted != nil && opened.Hosted.ObserveOutputHoles != nil {
			opened.Hosted.ObserveOutputHoles(func(lost uint64, reason string) {
				rx.recordOutputHole(lost, sessionOutputHoleReason(reason))
			})
		}
		s.pumpToRing(context.Background(), opened.Session, rx.ring)
		rx.monitorOnce.Do(func() {
			go s.monitorExit(rx, opened.Session)
		})
	}
	// AND ONLY NOW IS THE FIRST SHOWN SHELL A SESSION ANY CLIENT MAY SEE
	// (nocx-oalo1.8.8). A backend caller has no ack to order against, so the
	// registrations above are its commit: the receiver exists, the pump is
	// reading, the exit is watched. The acceptance publishes the winner and
	// opens the order's first-bind barrier; a failure here is a session the
	// registry no longer holds, which is the session's own end and not this
	// open's refusal.
	if opened.Hosted != nil && opened.Hosted.AcceptFirst != nil {
		if err := opened.Hosted.AcceptFirst(); err != nil {
			log.From(ctx).Warn("backend open: the first shown shell could not be published",
				"pane_id", spec.PaneID, "session", string(opened.Session.ID()), "error", err)
		}
	}
	return opened, nil
}
