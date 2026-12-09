package toolendpoint

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/coordinator"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/toolendpoint/panebind"
	"github.com/shady2k/nocx/internal/toolendpoint/turnbind"
	"github.com/shady2k/nocx/internal/workers"
)

const (
	toolSocketName    = "tool.sock"
	maxEnvelopeBytes  = 256 << 10
	requestReadWindow = 11 * time.Minute
)

var (
	errOversizedEnvelope  = errors.New("toolendpoint: request envelope exceeds the size bound")
	errIncompleteEnvelope = errors.New("toolendpoint: request did not end with a newline")
	// errUnpublishedAdmission is an authorizer returning a grant without
	// having published the admission through the callback it was handed. The
	// connection it describes is one no interval can close, so it is refused
	// rather than served.
	errUnpublishedAdmission = errors.New("toolendpoint: authorizer admitted a peer without publishing the admission")
	// errPaneRecordRequired is a connection on the helper's lane that did not
	// carry a pane record at all — a helper older than this build, or the pid
	// of one reused by something else. Either way it names no pane, and a
	// connection on that lane is never guessed at: guessing would be exactly
	// the "some enrolled session" answer the record exists to replace.
	errPaneRecordRequired = errors.New("toolendpoint: a connection on the helper's lane carried no pane record")
)

// paneRecordTimeout bounds the wait for a pane record before the connection is
// refused. It is a HANG LIMIT and not a deadline anything waits for: the helper
// writes the record before it pipes a single far byte, so the read has already
// returned by the time the file descriptor is readable at all. A peer that
// connects on this lane and then says nothing is not a helper mid-write, and it
// must not hold a serve goroutine open for the connection's whole life.
const paneRecordTimeout = 5 * time.Second

const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603
	rpcDomainError    = -32000
	rpcPeerRefused    = -32001
)

// ObservationKind names the endpoint event that the composition root may
// project onto a user-visible session fact.
type ObservationKind string

const (
	ObservationAdmitted  ObservationKind = "admitted"
	ObservationCatalogue ObservationKind = "catalogue"
	ObservationRefusal   ObservationKind = "refusal"
)

// Observation is what the endpoint saw on one launch's tool-surface path.
// SessionID is empty when a peer was refused before the authorizer could bind
// it to a session; an authorizer may implement PeerSessionResolver to provide
// that binding for refusal observations.
type Observation struct {
	SessionID string
	Kind      ObservationKind
	Reason    string
}

// Observer receives endpoint observations. The endpoint reports facts only;
// the composition root owns deadlines, deduplication and presentation.
type Observer interface {
	Observe(Observation)
}

// PeerSessionResolver optionally supplies the session a refused peer was
// attempting to reach. It is separate from Authorizer so existing authorizers
// remain valid and refusals stay fail-closed when no binding is available.
type PeerSessionResolver interface {
	SessionForPeer(Peer) (string, bool)
}

// Config is everything the endpoint needs, supplied by the composition root.
// A nil dependency is an error rather than a permissive default: an endpoint
// without an authorizer would turn same-uid membership into authority.
type Config struct {
	// Dir is the runtime directory shared with the coordinator discovery socket.
	Dir string
	// Peers reads kernel-stamped identity assertions from accepted connections.
	Peers coordinator.PeerCredentials
	// Owner checks ownership of Dir without following its final symlink.
	Owner coordinator.PathOwner
	// SelfUID is the uid that an accepted local peer must have before admission.
	SelfUID uint32
	// Auth binds an accepted peer to a session, grant and run context.
	Auth Authorizer
	// Lane answers whether an accepted peer is this machine's helper daemon —
	// the one process whose connections may name a pane (nocx-50w7p.16). The
	// composition root owns it because the answer is a comparison between the
	// process the coordinator dialed its helper as and the start time that pid
	// has now; the endpoint only asks.
	//
	// NIL MEANS NO LANE, and then NO connection may name a pane: a record
	// arriving anywhere else is not read, not honoured, and not a fallback the
	// endpoint invents. That is the fail-closed direction — a coordinator with
	// no helper admits no far agent, which is exactly today's behaviour.
	Lane func(Peer) bool
	// Dispatch runs the common worker declaration and executor pipeline.
	Dispatch assistant.ToolDispatcher
	// Observer receives admission, refusal and catalogue observations for the
	// composition root's session-level tool-surface monitor.
	Observer Observer
	// Logger receives lifecycle diagnostics and never receives request payloads.
	Logger *slog.Logger
}

// Endpoint owns the local worker JSON-RPC socket.
type Endpoint struct {
	cfg    Config
	socket string

	mu       sync.Mutex
	listener *net.UnixListener
	closed   bool
	conns    map[*net.UnixConn]struct{}
	// admitted is the same set keyed by the session each connection was
	// admitted for, carrying the EPOCH it was admitted under. ADR-0058 makes
	// the admission interval the unit of authority and names its closing
	// events; a connection outlives a single call, so the interval has to be
	// closable by session or a withdrawn answer keeps working until the socket
	// happens to end. The epoch is what makes the closing exact: a session can
	// hold two intervals with identical approval, and only the epoch says which
	// of them a live connection belongs to.
	admitted map[string]map[*net.UnixConn]*admission
	// retired is the highest epoch per pane whose interval has ENDED, and
	// it only ever moves forward. A publication naming an epoch at or below it
	// is refused: the interval that decided the admission is over, so a
	// connection arriving late from it must not be recorded. It is the one
	// piece of state that makes the publication and the retirement
	// linearizable — both take the lock below, so the two orders that exist
	// are "published then retired", which closes the connection, and "retired
	// then published", which refuses it.
	retired map[string]AdmissionEpoch
	wait    sync.WaitGroup
}

// admission stays registered until every accepted call and the authorizer's
// release have completed. All fields except done are protected by Endpoint.mu.
type admission struct {
	epoch    AdmissionEpoch
	pending  int
	stopping bool
	done     chan struct{}
	cancels  *requestCancels
}

// New validates the endpoint configuration and computes its socket path. It
// touches no filesystem; failures against the runtime directory happen in
// Start, after the caller is ready to handle them.
func New(cfg Config) (*Endpoint, error) {
	switch {
	case cfg.Dir == "":
		return nil, errors.New("toolendpoint: no runtime directory")
	case !filepath.IsAbs(cfg.Dir):
		return nil, fmt.Errorf("toolendpoint: runtime directory %q is not absolute", cfg.Dir)
	case cfg.Peers == nil:
		return nil, errors.New("toolendpoint: no peer credentials")
	case cfg.Owner == nil:
		return nil, errors.New("toolendpoint: no path owner")
	case isNilDependency(cfg.Auth):
		return nil, errors.New("toolendpoint: no authorizer")
	case isNilDependency(cfg.Dispatch):
		return nil, errors.New("toolendpoint: no worker dispatcher")
	// The catalogue is what lets a caller obey "an unreachable tool is not
	// offered": without it the endpoint can execute calls it cannot enumerate,
	// and a caller has to guess its own eligibility. Required at composition
	// rather than discovered on the first tools.catalogue, because a
	// capability found missing at call time is a soft degrade nobody sees —
	// the caller gets one refused method and goes on believing the surface is
	// whole.
	case !implementsCatalogue(cfg.Dispatch):
		return nil, errors.New("toolendpoint: dispatcher cannot enumerate what a grant admits")
	case cfg.Logger == nil:
		return nil, errors.New("toolendpoint: no logger")
	}
	endpoint := &Endpoint{
		cfg:      cfg,
		socket:   filepath.Join(cfg.Dir, toolSocketName),
		conns:    make(map[*net.UnixConn]struct{}),
		admitted: make(map[string]map[*net.UnixConn]*admission),
		retired:  make(map[string]AdmissionEpoch),
	}
	// An authorizer whose own authority can end while a connection is open
	// takes the endpoint's admissions here, at construction, rather than
	// through a second wiring step some composition root has to remember: the
	// endpoint and the authorizer are joined by this call in every build,
	// tests included.
	if binder, ok := cfg.Auth.(SessionAdmissionBinder); ok {
		binder.BindSessionAdmissions(endpoint)
	}
	return endpoint, nil
}

// SessionAdmissions is the endpoint's view of what it has admitted, handed to
// an authorizer that needs to end an interval early: the epoch of one session's
// authority, and the way to retire it.
type SessionAdmissions interface {
	// RetireAdmissions ends the authority an interval carried. Every live
	// connection admitted for the session under an epoch at or before epoch is
	// closed — which cancels the request contexts in flight on it — and every
	// later pane publication naming one of those epochs is refused. Turn
	// authorizers must hold their live-authority guard across publication and
	// mark it inactive before calling RetireAdmissions. It returns how
	// many connections it closed.
	//
	// It is idempotent in the sense that matters: retiring an epoch that was
	// already retired closes nothing and refuses everything it refused before.
	// A session's epochs only move forward, so a retirement is never undone
	// and a later interval is never caught by an earlier retirement.
	RetireAdmissions(session string, epoch AdmissionEpoch) int
}

// SessionAdmissionBinder is implemented by an Authorizer that owns authority
// which can be withdrawn mid-connection. toolendpoint binds at construction.
type SessionAdmissionBinder interface {
	BindSessionAdmissions(SessionAdmissions)
}

// AdmittedSessions names the sessions with a live admitted connection, in a
// stable order so a caller comparing them sees a set rather than a map walk.
func (e *Endpoint) AdmittedSessions() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	sessions := make([]string, 0, len(e.admitted))
	for session := range e.admitted {
		sessions = append(sessions, session)
	}
	sort.Strings(sessions)
	return sessions
}

// RetireAdmissions ends the authority of a session's interval. It is the
// closing event ADR-0058 names for a shared connection: the interval's grant is
// immutable, so ending the interval is the only way a withdrawal takes effect
// before the session itself ends.
//
// The epoch is what makes it exact rather than approximate. A session can hold
// two intervals the approval cannot tell apart — withdrawn and enrolled again —
// and a retirement that closed "whatever is live for this session" would take
// the new interval's connection with the old one's. Only the connections whose
// epoch has ENDED are closed here; the higher floor left behind is what refuses
// the late publication of a decision taken under the ended epoch.
func (e *Endpoint) RetireAdmissions(session string, epoch AdmissionEpoch) int {
	if session == "" || epoch == 0 {
		return 0
	}
	e.mu.Lock()
	// Turn authority guards publication until retirement has made it inactive.
	// Its unique scopes need no permanent endpoint tombstones; pane intervals do.
	if !strings.HasPrefix(session, TurnScope("")) && epoch > e.retired[session] {
		e.retired[session] = epoch
	}
	// The floor, not the argument, decides what is closed: an epoch retired
	// earlier has already been refused, and a connection stamped with it
	// cannot exist. Reading it back keeps the two in one place.
	floor := epoch
	if retired := e.retired[session]; retired > floor {
		floor = retired
	}
	var connections []*net.UnixConn
	for conn, admitted := range e.admitted[session] {
		if admitted.epoch <= floor {
			admitted.stopping = true
			connections = append(connections, conn)
		}
	}
	e.mu.Unlock()
	for _, conn := range connections {
		_ = conn.Close()
	}
	return len(connections)
}

// SettleAdmissions cancels calls at or before epoch, writes their answers,
// then closes connections and waits for authorizer releases. The authority owner must prevent new
// publications for this interval before calling it, as with RetireAdmissions.
func (e *Endpoint) SettleAdmissions(scope string, epoch AdmissionEpoch) {
	_ = e.SettleAdmissionsContext(context.Background(), scope, epoch)
}

// SettleAdmissionsContext cancels accepted work through the per-call path,
// drains its answers, then closes admission connections. A caller deadline does not reopen admissions or forget pending work.
func (e *Endpoint) SettleAdmissionsContext(ctx context.Context, scope string, epoch AdmissionEpoch) error {
	e.mu.Lock()
	if !strings.HasPrefix(scope, TurnScope("")) && epoch > e.retired[scope] {
		e.retired[scope] = epoch
	}
	var waiting []<-chan struct{}
	type stoppingAdmission struct {
		conn    *net.UnixConn
		cancels *requestCancels
	}
	var stopping []stoppingAdmission
	for conn, a := range e.admitted[scope] {
		if a.epoch <= epoch {
			a.stopping = true
			waiting = append(waiting, a.done)
			stopping = append(stopping, stoppingAdmission{conn, a.cancels})
		}
	}
	e.mu.Unlock()
	for _, a := range stopping {
		a.cancels.cancelAll()
		// End the read loop without closing the write side. Its deferred wait
		// keeps the socket alive until every accepted call has written its answer.
		_ = a.conn.CloseRead()
	}
	for _, done := range waiting {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// PendingAdmissions reports accepted calls, including calls waiting for an
// approval or still unwinding cancellation. Idle connections do not count.
func (e *Endpoint) PendingAdmissions(scope string, epoch AdmissionEpoch) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, a := range e.admitted[scope] {
		if a.epoch <= epoch && a.pending > 0 {
			return true
		}
	}
	return false
}

func (e *Endpoint) acceptRequest(scope string, conn *net.UnixConn) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.admitted[scope][conn]
	if e.closed || a == nil || a.stopping {
		return false
	}
	a.pending++
	return true
}

func (e *Endpoint) finishRequest(scope string, conn *net.UnixConn) {
	e.mu.Lock()
	e.admitted[scope][conn].pending--
	e.mu.Unlock()
}

func isNilDependency(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}

// SocketPath returns the endpoint path before or after Start.
func (e *Endpoint) SocketPath() string { return e.socket }

// Start prepares the shared runtime directory, publishes tool.sock atomically
// through the coordinator's path-security answer, and begins accepting peers.
func (e *Endpoint) Start() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errors.New("toolendpoint: endpoint is closed")
	}
	if e.listener != nil {
		return errors.New("toolendpoint: endpoint is already started")
	}
	if err := coordinator.PrepareRuntimeDir(e.cfg.Dir, e.cfg.Owner, e.cfg.SelfUID); err != nil {
		return err
	}
	listener, err := coordinator.BindSocket(e.cfg.Dir, toolSocketName)
	if err != nil {
		return err
	}
	e.listener = listener
	e.wait.Add(1)
	go e.accept(listener)
	return nil
}

// Close stops accepting, closes active connections so their request contexts
// are canceled, waits for handlers, and removes the published socket. It is
// idempotent.
func (e *Endpoint) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	listener := e.listener
	started := listener != nil
	e.listener = nil
	connections := make([]*net.UnixConn, 0, len(e.conns))
	for conn := range e.conns {
		connections = append(connections, conn)
	}
	e.mu.Unlock()

	if listener != nil {
		_ = listener.Close()
	}
	for _, conn := range connections {
		_ = conn.Close()
	}
	e.wait.Wait()
	if !started {
		return nil
	}
	if err := os.Remove(e.socket); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("toolendpoint: remove socket: %w", err)
	}
	return nil
}

func (e *Endpoint) accept(listener *net.UnixListener) {
	defer e.wait.Done()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			e.cfg.Logger.Warn("toolendpoint: accept failed")
			return
		}

		// Kernel identity is read synchronously in the accept loop, before the
		// connection is handed to a request parser. No request bytes are read
		// until both uid and (when available) pid are established.
		peer, err := e.peer(conn)
		if err != nil {
			e.observePeerRefusal(Peer{}, "peer credentials unavailable")
			e.writeError(conn, nil, rpcPeerRefused, "peer credentials unavailable", "peer credentials unavailable")
			_ = conn.Close()
			continue
		}
		if peer.UID != e.cfg.SelfUID {
			e.cfg.Logger.Warn("toolendpoint: refusing foreign peer")
			e.observePeerRefusal(peer, "peer uid is not permitted")
			e.writeError(conn, nil, rpcPeerRefused, "peer uid is not permitted", "peer uid is not permitted")
			_ = conn.Close()
			continue
		}
		if !e.track(conn) {
			_ = conn.Close()
			return
		}
		// WHETHER THIS PEER MAY NAME A PANE, decided here and not in the serve
		// goroutine: it is a comparison against a fact the coordinator recorded,
		// it never touches the peer's bytes, and a connection that is NOT the
		// lane must be served exactly as it was before this bead — no record
		// read, no preamble, the same JSON ahead of it.
		onLane := e.cfg.Lane != nil && e.cfg.Lane(peer)
		go func() {
			defer e.wait.Done()
			e.serve(conn, peer, onLane)
		}()
	}
}

func (e *Endpoint) peer(conn *net.UnixConn) (Peer, error) {
	uid, err := e.cfg.Peers.PeerUID(conn)
	if err != nil {
		return Peer{}, err
	}
	if uid != e.cfg.SelfUID {
		return Peer{UID: uid}, nil
	}
	pid := 0
	if process, ok := e.cfg.Peers.(coordinator.PeerProcess); ok {
		pid, err = process.PeerPID(conn)
		if err != nil {
			return Peer{}, err
		}
	}
	return Peer{UID: uid, PID: pid}, nil
}

func (e *Endpoint) track(conn *net.UnixConn) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return false
	}
	e.conns[conn] = struct{}{}
	e.wait.Add(1)
	return true
}

func (e *Endpoint) untrack(conn *net.UnixConn) {
	e.mu.Lock()
	delete(e.conns, conn)
	e.mu.Unlock()
}

// publishAdmission records which session — and which INTERVAL of it — this
// connection was admitted for. It is called BY the authorizer from inside the
// decision that admitted the connection, never by the endpoint after that
// decision returned, so a retirement ordered between the two cannot miss it:
// both take this mutex, and the two orders that exist are "published then
// retired", where the retirement finds this connection and closes it, and
// "retired then published", where the epoch is at or below the floor and this
// returns false.
//
// The record is removed by the serve loop that owns the connection, or — when
// the decision published and then failed — by the refusal path that owns that
// failure. Either way a record and a live serve loop are the same thing.
func (e *Endpoint) publishAdmission(session string, epoch AdmissionEpoch, conn *net.UnixConn) bool {
	if session == "" || epoch == 0 {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return false
	}
	if epoch <= e.retired[session] {
		// The interval this decision was taken under has ended. A connection
		// admitted from it now would carry a grant nobody holds, which is the
		// state the epoch exists to make impossible.
		return false
	}
	if e.admitted == nil {
		e.admitted = make(map[string]map[*net.UnixConn]*admission)
	}
	if e.admitted[session] == nil {
		e.admitted[session] = make(map[*net.UnixConn]*admission)
	}
	e.admitted[session][conn] = &admission{epoch: epoch, done: make(chan struct{}), cancels: newRequestCancels()}
	return true
}

func (e *Endpoint) forgetSession(session string, conn *net.UnixConn) {
	if session == "" {
		return
	}
	e.mu.Lock()
	if a := e.admitted[session][conn]; a != nil {
		close(a.done)
	}
	delete(e.admitted[session], conn)
	if len(e.admitted[session]) == 0 {
		delete(e.admitted, session)
	}
	e.mu.Unlock()
}

func (e *Endpoint) observe(observation Observation) {
	if e.cfg.Observer != nil {
		e.cfg.Observer.Observe(observation)
	}
}

func (e *Endpoint) observePeerRefusal(peer Peer, reason string) {
	observation := Observation{Kind: ObservationRefusal, Reason: reason}
	if resolver, ok := e.cfg.Auth.(PeerSessionResolver); ok {
		if sid, found := resolver.SessionForPeer(peer); found {
			observation.SessionID = sid
		}
	}
	e.observe(observation)
}

// readPaneRecord reads the one frame a helper writes ahead of a far agent's
// own bytes: which pane the connection arrived on (nocx-50w7p.16).
//
// The deadline is set and CLEARED around this read rather than left on the
// connection. What follows it is a long-lived request loop, and a read deadline
// that outlived the record would end every idle connection a helper holds —
// which is every far agent that is thinking rather than calling.
func (e *Endpoint) readPaneRecord(conn *net.UnixConn) (string, string, error) {
	if err := conn.SetReadDeadline(time.Now().Add(paneRecordTimeout)); err != nil {
		return "", "", err
	}
	pane, err := panebind.Read(conn)
	if err == nil {
		// THE BEARER, from the OTHER party. The record is the helper's claim
		// about which pane this connection arrived on and the token is the
		// agent's claim about itself; the authorizer is what decides whether
		// they belong together (nocx-50w7p.16). Read here, in the same window,
		// because one frame is useless without the other.
		var token string
		token, err = panebind.ReadToken(conn)
		// Cleared whether or not the reads worked: on failure the connection is
		// closed, and on success the request loop below must be able to wait.
		_ = conn.SetReadDeadline(time.Time{})
		if err != nil {
			return "", "", err
		}
		if pane == "" {
			return "", "", errPaneRecordRequired
		}
		return pane, token, nil
	}
	_ = conn.SetReadDeadline(time.Time{})
	return "", "", err
}

// readPresentedToken distinguishes an explicit turn preamble from JSON.
// Local admission has already happened; no local request is dispatched until
// this first-byte check completes. A partial preamble has one absolute limit.
func (e *Endpoint) readPresentedToken(conn *net.UnixConn, reader *bufio.Reader) (string, error) {
	first, err := reader.Peek(1)
	if err != nil {
		return "", nil
	}
	if first[0] != turnbind.TokenMagic[0] {
		return "", nil
	}
	if err := conn.SetReadDeadline(time.Now().Add(paneRecordTimeout)); err != nil {
		return "", err
	}
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	return turnbind.ReadToken(reader)
}

func (e *Endpoint) serve(conn *net.UnixConn, peer Peer, onLane bool) {
	var release func()
	published := false
	publishedSession := ""
	// Settlement observes completion only after requests, socket tracking and
	// the authorizer's slot have all ended, including on admission refusal.
	defer func() {
		_ = conn.Close()
		e.untrack(conn)
		if release != nil {
			release()
		}
		if published {
			e.forgetSession(publishedSession, conn)
		}
	}()

	// THE PANE RECORD, and it is read FIRST: before the decision, before any
	// request byte, and only on the lane. A far agent's connection is the
	// helper's, so the helper's report of which pane it arrived on is what the
	// authorizer decides on — and a failure to produce one is a refusal with a
	// sentence, never a fall back to the local rule (which would admit the
	// connection as whatever tree the kernel happened to match).
	var reader *bufio.Reader
	if onLane {
		pane, token, err := e.readPaneRecord(conn)
		if err != nil {
			code, message, reason := rpcErrorFor(err)
			e.observePeerRefusal(peer, reason)
			e.writeError(conn, nil, code, message, reason)
			return
		}
		peer.Pane, peer.Token = pane, token
	}

	// published records that the authorizer admitted this connection through
	// the callback below, and under which session. The endpoint grants nothing
	// it did not publish: an authorizer that returns a grant without publishing
	// has produced a connection the interval cannot close, which is refused
	// rather than served.
	admit := func() (assistant.ToolInvocation, func(), error) {
		return e.cfg.Auth.Admit(peer, func(session string, epoch AdmissionEpoch) bool {
			if !e.publishAdmission(session, epoch, conn) {
				return false
			}
			published = true
			publishedSession = session
			return true
		})
	}
	var invocation assistant.ToolInvocation
	var err error
	invocation, release, err = admit()
	if !onLane {
		if admitter, ok := e.cfg.Auth.(TurnBearerAdmitter); ok && admitter.AdmitsTurnBearer() {
			reader = bufio.NewReaderSize(conn, maxEnvelopeBytes)
			// A refused local peer may still present a turn bearer, but cannot
			// reserve a serve goroutine forever without sending its claim.
			if err != nil {
				_ = conn.SetReadDeadline(time.Now().Add(paneRecordTimeout))
			}
			token, readErr := e.readPresentedToken(conn, reader)
			_ = conn.SetReadDeadline(time.Time{})
			if readErr != nil || token != "" {
				if release != nil {
					release()
					release = nil
				}
				if published {
					e.forgetSession(publishedSession, conn)
					published = false
					publishedSession = ""
				}
				if readErr != nil {
					err = readErr
				} else {
					peer.Token = token
					invocation, release, err = admit()
				}
			}
		}
	}

	if err == nil && !published {
		err = errUnpublishedAdmission
	}
	if err != nil {
		// A DECISION THAT PUBLISHED AND THEN FAILED LEAVES NOTHING BEHIND. The
		// record is not conditional on the decision succeeding: this serve loop
		// never starts, so nothing else would remove it, and the endpoint would
		// report a session as admitted with no connection behind it until some
		// later retirement closed an interval that has nothing to close.
		code, message, reason := rpcErrorFor(err)
		e.observePeerRefusal(peer, reason)
		e.writeError(conn, nil, code, message, reason)
		return
	}
	base := invocation.Context
	if base == nil {
		base = context.Background()
	}
	e.observe(Observation{
		SessionID: invocation.RunContext.Session,
		Kind:      ObservationAdmitted,
	})
	connectionCtx, cancel := context.WithCancel(base)

	if reader == nil {
		reader = bufio.NewReaderSize(conn, maxEnvelopeBytes)
	}
	var requests sync.WaitGroup
	defer func() {
		cancel()
		requests.Wait()
	}()
	// THE CALLS IN FLIGHT ON THIS CONNECTION, by the id the caller gave each.
	// A cancel notification is read by the loop below, so a call has to be in
	// this set before the loop reads the next line — see where it is added.
	e.mu.Lock()
	cancels := e.admitted[publishedSession][conn].cancels
	e.mu.Unlock()
	var inFlight atomic.Int32
	for {
		if inFlight.Load() == 0 {
			if err := conn.SetReadDeadline(time.Now().Add(requestReadWindow)); err != nil {
				return
			}
		} else if err := conn.SetReadDeadline(time.Time{}); err != nil {
			return
		}
		line, err := readEnvelope(reader)
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, errOversizedEnvelope) {
			e.writeError(conn, nil, rpcInvalidRequest, "invalid request", "request envelope exceeds the size bound")
			break
		}
		if errors.Is(err, errIncompleteEnvelope) {
			e.writeError(conn, nil, rpcParseError, "parse error", "request did not end with a newline")
			break
		}
		if err != nil {
			break
		}

		request, parseErr := decodeRequest(line)
		if parseErr != nil {
			e.writeError(conn, nil, rpcParseError, "parse error", "request is not valid JSON")
			continue
		}
		if requestNotification(request) {
			// A CALLER MAY STOP ONE OF ITS OWN CALLS without ending the
			// connection its siblings share (nocx-98qho). The one message
			// that says so is consumed here; everything else is still a
			// notification this endpoint does not know.
			if e.cancelRequest(request, cancels) {
				continue
			}
			e.writeError(conn, request.ID, rpcInvalidRequest, "invalid request", "worker notifications are not supported")
			continue
		}
		if validationErr := validateRequest(request); validationErr != nil {
			e.writeError(conn, request.ID, rpcInvalidRequest, "invalid request", "request is not a valid JSON-RPC request")
			continue
		}

		// THE CALL'S OWN CONTEXT IS MADE HERE, NOT IN THE GOROUTINE. The
		// cancel notification is read by this loop, so the id it names must be
		// in the set before the next line is read: made inside the goroutine,
		// a cancel that follows its call immediately would find nothing, the
		// call would run to completion, and the defect this exists to fix
		// would come back as a scheduling window.
		requestCtx, requestCancel := context.WithCancel(connectionCtx)
		terminal := &assistant.CallTerminal{}
		entry := cancels.add(request.ID, func() {
			if terminal.Cancel(ErrPersonCancelled) {
				requestCancel()
			}
		})
		if entry == nil {
			requestCancel()
			e.writeError(conn, request.ID, rpcInvalidRequest, "invalid request", "request id is already in flight; use a distinct id")
			continue
		}
		if !e.acceptRequest(publishedSession, conn) {
			cancels.remove(request.ID, entry)
			requestCancel()
			return
		}
		requestInvocation := invocation
		requestInvocation.Context = requestCtx
		dispatch := e.cfg.Dispatch
		if invocation.Dispatcher != nil {
			dispatch = invocation.Dispatcher
		}
		releaseOrder := func() {}
		requestInvocation.Method = request.Method
		requestInvocation.AgentCallKey = request.AgentCallKey
		if reserver, ok := dispatch.(assistant.ToolRequestReserver); ok {
			requestInvocation, releaseOrder = reserver.ReserveInvocation(requestInvocation)
			requestCtx = requestInvocation.Context
		}
		requests.Add(1)
		inFlight.Add(1)
		go func(request rpcRequest, requestCtx context.Context, requestCancel context.CancelFunc) {
			defer requests.Done()
			defer releaseOrder()
			defer e.finishRequest(publishedSession, conn)
			defer func() {
				if inFlight.Add(-1) == 0 {
					_ = conn.SetReadDeadline(time.Now().Add(requestReadWindow))
				}
			}()
			// THE SET IS CLEANED BEFORE THE CONTEXT IS ENDED, so a cancel that
			// races the answer finds either a live call or nothing — never an
			// entry whose cancel function is about to be called anyway.
			defer requestCancel()
			defer cancels.remove(request.ID, entry)
			// The caller's frame becomes this one's parent, and this request
			// gets a span of its own under their trace. Everything below —
			// the dispatch, the refusals, the answer — hangs off it, because
			// the context is what the dispatcher is handed.
			requestCtx = nocxlog.ContinueTrace(requestCtx, request.Traceparent)
			requestCtx = nocxlog.WithRequestID(requestCtx, requestIDTag(request.ID))
			// BOUND, not passed as start-line arguments: the start line is
			// debug and a release build does not write it, so a caller named
			// only there would be absent from the one record that matters —
			// the failure.
			requestCtx, requestLog, endRequest := nocxlog.Start(requestCtx,
				nocxlog.NewSlogAdapter(e.log()).With(
					"session_id", invocation.RunContext.Session,
					"participant", invocation.RunContext.Participant,
				),
				request.Method)
			requestInvocation.Context = requestCtx
			requestInvocation.Terminal = terminal
			requestInvocation.Method = request.Method
			requestInvocation.RawParams = append(json.RawMessage(nil), request.Params...)
			var result string
			var dispatchErr error
			// TWO ANSWERS COME FROM THE GRANT RATHER THAN FROM THE
			// DISPATCHER, and they are answers about the CALLER: what it may
			// call, and what it is told about the surface it was given
			// (nocx-xn63t.6.45). Neither takes params — the authority is the
			// admitted invocation's, never an argument.
			if request.Method == "tools.instructions" {
				var instructions []byte
				instructions, dispatchErr = buildDispatcherInstructions(dispatch, requestInvocation.Grant)
				result = string(instructions)
			} else if request.Method == "tools.catalogue" {
				var catalogueResult []byte
				catalogueResult, dispatchErr = buildCatalogue(dispatch, requestInvocation.Grant)
				result = string(catalogueResult)
			} else {
				result, dispatchErr = dispatch.Dispatch(requestInvocation)
			}
			dispatchErr = terminal.Delivery(requestCtx, dispatchErr)
			// Retire before publishing any answer: its recipient may reuse the id
			// immediately, while this goroutine is still unwinding its defers.
			cancels.remove(request.ID, entry)
			if dispatchErr != nil {
				code, message, reason := rpcErrorFor(dispatchErr)
				if code == rpcInternalError {
					// THE ONE ERROR NOBODY CLASSIFIED, and it used to be the
					// only one that left no trace on either side: the caller
					// got two words naming no cause, and nothing was written
					// here. So the case that most needs diagnosis was the
					// case with the least evidence (nocx-1w3my).
					//
					// The wire answer stays generic on purpose — an
					// unclassified error must not spell a backend's internals
					// to an agent — which is exactly why the log has to carry
					// it.
					// The method, the session and the participant are on the
					// record already — requestLog is bound to the span this
					// request opened — so what this line adds is the error
					// itself, which is the fact the wire deliberately withholds.
					requestLog.Error("tool endpoint: unclassified dispatch failure",
						"error", dispatchErr)
				}
				endRequest(dispatchErr)
				e.writeError(conn, request.ID, code, message, reason)
				return
			}
			if !json.Valid([]byte(result)) {
				// The second unlogged internal error, and it had the same
				// shape as the one nocx-1w3my found: two words on the wire and
				// nothing anywhere naming the dispatcher that produced them.
				invalid := errors.New("dispatcher returned an invalid result")
				requestLog.Error("tool endpoint: " + invalid.Error())
				endRequest(invalid)
				e.writeError(conn, request.ID, rpcInternalError, "internal error", "dispatcher returned an invalid result")
				return
			}
			endRequest(nil)
			if request.Method == "tools.catalogue" {
				e.observe(Observation{
					SessionID: requestInvocation.RunContext.Session,
					Kind:      ObservationCatalogue,
				})
			}
			e.writeResult(conn, request.ID, json.RawMessage(result))
		}(request, requestCtx, requestCancel)

	}
}

func readEnvelope(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > maxEnvelopeBytes {
			return nil, errOversizedEnvelope
		}
		line = append(line, fragment...)
		if err == nil {
			return line, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(line) == 0 {
				return nil, io.EOF
			}
			return nil, errIncompleteEnvelope
		}
		return nil, err
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	// AgentCallKey correlates an assistant MCP call with its ordered start.
	// It carries no authority and is outside the tool's arguments.
	AgentCallKey string `json:"agentCallKey,omitempty"`
	// Traceparent is the caller's W3C Trace Context header, and it is the one
	// member here that is not JSON-RPC's. It carries the exchange across the
	// process boundary: a coordinator's MCP call is served by nocx-helper,
	// which asks this socket, and without it those are three sets of log lines
	// with nothing in common — which is exactly how the failure of 2026-09-09
	// had to be assembled, by reading timestamps (nocx-4l2a5.3).
	//
	// Absent or malformed is not a bad request. It means a caller whose
	// telemetry we cannot join, and the call still runs: an observability
	// mechanism that can refuse service is not one.
	Traceparent string `json:"traceparent,omitempty"`
}

func decodeRequest(line []byte) (rpcRequest, error) {
	var request rpcRequest
	if err := json.Unmarshal(line, &request); err != nil {
		return rpcRequest{}, err
	}
	return request, nil
}

func requestNotification(request rpcRequest) bool {
	return len(request.ID) == 0 || bytes.Equal(bytes.TrimSpace(request.ID), []byte("null"))
}

func validateRequest(request rpcRequest) error {
	if request.JSONRPC != "2.0" || request.Method == "" || requestNotification(request) {
		return errors.New("invalid JSON-RPC request")
	}
	var id any
	if err := json.Unmarshal(request.ID, &id); err != nil {
		return err
	}
	switch id.(type) {
	case string, float64:
		return nil
	default:
		return errors.New("JSON-RPC id must be a string or number")
	}
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int           `json:"code"`
	Message string        `json:"message"`
	Data    *rpcErrorData `json:"data,omitempty"`
}

type rpcErrorData struct {
	Reason string `json:"reason"`
}

func (e *Endpoint) writeResult(conn *net.UnixConn, id json.RawMessage, result json.RawMessage) {
	e.write(conn, rpcResponse{JSONRPC: "2.0", ID: append(json.RawMessage(nil), id...), Result: result})
}

func (e *Endpoint) writeError(conn *net.UnixConn, id json.RawMessage, code int, message, reason string) {
	if len(id) == 0 || bytes.Equal(bytes.TrimSpace(id), []byte("null")) {
		id = json.RawMessage("null")
	}
	response := rpcResponse{JSONRPC: "2.0", ID: append(json.RawMessage(nil), id...), Error: &rpcError{Code: code, Message: message}}
	if reason != "" {
		response.Error.Data = &rpcErrorData{Reason: reason}
	}
	e.write(conn, response)
}

func (e *Endpoint) write(conn *net.UnixConn, response rpcResponse) {
	line, err := json.Marshal(response)
	if err != nil {
		return
	}
	line = append(line, '\n')
	// net.UnixConn writes are serialized per connection. Without this mutex,
	// concurrent worker calls could interleave two otherwise valid JSON lines.
	connWriteMu.Lock()
	defer connWriteMu.Unlock()
	_, _ = conn.Write(line)
}

var connWriteMu sync.Mutex

// rpcErrorFor turns a dispatch failure into what an AGENT reads.
//
// THE REASON IS AN INSTRUCTION, NOT A LABEL. Every sentence here says three
// things: what happened, why, and what the caller should do next. That is not
// a preference — it is the standard this product already holds its own model
// to. internal/assistant's refusalResult answers the built-in assistant with
// "REFUSED: the person declined your call to X — it did not run. Say what you
// needed in words instead", and an external coordinator was getting "method is
// not assembled". A caller that cannot tell "you may never do this" from "try
// again" does the wrong one, and the wrong one is usually the retry.
//
// What the model actually sees: on a domain refusal the MCP adapter shows the
// reason (mcpstdio handleCall -> toolError); on everything else it shows the
// message. Both are written for that reader.
func (e *Endpoint) log() *slog.Logger {
	if e != nil && e.cfg.Logger != nil {
		return e.cfg.Logger
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func personCancelledTurn(err error) bool {
	reason, ok := assistant.TurnEndedReason(err)
	return ok && reason == content.TermUserKilled
}

func rpcErrorFor(err error) (code int, message, reason string) {
	const busyShell = "the shell is not at a ready prompt, so the command was not sent — a previous command still owns this session"
	if strings.Contains(err.Error(), busyShell) {
		return rpcDomainError, "worker request refused", busyShell
	}
	var screening *assistant.EgressScreeningError
	if errors.As(err, &screening) {
		return rpcDomainError, "worker request refused", "the result was withheld because the egress safety check could not complete. Do not repeat the call; tell the person the safety check is unavailable."
	}
	var lease *assistant.RunLeaseError
	if errors.As(err, &lease) {
		sentence := assistant.RunLeaseOutcomeSentence(lease)
		return rpcInternalError, sentence, sentence
	}
	var refusal *assistant.DispatchRefusalError
	if errors.As(err, &refusal) {
		return rpcDomainError, "worker request refused", refusal.Reason
	}
	switch {
	case errors.Is(err, assistant.ErrUnknownMethod):
		return rpcMethodNotFound, "method not found",
			"nocx has no tool by that name. Call tools.catalogue to see what this session is offered, and use one of those names."
	case errors.Is(err, assistant.ErrInvalidParams):
		return rpcInvalidParams, "invalid params",
			"the arguments do not match this tool's schema. Read the tool's schema in tools.catalogue and call it again with corrected arguments."
	case errors.Is(err, assistant.ErrUnreachableMethod):
		return rpcDomainError, "worker request refused",
			"this tool exists but is not offered to this session, so calling it again will fail the same way. Work with the tools tools.catalogue lists for you, or say in words what you needed it for."
	case errors.Is(err, assistant.ErrInvalidResult):
		return rpcDomainError, "worker request refused",
			"the tool ran and produced a result nocx could not read, so nothing can be reported about it. Do not repeat the call; say what you were trying to find out."
	case errors.Is(err, workers.ErrNotHeld):
		// OWNERSHIP. Split from the state refusal below (nocx-e5e8q): one
		// error used to carry both facts and the wire spelled them with this
		// sentence, so a coordinator refused because a delegation had ended
		// was told the participant belonged to somebody else — which it will
		// not question, and which workers.holdings contradicts on the next
		// call.
		return rpcDomainError, "worker request refused",
			"that participant is held by another session, so this session may not act on it. Call workers.holdings to see the participants that are yours."
	case errors.Is(err, workers.ErrNotDelegated):
		// STATE. The participant IS this caller's; the authority over it is
		// no longer active.
		return rpcDomainError, "worker request refused",
			"that participant is yours, but its delegation is no longer active, so it can no longer be acted on. Call workers.holdings to see its state; a participant that has ended needs nothing further from you."
	case errors.Is(err, workers.ErrReportAfterEnd):
		// A REPORT FROM A WORKER THAT HAD ALREADY ENDED (nocx-luqz9.4; mesh
		// design §6 rule 3, §9 assertion 4). Placed ABOVE the ErrTerminal arm
		// because the record wraps both: the fact is the same ("this
		// participant is over") and the caller's situation is not, so the
		// classification has to take the more specific one.
		//
		// The sentence ErrTerminal would have given — "there is nothing on its
		// screen to answer" — names the wrong object for this caller and sends
		// it to look at a pane. What is true is that the worker has ended, the
		// coordinator already has that fact, and there is nothing to retry:
		// the call is over because the process is.
		return rpcDomainError, "worker request refused",
			"this worker had already ended when your report arrived, so it was not recorded and your coordinator was not told — what it has instead is the worker's exit, which nocx reports for itself. Nothing you send now will change that, and there is nothing to retry: this session is over. If your coordinator asks you for something, it will reach you as a new worker."
	case errors.Is(err, workers.ErrTerminal):
		// ENDED (nocx-f545a.4): a fact arrived about a participant already
		// over, refused for being over rather than tidied up after. Mapped
		// rather than left to the default arm, whose sentence would call it
		// a backend fault.
		return rpcDomainError, "worker request refused",
			"that worker has already ended, so there is nothing on its screen to answer. Call workers.holdings to see how it ended."
	case errors.Is(err, workers.ErrPaneNeverTypable):
		var never *workers.PaneNeverTypable
		if errors.As(err, &never) && never.Unreadable() {
			// NOT WORTH RETRYING (nocx-f545a.3). nocx could not read the
			// pane at all, and the error one layer down already said a pane
			// it cannot read will not become typable on its own. This arm
			// used to answer it with the retry sentence below, which sent a
			// coordinator back to do exactly what could not work.
			return rpcDomainError, "worker request refused",
				"the worker started but nocx could not read what its pane was showing, so nothing was typed into it and the worker was not left running unsupervised. Spawning again the same way will fail the same way; say in words what you were trying to start, and that its pane showed something nocx does not recognise."
		}
		// WORTH RETRYING. nocx read the pane and the agent was still busy —
		// a slower machine, a loaded helper. Split from the arm below for the
		// same reason the axis's two refusals are split: a coordinator that
		// cannot tell "not ready yet" from "your task was refused" fixes the
		// wrong half.
		return rpcDomainError, "worker request refused",
			"the worker started but its pane was still busy when the budget ran out, so nothing was typed into it and the worker was not left running unsupervised. Spawning again may succeed if this was transient."
	case errors.Is(err, workers.ErrTaskSubmitRefused):
		// NOT WORTH RETRYING UNMODIFIED. The pane opened for typing and nocx's
		// own gate then refused the write — the screen said something other
		// than "waiting for input" at the moment of the attempt.
		return rpcDomainError, "worker request refused",
			"the worker's pane became ready and nocx's own typing gate then refused to submit the task into it, so the worker was not left running with no task. Do not retry the same call unmodified until you understand why the gate refused it."
	case errors.Is(err, ErrSessionCallerActive):
		return rpcPeerRefused, "worker caller refused",
			"another call from this session is still running, and nocx serves one at a time. Wait for that call to answer, then make this one."
	case errors.Is(err, ErrNotEnrolled):
		return rpcPeerRefused, "worker caller refused",
			"this process is not in a pane nocx has enrolled, so it has no worker tools. Nothing you can call will change that; tell the person their pane is not orchestrated."
	case errors.Is(err, ErrNoLiveInterval):
		// THE PANE IS REAL AND ITS ADMISSION IS OVER (nocx-50w7p.16). Split from
		// the arm above because the two send the reader to different facts: that
		// one means nocx does not know this pane, this one means it does and
		// nothing admits into it — no answer has been given for its agent, or
		// the answer that admitted it has ended (the session finished, or the
		// person turned the agent off). Reported with the epoch's own words
		// rather than as an orchestration fault, which is what a shared
		// sentence would have sent a person to look for.
		return rpcPeerRefused, "worker caller refused",
			"the pane this connection arrived on holds no live admission interval, so nothing it asked for was run: either nobody has answered yet for the agent in that pane, or the answer that admitted it has ended — the session finished, or the person withdrew the approval. Tell the person; approving that agent in that pane again opens a new interval."
	case errors.Is(err, ErrBearerRefused):
		// THE CLAIM, NOT THE PANE. The interval is live and the caller is in an
		// orchestrated pane; what does not match is the bearer it presented,
		// which is a value from another pane, another launch, or an interval
		// that has been replaced. Said in those terms because the repair is
		// different: nobody has to re-approve anything, the agent in that pane
		// has to present the value the pane actually holds.
		return rpcPeerRefused, "worker caller refused",
			"this connection did not present the bearer nocx holds for the pane it arrived on, so nothing it asked for was run. A bearer belongs to one pane and one interval: one from another pane, an earlier launch, or an interval that has been replaced is refused here. Tell the person to restart the agent in that pane."
	case errors.Is(err, ErrTurnBearerRefused):
		// THE TURN'S BEARER, off the helper's lane (ADR-anntnxdj decision 3).
		// The caller is the assistant's bridge, which nocx-server started, so
		// the repair is not the pane's: either the value is not the one nocx
		// handed this bridge, or the turn it belonged to has ended and its
		// bearer is retired with it.
		return rpcPeerRefused, "worker caller refused",
			"this connection presented a bearer that does not belong to a live assistant turn, so nothing it asked for was run. A turn's bearer lives only for that turn: a wrong value, a value from another turn, or one retired when its turn ended is refused here. Tell the person the assistant turn is over."
	case errors.Is(err, panebind.ErrShortRecord):
		// THE HELPER'S REPORT DID NOT ARRIVE WHOLE. Nothing of the call ran,
		// and retrying on this connection is not possible — but the fact is
		// about the helper that opened the pane rather than about the caller,
		// so the sentence says which of the two is broken.
		return rpcPeerRefused, "worker caller refused",
			"this connection stopped before it said which pane it belongs to, so nocx never learned what it was for and ran none of it. The helper holding this pane is the part that failed; the pane's agent can try again once that helper is restarted."
	case errors.Is(err, panebind.ErrShortToken), errors.Is(err, panebind.ErrNotAToken):
		// THE BEARER, and it is the pane's OWN agent bridge that writes it —
		// a different party from the helper whose record came first, which is
		// why the two failures read differently. A connection that stopped
		// before presenting one, or presented bytes that are not one, is
		// refused rather than defaulted: the record says which pane this
		// arrived on, and this is the claim that the caller holds that pane's
		// bearer.
		return rpcPeerRefused, "worker caller refused",
			"this connection did not present the token nocx minted for the pane it arrived on, so nothing it asked for was run. The agent in that pane can try again; if it keeps failing, restart the agent there."
	case errors.Is(err, panebind.ErrNotAPaneRecord), errors.Is(err, errPaneRecordRequired):
		// A connection on the helper's lane that names no pane. It is refused
		// rather than matched against the local rule: that rule answers for a
		// process tree on THIS machine, and this connection is a far host's.
		return rpcPeerRefused, "worker caller refused",
			"this connection arrived on the lane nocx's helper uses but did not name a pane, so there is no pane whose tools it could be given and none of the call was run. This is a mismatch between the running helper and this build; say so rather than retrying."
	case errors.Is(err, errUnpublishedAdmission):
		// THE ONE ADMISSION THAT IS NOCX'S OWN FAULT. The authorizer granted
		// and did not record, so the connection would have served under an
		// interval nothing can close. Refused rather than retried: the same
		// dial reaches the same authorizer.
		return rpcPeerRefused, "worker caller refused",
			"nocx decided to admit this caller and could not record the admission, so nothing was granted and no call was made. This is a fault in how this pane's tools are wired, not in what you sent; reconnecting will fail the same way, so tell the person their pane is not orchestrated."
	case errors.Is(err, helperclient.ErrTargetCapacity):
		// THE PANE'S OWN BOOK IS FULL, AND IT IS THE CALLER'S OWN DOING
		// (nocx-xn63t.4.1). A mint refused because the session already holds
		// maxLiveTokens live targets; by spec nothing is evicted to make
		// room, so a slot returns only once a token has expired AND the
		// retention after it has passed. The failure this sentence was
		// written for is a coordinator that could not answer a menu at all:
		// it read the pane with no target and every targeted read answered
		// `capacity`, so the one call that would have taken the menu down was
		// the one being refused. Named rather than left to the default arm,
		// whose sentence would call it a backend fault and tell the caller to
		// stop — while "wait, then ask again" is exactly what works here.
		return rpcDomainError, "worker request refused",
			"nocx could not take a target on that pane because the pane already holds as many live targets as it is allowed, so nothing was read and nothing was typed. A target is released only after it expires and spends about five minutes terminal — about six minutes after it was minted — so waiting and calling again is the way through. Reading that pane WITHOUT a target still works meanwhile, so watch it that way and do not ask for a target in a loop."
	case errors.Is(err, helperclient.ErrSnapshotGone):
		// THE SCREEN MOVED UNDER THE MINT. session.read mints from the same
		// snapshot it classified (design §6.1) and retries once from a fresh
		// one; this is that retry having failed too, which means the pane is
		// repainting faster than it can be read. Nothing was typed and
		// nothing is broken, so asking again — not giving up — is the
		// instruction, and the caller should not read it as "the pane is
		// gone".
		return rpcDomainError, "worker request refused",
			"the pane redrew before nocx could take a target on the screen it had just read, even after reading it again, so no target was minted and nothing was typed. Nothing here failed and the pane is still there; call again, and expect the same read to succeed once that pane stops repainting so fast."
	case errors.Is(err, agenttools.ErrNoParticipant):
		// A WORKER'S OWN CALL, MADE BY SOMEBODY WHO IS NOT A WORKER
		// (nocx-luqz9.4). workers.report is the one tool whose holder must BE a
		// participant, and the refusal happens at the constructor: the run
		// context carries the identity, so there is no field for the caller to
		// correct and no second attempt that could succeed.
		//
		// ITS OWN SENTENCE, and it has to be: the default arm would call this an
		// internal error and tell the agent to stop — but nothing failed, and
		// what the caller should do is the calls it DOES have. Said as a
		// statement about the RUN rather than about the arguments, because that
		// is where the fact lives and it is the same sentence whichever tool
		// narrows to a participant.
		return rpcDomainError, "worker request refused",
			"this call belongs to a WORKER reporting to the coordinator that started it, and this session is not a worker's, so nothing was recorded and nothing changed. Nothing you can send will change that. If you are the coordinator, your workers' reports reach you instead: call workers.inbox and read them; if you wanted to tell your own coordinator something, this is not the process that can."
	case errors.Is(err, workers.ErrNoCoordinator):
		// A WORKER NOTHING COORDINATES. Its report has no mailbox to reach, and
		// the record — not the caller — is what says so. Named rather than left
		// to the default arm for the reason the sentence above is named: the
		// honest fact is about the record, and an agent told "a fault inside
		// nocx, do not repeat it" would carry on without ever being told that
		// its report reached nobody.
		return rpcDomainError, "worker request refused",
			"this worker has no coordinator recorded, so there is no mailbox your report could be written to and none of it was. Nothing you send will change that; tell the person this worker was started without a coordinator, because that is a fault in how it was started rather than in what you asked for."
	case errors.Is(err, workers.ErrReportNotRecorded):
		// THE WRITE FAILED. The row is not in the box, so the report did not
		// happen — and, unlike the two arms above, saying it again is the
		// ordinary path rather than a repeat of something already refused.
		return rpcDomainError, "worker request refused",
			"nocx could not write your report into your coordinator's mailbox, so it was not recorded and your coordinator has not been told. Nothing about what you sent was refused; say it again, and if it keeps failing tell the person your reports are not arriving."
	case errors.Is(err, workers.ErrNotAReport):
		// A SHAPE A WORKER'S TOOL COULD NOT PRODUCE. The params schema refuses
		// every one of these first, so this arm is what a caller sees only if
		// the two ever disagree — which is exactly the drift worth naming out
		// loud rather than reporting as a fault inside nocx.
		return rpcInvalidParams, "invalid params",
			"this report is not one a worker's tool can send — the kind must be done, question or progress, and estimate and artifact belong to a progress checkpoint only. Correct it and call again; the tool's schema in tools.catalogue says what each one accepts."
	case errors.Is(err, ErrPersonCancelled) || personCancelledTurn(err):
		return rpcDomainError, "call abandoned", "The person cancelled this call before it finished. Do not repeat it unless they ask."
	case errors.Is(err, context.Canceled):
		// THE CALLER STOPPED WAITING; NOTHING FAILED INSIDE NOCX. This is
		// what a dispatch reports when its own context ends before it
		// produces an answer — a person interrupting the session that is
		// holding a long call before it has reported is exactly that
		// (nocx-uhii1). It is neither of the two things the
		// default arm's sentence would tell an agent: not a backend
		// fault, and not a call the agent should stop retrying. The
		// honest fact is the opposite of "do not repeat it" — the call
		// was abandoned before it could answer, and asking again is the
		// normal way to get an answer this time. Split from the deadline
		// arm below only so the two keep distinct sentences; a caller
		// that cannot tell them apart cannot tell "somebody gave up
		// waiting" from "the call's own bound ran out" either.
		return rpcDomainError, "call abandoned",
			"the caller stopped waiting for this call and its context was canceled before it produced an answer, so nocx never got to finish it — nothing here failed and nothing here was refused. Calling it again is legitimate; if you still need the result, ask again and wait for it."
	case errors.Is(err, context.DeadlineExceeded):
		return rpcDomainError, "call abandoned",
			"this call ran past its own bound and its context expired before it produced an answer, so nocx never got to finish it — nothing here failed and nothing here was refused. Calling it again is legitimate; if you still need the result, ask again with time to wait for it."
	default:
		// Deliberately generic on the wire and fully logged at the call site:
		// an error nobody classified must not spell a backend's internals to
		// an agent. What it MUST do is stop the agent from retrying a call
		// that failed for a reason it cannot affect.
		return rpcInternalError, "internal error",
			"nocx failed to complete this call for a reason inside nocx, not in what you sent. Do not repeat it; carry on without this tool and say what you could not do."
	}
}

// requestIDTag is the caller's JSON-RPC id as a log value. It is their token
// and not ours, so it is quoted-string-unwrapped for readability and otherwise
// passed through: a caller that numbered its requests reads "7", one that named
// them reads the name.
func requestIDTag(id json.RawMessage) string {
	trimmed := strings.TrimSpace(string(id))
	if unquoted, err := strconv.Unquote(trimmed); err == nil {
		return unquoted
	}
	return trimmed
}
