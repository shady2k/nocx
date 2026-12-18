package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/sessionid"
	"github.com/shady2k/nocx/internal/ssh"
)

// ID is a session's identity. It is an ALIAS rather than a defined type
// so that a package which only needs to name a session depends on
// internal/sessionid instead of on this package and, through it, on the
// whole connection stack (design C24, C30). Every existing session.ID
// call site keeps compiling without a conversion.
type ID = sessionid.ID

// InstanceID names one backend instance: minted once per registry (one per
// backend start), so two instances are never equal and a record from a
// previous instance can never be mistaken for one from the current. Same
// shape as ID — 32 hex chars from crypto/rand — and deliberately a
// different type: a session id and an instance id are not interchangeable,
// and assigning one where the other is expected should not compile.
type InstanceID string

// Identity names one session incarnation: the backend instance that minted
// it and the session's epoch within that instance. This is the pair that
// tells a restored record from a current incarnation — the whole reason
// the fields exist (nocx-3oupk).
//
// Within one instance two LIVE sessions can never share an id: the
// registry keys its map on ID, so a second insert would collide. The
// epoch's work is therefore not between two live sessions; it is across
// time. A restore path that reuses an id — re-opening the tab a record
// names — creates a different incarnation at a fresh epoch, and a record
// from a previous backend instance is a different incarnation at a
// different instance. (instance, epoch) says so even where the id does
// not, which is what makes the refusal total rather than probabilistic.
//
// The epoch follows the rule internal/lifecycle states for its own epochs
// (decision 8): monotonic per registry, fresh per session, never reused,
// never resumed. It is NOT the lifecycle kernel's epoch: that one is
// per-domain and minted by the kernel for envelope authentication, while
// this one is per-session-record and minted by the session registry, so a
// conventional session that never integrated still has one, and a session
// that spawns several lifecycle domains (nested ssh) does not change its
// own. internal/content/ledger.go's Session is the ledger's restore key
// (id + workspace, keyed by the bare id — exactly the ambiguity this
// identity resolves) and has no instance/epoch vocabulary of its own; the
// ledger will record this identity when the restore path lands, rather
// than spelling a second one now.
type Identity struct {
	InstanceID InstanceID
	Epoch      uint64
}

// SameIncarnation reports whether a record naming session id with this
// identity refers to the same session incarnation as sess: the id, the
// instance and the epoch must all agree. Each field carries part of the
// refusal — the id says which session the record names, the instance says
// which backend minted it (a record out of a previous instance never
// resolves to a current session of the same id), and the epoch says which
// incarnation of that id within the instance (a later session reusing the
// id is a different incarnation even when the id matches).
func (i Identity) SameIncarnation(id ID, sess Session) bool {
	return sess.ID() == id && sess.Identity() == i
}

// ErrSessionClosed is returned by Write once Close has been called: the
// write loop has stopped and nothing further will reach the channel.
var ErrSessionClosed = errors.New("session is closed")

// ErrInputRefused is the refusal of the USER's input path with nothing written:
// the queue is full, or the session is inside its bootstrap quarantine, where a
// keystroke is refused rather than buffered. It is distinct from the channel's
// own write error, because the two mean different things to a caller that has
// to say what happened (nocx-zas0d): one is "there was no room at this instant",
// the other is "the terminal did not take it".
var ErrInputRefused = errors.New("session input refused")

// writeQueueDepth is how many data frames a session may have in flight
// before the transport starts dropping them. It buys the write loop room
// to fall behind a burst — a paste, a held key — without letting a channel
// that has stopped accepting bytes grow the queue without bound. A session
// that reaches this depth is not slow, it is stuck, and the transport says
// so rather than buffering input the user will never see arrive.
const writeQueueDepth = 64

type Kind int

const (
	KindLocal Kind = iota
	KindRemote
)

// ExitCause discriminates how a session ended (nocx-ictcq). It is a closed
// set — the wire enum — never a free string.
type ExitCause string

const (
	// ExitExited is an authoritative terminal event: the shell process
	// itself exited, and ExitOutcome's status carries its exit status.
	// "exited" is a new word because no existing vocabulary names a shell's
	// own exit: the content ledger's terminal states are about agent runs,
	// and the lifecycle's lost/closed words describe the transport, not the
	// process. The plain verb is the honest one.
	ExitExited ExitCause = "exited"
	// ExitInterrupted is a loss: the channel is gone, the host is
	// unreachable, a handshake expired, a reattach failed, or the session
	// was torn down without an authoritative status. The word is the
	// content ledger's (internal/content/ledger.go) — a state chosen after
	// a restart rather than an assertion of liveness — reused here because
	// it is the same statement: the backend cannot assert how the session
	// ended, so it does not invent an exit.
	//
	// The granular loss detail is deliberately NOT part of this vocabulary.
	// internal/lifecyclechannel.LossCause (hello-timeout, end-of-stream,
	// read-error, closed) names losses of the AUTHENTICATED LIFECYCLE
	// CHANNEL — the shell-integration descriptor — and nocx-viil.1 makes it
	// the single owner of that set. This cause rides the exit notification,
	// which fires for every session, including plain non-integrated ssh and
	// local shells where no lifecycle channel ever existed; their losses
	// cannot be spelled in LossCause's words, and extending that set here
	// would be a second one (the exact thing viil.1 forbids). The
	// integration axis (session.integrationChanged) already carries the
	// reason vocabulary (ssh.RefusalReason, including handshake-timeout and
	// channel-lost) for the sessions that have one, so the detail the
	// backend knows is reported on the axis that knows it. The exit cause
	// stays the two-value discriminator: authoritative exit versus loss.
	ExitInterrupted ExitCause = "interrupted"
)

type Config struct {
	Kind     Kind
	Cwd      string
	Host     string
	Local    *pty.Config
	Remote   *ssh.ConnectConfig
	PlainSSH *proto.PlainSSHLaunch
	// PlainSSHHostConfig holds the effective route of a fresh launch.
	PlainSSHHostConfig *ssh.HostConfig
	// AdoptedPlainSSH comes from the helper's record for an already-running process.
	AdoptedPlainSSH       bool
	PlainSSHReason        string
	ProfileMatchAmbiguous bool
	// Cols/Rows/XPixel/YPixel are the geometry the opening CLIENT REPORTED
	// (nocx-eidfb.1). They are a measurement, not an instruction: only a
	// webview knows its own font metrics and pane geometry, so the client
	// still measures — but the size the channel is created at is decided
	// here, by effectiveSize, and read back off the session. A config that
	// reports nothing (no client attached at all) is not an error and does
	// not open a 0x0 channel: the session runs at DefaultSize.
	Cols   uint16
	Rows   uint16
	XPixel uint16
	YPixel uint16
	// Enhanced requests the marker-only prompt env (ADR-0006) for this session.
	Enhanced bool
	// ShellInput gives the shell the command line from its first prompt.
	// It is resolved for a fresh interactive launch by the coordinator.
	ShellInput bool
	// ProfileID records the profile this session was opened from, enabling
	// the connection list to report which rows are live and when they were
	// last used (nocx-uxs5.4). Empty for ad-hoc/local sessions.
	ProfileID string
	// CredentialID records the credential this session was opened with.
	// Used by revocation to find sessions running that credential.
	// Empty for sessions with no linked credential (inline auth).
	CredentialID string
	// Parent claims the session that opened this one (nocx-9hu9d). The zero
	// Ref means "no parent" — a root session, which is every session the
	// product opens today. A non-zero Ref is a CLAIM, checked by
	// validateParent before anything is spawned and recorded immutably on
	// the session afterwards; see lineage.go for what is refused and why.
	// It carries provenance and nothing else: no part of Open reads it to
	// decide what the session may do.
	Parent Ref
	// OpenedAt is the moment this session's pipe was really opened. A fresh
	// open leaves it zero and the registry stamps the construction instant;
	// a RE-ADOPTION carries the original across (the helper's session
	// record, via the pending session's started-at), because a re-adopted
	// session is THE SAME session -- a floor stamped at the adoption would
	// hide every block recorded before the restart (nocx-zg3k3.5.3,
	// REVIEW-1).
	OpenedAt time.Time
	// PaneID names the pane this session is the pipe of (design §6.1 and
	// §7). Frontend-minted UUIDv7, validated and resolved by the transport
	// BEFORE anything is spawned, and empty when this session is attached to
	// no recorded pane.
	//
	// It is recorded rather than derived, unlike the workspace beside it —
	// see the note on Session.PaneID.
	PaneID string
	// Options are the connection options this session rides, for a caller
	// that holds them AS OPTIONS rather than as a Remote config — a
	// re-attachment, whose route is the carrier's own option list and whose
	// ConnectConfig nobody kept. When set they are used as they are, and
	// Remote is not consulted for them.
	//
	// It is not a second spelling of Remote: a fresh open builds a
	// ConnectConfig because that is what the resolver answers, and this is
	// the same list after the one conversion that turns a config into it.
	// A caller with a config leaves this empty.
	Options []ssh.ConnectOption
	// Hidden marks a session the OPEN ORDER spawned but has not shown
	// (design §5.2, nocx-oalo1.8.7): a candidate of a race the pane has not
	// decided yet. It is in this registry because its lifecycle leg is
	// already writing against it and its helper session is real, but it is
	// not a session any client may see or attach to until Publish makes it
	// the pane's.
	//
	// FALSE IS THE SHAPE OF EVERY OTHER SESSION, and that is why it is a
	// field a caller may set rather than a second constructor: a re-adoption,
	// a single-spawn open and every session the backend opens itself are
	// published the moment they exist, and only the order's two attempts are
	// born invisible.
	Hidden bool
}

// clientSize is the geometry this config reports, as one value. One reader
// of the four loose fields, so nowhere else has to know they are four.
func (c Config) clientSize() Size {
	return Size{Cols: c.Cols, Rows: c.Rows, XPixel: c.XPixel, YPixel: c.YPixel}
}

type PTYFactory interface {
	NewPTY(ctx context.Context, cfg pty.Config) (pty.Pty, error)
}

type OutputHandler func(data []byte) error

type Session interface {
	ID() ID
	Kind() Kind
	// Identity returns the session's incarnation identity: the backend
	// instance that minted it and the session's epoch within that instance
	// (nocx-3oupk). Immutable for the session's lifetime. This is what a
	// restored record carries and what a late observation is compared
	// against — a record or message naming this sessionId from a previous
	// instance, or an earlier epoch of this one, is a different
	// incarnation and must not resolve to this session.
	Identity() Identity
	// Parent returns the session that opened this one, and whether there is
	// one at all (nocx-9hu9d). The edge is immutable: it is written once, at
	// creation, and exists from then until the registry drops this session's
	// record — the parent's own death is not an end of that interval, because
	// provenance does not stop being true when its subject dies (D6). The Ref
	// is returned BY VALUE for the same reason: a caller cannot write back
	// through what it is handed, and there is no other door — nothing on this
	// interface takes a Ref.
	//
	// It answers "who created this", never "who may act on this". A caller
	// deciding an authority question from this value is the defect ADR-0020 §5
	// names; the revocable delegation that does answer it is a later epic.
	Parent() (Ref, bool)
	// PaneID returns the pane this session is the pipe of, or empty when it
	// is attached to none (nocx-rtg0.28). Immutable: a session is the pipe
	// of one pane for its whole life, and the pane outlives it (D5) rather
	// than the other way round.
	//
	// This is NOT the second owner the workspace below would have been, and
	// the difference is where the fact comes from. The workspace is DERIVED
	// — the chain pane → tab → workspace answers it, and a copy here would
	// start lying the first time a pane was dragged. The pane is not derived
	// from anything the session holds; it is what the opener named, and the
	// transport already refused it if it named nothing. It is here because
	// the ledger's write path needs the anchor for every block this session
	// records (design §6.1), and reading it off the session is what keeps
	// the renderer from restating it per event on the envelope — which would
	// be two surfaces owning one input.
	PaneID() string
	// OpenedAt is the moment this session's pipe was opened, on the
	// backend's wall clock. Immutable, and it exists for one question the
	// ledger cannot answer on its own: WHICH of a pane's recorded blocks
	// belong to THIS session. A block is anchored to the pane, not to the
	// session — entries.session_id is deliberately NULL for a command
	// (ws_ledger.go) because the pane is what outlives the pipe — so a pane
	// that has been through a restart, or a second session, carries the
	// blocks of both. The agent's block tools are granted one session
	// (ADR-0020 decision 5), and this is the floor that makes "this
	// session's blocks" expressible: entries recorded before the pipe
	// existed are somebody else's.
	//
	// It is here rather than beside the block tools because nothing else in
	// the process knows it — a copy kept by whoever asked first would be a
	// second owner of a fact the session is born with.
	OpenedAt() time.Time
	// There is deliberately NO WorkspaceID here (nocx-isoph.2). The field
	// nocx-fraus put on the session was the intermediate step, not the
	// destination: since tabs-panes-and-blocks §4.5 the workspace is a
	// column on the TAB, and the backend owns the whole chain, so it
	// RESOLVES pane → tab → workspace itself (content.LayoutRepository's
	// WorkspaceForPane). A copy on the session would be the second owner of
	// one fact, and the two would part company the first time a pane was
	// dragged into another tab — with the session's copy still answering
	// confidently. The invariant is unchanged: never null, one owner of the
	// default (internal/workspace.Default).
	// Host returns the session's remote hostname. Empty for a local session.
	Host() string
	// Cwd is where the session's shell was started. It is the tab's name
	// until a program sets a title; it does NOT follow `cd`, which needs the
	// OSC 7 events in nocx-5mn.2.
	Cwd() string
	// ProfileID returns the profile ID this session was opened from.
	// Empty for ad-hoc/local sessions (nocx-uxs5.4).
	ProfileID() string

	// CredentialID returns the credential ID this session was opened with.
	// Empty for sessions with no linked credential (inline auth) and for
	// local/ad-hoc sessions.
	CredentialID() string
	// Write sends p to the session's channel and returns the number of
	// bytes written and any error. It blocks until the write completes
	// (or the session dies); callers that must not block — the
	// transport readLoop — use EnqueueWrite instead.
	Write(p []byte) (int, error)
	// EnqueueWrite submits p to the session's write queue without
	// waiting for the channel write to complete. It preserves FIFO
	// order relative to other EnqueueWrite calls from the same caller
	// (the transport readLoop), and never blocks: if the queue is
	// full the frame is dropped. Returns false if the session is
	// closed or the queue is full.
	EnqueueWrite(p []byte) bool
	// EnqueueInputIf queues p on the SAME user-input path EnqueueWrite uses —
	// the same queue, the same quarantine — and asks holds IMMEDIATELY BEFORE
	// the channel write, discarding p when the answer is false. settle is
	// called ON THE WRITING GOROUTINE, exactly once, with the verdict: written
	// (the channel took the bytes), discarded (holds went false at the write,
	// so nothing was written — false with a nil error), or failed (the
	// channel's own write returned an error). The caller never waits here.
	//
	// IT EXISTS BECAUSE THE QUEUE OUTLIVES THE CALLER'S KNOWLEDGE (nocx-zas0d,
	// review finding 1 of 1e899f6a). A caller that has just checked that its
	// byte still has an addressee has checked nothing about the write: the
	// item waits in the queue, and by the time writeLoop reaches it the
	// command may be gone and the terminal may belong to something else. Only
	// a check that runs AT the write can close that, and it has to run on the
	// one goroutine that writes.
	//
	// AND THE VERDICT IS HANDED BACK, NEVER WAITED OUT (review of 6830b43d,
	// blocker 1). A caller that stops waiting knows "I stopped waiting", which
	// is not "nothing was written": the payload is still queued and may land
	// afterwards. So there is no expiry on this verb at all — a caller that
	// must answer somebody in bounded time waits on its own settle callback,
	// and whatever it answers, the callback still reports the truth later.
	//
	// False means the queue itself refused the payload — full, closed, or
	// inside the bootstrap quarantine — and nothing was queued: settle is NOT
	// called, because a refused payload has no verdict to wait for.
	//
	// WHAT THIS DOES AND DOES NOT GUARANTEE, exactly. What it guarantees, and
	// all it guarantees:
	//
	//   - ORDER. The payload keeps the position it was queued in, because it
	//     is an item on the one queue writeLoop drains one job at a time. A
	//     condition that goes false is decided IN PLACE — the payload is
	//     discarded and the items behind it are written, in their own order,
	//     exactly as they would have been — so nothing can be re-ordered
	//     around it, and nothing queued after it can reach the channel first.
	//     That matters because the queue carries the USER's input: a later
	//     command line can only be written after this byte, never instead of
	//     it or ahead of it.
	//   - The condition is asked on the writing goroutine, immediately before
	//     the channel write, so a payload whose addressee has gone is decided
	//     against the state at the write rather than at the call.
	//
	// What it does NOT guarantee: atomicity between the condition and the
	// write itself. The two live in different domains — this queue writes to a
	// terminal, the condition reads whatever the caller cares about (for the
	// transport, the lifecycle kernel's attempt) — and no lock spans both, so
	// the addressee can still leave in the window between the answer and the
	// syscall. That window is one write(2) wide; it is the same window a
	// person's own keystroke has, and it is the reason a byte that arrives
	// after its command ended must be harmless on the far side (an interrupt
	// into an idle line is discarded by the line editor) rather than assumed
	// impossible here. A session that closes with the payload still queued
	// settles nothing: the caller's own view of the session's end is the
	// answer there.
	EnqueueInputIf(p []byte, holds func() bool, settle func(written bool, err error)) bool
	// EffectiveSize is the geometry this session's channel is running at —
	// the backend's own conclusion, never the client's claim (nocx-eidfb.1).
	// It is never the zero Size: a session with no client attached holds
	// DefaultSize, which is the whole point of the field. Read it to answer
	// "how big is this session", including from a client that has just
	// attached and reported something else.
	EffectiveSize() Size
	// Resize REPORTS a client's new geometry and returns once the channel
	// has taken whatever size the backend concluded from it. The argument
	// is a report for exactly the reason Config's is: the measurement is
	// the client's and the decision is not. A report the backend cannot use
	// puts the session on DefaultSize rather than on nothing.
	//
	// On a channel that refuses the resize the error is returned and
	// EffectiveSize is left describing the size the channel is still
	// running at — a session must never report a grid its channel never
	// took.
	Resize(ctx context.Context, reported Size) error
	Close() error
	Done() <-chan struct{}
	StartOutput(ctx context.Context, onOutput OutputHandler) error
	// OpenBootstrapWindow opens the one interval in which the backend reads
	// this session's output and writes to its input (design §5.5). It is
	// how a typed `ssh` inside this session's shell reaches the far-side
	// loader: the frames travel through this pty and the loader's tokens
	// come back through it. The window takes no byte away from the
	// renderer, and while it is open the user's own input is refused.
	//
	// One window at a time; a second open is an error rather than a second
	// owner of one stream.
	OpenBootstrapWindow() (BootstrapWindow, error)
	// ShellIntegrationReason reports why shell integration did not happen
	// for this session (nocx-r52q). Remote sessions surface the refusal
	// reason decided when the shell started; local sessions always return
	// ReasonNone. The transport carries this value to the UI.
	ShellIntegrationReason() ssh.RefusalReason
	// ExitOutcome reports how the session ended, once Done is closed
	// (nocx-ictcq): an authoritative shell exit with its status, or a loss.
	// The status is meaningful only for ExitExited. Before Done closes the
	// answer is undefined; after a forced teardown (an explicit Close that
	// beat the watcher) it is ExitInterrupted — a teardown is never dressed
	// up as a shell's own exit.
	ExitOutcome() (ExitCause, int)
	// SSHOptions returns the connect options this session opened with, in
	// order. They identify the resolved route and credentials. Local
	// sessions return nil.
	SSHOptions() []ssh.ConnectOption
	// HostKeyFingerprint returns the SHA256 fingerprint of the remote
	// host's public key, as observed and verified when the connection was
	// dialed (the consent design §3.2 keys consent by it — the same
	// machine reached any way is one answer). Empty for local sessions and
	// for channels that did not capture one; an empty fingerprint never
	// keys a consent answer.
	HostKeyFingerprint() string
}

// ProfileUsageTracker records profile session activity (nocx-uxs5.4).
// Implementations may persist last-used timestamps; a nil tracker is a no-op.
type ProfileUsageTracker interface {
	// SessionOpened is called when a session is created for a profile.
	SessionOpened(profileID string)
	// SessionClosed is called when a session for a profile ends.
	SessionClosed(profileID string)
	// LastUsedForProfiles returns the last-used time for each requested
	// profile ID. Profiles with no recorded usage are absent from the map.
	LastUsedForProfiles(profileIDs []string) (map[string]time.Time, error)
}

type Registry interface {
	Open(ctx context.Context, cfg Config) (Session, error)
	Get(id ID) (Session, error)
	Close(id ID) error
	// PrepareDetachSession is the detach counterpart to PrepareEndSession.
	PrepareDetachSession(id ID) (Session, func() error, error)
	// EndSession is Close's sibling for a caller that knows nobody will ever
	// want this session again (nocx-isjh4) — see Reg.EndSession's own doc for
	// the full rule of which callers use which verb.
	EndSession(id ID) error
	// PrepareEndSession atomically removes id and returns the original session
	// and its teardown. On success the caller must immediately defer the
	// completion and invoke it exactly once, even after cancellation, outside
	// any global registry-operation gate. On failure both results are nil.
	PrepareEndSession(id ID, expected ...Identity) (Session, func() error, error)
	List() []Session
	// InstanceID is the backend instance every session this registry opens is
	// stamped with — see Reg.InstanceID for why a claim cannot be judged
	// without it.
	InstanceID() InstanceID
}

func NewID() ID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return IDFromBytes(b)
}

func IDFromBytes(b [16]byte) ID {
	buf := make([]byte, 32)
	hex.Encode(buf, b[:])
	return ID(buf)
}

func IDToBytes(id ID) ([16]byte, error) {
	if len(id) != 32 {
		return [16]byte{}, fmt.Errorf("session id must be 32 hex chars, got %d", len(id))
	}
	var b [16]byte
	_, err := hex.Decode(b[:], []byte(id))
	if err != nil {
		return [16]byte{}, fmt.Errorf("invalid session id hex: %w", err)
	}
	return b, nil
}

// mintInstanceID is the reader-taking mint the failure-path test drives:
// a reader that fails yields a refused identity rather than one that could
// equal another instance's. Reg.New's entropy source is crypto/rand; the
// reader seam exists so the error is observable where it happens.
func mintInstanceID(r io.Reader) (InstanceID, error) {
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", fmt.Errorf("mint instance id: %w", err)
	}
	buf := make([]byte, 32)
	hex.Encode(buf, b[:])
	return InstanceID(buf), nil
}

type Reg struct {
	log          log.Logger
	ptf          PTYFactory
	mu           sync.Mutex
	sessions     map[ID]*realSession
	usageTracker ProfileUsageTracker
	// instanceID is this registry's backend-instance identity: minted once
	// at construction, never equal to any other registry's, and stamped on
	// every session it opens. A record from a previous backend instance
	// carries a different one, which is what the refusal compares.
	instanceID InstanceID
	// epochCounter mints the per-session epoch: atomic because Open is
	// called concurrently (one per tab) and the counter has no other lock
	// of its own — the sessions-map insert takes r.mu, but the mint must be
	// safe whether or not the open later fails.
	epochCounter atomic.Uint64
}

// New builds a registry with crypto/rand as its entropy source. It cannot
// fail for the same reason NewID cannot: a rand failure at construction is
// a process-level catastrophe, and the panic exists so a registry never
// starts with an instance identity that could equal another's. The
// failure itself is real and proven through newReg, which is what this
// wraps.
func New(logger log.Logger, ptf PTYFactory) *Reg {
	r, err := newReg(logger, ptf, rand.Reader)
	if err != nil {
		panic("session: " + err.Error())
	}
	return r
}

// newReg is the constructor with the entropy source made explicit — the
// seam the failure-path test drives, so the mint error is observable where
// it happens instead of being swallowed at the public boundary.
func newReg(logger log.Logger, ptf PTYFactory, entropy io.Reader) (*Reg, error) {
	instanceID, err := mintInstanceID(entropy)
	if err != nil {
		return nil, err
	}
	return &Reg{
		log:        logger,
		ptf:        ptf,
		sessions:   make(map[ID]*realSession),
		instanceID: instanceID,
	}, nil
}

// WithProfileUsageTracker injects a ProfileUsageTracker, enabling last-used
// persistence and the sessions.status RPC (nocx-uxs5.4). A nil tracker is a
// no-op — Open and Close work without it.
func (r *Reg) WithProfileUsageTracker(t ProfileUsageTracker) *Reg {
	r.usageTracker = t
	return r
}

func (r *Reg) Open(ctx context.Context, cfg Config) (Session, error) {
	// AN SSH SESSION IS NOT OPENED HERE (ADR-0057, nocx-50w7p.5).
	//
	// Every ssh connection this product makes is this machine's helper's: the
	// coordinator resolves and authorizes the destination and the helper dials
	// it. A registry that could also dial would be a second owner of one
	// connection, and the second dial stack that made that possible survived
	// only through its own tests (nocx-oalo1.3.2). The refusal names the ROUTE
	// rather than a missing seam, because the route is what a caller has to
	// use: a fallback here is exactly the rarely executed path that diverges
	// silently (ADR-0057).
	if cfg.Kind == KindRemote {
		return nil, errors.New("ssh sessions are opened by this machine's helper, not by the session registry")
	}

	// Mint the session ID before anything is created: a refused open
	// registers nothing and the ID is simply unused.
	id := NewID()
	// Mint the session's epoch up front, like the id: the record the id
	// names is (instance, epoch), and the identity is immutable from the
	// moment the session exists.
	epoch := r.epochCounter.Add(1)
	// The parent edge is checked BEFORE anything is spawned (nocx-9hu9d): a
	// claim that cannot be true must not cost the user a shell, and a refused
	// open must leave nothing behind for a later session to inherit. A zero
	// Ref is a root session and skips it.
	if !cfg.Parent.Zero() {
		if err := r.validateParent(id, cfg.Parent); err != nil {
			return nil, err
		}
	}

	// THE size decision, made once, before anything is created (nocx-eidfb.1).
	// The channel is created at exactly this size and never resized afterwards,
	// which is AD-1's "created at that size — never spawned-then-resized" with
	// the chooser changed from the client to the backend. A config that
	// reported nothing lands on DefaultSize here, so there is no path from this
	// point on where a session has no size.
	eff := effectiveSize(cfg.clientSize())

	// A LOCAL SESSION IS NOT OPENED HERE IN A SHIPPED BUILD, and this says so
	// (nocx-ie23r.3). On this machine the pane belongs to the helper: the
	// daemon owns the PTY, the coordinator adopts what the helper minted, and
	// the shipped composition root supplies no local PTY factory at all — so
	// there is exactly one constructor of a local PTY in the repository and it
	// is not reachable from here.
	//
	// It is a refusal rather than a fallback, deliberately (ADR-0057). The
	// factory survives as a SEAM because the registry is a general one and a
	// test may legitimately supply a channel; nothing shipped does.
	if r.ptf == nil {
		return nil, errors.New("local sessions are opened by this machine's helper, not by the session registry (no local PTY factory wired)")
	}
	pt, perr := r.ptf.NewPTY(ctx, pty.Config{
		Cwd:       cfg.Cwd,
		Cols:      eff.Cols,
		Rows:      eff.Rows,
		XPixel:    eff.XPixel,
		YPixel:    eff.YPixel,
		Enhanced:  cfg.Enhanced,
		SessionID: string(id),
	})
	if perr != nil {
		return nil, fmt.Errorf("open session: %w", perr)
	}
	var ch Channel = pt

	s := &realSession{
		id:           id,
		openedAt:     time.Now(),
		identity:     Identity{InstanceID: r.instanceID, Epoch: epoch},
		parent:       cfg.Parent,
		kind:         cfg.Kind,
		host:         cfg.Host,
		cwd:          resolveSessionCwd(cfg.Cwd),
		paneID:       cfg.PaneID,
		profileID:    cfg.ProfileID,
		credentialID: cfg.CredentialID,
		ch:           ch,
		size:         eff,
		// THE SESSION KEEPS THE EXCHANGE THAT OPENED IT (nocx-n14oo.3). A
		// session outlives the call that made it and is written about from
		// timers, pumps and goroutines that hold no context, so binding the
		// caller's trace ONCE here is the only place it can be done — and it
		// is what puts a pane's whole life under the spawn that asked for it.
		log:       r.log.WithContext(ctx).With("session_id", string(id)),
		writeCh:   make(chan writeJob, writeQueueDepth),
		writeDone: make(chan struct{}),
	}
	s.startWriteLoop()
	s.published.Store(!cfg.Hidden)

	r.mu.Lock()
	r.sessions[id] = s
	r.mu.Unlock()

	s.log.Info("session opened", "id", string(id), "instance_id", string(r.instanceID), "epoch", epoch, "kind", kindName(cfg.Kind), "profile_id", cfg.ProfileID)
	if r.usageTracker != nil && cfg.ProfileID != "" {
		r.usageTracker.SessionOpened(cfg.ProfileID)
	}
	return s, nil
}

// Adopt registers a session whose execution channel was created by an
// execution-host helper. The helper mints the id; the registry preserves it
// rather than generating a second coordinator id (AD-7).
// The context is the CALLER'S EXCHANGE and nothing else — no deadline is read
// from it and no cancellation acted on. It is here because an adopted session
// is the helper-hosted path, which is every local pane on this machine, and a
// pane whose whole life is unattributable to the call that opened it is exactly
// what made a failed spawn unreadable (nocx-n14oo.3).
func (r *Reg) Adopt(ctx context.Context, cfg Config, id ID, ch Channel) (Session, error) {
	if ch == nil {
		return nil, errors.New("session: helper returned a nil channel")
	}
	if id == "" {
		_ = ch.Close()
		return nil, errors.New("session: helper returned an empty session id")
	}
	if !cfg.Parent.Zero() {
		if err := r.validateParent(id, cfg.Parent); err != nil {
			_ = ch.Close()
			return nil, err
		}
	}
	eff := effectiveSize(cfg.clientSize())
	epoch := r.epochCounter.Add(1)
	var opts []ssh.ConnectOption
	if len(cfg.Options) > 0 {
		opts = cfg.Options
	} else if cfg.Remote != nil {
		opts = sshOptionsFromConfig(cfg.Remote)
	}
	// The carried opened-at wins when a re-adoption supplies it; a fresh
	// open is stamped here, at construction.
	openedAt := time.Now()
	if !cfg.OpenedAt.IsZero() {
		openedAt = cfg.OpenedAt
	}
	s := &realSession{
		id: id, openedAt: openedAt, identity: Identity{InstanceID: r.instanceID, Epoch: epoch},
		parent: cfg.Parent, kind: cfg.Kind, host: cfg.Host, cwd: resolveSessionCwd(cfg.Cwd),
		plainSSH: cfg.PlainSSH != nil || cfg.AdoptedPlainSSH,
		paneID:   cfg.PaneID, profileID: cfg.ProfileID, credentialID: cfg.CredentialID,
		sshOpts: opts, ch: ch, size: eff, log: r.log.WithContext(ctx).With("session_id", string(id)),
		writeCh: make(chan writeJob, writeQueueDepth), writeDone: make(chan struct{}),
	}
	s.published.Store(!cfg.Hidden)
	r.mu.Lock()
	if _, exists := r.sessions[id]; exists {
		r.mu.Unlock()
		_ = ch.Close()
		return nil, fmt.Errorf("session: session already exists: %s", id)
	}
	r.sessions[id] = s
	r.mu.Unlock()
	s.startWriteLoop()
	s.log.Info("helper session adopted", "id", string(id), "instance_id", string(r.instanceID), "epoch", epoch)
	if r.usageTracker != nil && cfg.ProfileID != "" {
		r.usageTracker.SessionOpened(cfg.ProfileID)
	}
	return s, nil
}

// InstanceID is this backend instance's identity: the value stamped on every
// session this registry opens, minted once at construction and equal to no
// other registry's.
//
// It is readable because a CLAIM has to be judged against it, and the judgement
// must be possible when the registry holds nothing at all. A claim carrying
// another instance's id names a session that died with the backend that minted
// it, whatever the session id says — so the refusal is "that is a different
// backend", which is a different fact from "I do not hold that session", and
// only this value can tell them apart on an empty registry (nocx-oevq4, the
// nocx-server design D5). validateParentLocked already judges the parent edge
// this way, against this same field; this is the same question asked from
// outside the package rather than a second answer to it.
//
// No lock: the field is written once, by newReg, before the registry is
// reachable, and never again.
func (r *Reg) InstanceID() InstanceID { return r.instanceID }

// Publish makes a session an open order spawned visible to every client-facing
// surface (nocx-oalo1.8.7, design §5.2). It is idempotent and one-way: a
// published session cannot be hidden again, because the transition is "the
// order showed this shell" and the pane's own teardown is what ends it.
//
// The session must still be here: a candidate the order closed before showing
// (the plain shell won) answers not-found, which is the caller's signal that
// there is nothing to publish.
func (r *Reg) Publish(id ID) error {
	r.mu.Lock()
	s, ok := r.sessions[id]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("session not found: %s", id)
	}
	s.published.Store(true)
	return nil
}

func (r *Reg) Get(id ID) (Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.sessions[id]
	if !ok {
		return nil, fmt.Errorf("session not found: %s", id)
	}
	return s, nil
}

// RecordOwnedProcessPID records the process the backend opened for a session.
// The launch record is the only permitted source; callers must not derive this
// value from a request or from the session's byte stream.
func (r *Reg) RecordOwnedProcessPID(id ID, pid int) error {
	if pid <= 0 {
		return fmt.Errorf("owned process pid must be positive: %d", pid)
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.sessions[id]
	if !ok {
		return fmt.Errorf("session not found: %s", id)
	}
	s.ownedProcessMu.Lock()
	defer s.ownedProcessMu.Unlock()
	if s.ownedProcessPID != 0 && s.ownedProcessPID != pid {
		return fmt.Errorf("owned process pid already recorded for session: %s", id)
	}
	s.ownedProcessPID = pid
	return nil
}

// RecordHostKeyFingerprint records the fingerprint a helper-hosted ssh
// session's own dial verified, once, right after the spawn that opened it
// (nocx-y6fh7 items 5 and 6's shared foundation).
//
// It exists because HostKeyFingerprint()'s ordinary path — asking the
// session's own Channel — answers "" for one: AttachedSession is a data-plane
// attachment to a session the HELPER dialed (ADR-0057), and it has no
// handshake of its own to have observed. The coordinator is not blind to the
// fact, though — its own verifyHostKey reverse handler computes the SAME
// fingerprint, synchronously, in-process, the moment the helper's dial asks
// it what to make of the offered key. internal/app captures that answer
// (keyed by the same storage identity the dial resolved) and calls this,
// right after the spawn it belongs to, rather than inventing a wire field:
// nothing here crosses a process boundary that was not already crossing it.
//
// Set-once, like ownedProcessPID: a session that reconnects keeps the
// fingerprint of the FIRST successful handshake, and a caller naming a
// different one for the same session is refused rather than silently
// overwriting evidence a consent decision may already be keyed by.
func (r *Reg) RecordHostKeyFingerprint(id ID, fingerprint string) error {
	if fingerprint == "" {
		return fmt.Errorf("host key fingerprint must not be empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.sessions[id]
	if !ok {
		return fmt.Errorf("session not found: %s", id)
	}
	s.hostKeyFingerprintMu.Lock()
	defer s.hostKeyFingerprintMu.Unlock()
	if s.hostKeyFingerprint != "" && s.hostKeyFingerprint != fingerprint {
		return fmt.Errorf("host key fingerprint already recorded for session: %s", id)
	}
	s.hostKeyFingerprint = fingerprint
	return nil
}

// OwnedProcessPID returns the process the backend opened for id. The second
// result distinguishes an absent process from a valid PID, including for
// sessions opened through SSH.
func (r *Reg) OwnedProcessPID(id ID) (int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.sessions[id]
	if !ok {
		return 0, false
	}
	s.ownedProcessMu.RLock()
	defer s.ownedProcessMu.RUnlock()
	if s.ownedProcessPID <= 0 {
		return 0, false
	}
	return s.ownedProcessPID, true
}

func (r *Reg) Close(id ID) error {
	_, finish, err := r.PrepareDetachSession(id)
	if err != nil {
		return err
	}
	return finish()
}

func (r *Reg) PrepareDetachSession(id ID) (Session, func() error, error) {
	s, err := r.removeSession(id)
	if err != nil {
		return nil, nil, err
	}
	return s, func() error { return r.finishDetachSession(s) }, nil
}

func (r *Reg) finishDetachSession(s *realSession) error {
	// The SESSION's logger, not the registry's: it carries the exchange that
	// opened this session, so a close reads under the same trace as the open
	// — which is the pairing somebody diagnosing a torn-down pane is looking
	// for. Close has no context of its own to bind, and does not need one.
	//
	// The lifecycle leg's orderly handover runs BEFORE the channel closes:
	// after it, the adapter would learn of the detach only from its
	// carrier's EOF and would have to read that as a loss — settling the
	// session's open attempts unknown and closing the ledger entry of a
	// command that is still running (ADR-0076).
	s.runLifecycleDetach()
	s.log.Info("session closed", "id", string(s.id))
	err := s.Close()
	if r.usageTracker != nil && s.profileID != "" {
		r.usageTracker.SessionClosed(s.profileID)
	}
	return err
}

// EndSession removes id from the registry exactly as Close does, but ends
// the underlying session rather than merely detaching from it (nocx-isjh4):
// a helper-hosted session gives back its reserved window budget and key
// claim, because this caller KNOWS nobody will ever want it again.
//
// Use this from: the pane's own close (the layout chain, or the explicit
// "close" RPC) and a shell exit once its result has been persisted. Use
// Close, never this, from anything that must leave a helper-hosted session
// alive for a later coordinator — shutdown foremost among them, since a
// session outlives the coordinator that opened it by design (D1/D3/D10).
// Calling the wrong one is the two-owners-of-one-input defect AGENTS.md
// names: whichever verb reaches a session first decides its fate, and only
// one of them may ever be the wrong answer for shutdown.
func (r *Reg) EndSession(id ID) error {
	s, err := r.removeSession(id)
	if err != nil {
		return err
	}
	return r.finishEndSession(s)
}

// PrepareEndSession separates authoritative removal from potentially slow
// teardown, so unrelated sessions need not wait for this session's channel.
// The returned session is the removed incarnation; the completion performs
// EndSession's teardown and profile accounting, not Close's detach. After
// success the caller must immediately defer completion and invoke it exactly
// once, even if cancelled, after releasing any global registry-operation gate.
// An unknown id returns an error with no session or completion.
func (r *Reg) PrepareEndSession(id ID, expected ...Identity) (Session, func() error, error) {
	s, err := r.removeSession(id, expected...)
	if err != nil {
		return nil, nil, err
	}
	return s, func() error { return r.finishEndSession(s) }, nil
}

func (r *Reg) removeSession(id ID, expected ...Identity) (*realSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok || (len(expected) != 0 && !expected[0].SameIncarnation(id, s)) {
		return nil, fmt.Errorf("session not found: %s", id)
	}
	delete(r.sessions, id)
	return s, nil
}

func (r *Reg) finishEndSession(s *realSession) error {
	// Logged as "session closed" — the same phrase Close uses — because a log
	// reader asking "did this session's row leave the registry" (worker_trace_
	// test.go's own check, among others) cares that it did, not which of the
	// two verbs did it; the verb split is a today's-caller distinction, not a
	// second vocabulary for one outcome.
	s.log.Info("session closed", "id", string(s.id))
	err := s.EndSession()
	if r.usageTracker != nil && s.profileID != "" {
		r.usageTracker.SessionClosed(s.profileID)
	}
	return err
}

func (r *Reg) List() []Session {
	r.mu.Lock()
	defer r.mu.Unlock()

	sessions := make([]Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		sessions = append(sessions, s)
	}
	return sessions
}

// resolveSessionCwd mirrors what the PTY layer will actually do, so the value
// the client is told matches the directory the shell really starts in, and
// renders it the way a terminal user expects to read it. Only this side knows
// the home directory, so the ~ abbreviation happens here rather than in the UI.
func resolveSessionCwd(cwd string) string {
	dir := cwd
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = home
	}
	return abbreviateHome(dir)
}

func abbreviateHome(dir string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return dir
	}
	if dir == home {
		return "~"
	}
	if strings.HasPrefix(dir, home+string(os.PathSeparator)) {
		return "~" + dir[len(home):]
	}
	return dir
}

func kindName(k Kind) string {
	switch k {
	case KindLocal:
		return "local"
	case KindRemote:
		return "ssh"
	default:
		return "unknown"
	}
}

// sshOptionsFromConfig converts a ssh.ConnectConfig into ConnectOptions.
//
// It deliberately does NOT translate a size. The channel's size is the
// registry's decision, not the caller's (nocx-eidfb.1), and the open that
// reaches a helper carries it in its own spawn params — a size written onto
// the ConnectConfig as well would be a second answer to one question, and the
// two would part company the first time a session ran at a size no client had
// reported.
func sshOptionsFromConfig(cfg *ssh.ConnectConfig) []ssh.ConnectOption {
	var opts []ssh.ConnectOption
	if cfg.HostKeyFingerprint != "" {
		opts = append(opts, ssh.WithHostKeyPin(cfg.HostKeyFingerprint))
	}
	if cfg.User != "" {
		opts = append(opts, ssh.WithUser(cfg.User))
	}
	if cfg.Port > 0 {
		opts = append(opts, ssh.WithPort(cfg.Port))
	}
	if cfg.KeyFile != "" {
		opts = append(opts, ssh.WithKeyFile(cfg.KeyFile))
	}
	if cfg.UseAgent {
		opts = append(opts, ssh.WithAgent())
	}
	if cfg.AuthMode != "" {
		opts = append(opts, ssh.WithAuthMode(cfg.AuthMode))
	}
	if cfg.JumpHost != "" {
		opts = append(opts, ssh.WithJumpHost(cfg.JumpHost, cfg.JumpPort, cfg.JumpUser, cfg.JumpAuthMode))
	}
	// JumpConfig carries the full recursive jump configuration (Secrets,
	// SecretID, KeyFile, AuthMode, nested JumpConfig) — without it the
	// session→ssh seam drops the bastion's auth material and the dial
	// offers no methods (nocx-8b1v).
	if cfg.JumpConfig != nil {
		opts = append(opts, ssh.WithJumpConfig(cfg.JumpConfig))
	}
	if cfg.JumpSecrets != nil {
		opts = append(opts, ssh.WithJumpCredentials(cfg.JumpSecrets, cfg.JumpSecretID))
	}
	if cfg.JumpPassphraseSecretID != "" {
		opts = append(opts, ssh.WithJumpPassphraseSecretID(cfg.JumpPassphraseSecretID))
	}
	if cfg.Secrets != nil {
		opts = append(opts, ssh.WithCredentials(cfg.Secrets, cfg.SecretID))
	}
	// The vault-stored key (and its passphrase) ride the same store: without
	// them the dial sees publicKey auth with nothing to offer — the probe
	// works because it uses the resolved config directly, the session loses
	// the binding here. ADR-0017: a connection references a secret.
	if cfg.KeySecretID != "" {
		opts = append(opts, ssh.WithKeySecretID(cfg.KeySecretID))
	}
	if cfg.PassphraseSecretID != "" {
		opts = append(opts, ssh.WithPassphraseSecretID(cfg.PassphraseSecretID))
	}
	if cfg.ConnectionName != "" {
		opts = append(opts, ssh.WithConnectionName(cfg.ConnectionName))
	}
	if cfg.ProfileID != "" {
		opts = append(opts, ssh.WithProfileID(cfg.ProfileID))
	}
	if cfg.PasswordRequester != nil {
		opts = append(opts, ssh.WithPasswordRequester(cfg.PasswordRequester))
	}
	if cfg.AuthorizedEndpoint != "" {
		opts = append(opts, ssh.WithAuthorizedEndpoint(cfg.AuthorizedEndpoint))
	}
	if cfg.JumpAuthorizedEndpoint != "" {
		opts = append(opts, ssh.WithJumpAuthorizedEndpoint(cfg.JumpAuthorizedEndpoint))
	}
	if cfg.RemoteLauncher != nil {
		opts = append(opts, ssh.WithRemoteLauncher(cfg.RemoteLauncher))
	}
	if cfg.RemoteLifecycle != nil {
		opts = append(opts, ssh.WithRemoteLifecycle(cfg.RemoteLifecycle))
	}
	// The host's mode rides the same path (ADR-727g63tr decision 1): without
	// this the open path's answer dies here and every session — raw included —
	// would integrate at open. A field that is carried and discarded is worse
	// than one that is missing.
	if cfg.IntegrationMode != "" {
		opts = append(opts, ssh.WithIntegrationMode(cfg.IntegrationMode))
	}
	// The shell pin rides the same path as the launcher: without this the
	// pin dies here and the launcher always receives ShellAuto — a field
	// that is carried and discarded is worse than one that is missing,
	// because it looks configured (nocx-pu4.1). Empty means detect: the
	// launcher maps "" to ShellAuto at the far end (nocx-6rj0).
	if cfg.Shell != "" {
		opts = append(opts, ssh.WithShell(cfg.Shell))
	}
	if cfg.RemoteInstaller != nil {
		opts = append(opts, ssh.WithRemoteInstaller(cfg.RemoteInstaller))
	}
	// THE FOUR THE RESOLVER COMPUTES AND THIS FUNCTION USED TO EAT.
	// internal/connection.Resolver resolves a profile's effective options and
	// writes keepalive, the connect deadline and agent forwarding onto the
	// config (resolver.go:175-190); none of them was translated here, so all
	// four arrived at the dial as zero.
	//
	// Keepalive is the one that cost a person their session. A zero interval
	// makes startKeepalive return before it starts anything (ssh_keepalive.go),
	// so there was no prober in the shipped product at all: nothing ever
	// noticed a transport that died without saying so, the LivenessObserver
	// wired two hundred lines above this could not fire, and liveness's whole
	// `unknown` vocabulary was unreachable. A pane whose host went away — a
	// closed laptop lid is enough — sat on a dead pipe in silence, with no
	// exit, no mark and nothing to reconnect from.
	//
	// This is the third time a field has been carried to this function and
	// dropped by it (the integration mode, nocx-mlm7; Shell, nocx-pu4.1), and both of
	// those comments say why it is worse than a field that was never there:
	// it looks configured. TestSSHOptions_Carry* is the ratchet — a field
	// added to ConnectConfig and not to this list now fails a test rather
	// than waiting to be noticed.
	if cfg.KeepaliveInterval > 0 {
		opts = append(opts, ssh.WithKeepalive(cfg.KeepaliveInterval))
	}
	if cfg.ReadyTimeout > 0 {
		opts = append(opts, ssh.WithTimeout(cfg.ReadyTimeout))
	}
	if cfg.AgentForward {
		opts = append(opts, ssh.WithAgentForward())
	}
	return opts
}

// SSHOptionsFromConfig returns the canonical option translation used by the
// registry when a helper-backed session needs the same destination credentials.
func SSHOptionsFromConfig(cfg *ssh.ConnectConfig) []ssh.ConnectOption {
	return sshOptionsFromConfig(cfg)
}

// realSession is the concrete Session implementation.
//
// Deleted profile with open session: the session holds its own Channel
// (SSH connection or PTY) and does not reference the profile store at
// all. The ownedProcessPID is different: it is set only when the
// composition root records a process the backend opened for this session.
// Zero means that this session has no backend-owned process.
type realSession struct {
	id ID
	// published answers whether a client-facing surface may see this session
	// (nocx-oalo1.8.7). An open-order candidate is born false and Publish is
	// the only thing that flips it; every other session is born true, which is
	// the zero-value policy stated at Config.Hidden. Atomic because Publish
	// runs on the opener's goroutine while `sessions.live` reads it on a
	// client's, and there is no lock shared by the two.
	published    atomic.Bool
	identity     Identity // the incarnation identity: instance + epoch, immutable
	parent       Ref      // who opened this session; zero for a root. Written once, at construction, and never again — there is no setter, and Parent hands out a copy
	kind         Kind
	host         string // empty for local sessions; the remote hostname for SSH
	plainSSH     bool
	cwd          string
	paneID       string    // the pane this session is the pipe of; empty for none. Written once, at construction
	openedAt     time.Time // when the pipe was opened. Written once, at construction; see Session.OpenedAt
	profileID    string
	credentialID string
	sshOpts      []ssh.ConnectOption // the options the SSH connection was opened with; nil for local

	// ownedProcessPID is protected separately so a transport caller can read
	// the immutable launch fact without reaching into the registry lock.
	ownedProcessMu  sync.RWMutex
	ownedProcessPID int
	// hostKeyFingerprintMu guards hostKeyFingerprint on the same terms
	// ownedProcessMu guards its neighbour: a recorded fact set once, after
	// the session already exists, read far more often than it is written.
	// See RecordHostKeyFingerprint's own comment for why a helper-hosted
	// session needs one at all — its channel (AttachedSession) cannot answer
	// HostKeyFingerprint() the way a coordinator-dialed one can.
	hostKeyFingerprintMu sync.RWMutex
	hostKeyFingerprint   string

	// lifecycleDetach is the hosted lifecycle's orderly handover, armed by
	// the transport when the open carried a lifecycle leg, and run by the
	// registry's Close — the coordinator-detach verb — BEFORE the channel
	// closes. The order is the point: after the channel closes, the leg's
	// adapter could learn of the detach only from its own carrier's EOF,
	// which it would have to read as a loss — settling the session's open
	// attempts unknown and closing the ledger entry of a command that is
	// still running (the exact wrong ADR-0076 forbids). Guarded by
	// lifecycleDetachMu on the same terms as hostKeyFingerprint above: a
	// fact set once, after the session already exists.
	lifecycleDetachMu sync.Mutex
	lifecycleDetach   func()

	ch        Channel
	log       log.Logger
	handler   OutputHandler
	handlerMu sync.Mutex
	closeOnce sync.Once

	// size is what the session is RUNNING at: the backend's conclusion,
	// written at construction (never after the channel exists at a
	// different one) and again after each resize the channel accepted.
	// Guarded by its own mutex because every reader of it — the open ack,
	// the resize lane's follow-up, a later attaching client — asks while
	// something else may be resizing, and none of them should contend with
	// a handler swap or a write.
	sizeMu sync.Mutex
	size   Size

	// writeCh feeds a single write goroutine that serialises every write in
	// arrival order. The readLoop hands frames over without waiting, so
	// ordering has to be the queue's job: two frames for one session —
	// "pwd\n" then "hostname\n" — must reach the channel in that order or
	// the user sees "pwdhostname". It is bounded so a channel that has
	// stopped accepting bytes cannot grow it without limit.
	//
	// writeCh is NEVER closed. Closing it would race every sender: the
	// readLoop can be inside EnqueueWrite, past any closed check, at the
	// moment Close runs — and a send on a closed channel is a panic that
	// takes the whole backend down, not one tab. writeDone is the stop
	// signal instead; a send on an open channel is always safe.
	writeCh   chan writeJob
	writeDone chan struct{}

	// window is the open bootstrap window's tap, or nil (design §5.5).
	// inputQuarantined is the same interval seen from the input side: while
	// it is true the USER's bytes are refused, never buffered. Both are
	// guarded by windowMu, which is separate from handlerMu because the
	// read pump takes it on every chunk and must never contend with a
	// handler swap.
	windowMu         sync.Mutex
	window           *outputTap
	inputQuarantined bool

	// inputTap, when set, is told how many bytes of the person's input
	// actually reached the session's channel. It is the one answer to "did a
	// byte go to this shell" that the open order needs before it may replace
	// that shell (design §5.2: "nothing typed" means no byte went to the
	// channel, and a resize does not count). It lives at the write loop
	// because that is the single place every user-input path — Write,
	// EnqueueWrite, EnqueueInputIf — reaches the channel, so a second
	// counter over the callers could only disagree with it.
	inputTap atomic.Pointer[func(int)]

	// inputGate, when set, orders the admission of the person's input against
	// the open order's decision to replace this shell (design §5.2,
	// nocx-oalo1.8.8). A writer holds it from BEFORE the byte is written until
	// the byte is recorded on inputTap; the order holds the same lock from
	// before it reads Typed until it has closed the shell it is replacing. The
	// transport takes it through InputGate, the order through its candidate.
	// nil means no order is racing this shell, so there is nothing to order.
	inputGate atomic.Pointer[sync.Locker]
}

// writeJob carries a payload and its result channel. The result is
// best-effort: the transport logs errors and does not block on them,
// but returning the error keeps the Write signature honest.
type writeJob struct {
	p   []byte
	res chan writeResult
	// holds is the condition the payload was queued under, asked at the WRITE
	// (EnqueueInputIf). nil means unconditional — every
	// EnqueueWrite.
	holds func() bool
	// settle receives the verdict on the writing goroutine, exactly once —
	// EnqueueInputIf's caller, which must not wait for it. nil for every
	// caller that waits on res or does not want the answer at all.
	settle func(written bool, err error)
}

type writeResult struct {
	n   int
	err error
}

func (s *realSession) ID() ID             { return s.id }
func (s *realSession) Identity() Identity { return s.identity }

// Published reports whether a client-facing surface may see this session
// (nocx-oalo1.8.7). It is not part of the Session interface on purpose: only an
// open order's candidate is ever unpublished, and the surfaces that must filter
// it are in another package, so they assert this optional method rather than
// every double in the tree growing a method it would answer true to anyway.
func (s *realSession) Published() bool     { return s.published.Load() }
func (s *realSession) Parent() (Ref, bool) { return s.parent, !s.parent.Zero() }
func (s *realSession) Kind() Kind          { return s.kind }
func (s *realSession) PaneID() string      { return s.paneID }
func (s *realSession) OpenedAt() time.Time { return s.openedAt }
func (s *realSession) PlainSSH() bool      { return s.plainSSH }

func (s *realSession) Host() string { return s.host }
func (s *realSession) Cwd() string  { return s.cwd }

// OwnedProcessPID exposes the launch fact to transport projections without
// exposing a mutator on Session.
func (s *realSession) OwnedProcessPID() (int, bool) {
	s.ownedProcessMu.RLock()
	defer s.ownedProcessMu.RUnlock()
	if s.ownedProcessPID <= 0 {
		return 0, false
	}
	return s.ownedProcessPID, true
}

func (s *realSession) ProfileID() string               { return s.profileID }
func (s *realSession) CredentialID() string            { return s.credentialID }
func (s *realSession) SSHOptions() []ssh.ConnectOption { return s.sshOpts }

func (s *realSession) Write(p []byte) (int, error) {
	res := make(chan writeResult, 1)
	select {
	case s.writeCh <- writeJob{p: p, res: res}:
	case <-s.writeDone:
		return 0, ErrSessionClosed
	case <-s.ch.Done():
		return 0, ErrSessionClosed
	}
	select {
	case r := <-res:
		return r.n, r.err
	case <-s.writeDone:
		return 0, ErrSessionClosed
	case <-s.ch.Done():
		return 0, ErrSessionClosed
	}
}

// EnqueueWrite submits p to the write queue without blocking. The
// transport readLoop calls this for every data frame: it must never
// stall on one session (a dead SSH channel would freeze every other
// tab). If the bounded queue is full the frame is dropped — a slow
// channel should not be able to exhaust memory. The result channel is
// nil — the transport does not need the write result, and writeLoop
// skips the send when res is nil.
//
// TWO SENDERS, AND WHAT ORDER MEANS BETWEEN THEM (nocx-7l4ex.12). The
// readLoop is one, and because it is a single goroutine the bytes a
// person typed keep the order they typed them in: frame N is enqueued
// before frame N+1, always. The second is session.signal's protected-group
// mechanism, which writes one 0x03 here rather than through Write
// precisely so that it is subject to everything a keystroke is subject to
// — the quarantine below, the queue's bound, this session and no other.
// It is deliberately NOT ordered against input in flight, and could not
// be: it is a gesture aimed at the pane by someone who may not have the
// keyboard at all, so there is no "before" or "after" to preserve. What
// IS guaranteed is that it arrives whole and between two frames, never
// inside one, because writeLoop drains this queue one job at a time.
//
// ACCEPTED IS NOT DELIVERED, and no caller may report otherwise. True
// here means the queue took it; the channel write happens later on
// writeLoop and can still fail.
func (s *realSession) EnqueueWrite(p []byte) bool {
	select {
	case <-s.writeDone:
		return false
	default:
	}
	// The input quarantine (design §5.3). This is the USER's path — every
	// keystroke, paste and synthetic input arrives here — so this is where
	// the bootstrap window refuses them. REFUSED, not buffered: a buffered
	// keystroke is a command the user did not knowingly run, executed later
	// at a prompt they were not looking at. Resize and the other control
	// events do not travel this way and keep working.
	if s.inputRefused() {
		return false
	}
	select {
	case s.writeCh <- writeJob{p: p}:
		return true
	default:
		return false
	}
}

// EnqueueInputIf queues the payload with its condition, and lets the writing
// goroutine settle it. See the interface.
func (s *realSession) EnqueueInputIf(p []byte, holds func() bool, settle func(written bool, err error)) bool {
	select {
	case <-s.writeDone:
		return false
	default:
	}
	if s.inputRefused() {
		return false
	}
	select {
	case s.writeCh <- writeJob{p: p, holds: holds, settle: settle}:
		return true
	case <-s.writeDone:
		return false
	case <-s.ch.Done():
		return false
	default:
		return false
	}
}

// startWriteLoop runs the single goroutine that drains writeCh in FIFO
// order. It exits on writeDone, which Close closes, so it never leaks and
// never observes a closed writeCh.
func (s *realSession) startWriteLoop() {
	go func() {
		for {
			select {
			case <-s.writeDone:
				return
			case job := <-s.writeCh:
				if job.holds != nil && !job.holds() {
					// The condition the payload was queued under no longer
					// holds AT THE MOMENT OF THE WRITE. It is discarded rather
					// than written into whatever holds the terminal now, and
					// the caller is told (written false, no error: not an
					// error, an outcome).
					if job.settle != nil {
						job.settle(false, nil)
					}
					continue
				}
				gate := s.InputGate()
				if gate != nil {
					gate.Lock()
				}
				var n int
				var err error
				select {
				case <-s.writeDone:
					err = ErrSessionClosed
				default:
					n, err = s.ch.Write(job.p)
					s.noteInput(n)
				}
				if gate != nil {
					gate.Unlock()
				}
				if job.settle != nil {
					// The caller that must not wait is told HERE, on this
					// goroutine: this is the only place a queued payload's
					// verdict exists.
					job.settle(n == len(job.p), err)
					continue
				}
				// res == nil is the TRANSPORT's path — every byte the user
				// types arrives here, and nobody is waiting for the result.
				// So an error here had exactly one reader and it was
				// discarded: a keystroke that never reached the pty looked
				// identical to one that did, from every log this product
				// keeps. That is the shape of "input is trapped", and it must
				// not be silent (nocx-xplc).
				//
				// Warn on the error, because a failed write on the input path
				// is the user typing into nothing. Debug on the short write —
				// same question, lower volume.
				switch {
				case job.res != nil:
					// A caller is waiting; the result is theirs to read, and
					// theirs to report.
					job.res <- writeResult{n: n, err: err}
				case err != nil:
					s.log.Warn("session input write failed; keystrokes did not reach the terminal",
						"error", err, "bytes", len(job.p), "written", n)
				case n != len(job.p):
					s.log.Debug("session input short write",
						"bytes", len(job.p), "written", n)
				}
			}
		}
	}()
}

// SetInputTap installs the observer told the byte count of every input the
// session's channel takes.
//
// It is an optional method rather than part of Session: only the open order
// asks (design §5.2, nocx-oalo1.8.3), and a session constructed by a test or a
// channel with no order beside it has no reason to carry a field it will never
// fill. nil removes it.
// NoteInput records input that reached this terminal on a path that is not
// this session's write loop — today the bytes a structured intent committed
// (session.intent, which the helper's own session owner writes against the
// program's modes and never hands to the channel's queue here).
//
// ONE COUNTER, TWO PATHS. The write loop calls noteInput for every byte it
// hands the channel; this is the same counter for a byte the helper wrote on
// the person's behalf. They are one method so a second reader of "the person
// typed" cannot be added that counts only one of them: the open order read a
// pane somebody was typing into as untouched, and quietly replaced the shell
// under them (nocx-oalo1.8.8).
func (s *realSession) NoteInput(n int) { s.noteInput(n) }

// noteInput is the one place the tap is told a byte reached the terminal.
func (s *realSession) noteInput(n int) {
	if n <= 0 {
		return
	}
	if tap := s.inputTap.Load(); tap != nil {
		(*tap)(n)
	}
}

func (s *realSession) SetInputTap(fn func(int)) {
	if fn == nil {
		s.inputTap.Store(nil)
		return
	}
	s.inputTap.Store(&fn)
}

// SetInputGate installs the lock that orders this session's input against the
// open order's decision to replace the shell (design §5.2, nocx-oalo1.8.8).
//
// It is an optional method, like SetInputTap: only a session that has an open
// order beside it carries one. nil removes it.
func (s *realSession) SetInputGate(gate sync.Locker) {
	if gate == nil {
		s.inputGate.Store(nil)
		return
	}
	s.inputGate.Store(&gate)
}

// InputGate returns the lock SetInputGate installed, or nil when no order is
// racing this shell. A writer takes it before it writes and releases it after
// the byte is recorded, so the order never decides a swap between the two.
func (s *realSession) InputGate() sync.Locker {
	gate := s.inputGate.Load()
	if gate == nil {
		return nil
	}
	return *gate
}

func (s *realSession) EffectiveSize() Size {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	return s.size
}

func (s *realSession) Resize(ctx context.Context, reported Size) error {
	// The same decision Open made, asked again — one owner, so a resize can
	// never put a session on a size an open would have refused.
	eff := effectiveSize(reported)
	if err := s.ch.Resize(ctx, eff.Cols, eff.Rows, eff.XPixel, eff.YPixel); err != nil {
		return err
	}
	// Recorded only after the channel took it: the interval in which this
	// field is true opens when the channel accepts the size and closes when
	// the next accepted resize replaces it, so a refusal leaves the session
	// describing what it is still running at rather than what was asked for.
	s.sizeMu.Lock()
	s.size = eff
	s.sizeMu.Unlock()
	return nil
}

// channelEnder is the optional verb a helper-hosted CHANNEL answers to
// (internal/helper/client.AttachedSession.EndSession, nocx-isjh4): release
// the helper's reserved window budget and key claim along with the
// attachment, rather than merely detaching. A channel with no helper session
// behind it — a bare PTY, an ssh.Channel — has nothing to release beyond
// itself and answers only the plain io.Closer.
type channelEnder interface {
	EndSession(ctx context.Context) error
}

// Close ends this coordinator's OWN hold on the session and nothing more: it
// detaches from a helper-hosted channel without telling the helper the
// session is over. This is deliberately the ONLY thing it does, because it
// is also what a coordinator giving up its session for reasons that have
// nothing to do with the session's own fate must call — process shutdown
// (AD-1/D1: a session outlives the coordinator that opened it) and a
// re-adopt that lost the write-lease race to another coordinator
// (internal/app/session_readopt.go), where the session must stay alive on
// the helper for whoever already holds it. EndSession below is the other
// verb, for a caller that KNOWS nobody will ever need this session again.
func (s *realSession) Close() error {
	var err error
	s.closeOnce.Do(func() {
		s.log.Debug("closing session")
		// Signal the write loop and close the channel without waiting for
		// it. Waiting would hand a dead SSH channel the power to block
		// Close for as long as its write blocks — and `close` is handled
		// on the readLoop, so that would be the freeze this change exists
		// to remove, arriving through the other door. ch.Close is what
		// unblocks the in-flight write; the loop then sees writeDone.
		close(s.writeDone)
		err = s.ch.Close()
	})
	return err
}

// EndSession ends this session FOR GOOD (nocx-isjh4): closer 1 (a pane's
// helper session, the moment the pane leaves the layout), closer 2 (a shell
// that exited, once the coordinator has persisted its result) and the
// explicit "close" RPC all call it rather than Close, because all three
// KNOW nobody will ever attach to this session again. A helper-hosted
// channel releases its reserved window budget and key claim through it; any
// other channel has nothing more to give up than Close already releases.
//
// It shares Close's closeOnce: whichever of the two verbs reaches this
// session FIRST decides its fate, and that ordering is exactly what keeps
// the two from disagreeing about a session's own life — see Close's doc.
func (s *realSession) EndSession() error {
	var err error
	s.closeOnce.Do(func() {
		s.log.Debug("ending session")
		close(s.writeDone)
		if ender, ok := s.ch.(channelEnder); ok {
			err = ender.EndSession(context.Background())
		} else {
			err = s.ch.Close()
		}
	})
	return err
}

// InputClosed reports whether this session has stopped accepting input. Callers
// sharing InputGate check it after acquiring the gate, before dispatching input.
func (s *realSession) InputClosed() bool {
	select {
	case <-s.writeDone:
		return true
	default:
		return false
	}
}

func (s *realSession) Done() <-chan struct{} {
	return s.ch.Done()
}

// SetLifecycleDetach arms the session's hosted lifecycle orderly handover.
// An optional capability in this package's existing style (see
// ShellIntegrationReason): only a session whose open carried a lifecycle
// leg is armed, and the transport holds the closure because it built the
// leg. Run by the registry's Close; see the field's own comment for why
// the order is load-bearing.
func (s *realSession) SetLifecycleDetach(f func()) {
	s.lifecycleDetachMu.Lock()
	defer s.lifecycleDetachMu.Unlock()
	s.lifecycleDetach = f
}

func (s *realSession) runLifecycleDetach() {
	s.lifecycleDetachMu.Lock()
	f := s.lifecycleDetach
	s.lifecycleDetach = nil
	s.lifecycleDetachMu.Unlock()
	if f != nil {
		f()
	}
}

// ShellIntegrationReason surfaces the connect-time refusal reason
// (nocx-r52q). The unified Channel has no such method — local PTYs have
// nothing to report — so this is an optional-method check: remote channels
// (ssh.Channel) carry it, everything else is ReasonNone.
func (s *realSession) ShellIntegrationReason() ssh.RefusalReason {
	if rc, ok := s.ch.(interface{ ShellIntegrationReason() ssh.RefusalReason }); ok {
		return rc.ShellIntegrationReason()
	}
	return ssh.ReasonNone
}

// ExitOutcome maps the channel's captured wait result to the wire cause
// (nocx-ictcq). The mapping is owned here, never by the transport, so no
// second owner can decide what an *exec.ExitError means. Only an exit the
// process itself reported — nil status 0, *exec.ExitError for a local shell,
// or the helper's exit status — is authoritative; everything else,
// including a channel that was closed before its watcher recorded, is a
// loss, and a loss never carries a fabricated status.
func (s *realSession) ExitOutcome() (ExitCause, int) {
	provider, ok := s.ch.(interface{ WaitErr() (error, bool) })
	if !ok {
		return ExitInterrupted, 0
	}
	waitErr, recorded := provider.WaitErr()
	if !recorded {
		return ExitInterrupted, 0
	}
	if waitErr == nil {
		return ExitExited, 0
	}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		return ExitExited, ee.ExitCode()
	}
	// The helper client carries the same process code in its existing
	// ExitStatus DTO, which implements ExitCode. This extends the established
	// exit-error mapping without adding a third outcome vocabulary; signal
	// termination keeps the existing -1 status semantics.
	var helperStatus interface{ ExitCode() int }
	if errors.As(waitErr, &helperStatus) {
		// A CONNECTION THAT ENDED UNDER THE SHELL is connection loss, not an
		// authoritative exit: the helper names the cause on its ExitStatus
		// DTO, read here through the SAME kind of optional interface probe as
		// ExitCode itself, so this mapping stays free of any dependency on the
		// helper's own wire types. The cause used to be a shell's own
		// keepalive prober giving up; since stage 2 it is the connection's
		// supervisor (design §5.3, nocx-oalo1.4.3), and the fact named is the
		// same one either way — the link is gone and the far command may still
		// be running. Anything else — including the far side hanging up with
		// no status at all, which carries no cause — is unchanged: an
		// authoritative exit.
		var causer interface{ ExitCause() string }
		if errors.As(waitErr, &causer) && causer.ExitCause() == string(proto.ExitCauseLinkLost) {
			return ExitInterrupted, helperStatus.ExitCode()
		}
		return ExitExited, helperStatus.ExitCode()
	}
	return ExitInterrupted, 0
}

// HostKeyFingerprint surfaces the host public-key fingerprint observed at
// dial time (the consent design's consent key). Like
// ShellIntegrationReason, the unified Channel has no such method — local
// PTYs and stubs have nothing to report — so this is an optional-method
// check: remote channels that captured the key carry it, everything else
// answers "".
func (s *realSession) HostKeyFingerprint() string {
	s.hostKeyFingerprintMu.RLock()
	recorded := s.hostKeyFingerprint
	s.hostKeyFingerprintMu.RUnlock()
	if recorded != "" {
		return recorded
	}
	if rc, ok := s.ch.(interface{ HostKeyFingerprint() string }); ok {
		return rc.HostKeyFingerprint()
	}
	return ""
}

func (s *realSession) StartOutput(ctx context.Context, onOutput OutputHandler) error {
	s.handlerMu.Lock()
	if s.handler != nil {
		s.handlerMu.Unlock()
		return fmt.Errorf("output already started for session %s", s.id)
	}
	s.handler = onOutput
	s.handlerMu.Unlock()

	go s.readPump(ctx)
	return nil
}

func (s *realSession) readPump(ctx context.Context) {
	buf := make([]byte, 32768)
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		n, err := s.ch.Read(buf)
		if err != nil {
			if err != io.EOF {
				s.log.Debug("pty read error", "error", err)
			}
			return
		}

		// The bootstrap window's copy, taken BEFORE the renderer's and
		// taking nothing from it (design §5.5): every byte still reaches
		// the renderer, in order, unchanged.
		s.tapOutput(buf[:n])

		s.handlerMu.Lock()
		h := s.handler
		s.handlerMu.Unlock()

		if h == nil {
			return
		}

		if err := h(buf[:n]); err != nil {
			s.log.Debug("output handler error", "error", err)
			return
		}
	}
}

// SignalForeground sends sig to the foreground process group of the
// session's terminal — the execution's own process group, created by the
// interactive shell's job control — so cancellation reaches the command's
// children rather than only the shell (ADR-0020 decision 2: cancellation
// escalates INT → TERM → KILL against the execution's group). The local
// pty channel implements it; a remote channel (the execution runs on the
// far host, unreachable from here) and the stub have no local process
// group and report pty.ErrNoForeground — the lease's escalation treats
// that as "nothing to cancel" and terminalizes the run without a kill,
// which is the honest answer for a host this process cannot signal.
func (s *realSession) SignalForeground(sig syscall.Signal) error {
	sg, ok := s.ch.(interface {
		SignalForeground(sig syscall.Signal) error
	})
	if !ok {
		return pty.ErrNoForeground
	}
	return sg.SignalForeground(sig)
}

// ForegroundJob names the foreground job's process group so a caller that
// signals more than once keeps ONE addressee across the whole escalation
// (nocx-uvac6.11). Same channel rule as SignalForeground: local pty answers,
// remote and stub report pty.ErrNoForeground.
func (s *realSession) ForegroundJob() (int, error) {
	fg, ok := s.ch.(interface {
		ForegroundJob() (int, error)
	})
	if !ok {
		return 0, pty.ErrNoForeground
	}
	return fg.ForegroundJob()
}

// SignalProcessGroup signals the exact group a previous ForegroundJob named.
func (s *realSession) SignalProcessGroup(pgid int, sig syscall.Signal) error {
	sg, ok := s.ch.(interface {
		SignalProcessGroup(pgid int, sig syscall.Signal) error
	})
	if !ok {
		return pty.ErrNoForeground
	}
	return sg.SignalProcessGroup(pgid, sig)
}
