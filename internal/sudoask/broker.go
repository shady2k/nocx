package sudoask

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Reason says why a ticket or a prompt ended. It is a closed vocabulary that
// reaches the agent and the card, so it carries no password, no host text and
// no error string from the OS.
type Reason string

const (
	// ReasonDone: the command finished and its owner closed the ticket.
	ReasonDone Reason = "done"
	// ReasonCancelled: the person pressed Cancel on the card.
	ReasonCancelled Reason = "cancelled"
	// ReasonStopped: Stop reached the attempt.
	ReasonStopped Reason = "stopped"
	// ReasonDisconnected: the renderer that held the card, or the link to the
	// host, was lost. Nobody is left to answer.
	ReasonDisconnected Reason = "disconnected"
	// ReasonShutdown: the broker itself ended (restart, generation change).
	ReasonShutdown Reason = "shutdown"
	// ReasonExpired: the protected launcher did not claim its arguments.
	ReasonExpired Reason = "expired"
	// ReasonDelivered closes a PROMPT, never a ticket: the secret went to
	// sudo and the card has nothing left to show.
	ReasonDelivered Reason = "delivered"
	// ReasonAskpassGone closes a PROMPT whose askpass process went away
	// before an answer came (sudo timed out, or was killed).
	ReasonAskpassGone Reason = "askpass-gone"
)

// Timeouts that bound what a peer can hold, never what a person can take: the
// wait for a human answer has no timer here, because the run's own deadline
// (the lease, or the broker's) is the only upper bound and a second one would
// be a second owner of "how long a run may take".
const (
	helloTimeout   = 3 * time.Second
	deliverTimeout = 3 * time.Second
)

// MaxPromptsPerTicket bounds how many times sudo may ask while one command
// runs. sudo's own default is three tries; the cap is above that and exists so
// a wrapper looping on askpass cannot become an endless stream of cards.
const MaxPromptsPerTicket = 5

// Plan is what the server knows about the command BEFORE it runs, and the only
// source of what a card says: nothing in it comes from sudo's prompt, a
// window title or the terminal.
type Plan struct {
	// Attempt is the server-minted identity of the command's attempt (AD-7).
	// Revoke addresses a ticket by it, so Stop and the ticket cannot disagree
	// about which command is meant.
	Attempt string
	Session string
	// Responder names the ONE renderer connection that may answer. Not a
	// broadcast: a second tab, or an answer replayed from elsewhere, is
	// refused (ErrWrongResponder).
	Responder string
	// Host, Account and Command are the confirmed facts the card shows.
	Host    string
	Account string
	Command string
	// Arguments are the literal argv authorized by the current run. An
	// empty slice creates an askpass-only ticket for a caller that already
	// owns the launch. A protected terminal submission sets both fields.
	Arguments       []string
	AuthorizeLaunch func(pid int, revoked <-chan struct{}) bool
	// AuthorizePrompt verifies the caller of an askpass-only ticket.
	AuthorizePrompt func(pid int, revoked <-chan struct{}) bool
	ObservePrompt   func(waiting bool)
	// LaunchDeadline bounds the interval before the launcher claims argv.
	// OnLaunchAbandoned runs once if the deadline or a disconnect revoked
	// an unclaimed launcher. The broker has removed the endpoints first.
	LaunchDeadline    time.Time
	OnLaunchAbandoned func()
	// Presenter optionally answers on the authenticated carrier that owns
	// this ticket. The local broker uses Config.Presenter.
	Presenter Presenter
}

// Prompt is one request for the password. A repeat prompt from the same sudo
// is a new Prompt with a new RequestID; an answer never carries over.
type Prompt struct {
	RequestID string
	Plan      Plan
	// Number counts this ticket's prompts from 1.
	Number int
	// PeerPID is the kernel identity of a checked askpass caller. It is zero
	// for unbound prompts and is never rendered or sent to the coordinator.
	PeerPID int
}

// Presenter shows and closes the card. It is the transport's seam: the
// production implementation addresses ONE connection (Plan.Responder), does
// not broadcast, and must not block on a slow client — the broker calls it
// from the prompt's own goroutine, never under its lock, but a stuck
// Presenter still holds that prompt's turn. Close follows a successful Present for the
// same RequestID, exactly once.
type Presenter interface {
	Present(Prompt) error
	Close(requestID, responder string, reason Reason)
}

// PeerCredentials answers which uid is on the other end of a connection. It is
// the shape coordinator.PeerCredentials already has, restated here so this
// package does not import the coordinator; coordinator.SystemPeerCredentials
// satisfies it, and a test substitutes a refusal an unprivileged run cannot
// otherwise produce.
type PeerCredentials interface {
	PeerUID(conn *net.UnixConn) (uint32, error)
}

// Config wires a Broker.
type Config struct {
	// Dir holds every ticket's socket and entry point. It must exist, be
	// owned by UID, be a real directory (not a symlink) and be mode 0700.
	Dir string
	// UID is the user this broker serves and the only uid it accepts.
	UID uint32
	// Exe is the program every entry point resolves to — the helper
	// generation that implements the askpass side of this wire.
	Exe string

	Peers     PeerCredentials
	Presenter Presenter
	// DirOwner answers who owns a path (without following a symlink). It is
	// a field for the same reason Peers is.
	DirOwner func(path string) (uint32, error)
}

// Errors the renderer-facing and run-facing calls return.
var (
	ErrUnknownRequest = errors.New("sudoask: no such password request")
	ErrWrongResponder = errors.New("sudoask: this connection did not receive the run")
	ErrNotPending     = errors.New("sudoask: the request is no longer waiting for an answer")
	ErrBrokerClosed   = errors.New("sudoask: the broker is closed")
	ErrUnsafeDir      = errors.New("sudoask: the ticket directory is not private to the user")
	ErrPathTooLong    = errors.New("sudoask: the ticket socket path is too long for a unix socket")
)

// Broker owns every live ticket on this host.
type Broker struct {
	cfg Config

	mu      sync.Mutex
	closed  bool
	tickets map[string]*Ticket
	reqs    map[string]*request
}

// New checks the directory and returns a Broker. The directory is checked
// once here and again by every askpass client before it connects: the second
// check is the one that stops a squatter, so it cannot be skipped by trusting
// this one.
func New(cfg Config) (*Broker, error) {
	if cfg.Peers == nil || cfg.Exe == "" || cfg.Dir == "" {
		return nil, errors.New("sudoask: Dir, Exe and Peers are required")
	}
	if cfg.DirOwner == nil {
		cfg.DirOwner = ownerUID
	}
	if err := checkPrivateDir(cfg.Dir, cfg.UID, cfg.DirOwner); err != nil {
		return nil, err
	}
	return &Broker{cfg: cfg, tickets: map[string]*Ticket{}, reqs: map[string]*request{}}, nil
}

// checkPrivateDir is the directory rule both ends apply: a real directory,
// owned by the user, and closed to everyone else.
func checkPrivateDir(dir string, uid uint32, owner func(string) (uint32, error)) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnsafeDir, err)
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: not a directory", ErrUnsafeDir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: mode %o", ErrUnsafeDir, fi.Mode().Perm())
	}
	got, err := owner(dir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnsafeDir, err)
	}
	if got != uid {
		return fmt.Errorf("%w: owned by another uid", ErrUnsafeDir)
	}
	return nil
}

// Outcome is what the ticket's owner learns when it ends.
type Outcome struct {
	// Reason is why the ticket ended, empty while it is live.
	Reason Reason
	// Prompts counts the prompts sudo raised, Delivered those answered with a
	// password. Delivered == 0 with Prompts > 0 and ReasonCancelled is the
	// agent's "the person declined sudo" fact.
	Prompts   int
	Delivered int
}

// Ticket is one command's channel. Its AskpassPath is what the launcher puts
// in SUDO_ASKPASS; nothing else about it is secret, and nothing about it is a
// bearer: a connection must also be the right uid and reach a live prompt.
type Ticket struct {
	presenter       Presenter
	authorizePrompt func(int, <-chan struct{}) bool
	ID              string
	AskpassPath     string
	LaunchPath      string

	b             *Broker
	plan          Plan
	ln            *net.UnixListener
	sock          string
	link          string
	observePrompt func(bool)
	launch        *launchPlan
	launchTimer   *time.Timer
	onUnclaimed   func()
	launched      bool
	revoked       bool
	reason        Reason
	prompts       int
	released      int
	pending       *request
	done          chan struct{}
}

// Done is closed when the ticket is revoked or closed.
func (t *Ticket) Done() <-chan struct{} { return t.done }

// Outcome is a snapshot of the ticket's facts.
func (t *Ticket) Outcome() Outcome {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	return t.outcomeLocked()
}

func (t *Ticket) outcomeLocked() Outcome {
	return Outcome{Reason: t.reason, Prompts: t.prompts, Delivered: t.released}
}

// Close ends the ticket because its command ended. Idempotent.
func (t *Ticket) Close() Outcome { return t.b.revokeTicket(t, ReasonDone).Outcome }

type reqState int

const (
	reqPending reqState = iota
	reqDelivering
	reqEnded
)

type request struct {
	id     string
	t      *Ticket
	conn   *net.UnixConn
	state  reqState
	secret chan []byte   // buffered 1: the one answer
	ended  chan Reason   // buffered 1: revocation, delivered to the prompt's goroutine
	gone   chan struct{} // closed when the askpass side hangs up
}

// Open prepares a ticket for a command about to run. After Open returns the
// socket accepts; nothing is presented until sudo actually asks.
func (b *Broker) Open(plan Plan) (*Ticket, error) {
	if plan.Attempt == "" || plan.Responder == "" {
		return nil, errors.New("sudoask: a plan names its attempt and the connection that may answer")
	}
	presenter := plan.Presenter
	if presenter == nil {
		presenter = b.cfg.Presenter
	}
	if presenter == nil {
		return nil, errors.New("sudoask: a ticket requires a presenter")
	}
	plan.Presenter = nil
	authorizePrompt := plan.AuthorizePrompt
	plan.AuthorizePrompt = nil
	if authorizePrompt != nil {
		if _, ok := b.cfg.Peers.(launchPeer); !ok {
			return nil, errors.New("sudoask: prompt authorization requires kernel process identity")
		}
	}
	launch, err := prepareLaunch(plan, b.cfg.Peers)
	if err != nil {
		return nil, err
	}
	plan.Arguments = nil
	plan.AuthorizeLaunch = nil
	observePrompt := plan.ObservePrompt
	plan.ObservePrompt = nil
	launchDeadline, onLaunchAbandoned := plan.LaunchDeadline, plan.OnLaunchAbandoned
	plan.LaunchDeadline, plan.OnLaunchAbandoned = time.Time{}, nil
	id, err := NewRequestID()
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(b.cfg.Dir, id+socketSuffix)
	link := filepath.Join(b.cfg.Dir, askpassPrefix+id)
	if len(sock) >= maxSocketPath {
		return nil, ErrPathTooLong
	}
	// The directory is the boundary; re-check it at the moment it matters.
	if dirErr := checkPrivateDir(b.cfg.Dir, b.cfg.UID, b.cfg.DirOwner); dirErr != nil {
		return nil, dirErr
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("sudoask: listen: %w", err)
	}
	ln.SetUnlinkOnClose(true)
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("sudoask: socket mode: %w", err)
	}
	if err := os.Symlink(b.cfg.Exe, link); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("sudoask: entry point: %w", err)
	}
	t := &Ticket{ID: id, AskpassPath: link, b: b, plan: plan, presenter: presenter, authorizePrompt: authorizePrompt, ln: ln, sock: sock, link: link, launch: launch, observePrompt: observePrompt, done: make(chan struct{})}
	if launch != nil {
		t.LaunchPath = filepath.Join(b.cfg.Dir, launcherPrefix+id)
		if err := os.Symlink(b.cfg.Exe, t.LaunchPath); err != nil {
			// The launcher link was never ours if Symlink failed.
			t.LaunchPath = ""
			t.removeEndpoints()
			return nil, fmt.Errorf("sudoask: launcher entry point: %w", err)
		}
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		t.removeEndpoints()
		return nil, ErrBrokerClosed
	}
	b.tickets[id] = t
	if launch != nil {
		t.onUnclaimed = onLaunchAbandoned
	}
	if !launchDeadline.IsZero() {
		if launch != nil {
			launch.deadline = launchDeadline
		}
		t.launchTimer = time.AfterFunc(time.Until(launchDeadline), func() {
			b.expireLaunch(t)
		})
	}
	b.mu.Unlock()

	go b.accept(t)
	return t, nil
}

func (b *Broker) expireLaunch(t *Ticket) {
	b.mu.Lock()
	if t.revoked || t.launched || t.prompts != 0 {
		b.mu.Unlock()
		return
	}
	onExpired := t.onUnclaimed
	b.revokeTicketLocked(t, ReasonExpired)
	b.mu.Unlock()
	t.removeEndpoints()
	if onExpired != nil {
		onExpired()
	}
}

// accept serves a ticket's socket until it is revoked.
func (b *Broker) accept(t *Ticket) {
	for {
		c, err := t.ln.AcceptUnix()
		if err != nil {
			return // closed by revoke
		}
		go b.serve(t, c)
	}
}

// serve is one askpass connection from hello to its end. It is the only
// goroutine that touches the connection, so a late Resolve and a Revoke
// communicate with it through channels and never through the socket.
func (b *Broker) serve(t *Ticket, conn *net.UnixConn) {
	defer func() { _ = conn.Close() }()

	// 1. Who is it? The kernel's answer, before a byte of the hello is read.
	uid, err := b.cfg.Peers.PeerUID(conn)
	if err != nil || uid != b.cfg.UID {
		return
	}
	// 2. What does it want? One bounded line, one bounded wait.
	_ = conn.SetReadDeadline(time.Now().Add(helloTimeout))
	line, err := bufio.NewReaderSize(io.LimitReader(conn, maxHelloBytes), maxHelloBytes).ReadBytes('\n')
	if err != nil {
		return
	}
	var hello struct {
		V      int    `json:"v"`
		Plan   string `json:"plan"`
		Launch bool   `json:"launch,omitempty"`
	}
	if json.Unmarshal(line, &hello) != nil || hello.V != WireVersion || hello.Plan != t.ID {
		return
	}
	if hello.Launch {
		b.sendLaunch(t, conn)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	var pid int
	if t.authorizePrompt != nil {
		peer, ok := b.cfg.Peers.(launchPeer)
		if !ok {
			return
		}
		var peerErr error
		pid, peerErr = peer.PeerPID(conn)
		if peerErr != nil || pid <= 0 || !t.authorizePrompt(pid, t.Done()) {
			return
		}
	}

	// 3. May it be a prompt? One live prompt per ticket, a bounded number of
	// them, and never on a revoked ticket.
	reqID, err := NewRequestID()
	if err != nil {
		return
	}
	req := &request{
		id: reqID, t: t, conn: conn,
		secret: make(chan []byte, 1), ended: make(chan Reason, 1), gone: make(chan struct{}),
	}
	b.mu.Lock()
	if t.revoked || (t.launch != nil && !t.launched) || t.pending != nil || t.prompts >= MaxPromptsPerTicket {
		b.mu.Unlock()
		return
	}
	t.prompts++
	if t.launchTimer != nil {
		t.launchTimer.Stop()
	}
	number := t.prompts
	t.pending = req
	b.reqs[reqID] = req
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.reqs, reqID)
		b.mu.Unlock()
	}()

	// The askpass client sends nothing after hello, so any read result means
	// it hung up: that is how a killed or timed-out sudo is noticed.
	go func() {
		var one [1]byte
		_, _ = conn.Read(one[:])
		close(req.gone)
	}()

	if t.observePrompt != nil {
		t.observePrompt(true)
		defer t.observePrompt(false)
	}
	if err := t.presenter.Present(Prompt{RequestID: reqID, Plan: t.plan, Number: number, PeerPID: pid}); err != nil {
		b.revokeTicket(t, ReasonDisconnected)
		return
	}

	select {
	case secret := <-req.secret:
		b.deliver(req, secret)
	case why := <-req.ended:
		t.presenter.Close(reqID, t.plan.Responder, why)
	case <-req.gone:
		b.mu.Lock()
		if req.state == reqPending {
			req.state = reqEnded
			t.pending = nil
			b.mu.Unlock()
			t.presenter.Close(reqID, t.plan.Responder, ReasonAskpassGone)
			return
		}
		b.mu.Unlock()
		// An answer was already accepted (or the ticket revoked) for a
		// client that just left: the delivery fails honestly and closes
		// the card.
		select {
		case secret := <-req.secret:
			b.deliver(req, secret)
		case why := <-req.ended:
			t.presenter.Close(reqID, t.plan.Responder, why)
		}
	}
}

// deliver writes the one framed secret, wipes the copy, and closes the card.
// Delivery is the commit point: once a request is reqDelivering a revoke can
// no longer take the password back, and says so.
func (b *Broker) deliver(req *request, secret []byte) {
	_ = req.conn.SetWriteDeadline(time.Now().Add(deliverTimeout))
	frame := frameSecret(secret)
	_, werr := req.conn.Write(frame)
	zero(frame)
	zero(secret)

	b.mu.Lock()
	req.state = reqEnded
	if req.t.pending == req {
		req.t.pending = nil
	}
	if werr == nil {
		req.t.released++
	}
	b.mu.Unlock()
	why := ReasonDelivered
	if werr != nil {
		why = ReasonAskpassGone
	}
	req.t.presenter.Close(req.id, req.t.plan.Responder, why)
}

// Resolve is the renderer's answer to a card. submit=false is Cancel and
// revokes the whole ticket: nobody asked for a retry, and a second card for
// the same refusal would be a nag. A submit the channel will not carry (empty,
// too long, NUL/CR/LF) is refused and leaves the card open to correct.
// Resolve takes ownership of secret and wipes it.
func (b *Broker) Resolve(requestID, responder string, submit bool, secret []byte) error {
	defer zero(secret)
	b.mu.Lock()
	req, ok := b.reqs[requestID]
	if !ok {
		b.mu.Unlock()
		return ErrUnknownRequest
	}
	if req.t.plan.Responder != responder {
		b.mu.Unlock()
		return ErrWrongResponder
	}
	if req.state != reqPending || req.t.revoked {
		b.mu.Unlock()
		return ErrNotPending
	}
	if !submit {
		b.revokeTicketLocked(req.t, ReasonCancelled)
		b.mu.Unlock()
		req.t.removeEndpoints()
		return nil
	}
	if err := ValidateSecret(secret); err != nil {
		b.mu.Unlock()
		return err
	}
	req.state = reqDelivering
	own := make([]byte, len(secret))
	copy(own, secret)
	req.secret <- own
	b.mu.Unlock()
	return nil
}

// Revoked is what a revocation tells its caller.
type Revoked struct {
	Ticket  string
	Outcome Outcome
	// SecretReleased is true when a password had already gone to sudo, or was
	// committed to going: the one thing a revocation cannot take back. The
	// caller's Stop still ends the same attempt; this only says what the
	// card may claim.
	SecretReleased bool
}

// Revoke ends every live ticket of an attempt and returns what it found.
// Immediate: when it returns, no further password will be delivered for it.
func (b *Broker) Revoke(attempt string, reason Reason) []Revoked {
	return b.revokeMatching(reason, func(plan Plan) bool { return plan.Attempt == attempt })
}

// RevokeResponder ends every ticket whose answering connection was lost.
func (b *Broker) RevokeResponder(responder string, reason Reason) []Revoked {
	return b.revokeMatching(reason, func(plan Plan) bool { return plan.Responder == responder })
}

// RevokeAttachment ends tickets for the session a window just lost.
func (b *Broker) RevokeAttachment(session, responder string) {
	b.revokeMatching(ReasonDisconnected, func(plan Plan) bool {
		return plan.Session == session && plan.Responder == responder
	})
}

func (b *Broker) revokeMatching(reason Reason, matches func(Plan) bool) []Revoked {
	b.mu.Lock()
	var hit []*Ticket
	for _, t := range b.tickets {
		if matches(t.plan) {
			hit = append(hit, t)
		}
	}
	b.mu.Unlock()
	return b.revokeAll(hit, reason)
}

// Close ends the broker and every ticket with it.
func (b *Broker) Close() {
	b.mu.Lock()
	b.closed = true
	var all []*Ticket
	for _, t := range b.tickets {
		all = append(all, t)
	}
	b.mu.Unlock()
	b.revokeAll(all, ReasonShutdown)
}

func (b *Broker) revokeAll(ts []*Ticket, reason Reason) []Revoked {
	out := make([]Revoked, 0, len(ts))
	for _, t := range ts {
		out = append(out, b.revokeTicket(t, reason))
	}
	return out
}

// revokeTicket is THE one transition from live to ended, under the lock, so a
// concurrent Resolve and Revoke cannot both win. A prompt still waiting is
// told through its channel and closes its connection with no bytes; a prompt
// whose answer is already committed keeps going, and SecretReleased says so.
func (b *Broker) revokeTicket(t *Ticket, reason Reason) Revoked {
	b.mu.Lock()
	var onDisconnected func()
	if reason == ReasonDisconnected && !t.revoked && !t.launched {
		onDisconnected = t.onUnclaimed
	}
	r := b.revokeTicketLocked(t, reason)
	b.mu.Unlock()
	t.removeEndpoints()
	if onDisconnected != nil {
		// Lifecycle withdrawal runs outside the connection's close path.
		time.AfterFunc(0, onDisconnected)
	}
	return r
}

func (b *Broker) revokeTicketLocked(t *Ticket, reason Reason) Revoked {
	if t.revoked {
		return Revoked{
			Ticket: t.ID, Outcome: t.outcomeLocked(),
			SecretReleased: t.released > 0 || (t.pending != nil && t.pending.state == reqDelivering),
		}
	}
	t.revoked = true
	t.reason = reason
	t.onUnclaimed = nil
	if t.launchTimer != nil {
		t.launchTimer.Stop()
	}
	released := t.released > 0
	if req := t.pending; req != nil {
		switch req.state {
		case reqPending:
			req.state = reqEnded
			t.pending = nil
			req.ended <- reason
		case reqDelivering:
			released = true
		case reqEnded:
		}
	}
	delete(b.tickets, t.ID)
	close(t.done)
	return Revoked{Ticket: t.ID, Outcome: t.outcomeLocked(), SecretReleased: released}
}

func (t *Ticket) removeEndpoints() {
	_ = t.ln.Close() // unlinks the socket
	_ = os.Remove(t.link)
	if t.LaunchPath != "" {
		_ = os.Remove(t.LaunchPath)
	}
}
