package lifecycle

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Options configure a Kernel. Zero fields fall back to the defaults: the real
// clock, crypto/rand, and DefaultBudgets.
type Options struct {
	Now     func() time.Time
	Rand    io.Reader
	Budgets Budgets
}

// Kernel is the pure authenticated lifecycle model. It is safe for concurrent
// use: each public method serializes on an internal mutex, applies its
// transition, and hands the outbound envelopes it produced (accept,
// refresh_request) back to the caller UNSENT — the caller owns delivery
// ordering. Deliver sends one such envelope to its transport's port, outside
// the lock, and is the closing event of ACCEPT's own gate: a domain is not
// live — lifecycle events are rejected with ErrDomainPending — until its
// minted accept has actually been delivered (decision 9's "live means past
// ACCEPT", not merely minted). The publisher (internal/lifecyclepub) is the
// caller in production and delivers an accept on its own authority as soon
// as it is minted (ADR-0062); this package does not know or care when
// Deliver is called, only that events are refused until it is. Invalid
// events mutate nothing and return a sentinel error (errors.go).
type Kernel struct {
	mu       sync.Mutex
	now      func() time.Time
	rand     io.Reader
	budgets  Budgets
	registry *DomainRegistry
	lanes    map[LaneID]*laneState
	attempts map[AttemptID]*ExecutionAttempt
	ports    map[TransportID]Port
}

// requestIDRe bounds a shell-minted domain-request id: [A-Za-z0-9._-]{1,64}.
// The id is the shell's nonce, echoed by the grant; the shape keeps it out
// of any quoting the shell side does and makes a malformed id a rejection
// rather than a string compared by accident.
var requestIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// agentNameRe bounds the agent an enrolment names: it is a driver key and a
// word a person reads in a refusal, so [A-Za-z0-9._-] and nothing else.
var agentNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,` + strconv.Itoa(maxAgentNameLen) + `}$`)

// Tickets are 256 random bits in unpadded base64url form. The shape is checked
// at the authenticated protocol boundary before the app consults its ticket map.
var launchTicketRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// Bounds on a domain request's carried ssh options (nocx-c6z0). They are not
// a shape — an ssh option argument is an arbitrary path, host list or config
// string, and constraining its CHARACTERS would refuse lines OpenSSH accepts.
// Quoting is what makes them safe (the composer shell-quotes each one); these
// two only keep a malformed frame from composing a line no shell will take.
// `ssh -o A -o B -o C -i k -J h -F c` is nine tokens, so 64 is generous, and
// the longest real argument is a path.
const (
	maxDomainRequestOpts   = 64
	maxDomainRequestOptLen = 4096
)

// New builds a Kernel with the given options. A nil Now uses time.Now; a nil
// Rand uses crypto/rand.Reader.
func New(opts Options) *Kernel {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Rand == nil {
		opts.Rand = rand.Reader
	}
	opts.Budgets = opts.Budgets.withDefaults()
	return &Kernel{
		now:      opts.Now,
		rand:     opts.Rand,
		budgets:  opts.Budgets,
		registry: NewDomainRegistry(),
		lanes:    make(map[LaneID]*laneState),
		attempts: make(map[AttemptID]*ExecutionAttempt),
		ports:    make(map[TransportID]Port),
	}
}

// BindTransport registers a transport and its outbound port. A transport binds
// once and is never unbound.
func (k *Kernel) BindTransport(t TransportID, port Port) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if t == "" || port == nil {
		return ErrInvalidArgument
	}
	if _, ok := k.ports[t]; ok {
		return ErrInvalidArgument
	}
	k.ports[t] = port
	return nil
}

// UnbindTransport removes a transport registration after a post-bind
// construction failure. It is intentionally narrow: callers cannot unbind a
// live transport through normal lifecycle operation.
func (k *Kernel) UnbindTransport(t TransportID) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.ports[t]; !ok {
		return ErrUnknownTransport
	}
	delete(k.ports, t)
	return nil
}

// RequestDomain mints a Pending domain bound to the transport: a fresh id, a
// fresh epoch and a fresh capability. The adapter substitutes the capability
// into the integration script and waits for the shell's hello; nothing is
// live until the handshake completes (decision 3). parent must be the top of
// the lane's stack; a top-level domain requires an empty lane.
func (k *Kernel) RequestDomain(lane LaneID, parent *DomainID, t TransportID) (DomainHandle, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.ports[t]; !ok {
		return DomainHandle{}, ErrUnknownTransport
	}
	ls := k.getLane(lane)
	if k.overHandshakeBudget(ls) {
		return DomainHandle{}, ErrHandshakeRateLimited
	}
	var parentID *DomainID
	if parent != nil {
		pd, ok := k.registry.Lookup(*parent)
		if !ok {
			return DomainHandle{}, ErrUnknownParent
		}
		if pd.State != DomainEstablished && pd.State != DomainSuspended {
			return DomainHandle{}, ErrParentNotLive
		}
		if pd.Lane != lane {
			return DomainHandle{}, ErrWrongLane
		}
		if ls.top() != pd.ID {
			return DomainHandle{}, ErrParentNotTop
		}
		pid := pd.ID
		parentID = &pid
	} else if ls.top() != "" {
		return DomainHandle{}, ErrLaneBusy
	}
	// Both secrets are minted BEFORE anything is registered: a mint that
	// cannot get randomness must leave no domain behind, not a domain
	// holding a value nobody can present (nocx-s16k8).
	capability, err := k.randomCapability()
	if err != nil {
		return DomainHandle{}, err
	}
	recovery, err := k.randomFence()
	if err != nil {
		return DomainHandle{}, err
	}
	domHex, err := k.randomHex(8)
	if err != nil {
		return DomainHandle{}, err
	}
	recoveryEpisodeRandom, err := k.randomHex(16)
	if err != nil {
		return DomainHandle{}, err
	}
	recoveryEpisodeID := "rec-" + recoveryEpisodeRandom
	d := &Domain{
		ID:                DomainID("dom-" + domHex),
		Epoch:             k.registry.nextEpoch(),
		Parent:            parentID,
		Lane:              lane,
		Transport:         t,
		State:             DomainPending,
		capability:        capability,
		recovery:          recovery,
		recoveryEpisodeID: recoveryEpisodeID,
	}
	k.registry.Register(d)
	// The lane mirrors the domain's recovery fence: the domain dies on
	// transport loss, and the lost lane must still be able to publish the
	// expected recovery fence to the renderer (decision 8). A fresh
	// establishment overwrites it — a new epoch, a new nonce, and a late
	// ack from the old episode can no longer match.
	ls.recoveryNonce = d.recovery
	ls.recoveryEpisodeID = d.recoveryEpisodeID
	ls.recoverySighted = false
	return DomainHandle{Domain: d.ID, Epoch: d.Epoch, Capability: d.capability, Recovery: d.recovery, RecoveryEpisodeID: d.recoveryEpisodeID}, nil
}

// Ingest delivers one authenticated envelope from a transport. Validation
// order (decision 7): protocol version, domain liveness, transport binding,
// epoch, capability — authentication terminates before any domain or sequence
// state is consulted — then lane match, then the monotonic sequence rule, then
// the legal transition. Invalid events mutate nothing, produce no outbound,
// and return a sentinel error.
//
// The outbound envelopes the transition produced (accept, refresh_request)
// are returned UNSENT: the caller owns their delivery ordering (decision 9).
func (k *Kernel) Ingest(t TransportID, env Envelope) ([]Outbound, error) {
	k.mu.Lock()
	out, err := k.ingestLocked(t, env)
	k.mu.Unlock()
	return out, err
}

func (k *Kernel) ingestLocked(t TransportID, env Envelope) ([]Outbound, error) {
	if _, ok := k.ports[t]; !ok {
		return nil, ErrUnknownTransport
	}
	if env.Version != ProtocolVersion {
		return nil, ErrBadVersion
	}
	if !env.Event.validInbound() {
		return nil, ErrIllegalEvent
	}
	d, ok := k.registry.Lookup(env.Domain)
	if !ok {
		k.recordAuthFailure(env.Lane)
		return nil, ErrUnknownDomain
	}
	if d.Transport != t {
		k.recordAuthFailure(d.Lane)
		return nil, ErrWrongTransport
	}
	if d.Epoch != env.Epoch {
		k.recordAuthFailure(d.Lane)
		return nil, ErrStaleEpoch
	}
	if d.capability == (Capability{}) || d.capability != env.Capability {
		// The zero test is not belt-and-braces, it is the difference between
		// authenticating and not: `d.capability != env.Capability` compares
		// EQUAL when both are zero, so a domain holding zeros would
		// authenticate any candidate who sent thirty-two zero bytes.
		//
		// randomCapability no longer produces a zero capability — a failed
		// random read is ErrNoRandomness and no domain is minted at all
		// (nocx-s16k8). This guard is not therefore redundant, and removing
		// it would be a mistake: it is the SECOND of two independent
		// defences, and it is the one that does not care how the zero got
		// there. A future path that writes the field, a deserialized domain,
		// a mint that regresses — a domain with no capability authenticates
		// nobody, whatever put it in that state.
		k.recordAuthFailure(d.Lane)
		return nil, ErrBadCapability
	}
	if d.Lane != env.Lane {
		return nil, ErrWrongLane
	}
	// Authenticated. Sequence state may mutate only after this point.
	if env.Sequence <= d.lastSeq {
		return nil, ErrSequenceReplay
	}
	ls := k.lanes[d.Lane]
	if d.State == DomainDesynchronized {
		k.checkDesyncBudget(d, ls) // time can elapse while nothing is scanned
	}
	input, previousAttempt := ls.commandInput, ls.lifecycleAttempt
	var out []Outbound
	var err error
	switch env.Event.Kind {
	case KindHello:
		out, err = k.applyHello(d, ls, env)
	case KindStart:
		out, err = k.applyStart(d, ls, env)
	case KindComplete:
		out, err = k.applyComplete(d, ls, env)
	case KindPromptReady:
		out, err = k.applyPromptReady(d, ls, env)
	case KindSnapshot:
		out, err = k.applySnapshot(d, ls, env)
	case KindDomainSuspended:
		out, err = k.applySuspend(d, ls, env)
	case KindDomainActivated:
		out, err = k.applyActivate(d, ls, env)
	case KindDomainClosed:
		out, err = k.applyClose(d, ls, env)
	case KindDomainRequest:
		out, err = k.applyDomainRequest(d, ls, env)
	case KindAgentEnrol:
		out, err = k.applyAgentEnrol(d, ls, env)
	case KindAgentLaunchResolve:
		out, err = k.applyAgentLaunchResolve(d, ls, env)
	case KindAgentLaunchCancel:
		out, err = k.applyAgentLaunchCancel(d, ls, env)
	case KindAgentWithdraw:
		out, err = k.applyAgentWithdraw(d, ls, env)
	default:
		return nil, ErrIllegalEvent
	}
	if err == nil {
		// The counter advances exactly when an event is accepted — never
		// before authentication, never on a rejected frame (decision 7).
		d.lastSeq = env.Sequence
		k.observeCommandInput(ls, d, input, previousAttempt, env.Event.Kind)
		if ls.lifecycle == LifecyclePromptReady && ls.lifecycleDomain == d.ID &&
			(env.Event.Kind == KindPromptReady || env.Event.Kind == KindSnapshot) {
			// A focus report may still write. Its receipt can invalidate
			// this proof, and while it is in flight no withdrawal can use it.
			ls.promptConfirmed = ls.inputPending == ls.focusPending
		}
	}
	return out, err
}

// NotifyGap reports framing corruption on a transport: the adapter scanned
// garbageBytes of garbage spanning garbageFrames frame boundaries. The domain
// enters Desynchronized (or the episode's budgets accumulate), nocx requests an
// authenticated snapshot, and only a snapshot answering it restores authority
// (decision 7). Budget exhaustion revokes the domain.
func (k *Kernel) NotifyGap(t TransportID, dID DomainID, garbageBytes, garbageFrames int) ([]Outbound, error) {
	k.mu.Lock()
	out, err := k.notifyGapLocked(t, dID, garbageBytes, garbageFrames)
	k.mu.Unlock()
	return out, err
}

func (k *Kernel) notifyGapLocked(t TransportID, dID DomainID, garbageBytes, garbageFrames int) ([]Outbound, error) {
	if _, ok := k.ports[t]; !ok {
		return nil, ErrUnknownTransport
	}
	if garbageBytes < 0 || garbageFrames < 0 {
		return nil, ErrInvalidArgument
	}
	d, ok := k.registry.Lookup(dID)
	if !ok {
		return nil, ErrUnknownDomain
	}
	if d.Transport != t {
		return nil, ErrWrongTransport
	}
	ls := k.lanes[d.Lane]
	var out []Outbound
	switch d.State {
	case DomainEstablished:
		if d.desyncEpisodes+1 > k.budgets.MaxDesyncEpisodes {
			k.revoke(d, ls)
			return out, nil
		}
		d.desyncEpisodes++
		d.State = DomainDesynchronized
		d.desyncSince = k.now()
		d.desyncBytes = garbageBytes
		d.desyncFrames = garbageFrames
		ridHex, ridErr := k.randomHex(8)
		if ridErr != nil {
			return nil, ridErr
		}
		rid := RequestID("req-" + ridHex)
		d.refreshRequest = &rid
		if ls.top() == d.ID {
			k.setLifecycle(ls, LifecycleDesynchronized, d.ID, "")
		}
		out = append(out, k.refreshOutbound(d, rid))
	case DomainDesynchronized:
		d.desyncBytes += garbageBytes
		d.desyncFrames += garbageFrames
		k.checkDesyncBudget(d, ls)
	default:
		return nil, ErrDomainNotLive
	}
	return out, nil
}

// TransportLost notifies that a transport died. Every domain bound to it is
// lost (decision 8), the cascade takes their descendants down too, open
// attempts become unknown and never successful, and each affected lane falls
// to LifecycleLost. A new session gets fresh epochs — never resumed ones.
func (k *Kernel) TransportLost(t TransportID) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.ports[t]; !ok {
		return ErrUnknownTransport
	}
	dead := make(map[DomainID]bool)
	for _, d := range k.registry.DomainsOnTransport(t) {
		dead[d.ID] = true
	}
	// Cascade: a domain cannot outlive its parent chain.
	changed := true
	for changed {
		changed = false
		for _, d := range k.registry.All() {
			if !dead[d.ID] && d.Parent != nil && dead[*d.Parent] {
				dead[d.ID] = true
				changed = true
			}
		}
	}
	affected := make(map[LaneID]bool)
	for _, d := range k.registry.All() {
		if !dead[d.ID] {
			continue
		}
		d.State = DomainLost
		d.refreshRequest = nil
		k.unknownOpenAttempts(d.ID)
		if ls, ok := k.lanes[d.Lane]; ok {
			affected[d.Lane] = true
			k.removeFromStack(ls, d.ID)
		}
	}
	for lane := range affected {
		ls, ok := k.lanes[lane]
		if !ok {
			continue
		}
		// The lane is lost only when nothing live remains on it. A lane can
		// lose ONE domain while its parent survives on another transport —
		// the ssh child whose forwarded channel dies after the parent
		// re-activated (nocx-1ebrs.39) — and a blanket Lost would stomp the
		// live parent's own lifecycle a moment after it claimed the lane.
		// What remains decides: no live domain at all is a lost lane; a
		// live top re-derives the state its own events would have set.
		top := ls.top()
		if top == "" {
			k.setLifecycle(ls, LifecycleLost, "", "")
			continue
		}
		d, ok := k.registry.Lookup(top)
		if !ok {
			k.setLifecycle(ls, LifecycleLost, "", "")
			continue
		}
		switch d.State {
		case DomainEstablished:
			if open := k.openAttemptFor(d.ID); open != nil {
				k.setLifecycle(ls, LifecycleRunning, d.ID, open.ID)
			} else {
				k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
			}
		case DomainSuspended:
			// A suspended parent with no active child: the lane has no
			// active domain — the same state applyClose leaves (§9).
			k.setLifecycle(ls, LifecycleNative, "", "")
		default:
			// Pending and Desynchronized tops publish their own states; a
			// loss elsewhere on the transport does not speak for them.
		}
	}
	return nil
}

// EstablishmentTimeout rolls back a domain whose accept was never delivered
// (decision 9): an accept-pending domain is revoked — Closed, its open
// attempts unknown, the lane back to Native — and the caller publishes the
// resulting safe state. A domain whose accept WAS delivered (the
// acknowledgement raced the timeout) is left live: the shell has its accept
// and must not be revoked under it. A domain that never helloed (Pending) is
// not touched either — the transport's own hello bound (TransportLost) owns
// that case.
func (k *Kernel) EstablishmentTimeout(domain DomainID) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	d, ok := k.registry.Lookup(domain)
	if !ok {
		return ErrUnknownDomain
	}
	if d.State != DomainEstablished || !d.acceptPending {
		return nil // delivered (race lost), or not awaiting an accept
	}
	ls := k.lanes[d.Lane]
	k.revoke(d, ls)
	return nil
}

// SightRecovery records the marker sighting for the exact current Lost episode.
// It changes no lifecycle authority and is idempotent for the same episode.
func (k *Kernel) SightRecovery(lane LaneID, episodeID string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	ls, ok := k.lanes[lane]
	if !ok {
		return ErrUnknownLane
	}
	if ls.lifecycle != LifecycleLost || episodeID == "" || ls.recoveryEpisodeID != episodeID {
		return ErrNotLost
	}
	ls.recoverySighted = true
	return nil
}

// RecoverLane completes a restoration acknowledgement — decision 8's
// composite ACK, once the renderer has both matched the shell's one-shot
// recovery fence on the pty and applied the conventional presentation. A
// Lost lane falls to Native: the session becomes a usable conventional
// terminal. The domain stays permanently Lost, and any future integration
// is a fresh epoch — never a resumption. Idempotent: an already-Native lane
// is a no-op success. It can never revoke a live domain: a lane with a
// live domain is refused (the ack permits only Lost → Native).
func (k *Kernel) RecoverLane(lane LaneID) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	ls, ok := k.lanes[lane]
	if !ok {
		return ErrUnknownLane
	}
	switch ls.lifecycle {
	case LifecycleLost:
		if !ls.recoverySighted {
			return ErrNotLost
		}
		k.setLifecycle(ls, LifecycleNative, "", "")
		return nil
	case LifecycleNative:
		return nil // idempotent: the recovery already landed
	default:
		return ErrNotLost
	}
}

// SubmitAttempt synchronously creates an app-originated attempt — id,
// app-owned command text, cwd, host, start time — before the bytes that could
// cause the shell's own start are written to the pty (decision 5). It requires
// a live, active, non-desynchronized domain at a ready prompt.
func (k *Kernel) SubmitAttempt(domain DomainID, command, cwd, host, submitID string) (ExecutionAttempt, error) {
	return k.submitAttempt(domain, command, cwd, host, submitID, false)
}

// SubmitAssistantAttempt reserves input for an authorized assistant run.
func (k *Kernel) SubmitAssistantAttempt(domain DomainID, command, cwd, host, submitID string) (ExecutionAttempt, error) {
	return k.submitAttempt(domain, command, cwd, host, submitID, true)
}

func (k *Kernel) submitAttempt(domain DomainID, command, cwd, host, submitID string, assistant bool) (ExecutionAttempt, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d, ok := k.registry.Lookup(domain)
	if !ok {
		return ExecutionAttempt{}, ErrUnknownDomain
	}
	ls := k.lanes[d.Lane]
	if err := k.requireActive(d, ls); err != nil {
		return ExecutionAttempt{}, err
	}
	if assistant && ls.commandInput != nil && ls.commandInput.phase == enterPromptReady {
		return ExecutionAttempt{}, ErrNotPromptReady
	}
	// A PRIMED ATTEMPT OVER A RUNNING LANE IS STILL A SUBMITTABLE PROMPT
	// (nocx-atpw5.1.41): the lane stays Running over a submitted attempt the
	// shell has not started (applyPromptReady), so a person's second Enter in
	// that window must still close the first attempt and open its own rather
	// than be refused. The open-attempt arm below is what closes it.
	primed := false
	if open := k.openAttemptFor(domain); open != nil && open.racedPromptReady && !open.Started {
		primed = true
	}
	if ls.lifecycle != LifecyclePromptReady && !(ls.lifecycle == LifecycleRunning && primed) {
		return ExecutionAttempt{}, ErrNotPromptReady
	}
	if len(command) > k.budgets.MaxCommandBytes {
		return ExecutionAttempt{}, ErrOversizeCommand
	}
	if open := k.openAttemptFor(d.ID); open != nil {
		if !open.racedPromptReady {
			return ExecutionAttempt{}, ErrAttemptOpen
		}
		// A fresh submit finding a PRIMED attempt still open is the other
		// half of applyPromptReady's invariant: a second prompt_ready would
		// have closed it, and a fresh submit instead is the same fact
		// arriving a different way — the shell reached a ready prompt a
		// second time with nothing ever attaching. Close it, then proceed
		// exactly as if nothing had been open.
		open.State = AttemptUnknown
	}
	aid, err := k.newAttemptID()
	if err != nil {
		return ExecutionAttempt{}, err
	}
	att := k.createAttempt(d, aid, OriginApp, false, command, cwd, host, k.now())
	att.SubmitID = submitID
	att.domainEpoch = d.Epoch
	confirmed := ls.lifecycle == LifecyclePromptReady && !primed && ls.promptConfirmed
	k.setLifecycle(ls, LifecycleRunning, d.ID, att.ID)
	ls.promptConfirmed = confirmed
	// A zero-byte expiry can settle the exact submission even if we
	// have no authenticated prompt to restore, as after adoption.
	if ls.inputPending == ls.focusPending {
		ls.commandInput = &commandInput{attempt: att.ID, domain: d.ID, epoch: d.Epoch}
	}
	return *att, nil
}

// AbandonAttempt marks an open attempt unknown — the explicit abandonment path
// (native-mode escape, decision 5). Nothing may mark it successful and nothing
// may assign it an exit code it did not report.
func (k *Kernel) AbandonAttempt(id AttemptID) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	att, ok := k.attempts[id]
	if !ok || att.State != AttemptOpen {
		return ErrAttemptNotOpen
	}
	att.State = AttemptUnknown
	return nil
}

// AbandonUnsentAttempt withdraws the exact live reservation. The caller owns
// the guarantee that execution was never sent. Started also rejects a
// contradictory lifecycle fact.
func (k *Kernel) AbandonUnsentAttempt(id AttemptID, allowRestore bool) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	att := k.attempts[id]
	if att == nil || att.State != AttemptOpen || att.Origin != OriginApp || att.Started {
		return false
	}
	d, ok := k.registry.Lookup(att.Domain)
	ls := k.lanes[att.Lane]
	if !ok || ls == nil || att.domainEpoch != d.Epoch || k.requireActive(d, ls) != nil ||
		ls.lifecycle != LifecycleRunning || ls.lifecycleDomain != d.ID || ls.lifecycleAttempt != id {
		return false
	}
	att.State = AttemptUnknown
	if ls.commandInput != nil && ls.commandInput.attempt == id {
		ls.commandInput = nil
	}
	if allowRestore && ls.promptConfirmed && ls.inputPending == 0 && !att.racedPromptReady {
		k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
		ls.promptConfirmed = true
	}
	return true
}

// State returns the read model of one lane.
func (k *Kernel) State(lane LaneID) (LaneSnapshot, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	ls, ok := k.lanes[lane]
	if !ok {
		return LaneSnapshot{}, ErrUnknownLane
	}
	snap := LaneSnapshot{
		Lane:              lane,
		Lifecycle:         ls.lifecycle,
		Domain:            ls.lifecycleDomain,
		Attempt:           ls.lifecycleAttempt,
		Stack:             append([]DomainID(nil), ls.stack...),
		RecoveryNonce:     ls.recoveryNonce,
		RecoveryEpisodeID: ls.recoveryEpisodeID,
		RecoverySighted:   ls.recoverySighted,
	}
	for _, att := range k.attempts {
		if att.State != AttemptOpen {
			continue
		}
		if dl, ok := k.registry.Lookup(att.Domain); ok && dl.Lane == lane {
			snap.OpenAttempts = append(snap.OpenAttempts, att.ID)
		}
	}
	sort.Slice(snap.OpenAttempts, func(i, j int) bool { return snap.OpenAttempts[i] < snap.OpenAttempts[j] })
	return snap, nil
}

// Attempt returns a copy of the attempt, if it exists.
func (k *Kernel) Attempt(id AttemptID) (ExecutionAttempt, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	att, ok := k.attempts[id]
	if !ok {
		return ExecutionAttempt{}, false
	}
	return *att, true
}

// OpenAttempt returns the single open attempt of a domain, if any. At most one
// attempt is open per domain at a time.
func (k *Kernel) OpenAttempt(domain DomainID) (ExecutionAttempt, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if att := k.openAttemptFor(domain); att != nil {
		return *att, true
	}
	return ExecutionAttempt{}, false
}

// Domain returns the read model of one domain.
// TerminalDomainOfLane returns the lane's most recent domain in a terminal
// state (closed or lost). A domain_closed can be ingested while the lane is
// still unregistered — the shell exits while the coordinator is away — and
// the projection replay derives nothing for an already-closed domain, so
// the recorded terminal state is what a re-adopting attach settles from
// (nocx-zg3k3.5.3 Round 9/10).
func (k *Kernel) TerminalDomainOfLane(lane LaneID) (Domain, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out *Domain
	for _, d := range k.registry.All() {
		if d.Lane != lane || (d.State != DomainClosed && d.State != DomainLost) {
			continue
		}
		if out == nil || d.ID > out.ID {
			out = d
		}
	}
	if out == nil {
		return Domain{}, false
	}
	return *out, true
}

func (k *Kernel) Domain(id DomainID) (Domain, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d, ok := k.registry.Lookup(id)
	if !ok {
		return Domain{}, false
	}
	return *d, true
}

// --- transitions -----------------------------------------------------------

func (k *Kernel) applyHello(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	switch d.State {
	case DomainPending:
		if d.Parent == nil {
			if ls.top() != "" {
				k.recordAuthFailure(d.Lane)
				return nil, ErrLaneBusy
			}
		} else {
			pd, ok := k.registry.Lookup(*d.Parent)
			if !ok {
				return nil, ErrUnknownParent
			}
			if pd.State != DomainSuspended {
				k.recordAuthFailure(d.Lane)
				return nil, ErrParentActive
			}
			if ls.top() != pd.ID {
				return nil, ErrParentNotTop
			}
		}
		// What the far shell says is installed on its host, kept before the
		// state moves so the fact is available from the moment the domain is
		// established rather than a frame later.
		d.BundleGeneration = env.Event.Hello.Generation
		d.State = DomainEstablished
		// The accept is minted but NOT delivered — the caller owns delivery
		// ordering (decision 9), and the domain is not live until the
		// accept reaches the shell (Deliver clears acceptPending). Events
		// are rejected meanwhile (requireActive → ErrDomainPending), and
		// EstablishmentTimeout rolls the domain back if the accept never
		// goes out.
		d.acceptPending = true
		ls.stack = append(ls.stack, d.ID)
		k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
		return []Outbound{k.acceptOutbound(d)}, nil
	case DomainEstablished, DomainSuspended, DomainDesynchronized:
		// Reconnect within the epoch: accepted, counter never resets,
		// authority unchanged. A fresh accept lets the shell gate its
		// prompt suppression on the reply.
		return []Outbound{k.acceptOutbound(d)}, nil
	default:
		return nil, ErrDomainNotLive
	}
}

func (k *Kernel) applyStart(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	if len(env.Event.Start.Command) > k.budgets.MaxCommandBytes {
		return nil, ErrOversizeCommand
	}
	open := k.openAttemptFor(d.ID)
	// Lifecycle gate (decision 5): a start attaches to the single pending
	// app attempt, or opens a shell-originated attempt — and only at a ready
	// prompt. Running with a just-completed attempt (awaiting prompt_ready)
	// or any other lane state is a violation.
	switch {
	case open != nil && !open.Started:
		if env.Event.Start.AttemptID != nil && *env.Event.Start.AttemptID != open.ID {
			// The shell names the attempt in its own namespace: it never
			// learns the app-minted id (protocol §8 — no outbound envelope
			// carries one), so its id is the only name it can report in a
			// snapshot. Record it as a per-attempt alias and attach. The app
			// id stays authoritative — the attempt keeps its id, command
			// text, cwd, host and secrets (decision 5) — and the alias is
			// learnable only here, downstream of requireActive above, never
			// from a snapshot (ADR-0024 constraint a). A second top-level
			// attempt over a pending one is still impossible: the attach
			// window admits exactly one start, because Started flips and the
			// next start hits ErrAttemptOpen (constraint d).
			// No collision check here (the default branch's
			// ErrAttemptIDExists guard does not apply): this id becomes an
			// alias on an existing record, never a map key, and an honest
			// shell mints s-<dom>-<counter> — which cannot equal any
			// existing attempt id: app-minted ids are att-<hex>, foreign
			// shells carry their own domain prefix, and this shell's
			// counter never re-mints a value. The default branch keeps its
			// check because there the id becomes the attempt's identity (a
			// map key), so a shell naming an id that is not its own must be
			// rejected rather than allowed to overwrite the record.
			open.shellID = *env.Event.Start.AttemptID
		}
		open.Started = true // attach: id, command text, cwd, host and secrets stay app-owned
		k.setLifecycle(ls, LifecycleRunning, d.ID, open.ID)
		return nil, nil
	case open != nil:
		return nil, ErrAttemptOpen // start while an attempt runs
	default:
		if ls.lifecycle != LifecyclePromptReady {
			return nil, ErrNotPromptReady // no prompt yet: completion pending, or lane lost/native
		}
		if env.Event.Start.AttemptID != nil {
			// The id becomes this attempt's identity (a map key): a global
			// id must stay unique. The domain-scoped mint makes an honest
			// collision impossible; this check is the guard for a shell that
			// names an id that is not its own.
			if _, exists := k.attempts[*env.Event.Start.AttemptID]; exists {
				return nil, ErrAttemptIDExists
			}
		}
		var id AttemptID
		if env.Event.Start.AttemptID != nil {
			id = *env.Event.Start.AttemptID
		} else {
			var idErr error
			if id, idErr = k.newAttemptID(); idErr != nil {
				return nil, idErr
			}
		}
		att := k.createAttempt(d, id, OriginShell, true, env.Event.Start.Command, "", "", k.now())
		k.setLifecycle(ls, LifecycleRunning, d.ID, att.ID)
		return nil, nil
	}
}

func (k *Kernel) applyComplete(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	c := env.Event.Complete
	if c.Fence == (FenceNonce{}) {
		return nil, ErrFenceMissing
	}
	att := k.openAttemptFor(d.ID)
	if c.AttemptID != nil {
		// The id the shell names is its own: the attempt's key for a
		// shell-originated command, the alias the start recorded for one
		// submitted from the app. Resolved exactly as a snapshot's
		// last_completed is (resolveAttempt), so both shipped shells can
		// name every completion with the id they minted at start — the
		// block's identity across coordinators (nocx-zg3k3.5.11).
		// A found id of another domain is refused below
		// (ErrAttemptDomainMismatch), so resolveAttempt's ownership bool is
		// not needed here.
		named, _ := k.resolveAttempt(d, *c.AttemptID)
		if named == nil {
			// A completion naming an attempt this kernel never saw is the
			// retained window's replay of a command that ran for the
			// coordinator BEFORE this one: the shell is the only witness
			// its old attempt ever had, and the frame carries the same
			// authenticated capability the live commands do. On an adopted
			// domain the attempt is reconstructed from that word and
			// completed below, so the lane fact closes the ledger row the
			// previous coordinator opened under the same id and resolves
			// the interval end the helper resent (ADR-0076). The lane is
			// set Running with the attempt named, which is what carries
			// the terminal fact — a completion never changes the lane
			// state itself. A kernel-native domain keeps the foreign-id
			// refusal: an id it neither minted nor adopted names nothing.
			if !d.adopted {
				return nil, ErrAttemptNotOpen
			}
			named = k.createAttempt(d, *c.AttemptID, OriginShell, true, "", "", "", k.now())
			k.setLifecycle(ls, LifecycleRunning, d.ID, named.ID)
		}
		if named.Domain != d.ID {
			return nil, ErrAttemptDomainMismatch
		}
		if att != nil && named.ID != att.ID {
			return nil, ErrAttemptMismatch
		}
		att = named
	}
	if att == nil {
		// The shell's own complete frame names no attempt id (the kernel
		// resolves the domain's single open attempt), so a completion-only
		// replay of a command that ran for the coordinator BEFORE this one
		// arrives unnamed on an adopted domain with no open attempt to
		// resolve. The attempt is reconstructed under a synthetic id — the
		// real id lives in the previous coordinator's ledger, which the
		// transport resolves when the fact closes the row — and completed
		// below with the frame's authenticated fence and exit (ADR-0076).
		// A kernel-native domain keeps the refusal: an unnamed completion
		// with no open attempt says nothing this kernel can hear.
		if !d.adopted {
			return nil, ErrAttemptNotOpen
		}
		att = k.createAttempt(d, AttemptID("adopted-complete/"+string(d.ID)+"/"+strconv.FormatUint(env.Sequence, 10)),
			OriginShell, true, "", "", "", k.now())
		k.setLifecycle(ls, LifecycleRunning, d.ID, att.ID)
	}
	if !att.Started {
		return nil, ErrAttemptNotStarted
	}
	if att.State != AttemptOpen {
		return nil, ErrAttemptNotOpen // exit status is set exactly once
	}
	now := k.now()
	att.State = AttemptCompleted
	att.ExitCode = c.ExitCode
	att.CompletedAt = &now
	att.Fence = c.Fence
	return nil, nil
}

// applyPromptReady is the domain's answer to a race that has two genuinely
// different causes producing the SAME wire shape — a prompt_ready arriving
// over an attempt SubmitAttempt opened but nothing has Started yet — and
// only one of the two may ever be assumed:
//
//  1. The DEBUG trap's start is a few milliseconds behind PROMPT_COMMAND's
//     own prompt_ready for the very same command (nocx-xn63t.6.1: CI runs
//     35143163428 and 35163055392, ~7-10ms apart). The start is still
//     coming.
//  2. An interrupt landed before the command ever reached the DEBUG trap —
//     readline discarded the whole line — and no start is ever coming.
//     Reproduced deliberately and reliably (not rarely: 40/40 iterations)
//     by TestInterruptRightAfterEnterNeverStartsWithoutASecondPromptReady,
//     which races \x03 against a just-submitted, fully-typed line through a
//     real bash.
//
// The wire cannot tell these apart at the moment this prompt_ready arrives
// — only the NEXT event can, which is why the attempt is not closed here on
// the first one. THE INTERVAL, both ends: an open-and-unstarted attempt
// becomes PRIMED the first time a prompt_ready arrives over it (case 1's
// signature, taken on faith once), and a PRIMED attempt closes as
// AttemptUnknown on the first of two events — a SECOND prompt_ready here,
// or a fresh SubmitAttempt finding it still open — because either one means
// the shell reached a full prompt cycle a second time with no start ever
// attaching, which case 1 cannot produce and only case 2 can. A start
// arriving before either of those still attaches, PRIMED or not —
// applyStart's `open != nil && !open.Started` arm does not consult the
// flag — which is what keeps the attempt's SubmitID/ledger binding alive
// through case 1 rather than minting a disconnected replacement (an
// earlier version of this fix closed the attempt on the FIRST prompt_ready
// unconditionally; that made the kernel's own bookkeeping consistent but
// broke exactly this binding, and a webkit container run against it still
// failed e2e/terminal-screen-register-mockup-pass.spec.ts:110 — differently,
// on a stalled row instead of a rejected envelope).
func (k *Kernel) applyPromptReady(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	if open := k.openAttemptFor(d.ID); open != nil {
		if open.Started {
			return nil, ErrPromptOverAttempt // a program is running; the shell is lying about its prompt
		}
		if open.racedPromptReady {
			// The second prompt_ready with no start between them: case 2.
			// Close it the same way replayLifecycleFacts already closes an
			// open attempt the shell's own snapshot does not claim
			// (kernel.go ~1013): "open, but the shell is not running it".
			open.State = AttemptUnknown
			k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
			return nil, nil
		}
		// First prompt_ready over it: prime it, and leave the attempt itself
		// untouched so an imminent start still attaches to it.
		//
		// AND THE LANE STAYS RUNNING WHILE IT IS (nocx-atpw5.1.41). This is the
		// same fact arriving in the other order — the shell's prompt mark for
		// the prompt the person LEFT, delivered after the submit that left it
		// (PROMPT_COMMAND's prompt_ready and the DEBUG trap's start for one
		// command race; attempt.go's own note says so) — and reporting
		// PromptReady for it told every pane the prompt was back the moment the
		// person pressed Enter. The composer came back and took the keyboard,
		// the shell's real start then took it away again, and a keystroke typed
		// in that flicker went to the pty: a `printf` lost its `E` into
		// readline. A submitter has left the prompt, so the only honest state
		// until its start or its second prompt mark is running. Case 2 above
		// still closes an attempt that never started.
		open.racedPromptReady = true
		if ls.lifecycle != LifecycleRunning {
			k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
		}
		return nil, nil
	}
	k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
	return nil, nil
}

func (k *Kernel) applySuspend(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	d.State = DomainSuspended
	// Suspension is NOT completion, and it must never be read as one
	// (nocx-2v80t.3.21's own investigation first tried marking the running
	// attempt Unknown here, and TestLiveSshd_SSHChildAssembly_
	// ExitFreezesTheChildBlockAndCompletesTheParent is exactly the measured
	// reason that is wrong: "the parent comes back and completes its own
	// block with the status the ssh client really exited with" — the local
	// `ssh` command's own attempt stays genuinely OPEN through the whole
	// nested session and is completed later, by its own authenticated
	// completion, with its own real exit code. Nothing here may end that
	// attempt early). What DOES end, once the CHILD domain this suspend
	// yields to actually establishes, is the block's ROWS ARTIFACT — its
	// closing screen, with no fence to authenticate it. That is
	// sessionruntime's own concern (Session.SealEnvironmentEntry), raised
	// from internal/app's environmentEntryEmitter, which watches the lane's
	// domain stack grow — never a change to the attempt this method leaves
	// untouched, and never this event's own kind: suspend fires before the
	// child has produced a single byte, so a screen read here would hold
	// only the echoed command line.
	k.setLifecycle(ls, LifecycleNative, "", "")
	return nil, nil
}

func (k *Kernel) applyActivate(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if d.State != DomainSuspended {
		return nil, ErrNotSuspended
	}
	// Everything above the activating domain must be its own descendant
	// (the chain is linear — protocol §9, one child at a time), and its
	// presence is not a refusal: it is a child whose interactive session
	// ended without the kernel having heard of it yet. The parent shell's
	// widget sends domain_activated the moment the nested child's process
	// returns (docs/lifecycle-protocol.md §9: "The parent resumes at its
	// next prompt boundary"), and the child's own end reaches the kernel by
	// a DIFFERENT channel — a forwarded transport's EOF, or a goodbye frame
	// the dying shell may never send (nocx-1ebrs.39: a zsh far-shell has no
	// exit-time domain_closed, and the ssh child's teardown races the
	// parent's local-channel activation on every exit). The parent is the
	// only witness that cannot be wrong about the child process having
	// returned: its widget physically waited for it. Refusing the frame
	// would strand the lane suspended forever — the shell never re-sends
	// the activation, and every later frame of the pane is rejected under
	// it, which is the shipped "a block never completes" defect.
	for ls.top() != d.ID {
		topID := ls.top()
		top, ok := k.registry.Lookup(topID)
		if !ok || !isDescendantOf(k, top, d.ID, len(ls.stack)) {
			// A stack entry the activator did not own is a corruption this
			// frame must not paper over; the old refusal stands for it.
			return nil, ErrDomainNotTop
		}
		// Revoke exactly as its own goodbye would have (applyClose's
		// effects, without the lifecycle write — the activation below owns
		// the lane's next state): the interactive session is over, its open
		// attempts can never complete, and a block that can never end must
		// not exist.
		top.State = DomainClosed
		top.refreshRequest = nil
		k.unknownOpenAttempts(top.ID)
		k.removeFromStack(ls, top.ID)
	}
	d.State = DomainEstablished
	if open := k.openAttemptFor(d.ID); open != nil {
		k.setLifecycle(ls, LifecycleRunning, d.ID, open.ID)
	} else {
		k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
	}
	return nil, nil
}

// isDescendantOf walks the parent chain from d upward and answers whether it
// reaches ancestor within bound steps. The bound is the lane's own stack
// depth: the chain cannot be longer than the stack it produced, and a cycle
// — unproducible through RequestDomain, which mints only under a suspended
// top — must terminate the walk rather than spin.
func isDescendantOf(k *Kernel, d *Domain, ancestor DomainID, bound int) bool {
	cur := d
	for i := 0; i < bound; i++ {
		if cur.Parent == nil {
			return false
		}
		if *cur.Parent == ancestor {
			return true
		}
		next, ok := k.registry.Lookup(*cur.Parent)
		if !ok {
			return false
		}
		cur = next
	}
	return false
}

func (k *Kernel) applyClose(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if d.State != DomainEstablished && d.State != DomainSuspended {
		return nil, ErrDomainNotLive
	}
	if ls.top() != d.ID {
		return nil, ErrDomainNotTop
	}
	ls.stack = ls.stack[:len(ls.stack)-1]
	d.State = DomainClosed
	k.unknownOpenAttempts(d.ID) // the shell is gone; no completion will come
	k.setLifecycle(ls, LifecycleNative, "", "")
	return nil, nil
}

func (k *Kernel) applyDomainRequest(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	req := env.Event.DomainRequest
	if req.RequestID == "" {
		return nil, ErrRequestIDShape
	}
	// The request id is the shell's own nonce; the grant echoes it so a
	// stale grant can never answer a newer request. The shape bound keeps
	// it out of any quoting the shell side does: [A-Za-z0-9._-]{1,64}.
	if !requestIDRe.MatchString(string(req.RequestID)) {
		return nil, ErrRequestIDShape
	}
	switch req.Env {
	case EnvSudo, EnvSu, EnvSSH:
		// Known kinds only; an unknown env is a malformed request, never a
		// silent conventional fallback (the refusal must be explicit).
	default:
		return nil, ErrBadRequest
	}
	if req.Env == EnvSSH && req.Host == "" {
		return nil, ErrBadRequest // no destination: nothing to compose a line for
	}
	if req.Port < 0 || req.Port > 65535 {
		return nil, ErrBadRequest
	}
	// The options are spliced into a command line the PARENT SHELL then
	// evaluates, so they are bounded here even though the frame is
	// capability-authenticated and the shell is the only thing that can have
	// sent it. The composer shell-quotes each one, which is what makes them
	// safe; these bounds are what keep a malformed frame from composing a
	// line no shell will accept. Every real ssh invocation is far inside
	// them, and an option this refuses refuses the whole request — the
	// parent then runs its command conventionally, which is the honest
	// fallback and never a silently altered command (nocx-c6z0).
	if len(req.Opts) > maxDomainRequestOpts {
		return nil, ErrBadRequest
	}
	for _, o := range req.Opts {
		if o == "" || len(o) > maxDomainRequestOptLen {
			return nil, ErrBadRequest
		}
	}
	// The kernel validates and mints nothing here: the grant's child is
	// minted by the publisher seam (kernel.RequestDomain — the kernel
	// stays the sole minter), which also picks the child's transport and
	// builds the bootstrap. This outbound is the request echo; the seam
	// enriches it (or delivers it as the empty-bootstrap refusal).
	return []Outbound{k.grantOutbound(d, req)}, nil
}

// applyAgentEnrol validates the enrolment act and echoes it for the seam that
// actually opens the grid.
//
// The kernel keeps NOTHING here, and that is the design rather than an
// omission. Enrolment is not lifecycle state: it may not open, complete or
// alter an execution attempt (ADR-0024 decision 1), and a kernel that held it
// would be a second place where "is this pane being watched" is answered. The
// kernel's job is the one thing only it can do — say that this frame really
// came from this domain in this epoch — after which the fact belongs to
// whoever owns grids, which is not this package and cannot be, since the
// kernel is a pure model with no transport and no pane.
func (k *Kernel) applyAgentEnrol(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	req := env.Event.AgentEnrol
	if req.RequestID == "" || !requestIDRe.MatchString(string(req.RequestID)) {
		return nil, ErrRequestIDShape
	}
	if !agentNameRe.MatchString(req.Agent) {
		return nil, ErrBadRequest
	}
	if req.LaunchTicket != "" && !launchTicketRe.MatchString(req.LaunchTicket) {
		return nil, ErrBadRequest
	}
	if req.Cols <= 0 || req.Rows <= 0 || req.Cols > maxPaneDimension || req.Rows > maxPaneDimension {
		return nil, ErrBadRequest
	}
	return []Outbound{k.outbound(d, Event{
		Kind:          KindAgentEnrolled,
		AgentEnrolled: &AgentEnrolled{RequestID: req.RequestID, Agent: req.Agent},
	})}, nil
}

// applyAgentLaunchResolve authenticates a request to resolve a launch name.
// The kernel echoes only the request identity; the publisher supplies the
// server-owned record-applicability classification, optional snapshot payload
// and ticket afterward.
func (k *Kernel) applyAgentLaunchResolve(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	req := env.Event.AgentLaunchResolve
	if req.RequestID == "" || !requestIDRe.MatchString(string(req.RequestID)) {
		return nil, ErrRequestIDShape
	}
	if !agentNameRe.MatchString(req.Agent) {
		return nil, ErrBadRequest
	}
	return []Outbound{k.outbound(d, Event{
		Kind: KindAgentLaunchResolved,
		AgentLaunchResolved: &AgentLaunchResolved{
			RequestID: req.RequestID,
			Agent:     req.Agent,
		},
	})}, nil
}

// applyAgentLaunchCancel is an authenticated best-effort ticket discard. It
// moves no lifecycle state and needs no reply: any ticket that is already gone
// is indistinguishable from one successfully cancelled.
func (k *Kernel) applyAgentLaunchCancel(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	if !agentNameRe.MatchString(env.Event.AgentLaunchCancel.Agent) || !launchTicketRe.MatchString(env.Event.AgentLaunchCancel.Ticket) {
		return nil, ErrBadRequest
	}
	return nil, nil
}

// applyAgentWithdraw closes the caller's end of the interval. It is answered
// rather than silently absorbed: an interval whose close is fire-and-forget is
// an interval with one end, which is the shape AGENTS.md names.
func (k *Kernel) applyAgentWithdraw(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if err := k.requireActive(d, ls); err != nil {
		return nil, err
	}
	req := env.Event.AgentWithdraw
	if req.RequestID == "" || !requestIDRe.MatchString(string(req.RequestID)) {
		return nil, ErrRequestIDShape
	}
	return []Outbound{k.outbound(d, Event{
		Kind:           KindAgentWithdrawn,
		AgentWithdrawn: &AgentWithdrawn{RequestID: req.RequestID},
	})}, nil
}

// outbound addresses one kernel→shell envelope to the domain that asked, by
// the tuple the adapter routes by: lane, domain and epoch. It is the ONE
// place that builds an outbound envelope, so that what follows is decided
// once rather than four times.
//
// # The outbound direction carries no capability, deliberately
//
// It used to carry it on every frame, and that undid what the capability is
// for (nocx-aqz7o). ADR-0024 makes the per-epoch capability mandatory rather
// than belt-and-braces for one named actor: a DESCENDANT of the shell, which
// inherits the lifecycle descriptor because bash's redirection is not
// close-on-exec and exec.Cmd.ExtraFiles clears FD_CLOEXEC. The transport
// stops whatever can only write to the terminal; the capability was supposed
// to stop that descendant. Writing the capability back onto the same
// descriptor, in cleartext, on the very first frame of the handshake, handed
// it to the actor it exists to exclude — a passive read, needing no ptrace
// and no /proc, by exactly the actor the ADR names and does not exclude.
//
// Nothing needed it. The kernel is the only sender on this direction; the
// shell already holds the capability it was given at bootstrap, so an echo
// authenticates nobody to anybody. Its one production reader was the accept
// check in the integration scripts, which used it as an "is this frame
// mine" test — and could not have been authenticating the peer, because the
// shell's own hello carries the capability to that peer one frame earlier.
// The scripts now make that test on the domain and epoch, which are the
// non-secret halves of the same tuple and are already in the shell's
// environment.
//
// What this does NOT close: a domain_grant's bootstrap payload is the child
// shell's rcfile text, and for a local nested environment that text contains
// the CHILD's capability. It rides this same descriptor, and it is inherent
// to the design — the parent has to receive something to hand its child.
// That is a separate exposure with a separate answer, and it is not this one.
func (k *Kernel) outbound(d *Domain, evt Event) Outbound {
	return Outbound{
		Transport: d.Transport,
		Envelope: Envelope{
			Version: ProtocolVersion, Lane: d.Lane, Domain: d.ID,
			Epoch: d.Epoch,
			Event: evt,
		},
	}
}

func (k *Kernel) grantOutbound(d *Domain, req *DomainRequest) Outbound {
	return k.outbound(d, Event{Kind: KindDomainGrant, DomainGrant: &DomainGrant{
		RequestID: req.RequestID,
		Env:       req.Env,
		Host:      req.Host,
		User:      req.User,
		Port:      req.Port,
		Opts:      req.Opts,
	}})
}

func (k *Kernel) applySnapshot(d *Domain, ls *laneState, env Envelope) ([]Outbound, error) {
	if d.State != DomainDesynchronized {
		return nil, ErrSnapshotUnexpected
	}
	s := env.Event.Snapshot
	if d.refreshRequest == nil || *d.refreshRequest != s.RequestID {
		return nil, ErrSnapshotMismatch
	}
	if s.NextSequence <= env.Sequence {
		return nil, ErrSnapshotSequence
	}
	if s.ActiveAttemptID != nil && s.LastCompleted != nil && *s.ActiveAttemptID == s.LastCompleted.AttemptID {
		return nil, ErrSnapshotConflict
	}
	// Resolution phase: map the shell-named ids to THIS domain's attempts —
	// exact id first (a shell-originated attempt's id IS the kernel's
	// record), then the per-attempt alias recorded from an authenticated
	// start. A snapshot may name an alias the kernel already learned, never
	// create one (constraint a), and aliases are per-domain: the alias scan
	// is scoped to this domain, so a child's or sibling's alias never
	// resolves here (constraint c).
	var active, completed *ExecutionAttempt
	var activeOwned, completedOwned bool
	if s.ActiveAttemptID != nil {
		active, activeOwned = k.resolveAttempt(d, *s.ActiveAttemptID)
	}
	if s.LastCompleted != nil {
		completed, completedOwned = k.resolveAttempt(d, s.LastCompleted.AttemptID)
	}
	// Validation phase: every reference in the snapshot must agree with the
	// kernel's records before anything mutates (decision 7: invalid events
	// mutate nothing). A named id that exists under a DIFFERENT domain is a
	// contradiction, not an unknown id — resolveAttempt's bool is the single
	// owner of that "does this attempt belong to the domain" question, and
	// both call sites consume it. An unknown active attempt is fine — it
	// will be created from the snapshot (its start was lost in the gap) —
	// and an unknown last-completed attempt is fine — there is nothing open
	// to reconcile against it.
	if active != nil {
		if !activeOwned {
			return nil, ErrSnapshotConflict
		}
		if active.State != AttemptOpen {
			return nil, ErrSnapshotConflict // shell claims running; we have it terminal
		}
	}
	if completed != nil && !completedOwned {
		return nil, ErrSnapshotConflict
	}
	// Apply phase: all validation passed, so every mutation below is final.
	if s.ActiveAttemptID != nil && active == nil {
		active = k.createAttempt(d, *s.ActiveAttemptID, OriginShell, true, "", "", "", k.now())
	}
	if s.LastCompleted != nil && completed != nil && completed.State == AttemptOpen {
		now := k.now()
		completed.State = AttemptCompleted
		completed.ExitCode = s.LastCompleted.ExitCode
		completed.CompletedAt = &now
	}
	// Already terminal: nothing to reconcile.
	for _, att := range k.attempts {
		if att.Domain == d.ID && att.State == AttemptOpen && att != active {
			att.State = AttemptUnknown // open, but the shell is not running it
		}
	}
	d.State = DomainEstablished
	d.refreshRequest = nil
	d.desyncBytes, d.desyncFrames = 0, 0
	if ls.top() == d.ID {
		if s.ActiveAttemptID != nil {
			k.setLifecycle(ls, LifecycleRunning, d.ID, active.ID)
		} else {
			k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
		}
	}
	return nil, nil
}

// resolveAttempt maps a shell-named attempt id to a kernel attempt of this
// domain: exact id first — a shell-originated attempt's id IS the kernel's
// record — then the per-attempt alias recorded from an authenticated start
// (constraint a: a snapshot may name an alias the kernel already learned,
// never create one). Aliases are per-domain (constraint c): the alias scan
// is scoped to this domain, so a child's or sibling's alias never resolves
// here. The bool reports whether the found attempt belongs to the domain: a
// named id that exists under a different domain is a contradiction for the
// caller, not an unknown id.
func (k *Kernel) resolveAttempt(d *Domain, id AttemptID) (*ExecutionAttempt, bool) {
	if att, ok := k.attempts[id]; ok {
		return att, att.Domain == d.ID
	}
	for _, att := range k.attempts {
		if att.Domain == d.ID && att.shellID == id {
			return att, true
		}
	}
	return nil, false
}

// --- helpers ---------------------------------------------------------------

// Outbound is one kernel-originated envelope awaiting delivery — accept or
// refresh_request, the only two kinds the kernel sends. It is addressed to
// the transport the domain is bound to; the caller delivers it with Deliver,
// owning the ordering (decision 9). The transport port itself stays private
// to the kernel; the caller never touches it.
type Outbound struct {
	Transport TransportID
	Envelope  Envelope
}

// Deliver sends one outbound envelope to its transport's port. The port is
// looked up under the lock and the send runs OUTSIDE it — the "send outside
// the kernel mutex" invariant the old internal flush preserved. An accept is
// refused unless the domain is still Established: an accept for a revoked,
// lost or never-helloed domain would let a shell suppress its prompt against
// a dead domain (decision 9). On a successful accept send the domain's
// acceptPending clears — the domain is live past ACCEPT (decision 3), and
// only then may lifecycle events be accepted. Send failures are best-effort
// (safe direction: the shell times out its handshake).
func (k *Kernel) Deliver(out Outbound) error {
	k.mu.Lock()
	port, ok := k.ports[out.Transport]
	var d *Domain
	if ok {
		d, _ = k.registry.Lookup(out.Envelope.Domain)
	}
	if out.Envelope.Event.Kind == KindAccept && (d == nil || d.State != DomainEstablished) {
		k.mu.Unlock()
		return ErrDomainNotLive
	}
	k.mu.Unlock()
	if !ok || port == nil {
		return ErrUnknownTransport
	}
	err := port.Send(out.Envelope)
	if err == nil && out.Envelope.Event.Kind == KindAccept && d != nil {
		k.mu.Lock()
		if d.State == DomainEstablished && d.acceptPending {
			d.acceptPending = false
		}
		k.mu.Unlock()
	}
	return err
}

func (k *Kernel) acceptOutbound(d *Domain) Outbound {
	return k.outbound(d, Event{Kind: KindAccept, Accept: &Accept{}})
}

func (k *Kernel) refreshOutbound(d *Domain, rid RequestID) Outbound {
	return k.outbound(d, Event{Kind: KindRefreshRequest, RefreshRequest: &RefreshRequest{RequestID: rid}})
}

// requireActive enforces that the domain is live, established (not
// desynchronized), the top of its lane stack, and past ACCEPT (decision 9:
// a domain whose accept was minted but never delivered is not live).
func (k *Kernel) requireActive(d *Domain, ls *laneState) error {
	switch d.State {
	case DomainEstablished:
		if d.acceptPending {
			return ErrDomainPending // not past accept (decision 3/9)
		}
		if ls.top() != d.ID {
			return ErrDomainNotTop
		}
		return nil
	case DomainDesynchronized:
		return ErrDomainDesynchronized
	case DomainSuspended:
		return ErrDomainInactive
	case DomainPending:
		return ErrDomainPending
	default:
		return ErrDomainNotLive
	}
}

func (k *Kernel) createAttempt(d *Domain, id AttemptID, origin AttemptOrigin, started bool, command, cwd, host string, at time.Time) *ExecutionAttempt {
	att := &ExecutionAttempt{
		ID: id, Domain: d.ID, Lane: d.Lane,
		Command: command, Cwd: cwd, Host: host,
		StartedAt: at, Origin: origin, Started: started, State: AttemptOpen,
	}
	k.attempts[id] = att
	return att
}

func (k *Kernel) openAttemptFor(domain DomainID) *ExecutionAttempt {
	for _, att := range k.attempts {
		if att.Domain == domain && att.State == AttemptOpen {
			return att
		}
	}
	return nil
}

func (k *Kernel) unknownOpenAttempts(domain DomainID) {
	for _, att := range k.attempts {
		if att.Domain == domain && att.State == AttemptOpen {
			att.State = AttemptUnknown
		}
	}
}

func (k *Kernel) removeFromStack(ls *laneState, id DomainID) {
	for i, cur := range ls.stack {
		if cur == id {
			ls.stack = append(ls.stack[:i], ls.stack[i+1:]...)
			return
		}
	}
}

func (k *Kernel) revoke(d *Domain, ls *laneState) {
	d.State = DomainClosed
	d.refreshRequest = nil
	k.unknownOpenAttempts(d.ID)
	k.removeFromStack(ls, d.ID)
	k.setLifecycle(ls, LifecycleNative, "", "")
}

func (k *Kernel) checkDesyncBudget(d *Domain, ls *laneState) {
	if d.desyncBytes > k.budgets.ScanBytes ||
		d.desyncFrames > k.budgets.ScanFrames ||
		k.now().Sub(d.desyncSince) >= k.budgets.ScanDuration {
		k.revoke(d, ls)
	}
}

func (k *Kernel) getLane(lane LaneID) *laneState {
	if ls, ok := k.lanes[lane]; ok {
		return ls
	}
	ls := &laneState{lane: lane, lifecycle: LifecycleNative}
	k.lanes[lane] = ls
	return ls
}

func (k *Kernel) setLifecycle(ls *laneState, st LifecycleState, d DomainID, att AttemptID) {
	ls.commandInput = nil
	ls.promptConfirmed = false
	ls.lifecycle = st
	ls.lifecycleDomain = d
	ls.lifecycleAttempt = att
	if st == LifecycleNative {
		// THE RECOVERY FENCE'S AUTHORITY INTERVAL CLOSES HERE, and it is a
		// different interval from its confidentiality (carrier design §5.3).
		//
		// Authority opens once the bootstrap has succeeded and the backend
		// has registered the fence for a domain generation, and closes at
		// the FIRST of: the fence being sent once on channel loss and
		// acknowledged, teardown with no recovery needed, or a generation
		// replacement. Every one of those three ends with the lane back at
		// Native — RecoverLane completing the composite ACK, a clean
		// domain_closed, a revoke — which is why the close lives here
		// rather than in three call sites that would drift apart.
		//
		// The third event, a generation replacement, closes it from the
		// other direction: RequestDomain overwrites the nonce, so a late
		// ack from the previous episode can no longer match.
		//
		// The lane keeps the expected value until then and must: it is what
		// validates the acknowledgement, and dropping it at the moment the
		// fence goes out would leave nothing to check the answer against.
		//
		// Closing authority is NOT closing confidentiality, and conflating
		// them would promise more than we can hold. The domain's own record
		// still carries its fence, and the shell's copy is a variable in a
		// process on another host that we may no longer be able to address.
		// This clears one backend copy — the one whose PURPOSE has ended —
		// and claims nothing about the others.
		ls.recoveryNonce = FenceNonce{}
		ls.recoveryEpisodeID = ""
		ls.recoverySighted = false
	}
}

func (k *Kernel) overHandshakeBudget(ls *laneState) bool {
	if ls == nil {
		return false
	}
	now := k.now()
	keep := ls.helloFailures[:0]
	for _, t := range ls.helloFailures {
		if now.Sub(t) < k.budgets.HandshakeWindow {
			keep = append(keep, t)
		}
	}
	ls.helloFailures = keep
	return len(keep) >= k.budgets.HandshakeFailures
}

// randomFence mints the per-domain one-shot recovery fence: 32 random bytes,
// distinct from the capability, handed to the shell in the bootstrap while
// the channel is alive. Never reused: a fresh domain is a fresh nonce.
//
// A failed read is an error here too, and not because a zero fence is
// dangerous the way a zero capability is — the read model treats zero as "no
// recovery nonce" and disables the promise, which is the safe direction. It
// is an error because the fence and the capability come from the same source
// in the same breath: if this read failed, that one did, and one rule for
// "the machine has no randomness" is easier to hold than two (nocx-s16k8).
func (k *Kernel) randomFence() (FenceNonce, error) {
	var f FenceNonce
	if _, err := io.ReadFull(k.rand, f[:]); err != nil {
		return FenceNonce{}, fmt.Errorf("%w: recovery fence: %v", ErrNoRandomness, err)
	}
	return f, nil
}

// recordAuthFailure charges one failed handshake to the lane (decision 3's
// rate limit). Unknown lanes are skipped: garbage lane ids are the adapter's
// connection-level concern.
func (k *Kernel) recordAuthFailure(lane LaneID) {
	if ls, ok := k.lanes[lane]; ok {
		ls.helloFailures = append(ls.helloFailures, k.now())
	}
}

// randomHex mints an IDENTIFIER — a domain id, a refresh request id, an
// attempt id. None of these is an authenticator, so a zero value does not let
// anybody in. It does something else that is still a defect: every id becomes
// the SAME id, and every place that tells two things apart by id — the
// attempt registry, the refresh request the shell echoes back, the domain a
// frame names — stops telling them apart. That is the capability's failure
// mode one layer down, so it gets the capability's answer (nocx-s16k8).
func (k *Kernel) randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(k.rand, b); err != nil {
		return "", fmt.Errorf("%w: identifier: %v", ErrNoRandomness, err)
	}
	return hex.EncodeToString(b), nil
}

// randomCapability mints the per-epoch bearer. A failed random read is an
// ERROR and no capability is returned (nocx-s16k8).
//
// It used to be tolerated, leaving a zero capability, on the argument that
// the caller has no useful answer to "the machine has no randomness". But a
// zero capability is not a degraded authenticator, it is an authenticator
// every candidate can produce: the check is an equality against the expected
// value, and two zero values compare equal. ingestLocked refusing a zero
// capability closed that hole and still does — but a domain minted from a
// failed read was still registered, still offered to a shell, and still
// waiting for a handshake that could never authenticate. Failing here is
// what makes the failure a refusal instead of a session that hangs.
func (k *Kernel) randomCapability() (Capability, error) {
	var c Capability
	if _, err := io.ReadFull(k.rand, c[:]); err != nil {
		return Capability{}, fmt.Errorf("%w: per-epoch capability: %v", ErrNoRandomness, err)
	}
	return c, nil
}

func (k *Kernel) newAttemptID() (AttemptID, error) {
	h, err := k.randomHex(8)
	if err != nil {
		return "", err
	}
	return AttemptID("att-" + h), nil
}

// AdoptDomain installs a domain this kernel did not mint: the shell on the
// far side of a helper-owned session is still speaking, still holds the
// capability and epoch it was given at spawn, and has no idea that the
// coordinator it was talking to was replaced (nocx-k6p18.31).
//
// # This is not a Lost domain being revived, and the distinction is the whole
// # of the authority argument
//
// §12 says a Lost domain stays Lost and any future integration is a fresh
// epoch. That rule is about a kernel that WATCHED a transport die and revoked
// authority: it exists so that the renderer, having fallen back to a native
// prompt, can never be told the old authority is good again. Nothing of the
// sort happened here. The shell's end of the lifecycle channel is a
// socketpair descriptor handed over at spawn, and the HELPER holds the parent
// end — so when the coordinator process went away, the domain did not die,
// the registry that could address it did. Adoption re-establishes the
// coordinator↔helper leg and nothing else; the shell notices nothing, because
// there is nothing for it to notice.
//
// # What still stops a stale or hostile writer
//
// Exactly what stopped it before, unchanged: the per-frame bearer. Ingest
// authenticates domain, transport, epoch and capability before it consults
// any state, and adoption alters none of that — a descendant of the shell
// that inherited the descriptor cannot produce the capability, because the
// only place it could have READ one is the channel itself and the outbound
// direction no longer writes it there (see outbound; it did until
// nocx-aqz7o, and while it did this sentence was false). A frame from any
// OTHER domain still names an id this kernel does not hold.
// What adoption adds is one more holder of the capability: the replacing
// coordinator, which is the same trust class that minted it in the first
// place and which already owns the session's keyboard and its whole output
// stream. The one new exposure adoption WOULD create is replay of the
// helper's retained lifecycle window, and it is closed where the window is
// read rather than here: the re-attachment resumes at the cursor the
// previous coordinator stored of the last frame it applied (ADR-0077,
// superseding ADR-0024's resume at the head), so no frame it already
// applied is ever re-delivered.
//
// The domain is installed Established. Before the stream resumes, the
// caller can restore a running attempt proven at the durable replay cursor.
func (k *Kernel) AdoptDomain(lane LaneID, id DomainID, epoch uint64, capability Capability, recovery FenceNonce, t TransportID) (DomainHandle, error) {
	return k.AdoptDomainWithEpisode(lane, id, epoch, capability, recovery, "", t)
}

// AdoptDomainWithEpisode preserves the helper runtime's private recovery
// expectation across coordinator replacement.
func (k *Kernel) AdoptDomainWithEpisode(lane LaneID, id DomainID, epoch uint64, capability Capability, recovery FenceNonce, episodeID string, t TransportID) (DomainHandle, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.ports[t]; !ok {
		return DomainHandle{}, ErrUnknownTransport
	}
	// A zero capability authenticates thirty-two zero bytes, which is the
	// same trap ingest's own zero test guards; refused here so no such
	// domain is ever registered.
	if lane == "" || id == "" || epoch == 0 || capability == (Capability{}) {
		return DomainHandle{}, ErrInvalidArgument
	}
	existing, exists := k.registry.Lookup(id)
	if exists && (existing.State != DomainLost ||
		existing.Lane != lane ||
		existing.Epoch != epoch ||
		existing.capability != capability ||
		existing.recovery != recovery) {
		return DomainHandle{}, ErrDomainExists
	}
	ls := k.getLane(lane)
	if ls.top() != "" {
		return DomainHandle{}, ErrLaneBusy
	}
	if episodeID == "" {
		episodeRandom, err := k.randomHex(16)
		if err != nil {
			return DomainHandle{}, err
		}
		episodeID = "rec-" + episodeRandom
	} else if !recoveryEpisodeIDValid(episodeID) {
		return DomainHandle{}, ErrInvalidArgument
	}
	var d *Domain
	if exists {
		// Same-process re-attachment of a domain whose transport was lost
		// (nocx-oalo1.7.2): rebind the lost record onto the new transport so
		// the re-attached shell keeps producing blocks instead of degrading.
		d = existing
		k.registry.RebindTransport(d, t)
		d.State = DomainEstablished
		d.recoveryEpisodeID = episodeID
		d.adopted = true
		d.desyncBytes = 0
		d.desyncFrames = 0
		d.refreshRequest = nil
	} else {
		d = &Domain{
			ID:                id,
			Epoch:             epoch,
			Lane:              lane,
			Transport:         t,
			State:             DomainEstablished,
			capability:        capability,
			recovery:          recovery,
			recoveryEpisodeID: episodeID,
			adopted:           true,
		}
		k.registry.Register(d)
	}
	// The adopted epoch came from another process's counter. Lifting ours
	// past it keeps `nextEpoch` the monotonic, never-reused value decision 8
	// asks for across the two processes, not merely within this one.
	k.registry.adoptEpoch(epoch)
	ls.recoveryNonce = recovery
	ls.recoveryEpisodeID = episodeID
	ls.recoverySighted = false
	ls.stack = append(ls.stack, d.ID)
	k.setLifecycle(ls, LifecyclePromptReady, d.ID, "")
	return DomainHandle{Domain: d.ID, Epoch: d.Epoch, Capability: d.capability, Recovery: d.recovery, RecoveryEpisodeID: d.recoveryEpisodeID}, nil
}

// RestoreRunningAttempt restores the open attempt of an adopted domain before
// retained lifecycle frames are applied. The original start remains behind
// the cursor. Only the shell's own events can settle the attempt.
func (k *Kernel) RestoreRunningAttempt(lane LaneID, saved RunningAttempt) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	ls := k.lanes[lane]
	if ls == nil || ls.lifecycle != LifecyclePromptReady {
		return ErrNotPromptReady
	}
	d, ok := k.registry.Lookup(ls.top())
	if !ok || !d.adopted || k.requireActive(d, ls) != nil {
		return ErrDomainNotLive
	}
	// Shipped shell hooks mint s-<domain>-<counter>. A retained start from
	// a nested domain in the same session cannot open an attempt on this one.
	if saved.ID == "" || !strings.HasPrefix(string(saved.ShellID), "s-"+string(d.ID)+"-") {
		return ErrAttemptDomainMismatch
	}
	if _, exists := k.attempts[saved.ID]; exists {
		return ErrAttemptIDExists
	}
	origin := OriginShell
	if saved.ID != saved.ShellID {
		origin = OriginApp
	}
	att := k.createAttempt(d, saved.ID, origin, true, saved.Command, saved.Cwd, "", saved.StartedAt)
	att.shellID = saved.ShellID
	att.domainEpoch = d.Epoch
	k.setLifecycle(ls, LifecycleRunning, d.ID, att.ID)
	return nil
}

func recoveryEpisodeIDValid(id string) bool {
	if len(id) != 36 || id[:4] != "rec-" {
		return false
	}
	for _, c := range id[4:] {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
