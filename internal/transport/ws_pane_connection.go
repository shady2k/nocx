package transport

// pane.connection — what a pane's SSH connection is doing, from the moment the
// pane opens (design §5.6, nocx-oalo1.5.3).
//
// # Why this is keyed by pane and not by session
//
// AD-7 says the backend assigns a session id and the renderer addresses a
// session by it. But an SSH pane's connection is registered BEFORE its shell
// exists (design §5.5), and at that moment there is no session id to address.
// The pane is the renderer's own durable identity and it exists from the first
// frame, so it is what this notification is keyed by; the session id arrives
// here when a shell is adopted, exactly as the open ack used to be the only
// place it could.
//
// # Why the epoch is here, and what refuses what
//
// A connection's state is revised for as long as it exists, and an observation
// can be overtaken by a newer one before it is written. The driver stamps a
// per-pane epoch at observation, this publisher refuses an epoch that is not
// greater than the last one it sent for that pane, and the renderer refuses one
// that is not greater than the last it applied. Three refusals of one thing, at
// the three boundaries the value crosses.
//
// # What this file is not
//
// It is not the mapper. Which pane rides which connection, and what a
// connection event means for a pane, belong to internal/panedriver; this is
// only the last mile: the wire shape, the per-pane ordering guard, and the
// subscriber lookup. The composition root adapts one to the other, which keeps
// this package out of the connection state machine (design §5.1.1).

import (
	"context"
	"encoding/json"

	"github.com/shady2k/nocx/internal/log"

	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
)

// PaneShellFailure carries the same actionable refusal as the open RPC.
//
// Sequence is the refusal's own identity, minted by the pane driver and
// monotonic per pane (nocx-oalo1.25). The refusal is REPUBLISHED on every
// observation until a replacement shell is adopted — a rebind during the retry
// keeps it, deliberately, because the way out must stay on screen while the
// retry is in flight — so an epoch cannot say whether a read is looking at the
// same refusal or a new one. The sequence can, and the renderer asks its method
// question once per sequence.
type PaneShellFailure struct {
	Code     int    `json:"code"`
	Message  string `json:"message"`
	Data     any    `json:"data,omitempty"`
	Sequence uint64 `json:"sequence"`
	// Retryable says this refusal is a WAIT (design §5.4, C16): nobody could
	// be asked whether the shell is still there, so the automatic attempt loop
	// is still running and the surface says so instead of asking a person to
	// press Reconnect. A false refusal is an answer: a route that no longer
	// leads there, a helper that answered and does not hold the shell, or one
	// that would not give it back.
	Retryable bool `json:"retryable"`
}

// PaneConnection is the wire payload, declared once
// (contracts/pane.connection.schema.json) and pinned by the contract tests.
//
// The fields are pointers where the schema makes presence conditional, because
// `0` and `absent` are different statements: a connected connection with no
// plain shell says plainShells 0, while an opening connection must not carry the
// key at all. A value with omitempty cannot express the first.
type PaneConnection struct {
	Generation         uint64                   `json:"generation"`
	ShellFailure       *PaneShellFailure        `json:"shellFailure,omitempty"`
	ConnectionSequence uint64                   `json:"-"`
	PaneID             string                   `json:"paneId"`
	ConnectionID       string                   `json:"connectionId"`
	ConnectionEpoch    uint64                   `json:"connectionEpoch"`
	InstanceID         string                   `json:"instanceId"`
	SessionID          string                   `json:"sessionId,omitempty"`
	RemoteBridge       bool                     `json:"remoteBridge,omitempty"`
	Helper             PaneConnectionHelper     `json:"helper"`
	Transport          PaneConnectionTransport  `json:"transport"`
	Quality            *PaneConnectionQuality   `json:"quality,omitempty"`
	Attempt            PaneConnectionAttempt    `json:"attempt"`
	Reconnect          *PaneConnectionReconnect `json:"reconnect,omitempty"`
	ObservedAt         string                   `json:"observedAt"`
}

// PaneConnectionHelper is the far helper axis on the connection the pane
// rides: always present, because a fact of the connection belongs on every one
// of its panes. The schema's oneOf is the authority on which reason and action
// each state admits; this struct is the carrier.
type PaneConnectionHelper struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Action string `json:"action"`
}

// PaneConnectionKnownHosts names this machine's trust-store file and (when a
// specific line failed to parse) 1-based line number for a known-hosts-invalid
// connection failure.
type PaneConnectionKnownHosts struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// PaneConnectionTransport is the state, with exactly the fields that state
// makes true. The schema's oneOf is the authority on which may appear together;
// this struct is the carrier.
type PaneConnectionTransport struct {
	State          string                    `json:"state"`
	Reason         string                    `json:"reason,omitempty"`
	Stage          string                    `json:"stage,omitempty"`
	Person         string                    `json:"person,omitempty"`
	Cause          string                    `json:"cause,omitempty"`
	KnownHosts     *PaneConnectionKnownHosts `json:"knownHosts,omitempty"`
	Attempt        int                       `json:"attempt,omitempty"`
	StateMs        int64                     `json:"stateMs"`
	LookAnsweredAt string                    `json:"lookAnsweredAt,omitempty"`
	PlainShells    *int                      `json:"plainShells,omitempty"`
}

// PaneConnectionQuality is the measurement and its grade, as session.liveness
// carries them. The whole object is absent when nothing measured one; a grade
// without a measurement would be a claim about a number nobody took.
type PaneConnectionQuality struct {
	Slow        bool  `json:"slow"`
	RoundTripMS int64 `json:"roundTripMs"`
}

// PaneConnectionAttempt is the open order's state. Until the open order lands
// every member is the backend's `none`, and the object is present so a reader
// has one shape to read.
type PaneConnectionAttempt struct {
	ProfileMatchAmbiguous bool   `json:"profileMatchAmbiguous,omitempty"`
	Shown                 string `json:"shown"`
	Candidate             string `json:"candidate"`
	Reason                string `json:"reason"`
}

// PaneConnectionReconnect is the one action a person may take on this pane
// (design §5.6, §5.8). Its PRESENCE is the offer: an object means Reconnect is
// shown, and its absence means nothing is offered on this pane.
//
// EndsShells is how many shells would end if it is pressed — the connection's
// plain shells, hops included (design §5.4: "it asks first, naming how many
// plain shells end"). Zero is a real answer: a pane whose connection carries
// only helper-owned work ends nothing a person was using.
//
// ReopensPane is internal routing. It sends pane-local actions, including
// recovery of a readopted shell's binding, to the pane driver. Other presses
// claim the connection's transport through its supervisor.
type PaneConnectionReconnect struct {
	EndsShells  int  `json:"endsShells"`
	ReopensPane bool `json:"-"`
}

// paneRecord is what the backend keeps about one pane it opened: who is told
// about it, the open that made it (which a reconnect replays), and whether the
// last notification offered the person a Reconnect.
//
// The PARAMS are here and not on the driver because they are the wire's own
// open request, and a reconnect is the same open run again: the pane's profile,
// host, size and shell are facts the open stated, and nothing can re-derive
// them once the pane's session is gone.
type paneRecord struct {
	wconn  *wsConn
	state  *connState
	params openParams
	ctx    context.Context
	cancel context.CancelFunc
	// offer is the last published answer to "may this person press Reconnect".
	// The RPC refuses unless an offer stands, and it is the SAME value the
	// renderer was told, so the button and the call cannot disagree.
	offer bool
	// reopen routes the standing offer to the driver for a pane-local action.
	reopen bool
	// connectionID is the connection the newest observation named, kept so a
	// press answered after the frame can say which connection it acted on.
	connectionID string
	// helperRefresh is whether the last published observation offered the
	// person a Refresh on the far helper. Like offer, it is the SAME value the
	// renderer was told, so a button and the call cannot disagree.
	helperRefresh bool
	// busy is a reconnect being carried out for this pane RIGHT NOW, whoever
	// asked. It is the transport's own guard, because a second press arrives
	// on another request and would otherwise open a second shell while the
	// first is still dialing.
	busy               bool
	softRecovery       *plannedBridgeRecovery
	awaitingAttach     bool // a recovery reader is not subscribed until attach answers
	registering        chan struct{}
	connectionSequence uint64
	failedGeneration   uint64
	failedCause        string
	sshTarget          *ssh.DialTarget
	// Filled by the SSH binding established at open or readopt.
	bindingGeneration uint64
	// socketGone says the cancellation below came from the connection's
	// teardown, not from the pane. An open whose answer is already in the
	// socket's queue keeps its session (AD-9, nocx-oalo1.6.16), so the two
	// cancellations must be told apart by whoever evaluates the record next.
	socketGone bool
	// hostedShell names the far-helper shell this pane's newest open adopted,
	// or nil when that open made nothing a helper holds. It is the ONE fact a
	// reconnect needs and cannot re-derive: after a transport loss the session
	// itself is gone from this process, so whoever replaces it has nothing to
	// ask about unless the pane remembered which shell it had (design §5.4,
	// C16).
	//
	// It is the LAST adopted shell rather than a set: a pane is the pipe of one
	// session at a time, and a replacement open overwrites it with what it
	// actually got.
	hostedShell *hostedPaneShell
	// sentEpoch is the newest connectionEpoch delivered to THIS socket (wconn).
	// It stays distinct from s.paneEpochs[paneID]: an observation published
	// while no renderer was attached advances the server's epoch and is
	// retained in s.paneConnections, while a newly attached socket starts at
	// sentEpoch 0 so attach replays the latest snapshot once without
	// duplicating a live publication that raced ahead of it.
	sentEpoch uint64
}

// detachedPaneRecord preserves the socket-independent facts of a pane across
// a WebSocket disconnect or a startup readopt before any renderer attaches.
// Cleared when the pane itself closes (unbindPane) or is replaced by a fresh
// open, and adopted back into paneRecord when a renderer attaches to the
// pane's live session.
type detachedPaneRecord struct {
	softRecovery      *plannedBridgeRecovery
	params            openParams
	hostedShell       *hostedPaneShell
	sshTarget         *ssh.DialTarget
	bindingGeneration uint64
}

// hostedPaneShell is the identity of a shell a helper keeps, as far as the
// TRANSPORT needs it: enough to name it back to the coordinator, and no route
// facts — those belong to the coordinator that opened it, and the helper
// connection it kept is where they live.
type hostedPaneShell struct {
	Session       session.ID
	Host          string
	Account       string
	Generation    string
	HelperCommand string
}

// hostedShellOf derives what a pane should remember from one open's answer.
// Nil for every open that made no helper-held shell — a local PTY, a plain
// shell — which is what makes the reconnect path fall back to replacing a
// shell rather than asking about nothing.
//
// THE GENERATION IS THE WHOLE TEST, and HelperCommand deliberately is not.
// That field names the helper BINARY on a far host, and this machine's own
// helper has none to name: it is the process asking, not a binary the open
// execs (helper_local.go's local route leaves the command empty and its
// generation set). Carrying HelperCommand alongside Generation lets the
// reattacher tell the two carriers apart (empty = local daemon, non-empty =
// far helper) without ever asking this machine's socket for a far generation.
func hostedShellOf(sid session.ID, hosted *HostedSessionOpen) *hostedPaneShell {
	if hosted == nil || hosted.Generation == "" {
		return nil
	}
	return &hostedPaneShell{
		Session:       sid,
		Host:          hosted.Host,
		Account:       hosted.Account,
		Generation:    hosted.Generation,
		HelperCommand: hosted.HelperCommand,
	}
}

// reconnectShell is the shell this open should try to take back, read under
// the pane's lock. Nil is "this pane has nothing to ask about".
func (r *paneRecord) reconnectShell() *PaneShellRef {
	if r == nil || r.hostedShell == nil {
		return nil
	}
	return &PaneShellRef{
		Session:       r.hostedShell.Session,
		Host:          r.hostedShell.Host,
		Account:       r.hostedShell.Account,
		Generation:    r.hostedShell.Generation,
		HelperCommand: r.hostedShell.HelperCommand,
	}
}

// forgetHostedShell drops the pane's memory of a helper-held shell, for the one
// event that makes the memory wrong: the helper reported the shell's own exit.
// It matches on the session so a late end for a shell the pane has already
// replaced cannot forget the replacement.
func (s *WSServer) forgetHostedShell(sess session.Session) {
	if s == nil || sess == nil {
		return
	}
	paneID := sess.PaneID()
	if paneID == "" {
		return
	}
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	if rec := s.paneRecords[paneID]; rec != nil && rec.hostedShell != nil && rec.hostedShell.Session == sess.ID() {
		rec.hostedShell = nil
		rec.softRecovery = nil
	}
	if detached := s.detachedPanes[paneID]; detached != nil && detached.hostedShell != nil && detached.hostedShell.Session == sess.ID() {
		detached.hostedShell = nil
		detached.softRecovery = nil
	}
}

// bindPane records that this connection is the one a pane's notifications go
// to, and the open that created it. It is called before the open's own work
// starts: the first observation can arrive while the dial is still running, and
// a subscription installed after the ack would miss exactly the stage the pane
// exists for.
func (s *WSServer) bindPane(paneID string, wconn *wsConn, state *connState, params openParams) {
	_, _ = s.bindPaneForOpen(s.lifetimeCtx, paneID, wconn, state, params)
}

type (
	paneBindingKey           struct{}
	paneTargetKey            struct{}
	paneOpeningGenerationKey struct{}
)

// NotePaneSSHTarget records the destination bound to the SSH supervisor.
func NotePaneSSHTarget(ctx context.Context, target ssh.DialTarget) {
	if note, ok := ctx.Value(paneTargetKey{}).(func(ssh.DialTarget)); ok {
		note(target)
	}
}

// PaneOpeningGeneration is the binding that the open may replace.
func PaneOpeningGeneration(ctx context.Context) uint64 {
	generation, _ := ctx.Value(paneOpeningGenerationKey{}).(uint64)
	return generation
}

// BindPaneConnection associates the driver's binding with the exact open that created it.
func BindPaneConnection(ctx context.Context, generation uint64) {
	if bind, ok := ctx.Value(paneBindingKey{}).(func(uint64)); ok {
		bind(generation)
	}
}

type paneReconnectOpenKey struct{}

func (s *WSServer) bindPaneForOpen(ctx context.Context, paneID string, wconn *wsConn, state *connState, params openParams) (*paneRecord, error) {
	if paneID == "" || wconn == nil {
		return nil, ctx.Err()
	}
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if expected, _ := ctx.Value(paneReconnectOpenKey{}).(*paneRecord); expected != nil && s.paneRecords[paneID] != expected {
		return nil, errPaneNotBound
	}
	if s.paneRecords == nil {
		s.paneRecords = make(map[string]*paneRecord)
	}
	rec := s.paneRecords[paneID]
	if parked := s.parkedPanes[paneID]; parked != nil {
		active, _ := parked.stack.Active()
		if active != parked.local && ctx.Value(paneReconnectOpenKey{}) != rec {
			return nil, &openRefusal{code: -32602, message: "The pane already has an active shell over its local session"}
		}
	}
	if rec != nil && rec.wconn == wconn && rec.busy {
		if ctx.Value(paneReconnectOpenKey{}) != rec {
			return nil, errPaneReconnectBusy
		}
		rec.params = params
	} else {
		if rec != nil {
			rec.cancel()
		}
		if ctx.Value(paneReconnectOpenKey{}) == nil {
			delete(s.paneConnections, paneID)
			delete(s.detachedPanes, paneID)
		}
		ctx, cancel := context.WithCancel(s.lifetimeCtx)
		s.paneRecords[paneID] = &paneRecord{wconn: wconn, state: state, params: params, ctx: ctx, cancel: cancel}
	}
	return s.paneRecords[paneID], nil
}

// unbindPane forgets one pane. It is called when the pane closes, not when its
// session does: a reconnect closes a session and keeps the pane, and a pane that
// left the layout has neither.
//
// BOTH maps and the policy owner are cleared, and the policy owner last: it may
// publish from its own goroutine, and a record that is already gone cannot
// resurrect it.
func (s *WSServer) unbindPane(paneID string) {
	if paneID == "" {
		return
	}
	var forgottenHosted session.ID
	s.paneMu.Lock()
	if rec := s.paneRecords[paneID]; rec != nil {
		if rec.hostedShell != nil {
			forgottenHosted = rec.hostedShell.Session
		}
		rec.cancel()
	} else if detached := s.detachedPanes[paneID]; detached != nil && detached.hostedShell != nil {
		forgottenHosted = detached.hostedShell.Session
	}
	delete(s.paneRecords, paneID)
	delete(s.paneEpochs, paneID)
	delete(s.paneConnections, paneID)
	delete(s.detachedPanes, paneID)
	policy := s.paneConnectionPolicy
	s.paneMu.Unlock()
	// A dropped transport keeps its far carrier registered so the pane can
	// re-attach on reconnect. If the user closes the pane instead, retire that
	// retained carrier once the session is no longer live in the registry.
	if forgottenHosted != "" && s.paneAdmissions != nil {
		if _, err := s.registry.Get(forgottenHosted); err != nil {
			s.paneAdmissions.SessionEnded(string(forgottenHosted))
		}
	}
	if policy != nil {
		policy.PaneClosed(paneID)
	}
}

// paneRecordOf answers one pane's backend record, or nil.

// unbindPanesFor drops every pane this connection opened. A pane's state lives
// on its connection, and a pane whose window is gone has nobody to draw it.
//
// THE RECORD SAYS WHICH CANCELLATION THIS IS. Deleting it cancels the pane's
// lifetime, and an open still running for that pane reads the cancellation —
// but a lost socket is not a pane leaving: an answer already in the outbound
// queue keeps its session (AD-9, nocx-oalo1.6.16), and only the connection's
// part goes away. unbindPane, the pane's own departure, stamps nothing.
//
// Socket-independent facts (open params, hosted shell identity, SSH target,
// binding generation) are retained in detachedPanes alongside paneConnections
// so a reconnecting client calling attach restores the pane without losing its
// connection observation or reconnect/helper-refresh/ports capabilities.
func (s *WSServer) unbindPanesFor(wconn *wsConn) {
	if wconn == nil {
		return
	}
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	for paneID, rec := range s.paneRecords {
		if rec.wconn == wconn {
			if s.detachedPanes == nil {
				s.detachedPanes = make(map[string]*detachedPaneRecord)
			}
			s.detachedPanes[paneID] = &detachedPaneRecord{
				params:            rec.params,
				softRecovery:      rec.softRecovery,
				hostedShell:       rec.hostedShell,
				sshTarget:         rec.sshTarget,
				bindingGeneration: rec.bindingGeneration,
			}
			rec.socketGone = true
			rec.cancel()
			delete(s.paneRecords, paneID)
		}
	}
}

// paneBindingLost answers what is left of an open's binding: whether the pane
// superseded or left it, and whether its SOCKET went.
//
// The two are different answers and only the record can tell them apart. A
// superseded binding is a pane whose newer open owns the pane now, and a pane
// that left has no further use for a shell: both end the session. A socket
// that went does not — the session outlives its client (AD-9), so the caller
// keeps the session and drops only its own part.
func (s *WSServer) paneBindingLost(paneID string, rec *paneRecord, generation uint64) (lost, socketGone bool) {
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	return s.paneBindingLostLocked(paneID, rec, generation)
}

func (s *WSServer) paneBindingLostLocked(paneID string, rec *paneRecord, generation uint64) (lost, socketGone bool) {
	if rec.socketGone {
		return false, true
	}
	if s.paneRecords[paneID] != rec || rec.bindingGeneration != generation {
		return true, false
	}
	return rec.ctx.Err() != nil, false
}

// applyPaneConnectionLocked mirrors one accepted PaneConnection observation
// onto the attached paneRecord so RPC guards (pane.reconnect,
// connection.helperRefresh, ports.*) read the exact same offer and connection
// identity the renderer was sent.
func applyPaneConnectionLocked(rec *paneRecord, p PaneConnection) {
	rec.offer = p.Reconnect != nil
	rec.connectionID = p.ConnectionID
	rec.helperRefresh = helperRefreshOffered(p.Helper)
	rec.reopen = p.Reconnect != nil && p.Reconnect.ReopensPane
	rec.connectionSequence = p.ConnectionSequence
	rec.failedGeneration = 0
	rec.failedCause = ""
	if p.Transport.State == "failed" {
		rec.failedGeneration = p.Generation
		rec.failedCause = p.Transport.Cause
	}
}

// recordReadoptedPane remembers a readopted remote pane's hosted shell and
// basic open params before any WebSocket client has connected.
func (s *WSServer) recordReadoptedPane(hosted HostedSessionOpen) {
	if s == nil || hosted.Session == nil || hosted.Session.Kind() != session.KindRemote {
		return
	}
	paneID := hosted.Session.PaneID()
	if paneID == "" {
		return
	}
	shell := hostedShellOf(hosted.Session.ID(), &hosted)
	params := openParams{
		Kind:      "ssh",
		PaneID:    paneID,
		ProfileID: hosted.Session.ProfileID(),
		Host:      hosted.Session.Host(),
		User:      hosted.Account,
		Cols:      80,
		Rows:      24,
	}
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	if rec := s.paneRecords[paneID]; rec != nil {
		rec.hostedShell = shell
		if rec.params.Kind == "" {
			rec.params = params
		}
		return
	}
	if s.detachedPanes == nil {
		s.detachedPanes = make(map[string]*detachedPaneRecord)
	}
	detached := s.detachedPanes[paneID]
	if detached == nil {
		detached = &detachedPaneRecord{params: params}
		s.detachedPanes[paneID] = detached
	} else if detached.params.Kind == "" {
		detached.params = params
	}
	detached.hostedShell = shell
}

// NoteReadoptedPaneSSH records the SSH dial target and driver binding
// generation resolved during startup readopt, before a client attaches (or
// onto an already-attached pane record if a client raced ahead during a
// post-unlock retry pass).
func (s *WSServer) NoteReadoptedPaneSSH(paneID string, sid session.ID, target ssh.DialTarget, generation uint64) {
	if s == nil || paneID == "" {
		return
	}
	targetCopy := target
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	observation := s.paneConnections[paneID]
	if observation.Generation != generation || observation.SessionID != string(sid) {
		return
	}
	fillParams := func(p *openParams) {
		if p.Kind == "" {
			p.Kind = "ssh"
		}
		if p.PaneID == "" {
			p.PaneID = paneID
		}
		if p.Host == "" {
			p.Host = targetCopy.Host
		}
		if p.User == "" {
			p.User = targetCopy.User
		}
		if p.Port == nil && targetCopy.Port > 0 && p.ProfileID == "" {
			port := float64(targetCopy.Port)
			p.Port = &port
		}
		if p.Cols == 0 {
			p.Cols = 80
		}
		if p.Rows == 0 {
			p.Rows = 24
		}
	}
	if rec := s.paneRecords[paneID]; rec != nil {
		if rec.hostedShell != nil && rec.hostedShell.Session != sid {
			return
		}
		rec.sshTarget = &targetCopy
		if generation != 0 {
			rec.bindingGeneration = generation
		}
		fillParams(&rec.params)
		return
	}
	if s.detachedPanes == nil {
		s.detachedPanes = make(map[string]*detachedPaneRecord)
	}
	detached := s.detachedPanes[paneID]
	if detached == nil {
		detached = &detachedPaneRecord{}
		s.detachedPanes[paneID] = detached
	}
	detached.sshTarget = &targetCopy
	if generation != 0 {
		detached.bindingGeneration = generation
	}
	fillParams(&detached.params)
}

// attachRemotePaneLocked binds a remote pane to the attaching WebSocket,
// restoring its retained open/readopt metadata and latest PaneConnection
// fields so subsequent observations and pane-scoped RPCs (ports.*,
// pane.reconnect, connection.helperRefresh) recognize this connection.
func (s *WSServer) attachRemotePaneLocked(paneID string, sess session.Session, wconn *wsConn, owner *connState) *paneRecord {
	p := s.paneConnections[paneID]
	matchesSession := p.SessionID == string(sess.ID()) && p.InstanceID == string(sess.Identity().InstanceID)
	if p.SessionID != "" && !matchesSession {
		return nil
	}
	if rec := s.paneRecords[paneID]; rec != nil && rec.wconn == wconn {
		return rec
	}
	if rec := s.paneRecords[paneID]; rec != nil {
		if !matchesSession && (rec.hostedShell == nil || rec.hostedShell.Session != sess.ID()) {
			return nil
		}
	} else if detached := s.detachedPanes[paneID]; detached != nil {
		if !matchesSession && detached.hostedShell != nil && detached.hostedShell.Session != sess.ID() {
			return nil
		}
	}
	rec := s.takeRemotePaneLocked(paneID, wconn, owner)
	if rec.params.Kind == "" {
		rec.params = openParams{
			Kind:      "ssh",
			PaneID:    paneID,
			ProfileID: sess.ProfileID(),
			Host:      sess.Host(),
			Cols:      80,
			Rows:      24,
		}
	}
	if matchesSession {
		applyPaneConnectionLocked(rec, p)
	}
	return rec
}

// takeRemotePaneLocked transfers the existing binding to the new socket.
func (s *WSServer) takeRemotePaneLocked(paneID string, wconn *wsConn, owner *connState) *paneRecord {
	if current := s.paneRecords[paneID]; current != nil && current.wconn == wconn {
		return current
	}
	ctx, cancel := context.WithCancel(s.lifetimeCtx)
	rec := &paneRecord{wconn: wconn, state: owner, ctx: ctx, cancel: cancel}
	if current := s.paneRecords[paneID]; current != nil {
		rec.params = current.params
		rec.hostedShell = current.hostedShell
		rec.sshTarget = current.sshTarget
		rec.bindingGeneration = current.bindingGeneration
		rec.softRecovery = current.softRecovery
		current.socketGone = true
		current.cancel()
	} else if detached := s.detachedPanes[paneID]; detached != nil {
		rec.params = detached.params
		rec.hostedShell = detached.hostedShell
		rec.sshTarget = detached.sshTarget
		rec.bindingGeneration = detached.bindingGeneration
		rec.softRecovery = detached.softRecovery
	}
	if s.paneRecords == nil {
		s.paneRecords = make(map[string]*paneRecord)
	}
	s.paneRecords[paneID] = rec
	delete(s.detachedPanes, paneID)
	return rec
}

// The attach answer precedes pane.connection on the new socket. Keep the
// answer, binding and replay under the publication lock so a concurrent
// publisher or a pane RPC sees an ordered handover.
func (s *WSServer) answerRemoteAttach(rx *sessionRx, sess session.Session, wconn *wsConn, owner *connState, r Responder, id, result json.RawMessage) {
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	paneID := sess.PaneID()
	if err := r.TryResult(id, result); err != nil || paneID == "" || wconn == nil {
		return
	}
	if subscriber, _ := rx.getSubscriber(); subscriber != wconn {
		return
	}
	rec := s.attachRemotePaneLocked(paneID, sess, wconn, owner)
	if rec == nil {
		return
	}
	rec.awaitingAttach = false
	if parked := s.parkedPanes[paneID]; parked != nil {
		active, _ := parked.stack.Active()
		if active == parked.local && !rec.busy {
			return
		}
	}
	p := s.paneConnections[paneID]
	if p.SessionID != string(sess.ID()) || p.InstanceID != string(sess.Identity().InstanceID) ||
		rec.sentEpoch >= p.ConnectionEpoch {
		return
	}
	if err := wconn.TryNotify("pane.connection", mustMarshal(p)); err != nil {
		s.log.Debug("replay pane.connection notification", "pane", paneID, "error", err)
		return
	}
	rec.sentEpoch = p.ConnectionEpoch
}

// PublishPaneConnection sends one observation to the renderer that opened the
// pane, refusing an epoch that is not newer than the last one sent for it.
//
// A pane nobody is attached to is not an error: a pane can be readopted at
// startup before any renderer connects, or its window can be temporarily gone.
// The latest observation is retained under s.paneConnections alongside the
// epoch so attach replays it to the next socket that claims the pane.
func (s *WSServer) PublishPaneConnection(p PaneConnection) {
	if p.PaneID == "" || p.ConnectionEpoch == 0 {
		return
	}
	// THE GUARD COVERS THE ENQUEUE, not only the decision. Recording the
	// epoch under the lock and releasing it before writing let two publishers
	// pass the check in the wrong order: A admits epoch 1, pauses; B admits
	// and writes 2; A writes 1 — and the socket carries a decreasing epoch,
	// including an observation of a connection the pane has already left. The
	// write is a bounded, non-blocking enqueue, so holding the lock across it
	// costs the other panes one enqueue apiece.
	s.paneMu.Lock()
	if p.ConnectionEpoch <= s.paneEpochs[p.PaneID] {
		s.paneMu.Unlock()
		return
	}
	if s.paneEpochs == nil {
		s.paneEpochs = make(map[string]uint64)
	}
	if s.paneConnections == nil {
		s.paneConnections = make(map[string]PaneConnection)
	}
	rec := s.paneRecords[p.PaneID]
	if parked := s.parkedPanes[p.PaneID]; parked != nil {
		active, _ := parked.stack.Active()
		if active == parked.local && (rec == nil || !rec.busy) {
			s.paneMu.Unlock()
			return
		}
	}
	s.paneConnections[p.PaneID] = p
	s.paneEpochs[p.PaneID] = p.ConnectionEpoch
	if rec != nil {
		applyPaneConnectionLocked(rec, p)
		if rec.wconn != nil && !rec.awaitingAttach {
			if err := rec.wconn.TryNotify("pane.connection", mustMarshal(p)); err != nil {
				s.log.Debug("write pane.connection notification", "pane", p.PaneID, "error", err)
			} else {
				rec.sentEpoch = p.ConnectionEpoch
			}
		}
	}
	s.paneMu.Unlock()
}

// ledgerReconciledParams invalidates the pane's current reconciliation notice.
type ledgerReconciledParams struct {
	PaneID string `json:"paneId"`
}

// PublishLedgerReconciled tells the attached renderer to read the pane's
// ledger again. A renderer that attaches later reads the already-settled store.
func (s *WSServer) PublishLedgerReconciled(ctx context.Context, paneID string) {
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	if rec := s.paneRecords[paneID]; rec != nil && rec.wconn != nil && !rec.awaitingAttach {
		if err := rec.wconn.TryNotify("ledger.reconciled", mustMarshal(ledgerReconciledParams{PaneID: paneID})); err != nil {
			log.From(ctx).Debug("write ledger.reconciled notification", "pane", paneID, "error", err)
		}
	}
}

// helperRefreshOffered is the one axis reading a Refresh press may name
// (ADR-727g63tr decision 2): a helper that was serving and is gone. Every
// other state either has nothing to press or is a decision a button cannot
// change.
func helperRefreshOffered(h PaneConnectionHelper) bool {
	return h.State == "unavailable" && h.Reason == "helper-lost" && h.Action == "refresh"
}
