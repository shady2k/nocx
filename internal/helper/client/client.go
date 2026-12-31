package client

// The Client: one helper instance on one host, over one exec channel. After
// Dial the read pump runs for the connection's lifetime; Call sends one
// named operation and waits for its response, Cancel sends a cancel frame,
// and transport loss fails every request in flight with ErrLost — never a
// refusal — and closes Done.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	nocxlog "github.com/shady2k/nocx/internal/log"
)

// HelperConn is the pty-less exec lane the client rides (design D19): one
// long-lived exec session opened WITHOUT a pty-req — a pty applies line
// discipline and would corrupt the binary frames — with pipes, on a pooled
// reference the lane owns itself (ADR-0020, the DiscoveryConn shape).
// internal/ssh provides the real implementation; the interface exists so
// the client is testable over io.Pipe with no SSH at all.
type HelperConn interface {
	// Stdin returns the lane's stdin — the client's frame output.
	Stdin() io.WriteCloser
	// Stdout returns the lane's stdout — the wire.
	Stdout() io.Reader
	// Stderr returns the lane's stderr — diagnostics only (D22).
	Stderr() io.Reader
	// Start launches command over the already-open session. The channel was
	// opened without a pty-req (D19); a server refusal of the exec surfaces
	// here.
	Start(command string) error
	// Wait returns the remote exit status once the command has exited.
	// Call it once.
	Wait() (int, error)
	// Done closes when the underlying connection shuts down: connection
	// loss, server close, keepalive failure. It does NOT close on Close.
	Done() <-chan struct{}
	// LostErr reports why the connection shut down. Meaningful once Done
	// has closed; nil when the connection closed cleanly.
	LostErr() error
	// Close ends the lane: the session is closed and the lease's pooled
	// reference is released.
	Close() error
}

// Client is one helper instance on one host, over one exec channel.
type Client struct {
	conn HelperConn
	cfg  Config
	log  *slog.Logger

	protocol   string
	nonce      string
	instanceID string

	decoder *proto.Decoder

	writeMu sync.Mutex

	// mu guards pending, streams, nextID and lost. pending routes each
	// response to its waiting Call by request id; streams holds the D14
	// reassembly state of each chunked response in flight, keyed by the
	// stream id the ChunkedResult sentinel minted.
	mu          sync.Mutex
	pending     map[uint64]chan proto.Response
	streams     map[uint64]*chunkStream
	attachments map[[16]byte]*AttachedSession
	// channels holds the proxied ssh channels this coordinator opened on this
	// helper, keyed by the id the helper minted (channels.go). It is a
	// separate map from attachments because the two are keyed by different
	// identities and routed to different services; one map would make a
	// channel id a possible key for a session lookup.
	channels map[proto.ChannelID]*ChannelStream
	// screenAssembler reassembles the screen plane's parts on THIS
	// connection, keyed by session and subscriber inside. It is the third
	// plane's bounded reassembly state — per connection, which is the unit
	// its bounds are stated in (proto.ScreenAssembler).
	screenAssembler *proto.ScreenAssembler
	// parkedChannels parks the frames of a channel whose open has not returned
	// yet, so the first bytes of a stream are not lost to the round trip that
	// names it. Bounded (channels.go), and emptied by the claim or by the
	// loss. Distinct from pending above, which is the response waiters.
	parkedChannels map[proto.ChannelID][][]byte
	// parkedEnds parks the END of a channel whose open has not returned yet —
	// the same window parkedChannels covers, one notification over. It is not a
	// tidiness: a lane's bridge can fail in the microseconds between the
	// helper's open answer and this side claiming the id, and a dropped end is
	// a stream that never ends — the caller's read parks for ever and its dial
	// reports a sentinel timeout for a fact that was already on the wire
	// (nocx-50w7p.10 measured it: the same lane test, the same tree, red under
	// load). Bounded by parkedChannelFrames, emptied by the claim or by the
	// loss.
	parkedEnds map[proto.ChannelID]parkedEnd
	// forwards holds the remote listeners this coordinator asked for, keyed by
	// the id the helper minted (forward.go). A listener's accepted connections
	// are ordinary channels and live in the map above; this one owns the
	// listener's lifetime and nothing else.
	forwards map[proto.ForwardID]*Forward
	// parkedForwards parks the announcements of a listener whose `ssh.forward`
	// has not returned yet, so the first connection somebody makes to it is not
	// lost to the round trip that names the listener. Bounded (forward.go), and
	// emptied by the claim or by the loss. Distinct from parkedChannels above,
	// which parks a CHANNEL's bytes rather than a listener's connections.
	parkedForwards map[proto.ForwardID][]proto.ForwardedTCPIPEvent
	// probeLeases holds the probe references this coordinator asked for, keyed
	// by the id the helper minted (probes.go). A third map rather than a
	// reuse of either above, for the reason the other two are separate: the
	// three name different things, are ended by different ops, and one entry
	// keyed by another's identity is how a `close` becomes an `unlease`.
	probeLeases map[proto.LeaseID]*ProbeLease
	// fsWatches holds the handlers this coordinator registered for the fs
	// service's `changed` notifications, keyed by the watch id it minted
	// (watch.go). A fourth map rather than a reuse of any above for the reason
	// the others are separate: an fs watch id and a probe lease id are
	// different identities on the same wire, and one map would make one a
	// possible key for the other.
	fsWatches    map[string]fsHandler
	panelStreams map[string]*panelStream
	nextID       uint64
	lost         bool

	done      chan struct{}
	hsCh      chan error
	waitCh    chan waitResult
	doneOnce  sync.Once
	closeOnce sync.Once
	closeErr  error
	// closed is this SIDE ending the client, which is deliberately not the same
	// event as done: Done reports transport loss and never closes on Close, so a
	// watcher keyed on it alone would outlive every client the coordinator
	// closed (see the loss watcher in Dial).
	closed     chan struct{}
	closedOnce sync.Once

	// reverseCtx is the lifetime every reverse HANDLER runs under (reverse.go):
	// it ends when the connection does, so a handler blocked on a person does
	// not outlive the connection that asked it. cancelReverse is safe to call
	// more than once and from more than one goroutine.
	reverseCtx    context.Context
	cancelReverse context.CancelFunc
	reverseStops  map[uint64]context.CancelFunc // guarded by mu

	lostErr error
}

// chunkStream is the reassembly state of one chunked response (D14): the
// request it answers, the byte and chunk counts the sentinel promised, and
// the bytes collected so far, in stream order. The chunks arrive over one
// connection in order; the counts are what make a truncated or interleaved
// stream detectable instead of silently corrupt.
type chunkStream struct {
	reqID      uint64
	totalBytes int
	chunkCount int
	got        int
	buf        []byte
}

// InstanceID is the helper's self-issued instance ID from hello-ok (D15).
func (c *Client) InstanceID() string { return c.instanceID }

// BuildHash is the content hash verified during the hello.
func (c *Client) BuildHash() string { return c.cfg.ExpectHash }

// PeerProcess is a carrier that can name the process at its other end. Only a
// socket can: it was dialed, so the kernel stamped the peer, while an exec
// lane's peer is a process on another machine.
type PeerProcess interface {
	PeerPID() (int, bool)
}

// PeerPID answers the pid of this client's helper, when its carrier is a socket
// and the kernel can name one.
//
// The coordinator uses it to learn which process on this machine is the helper
// whose forwarded connections may name a pane (nocx-50w7p.16) — and it is read
// from the LIVE connection rather than remembered, so a helper that died and
// was replaced is a different answer rather than the same stale one.
func (c *Client) PeerPID() (int, bool) {
	if carrier, ok := c.conn.(PeerProcess); ok {
		return carrier.PeerPID()
	}
	return 0, false
}

// Done closes when the transport is lost: connection loss, server close,
// keepalive failure. It does not close on Close.
func (c *Client) Done() <-chan struct{} { return c.done }

// LostErr reports why the transport shut down. Meaningful once Done has
// closed; nil while the connection is alive, and nil when it closed cleanly.
//
// It is the same value Call puts in the error it fails a request with, so a
// caller that watched Done can report the cause a request would have reported
// — which is what a lease carrying several streams needs, since none of them
// was in flight when the connection died.
func (c *Client) LostErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lostErr
}

// Call sends one named operation and waits for its response. A refusal
// (proto.Error) returns *RefusalError; a dead transport returns an error
// wrapping ErrLost; ctx cancellation returns ctx.Err(). out, when non-nil,
// receives the decoded result.
func (c *Client) Call(ctx context.Context, service, op string, params, out any) error {
	return c.call(ctx, service, op, params, out, nil)
}

// CallCancellableRead waits for the helper's terminal reply after cancellation.
// It is for operations whose handlers honor TypeCancel. Other calls keep their
// existing cancellation behavior.
func (c *Client) CallCancellableRead(ctx context.Context, service, op string, params, out any) error {
	return c.call(ctx, service, op, params, out, c.awaitReadCancellation)
}

var ErrCancelUnconfirmed = errors.New("helper: cancelled read did not settle")

func (c *Client) call(ctx context.Context, service, op string, params, out any, settleCancellation func(error, <-chan proto.Response) (proto.Response, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := c.mintID()

	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("helper: params: %w", err)
		}
		raw = b
	}
	req := proto.Request{
		ID: id, Service: service, Op: op, Params: raw, Corr: randomCorr(),
		// The exchange this call belongs to, so the helper's lines join what
		// the backend was doing when it asked (nocx-n14oo.2).
		Traceparent: nocxlog.SpanFrom(ctx).Traceparent(),
	}
	// D26: the correlation id the helper logs for this request is the
	// SAME value the backend logs here — one trace across the two hops.
	//
	// log.From(ctx), not a wrap of c.log (nocx-n14oo.9): the caller's own
	// context is what carries the trace this request belongs to, and From
	// also names the module without being told. c.log stays the client's
	// fallback for the background pumps below, which own no request ctx.
	nocxlog.From(ctx).Debug("helper request", "service", service, "op", op, "corr", req.Corr)
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("helper: request: %w", err)
	}
	// A REQUEST IS NOT CHUNKED (D14 chunking is a response path), so a payload
	// above one frame is refused rather than handed to EncodeFrame, which
	// panics on it. The op that can actually reach this is the replay: its
	// params carry a capture's bytes, and a capture is a file a person may have
	// written.
	if len(payload) > proto.MaxFrameBytes {
		return fmt.Errorf("%w: %d bytes for %s.%s", ErrRequestTooLarge, len(payload), service, op)
	}

	ch := make(chan proto.Response, 1)
	c.mu.Lock()
	if c.lost {
		c.mu.Unlock()
		return fmt.Errorf("%w: %v", ErrLost, c.lostErr)
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	c.writeMu.Lock()
	// Authority can end while the request waits for the shared writer.
	// Sending a cancel frame afterward cannot prevent a handler from starting.
	if cancelErr := ctx.Err(); cancelErr != nil {
		c.writeMu.Unlock()
		return cancelErr
	}
	_, err = c.conn.Stdin().Write(proto.EncodeFrame(proto.TypeRequest, 0, 0, payload))
	c.writeMu.Unlock()
	if err != nil {
		// A FRAME THAT COULD NOT BE WRITTEN IS A LOST TRANSPORT (nocx-ouru5.1.8).
		// The write is where a released helper is usually found out: its end of
		// the socket is closed, the read pump has not reported anything yet, and
		// this is the first call to touch the wire. Two facts follow, and both
		// were wrong while this returned a plain error. The request never
		// reached the daemon, so the caller may dial again and ask the same
		// question — internal/app's local helper opener retries exactly
		// ErrLost, and it gave up instead. And the connection is gone for
		// EVERYONE riding it, not just this call, so it is marked lost here:
		// Done closes, `connect` stops handing the dead client to the next
		// open, and the panes attached through it learn what happened rather
		// than waiting for a read that will never come.
		c.lose(err)
		return fmt.Errorf("%w: helper: write request: %v", ErrLost, err)
	}

	var resp proto.Response
	select {
	case resp = <-ch:
	case <-ctx.Done():
		// The caller gave up on the answer. Tell the helper, so the work
		// actually stops on the remote host (D10) — abandoning the wait
		// client-side would leave git running there. Whether the helper
		// honours the cancel is the operation's decision: a mutation
		// refuses it (D11).
		c.Cancel(id)
		if settleCancellation == nil {
			return ctx.Err()
		}
		resp, err = settleCancellation(ctx.Err(), ch)
		if err != nil {
			return err
		}
	case <-c.done:
		// A draining helper can close immediately after its last answer.
		// Prefer the answer the read pump has already delivered.
		select {
		case resp = <-ch:
		default:
			return fmt.Errorf("%w: %v", ErrLost, c.lostErr)
		}
	}
	if resp.Error != nil {
		refusal := proto.Refusal{Code: resp.Error.Code, Message: resp.Error.Message}
		return &RefusalError{Code: refusal.Code, Message: refusal.Error(), Details: resp.Error.Details}
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("helper: result: %w", err)
		}
	}
	return nil
}

const cancelSettlementTimeout = 2 * time.Second

func (c *Client) awaitReadCancellation(cause error, response <-chan proto.Response) (proto.Response, error) {
	timer := time.NewTimer(cancelSettlementTimeout)
	defer timer.Stop()
	select {
	case reply := <-response:
		if reply.Error != nil && reply.Error.Code == proto.ErrCodeCancelRefused {
			return proto.Response{}, ErrCancelUnconfirmed
		}
		return proto.Response{}, cause
	case <-c.done:
		return proto.Response{}, ErrLost
	case <-timer.C:
		return proto.Response{}, ErrCancelUnconfirmed
	}
}

// A spawn reply that beat cancellation transfers a session ID. Keep it so
// the opener can roll back its candidate using the normal close path.
func (c *Client) awaitSpawnCancellation(cause error, response <-chan proto.Response) (proto.Response, error) {
	timer := time.NewTimer(cancelSettlementTimeout)
	defer timer.Stop()
	var reply proto.Response
	select {
	case reply = <-response:
	case <-c.done:
		select {
		case reply = <-response:
		default:
			return proto.Response{}, cause
		}
	case <-timer.C:
		return proto.Response{}, cause
	}
	if reply.Error != nil {
		return proto.Response{}, cause
	}
	return reply, nil
}

// Cancel sends a TypeCancel frame naming the request. Whether the helper
// honours it is the operation's decision; mutations are never cancelled
// (D11) — the git service refuses a cancel naming one.
func (c *Client) Cancel(id uint64) {
	payload, err := json.Marshal(proto.Cancel{ID: id})
	if err != nil {
		return
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, _ = c.conn.Stdin().Write(proto.EncodeFrame(proto.TypeCancel, 0, 0, payload))
}

// Close ends the connection: the lane is closed — the session dies, the
// helper's stdin reaches EOF and the helper exits — and the lane releases
// its pooled reference. Requests still in flight fail with ErrLost; the
// registry drains its use-guards before closing, so no caller sees that.
//
// THE LANE IS THIS CLIENT'S, so it ends when the client ends however that
// happens: this call, or the loss (endLane, which lose reaches). The two are
// one act and one once — a caller's Close after a loss closes nothing twice.
func (c *Client) Close() error {
	return c.endLane()
}

// CloseConfirmed closes the SSH carrier and requires its close acknowledgement.
// In particular, a locally closed or lost byte stream does not prove that
// the remote SSH channel closed. The channel ID stays available for retries.
func (c *Client) CloseConfirmed(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if lane, ok := c.conn.(*LaneConn); ok {
		if err := CloseLaneConfirmed(ctx, lane); err != nil {
			return err
		}
		c.closeOnce.Do(func() {
			c.stopLossWatch()
			c.cancelReverse()
		})
		return nil
	}
	return c.endLane()
}

// endLane ends the lane this client rides, once, whichever of the two ends
// arrives first: this side's Close, or the transport's loss.
//
// WHY THE LOSS ENDS IT (nocx-ouru5.1.8). Done used to close only when the
// CARRIER had already ended — a read that came back EOF, a lane's own Done —
// so every caller that answered it by forgetting the client was forgetting
// something whose lane was dead anyway. A frame that could not be written
// made that false: the write is now the loss's observer (Call's own note),
// the transport is gone for every pane riding it, and the lane may be all
// too alive — a socket whose peer has not closed its half yet, or a lane
// whose reads stay open. The opener and the registry answer what they always
// answered — a lost client is dropped, never reused (internal/app's
// dropIfLost, hostHelper.invalidate) — and a dropped client with an open lane
// is a lane nobody owns, a read pump parked in it, and the loss watcher
// Dial started still waiting on a Done that will never close. That is what
// ci-linux's stand leak caught: the fake helper process behind the lane was
// still serving after every test had ended, because nothing ever closed the
// lane the test's lost client rode.
func (c *Client) endLane() error {
	c.closeOnce.Do(func() {
		// Closing ends the connection, which is the end of every reverse
		// handler's lifetime too (reverse.go). Cancelled here as well as in
		// lose, because a caller that closes a client whose carrier never
		// reports the loss would otherwise leave a handler waiting.
		c.cancelReverse()
		// AND THE LOSS WATCHER ENDS HERE. conn.Done cannot be what ends it: a
		// SocketConn's Done closes when the loss is NOT ours and never on this
		// side's Close (socket.go says why), so a watcher keyed on the lane
		// alone outlived every client this side closed — one goroutine per
		// pane-close, helper retirement and shutdown, for the life of the
		// process (nocx-1ebrs.66.1.29: 81 of them on ci-linux, 121 with
		// nocx_local_ssh).
		c.stopLossWatch()
		c.closeErr = c.conn.Close()
	})
	return c.closeErr
}

// stopLossWatch ends the goroutine Dial started to watch this lane's loss. It
// is idempotent and safe from any goroutine; Close is its ordinary caller, and
// Dial's own failure paths are the other (a lane that never became a client
// still must not leave a watcher behind).
func (c *Client) stopLossWatch() {
	c.closedOnce.Do(func() { close(c.closed) })
}

func (c *Client) mintID() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

// lose marks the transport lost: every request in flight fails with ErrLost
// (their select on c.done), Done closes, and later Calls are refused with
// ErrLost rather than sent into the void.
func (c *Client) lose(reason error) {
	c.doneOnce.Do(func() {
		// Every reverse handler still running is freed here: the connection
		// that asked is gone, so an answer has nowhere to go (reverse.go).
		c.cancelReverse()
		c.mu.Lock()
		// The cause is written UNDER the same mutex its readers take, which is
		// what the field's own note in sendChannelData requires and what this
		// line used to break: it was assigned before the lock, so LostErr — the
		// accessor a lease watcher reads to report WHY its transport died — was
		// an unsynchronized read against an unsynchronized write. The window was
		// invisible while nobody read the field without also watching Done
		// first, and a reader that does not is exactly what a lease's watcher is.
		c.lostErr = reason
		c.lost = true
		matched := make([]*AttachedSession, 0, len(c.attachments))
		for _, a := range c.attachments {
			matched = append(matched, a)
		}
		c.attachments = make(map[[16]byte]*AttachedSession)
		// Proxied channels end with the connection that carried them, and
		// they are ended here rather than left registered so a reader parked
		// in Read is released now instead of when it next looks at c.done.
		channels := make([]*ChannelStream, 0, len(c.channels))
		for _, s := range c.channels {
			channels = append(channels, s)
		}
		c.channels = make(map[proto.ChannelID]*ChannelStream)
		// Remote listeners end with it too, for the same reason one step out:
		// a caller parked in Accept is waiting on the connection that just
		// died, and leaving the listener registered would park it for ever.
		forwards := make([]*Forward, 0, len(c.forwards))
		for _, f := range c.forwards {
			forwards = append(forwards, f)
		}
		c.forwards = make(map[proto.ForwardID]*Forward)
		// Announcements nobody can claim any more: the listener they belong to
		// is gone with the connection, and a paired stream held for one is a
		// leak with a caller's name on it.
		c.parkedForwards = make(map[proto.ForwardID][]proto.ForwardedTCPIPEvent)
		// The park goes with them: nothing can claim it once the wire is
		// gone, and a payload retained by a dead transport is a leak with a
		// caller's name on it.
		c.parkedChannels = make(map[proto.ChannelID][][]byte)
		// The parked ends go with them, for the same reason: nothing can claim
		// a stream on a wire that is gone.
		c.parkedEnds = make(map[proto.ChannelID]parkedEnd)
		// Watch handlers do not outlive the connection either: the watches they
		// belong to are re-subscribed on the next one, and a handler left here
		// would be a subscription to a wire that no longer exists.
		c.fsWatches = make(map[string]fsHandler)
		c.panelStreams = nil
		c.mu.Unlock()
		close(c.done)
		for _, s := range channels {
			// The transport died, so these streams are gone rather than
			// exited: no end of theirs was this side's act and no process
			// reported a status, which is exactly what a lane's Done
			// reports (channels.go's endOfStream).
			s.finish(fmt.Errorf("%w: %v", ErrLost, reason), endOfStream{})
		}
		for _, a := range matched {
			a.finish()
		}
		for _, f := range forwards {
			f.mu.Lock()
			if f.cause == nil {
				f.cause = fmt.Errorf("%w: %v", ErrLost, reason)
			}
			f.mu.Unlock()
			f.close()
		}
		// Probe leases end with it too: a lease is a reference to a connection
		// whose transport is this one, so a consumer watching Done must learn
		// here rather than at its next probe, which may be minutes away.
		c.endLeases(reason)
		// AND THE LANE GOES WITH THE TRANSPORT. Everything above was told
		// that the connection is over; this is the last party that has to be
		// — the lane itself, which is this client's (endLane's own note says
		// what a lane left open behind a lost client costs). LAST, so a
		// reader released above cannot meet a carrier that is already closed
		// and read that as a second, unexplained end.
		_ = c.endLane() // The client already reports the transport loss.
	})
}

// onFrame routes one decoded frame. The hello-ok belongs to the handshake;
// responses go to their waiting Call by id; chunk frames feed the D14
// reassembly of a response whose sentinel registered a stream; keepalives
// have no answer.
func (c *Client) onFrame(ty proto.FrameType, payload []byte) {
	switch ty {
	case proto.TypeHelloOK:
		c.verifyHelloOK(payload)
	case proto.TypeResponse:
		c.deliverResponse(payload)
	case proto.TypeRequest:
		// A request the HELPER sends this coordinator (reverse.go). It was
		// `unexpected frame` until the ssh service existed, and dropping it is
		// the one answer that always produces a hang: the helper is waiting
		// for this, and nobody else will answer.
		c.serveReverse(payload)
	case proto.TypeCancel:
		c.cancelReverseRequest(payload)
	case proto.TypeChunk:
		c.deliverChunk(payload)
	case proto.TypeNotify:
		c.sessionNotify(payload)
	case proto.TypeSessionData:
		c.sessionData(payload)
	case proto.TypeLifecycleData:
		c.lifecycleData(payload)
	case proto.TypeChannelData:
		c.channelData(payload)
	case proto.TypeScreenFrame:
		c.screenFrame(payload)
	case proto.TypeSessionEffect:
		c.sessionEffect(payload)
	case proto.TypeOutputRows:
		c.outputRows(payload)
	case proto.TypeIntervalEnd:
		c.intervalEnd(payload)
	case proto.TypeClearBoundary:
		c.clearBoundary(payload)
	case proto.TypeOutputStartRow:
		c.outputStartRow(payload)
	default:
		c.log.Warn("unexpected frame", "type", ty)
	}
}

func (c *Client) sessionNotify(payload []byte) {
	var n proto.Notification
	if err := json.Unmarshal(payload, &n); err != nil {
		c.log.Warn("malformed notify frame", "err", err)
		return
	}
	raw, err := json.Marshal(n.Params)
	if err != nil {
		return
	}
	switch n.Service {
	case proto.ServicePanel:
		if n.Event == proto.EventPanelStreamData {
			c.panelStreamData(raw)
		}
		return
	case proto.ServiceFS:
		// The fs service's one event: a watched directory's digest moved
		// (watch.go). Routed by id, because the id is what the caller minted
		// and the only thing that says which subscription this belongs to.
		c.fsChanged(raw)
		return
	case proto.ServiceSSH:
		// The ssh service's events: a proxied channel's remote end is gone, a
		// connection arrived on a listener this coordinator asked for, and a
		// listener ended (channels.go, forward.go). Routed by service rather
		// than folded into the session arm, because the two share nothing but
		// the frame.
		switch n.Event {
		case proto.EventChannelClosed:
			c.channelNotify(raw)
		case proto.EventForwardedTCPIP:
			c.forwardedTCPIP(raw)
		case proto.EventForwardClosed:
			c.forwardClosed(raw)
		case proto.EventConnectionState:
			c.connectionState(raw)
		}
		return
	case proto.ServiceSession:
	default:
		return
	}
	switch n.Event {
	case proto.EventSessionExit:
		c.sessionExited(raw)
	case proto.EventSessionReset:
		c.sessionReset(raw)
	case proto.EventSessionLiveness:
		c.sessionLiveness(raw)
	}
}

// sessionLiveness is EventSessionLiveness arriving: what an ssh session's own
// keepalive prober just learned (nocx-y6fh7 item 6). Delivered to every
// attachment on the session, on the same terms sessionExited already uses —
// a fact about the session, not about one reader.
func (c *Client) sessionLiveness(raw json.RawMessage) {
	var live proto.SessionLiveness
	if err := json.Unmarshal(raw, &live); err != nil {
		c.log.Warn("malformed session liveness notification", "err", err)
		return
	}
	for _, a := range c.attachedTo(live.Session.Session, "") {
		a.reportLiveness(live.Responsive, live.RoundTripMS)
	}
}

func (c *Client) sessionExited(raw json.RawMessage) {
	var exit proto.SessionExit
	if err := json.Unmarshal(raw, &exit); err != nil {
		c.log.Warn("malformed session exit notification", "err", err)
		return
	}
	for _, a := range c.attachedTo(exit.Session.Session, "") {
		a.recordExit(exit.Status)
		a.finish()
	}
}

// sessionReset is AD-9's live reset arriving mid-stream: this reader's cursor
// fell behind the helper's bounded window, the helper has already moved that
// subscriber's own cursors to the base, and the attachment must move with it
// or the very next ack is refused as behind and the tab reports a session that
// is still running as over.
func (c *Client) sessionReset(raw json.RawMessage) {
	var reset proto.SessionReset
	if err := json.Unmarshal(raw, &reset); err != nil {
		c.log.Warn("malformed session reset notification", "err", err)
		return
	}
	matched := c.attachedTo(reset.Session.Session, reset.Subscriber)
	if len(matched) == 0 {
		c.log.Warn("session reset dropped: no matching attachment",
			"session", reset.Session.Session, "subscriber", string(reset.Subscriber))
		return
	}
	for _, a := range matched {
		a.applyReset(reset)
	}
}

// attachedTo is the one match rule for a session notification: by session, so
// several attachments on one session all hear it, and additionally by
// subscriber when the event names one. A reset names one — it is a fact about
// ONE reader's cursor — and applying it to another reader's would move a
// cursor that never fell behind.
func (c *Client) attachedTo(session string, subscriber proto.SubscriberID) []*AttachedSession {
	sessionRaw, err := proto.SessionBytes(session)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	matched := make([]*AttachedSession, 0)
	for raw, a := range c.attachments {
		if a.session != sessionRaw {
			continue
		}
		if subscriber != "" && proto.SubscriberID(hex.EncodeToString(raw[:])) != subscriber {
			continue
		}
		matched = append(matched, a)
	}
	return matched
}

// sessionData routes raw PTY bytes to the attached subscriber. The subscriber
// is part of the frame identity: a displaced attachment must never feed the
// old coordinator.
func (c *Client) sessionData(payload []byte) {
	f, err := proto.DecodeSessionFrame(payload)
	if err != nil {
		c.log.Warn("malformed session data frame", "err", err, "bytes", len(payload))
		return
	}
	c.mu.Lock()
	a := c.attachments[f.Subscriber]
	c.mu.Unlock()
	if a == nil || a.session != f.Session {
		c.log.Warn("session data frame dropped: no matching attachment",
			"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
			"bytes", len(f.Payload))
		return
	}
	a.deliver(f.Payload)
}

func (c *Client) lifecycleData(payload []byte) {
	f, err := proto.DecodeSessionFrame(payload)
	if err != nil {
		c.log.Warn("malformed lifecycle data frame", "err", err, "bytes", len(payload))
		return
	}
	c.mu.Lock()
	a := c.attachments[f.Subscriber]
	c.mu.Unlock()
	if a == nil || a.session != f.Session {
		c.log.Warn("lifecycle data frame dropped: no matching attachment",
			"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
			"bytes", len(f.Payload))
		return
	}
	// THE MIDDLE HOP SAYS IT ARRIVED (nocx-n14oo.7). Only the DROP was
	// reported here, so "the frame never came" and "the frame came and the
	// bridge behind it did not move it" were the same silence. The lifecycle
	// stream is a handshake and a trickle of events, not the data plane, so
	// one line per frame costs nothing and answers the question directly.
	c.log.Debug("lifecycle data frame arrived",
		"session", fmt.Sprintf("%x", f.Session), "bytes", len(f.Payload))
	a.deliverLifecycle(f.Payload)
}

// screenFrame routes one screen-plane frame: the full snapshot a session's
// runtime published, split by the drain that sent it. Parts reassemble here
// — before anything parses the document they carry — against the attachment
// the frame names, for the same reason sessionData routes by subscriber: a
// displaced attachment must never be fed by the connection that displaced
// it. The assembler's drops are NAMED, and each one is reported to the
// attachment's screen-lost observer, because the invariant with both ends is
// that the reader holds the whole frame at that revision or has been told it
// lost it.
func (c *Client) sessionEffect(payload []byte) {
	f, err := proto.DecodeEffectFrame(payload)
	if err != nil {
		c.log.Warn("malformed session effect frame", "err", err, "bytes", len(payload))
		return
	}
	c.mu.Lock()
	a := c.attachments[f.Subscriber]
	c.mu.Unlock()
	if a == nil || a.session != f.Session {
		c.log.Warn("session effect dropped: no matching attachment",
			"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber), "effect_id", f.EffectID)
		return
	}
	a.deliverEffect(f)
}

func (c *Client) screenFrame(payload []byte) {
	f, err := proto.DecodeScreenDataFrame(payload)
	if err != nil {
		c.log.Warn("malformed screen frame", "err", err, "bytes", len(payload))
		return
	}
	c.mu.Lock()
	a := c.attachments[f.Subscriber]
	c.mu.Unlock()
	if a == nil || a.session != f.Session {
		c.log.Warn("screen frame dropped: no matching attachment",
			"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
			"revision", f.Revision, "part", f.PartIndex, "bytes", len(f.Payload))
		return
	}
	assembled, err := c.screenAssembler.Feed(f)
	if err != nil {
		c.log.Warn("screen assembly dropped", "session", fmt.Sprintf("%x", f.Session),
			"subscriber", fmt.Sprintf("%x", f.Subscriber), "revision", f.Revision, "err", err)
		// fmt.Sprint, not the error's own method: this line is not a log
		// call, and the context ratchet is a regex over source text.
		a.reportScreenLost(fmt.Sprint(err))
		return
	}
	if assembled != nil {
		a.deliverScreen(assembled)
	}
}

// deliverResponse routes one response frame. A response whose result is a
// ChunkedResult sentinel does not answer the request yet: it registers the
// stream the following TypeChunk frames will fill, and the pending entry
// stays until the last chunk delivers. Any other response answers its
// waiting Call directly.
func (c *Client) deliverResponse(payload []byte) {
	var resp proto.Response
	if err := json.Unmarshal(payload, &resp); err != nil {
		c.log.Warn("malformed response", "err", err)
		return
	}
	var cr proto.ChunkedResult
	if len(resp.Result) > 0 && json.Unmarshal(resp.Result, &cr) == nil && cr.ChunkedStreamID != 0 {
		c.mu.Lock()
		if _, ok := c.pending[resp.ID]; ok {
			c.streams[cr.ChunkedStreamID] = &chunkStream{
				reqID:      resp.ID,
				totalBytes: cr.TotalBytes,
				chunkCount: cr.ChunkCount,
			}
		}
		c.mu.Unlock()
		return
	}
	c.deliver(resp)
}

// deliver sends one completed response to the request waiting for it. The
// pending entry is consumed whether or not a Call is still listening — a
// response that arrives after its Call gave up is dropped, never delivered
// twice.
func (c *Client) deliver(resp proto.Response) {
	c.mu.Lock()
	ch, ok := c.pending[resp.ID]
	if ok {
		delete(c.pending, resp.ID)
	}
	c.mu.Unlock()
	if ok {
		ch <- resp
	}
}

// deliverChunk reassembles one TypeChunk frame into its stream. The stream
// was registered by the ChunkedResult sentinel; chunks arrive over one
// connection in stream order. When the declared chunk count has arrived,
// the concatenated bytes are delivered as the response to the request the
// sentinel named — or as an internal error if the byte count does not add
// up, so a corrupt stream surfaces instead of hanging the call.
func (c *Client) deliverChunk(payload []byte) {
	var ch proto.Chunk
	if err := json.Unmarshal(payload, &ch); err != nil {
		c.log.Warn("malformed chunk", "err", err)
		return
	}
	c.mu.Lock()
	st, ok := c.streams[ch.ChunkedStreamID]
	if !ok {
		c.mu.Unlock()
		c.log.Warn("chunk for unknown stream", "stream", ch.ChunkedStreamID)
		return
	}
	st.got++
	st.buf = append(st.buf, ch.Bytes...)
	complete := st.got == st.chunkCount
	if complete {
		delete(c.streams, ch.ChunkedStreamID)
	}
	c.mu.Unlock()
	if !complete {
		return
	}
	resp := proto.Response{ID: st.reqID}
	if len(st.buf) == st.totalBytes {
		resp.Result = st.buf
	} else {
		resp.Error = &proto.Error{Code: proto.ErrCodeInternal, Message: fmt.Sprintf("helper: chunk reassembly: %d of %d bytes", len(st.buf), st.totalBytes)}
	}
	c.deliver(resp)
}
