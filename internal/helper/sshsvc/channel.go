//go:build nocx_local_ssh

package sshsvc

// The PROXIED-CHANNEL half of the `ssh` service: the pool, the `open`/`close`
// ops, and the bytes in between.
//
// # What this file is for
//
// The owner's invariant is that there is no ssh connection without a helper
// (plan §1-§3), and an invariant about connections is only half a design: a
// connection with no channel on it is a resource nothing uses. So the helper
// opens the channels too — an SFTP subsystem today — and hands the coordinator
// the raw bytes, which is what lets the coordinator's file and install code
// stay exactly where it is while the transport underneath it moves.
//
// # One connection per (destination, identity), channels multiplexed
//
// AD-4's pool, and this service acquires from the coordinator's own ssh
// package rather than keeping one of its own (ssh.RealClient.AcquirePooled):
// one authenticated connection per host+port+user+identity, ref-counted, with
// each channel holding its own reference. So an install and a file listing to
// one host share one transport, and the transport survives the first of them
// ending — which is the whole point of a pool rather than a dial per channel.
//
// The reference is taken per CHANNEL and released when that channel ends,
// whichever end ended it. A channel that is opened and never closed keeps the
// connection alive, and that is deliberate rather than a leak to be collected:
// the coordinator owns the channel's lifetime, and the helper ending a stream
// the caller still holds would be the helper deciding something it was not
// asked about.
//
// # The ordering that makes the open answerable
//
// A caller cannot address a channel before it has been told the channel's id,
// and the id is minted here. So this service must not write a byte of a channel
// until the open's response is on the wire — otherwise the caller's first
// frames arrive for an id it has never heard of and are dropped as orphaned,
// which for an SFTP handshake is a hang.
//
// That is arranged by construction and not by hoping: the channel is registered
// by the handler, but its reader pump starts in ResponseWritten, which the host
// calls AFTER the response frame has been written (host.ResponseObserver). The
// ordering is a happens-before edge on one goroutine, so there is no window to
// lose — see the type's own comment for why "start the pump in the handler"
// would have one.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/helper/sshconn"
	"github.com/shady2k/nocx/internal/helper/sshdial"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/ssh"
	gossh "golang.org/x/crypto/ssh"
)

// channelReadBuf is one read's buffer: the largest payload that still fits in
// ONE TypeChannelData frame (proto.MaxChannelPayloadBytes — the frame bound
// minus the channel header, which is stated there rather than recomputed
// here). A larger read would produce a frame EncodeFrame PANICS on, so the
// bound is the smaller of the two and never the frame bound itself.
const channelReadBuf = proto.MaxChannelPayloadBytes

// errNoChannelCarrier is a connection whose carrier cannot open the channel
// kinds this service serves. It is a capability answer, not a failure: the
// seam's channels are later work (design §5.1.2), and until then only the
// x/crypto carrier speaks them.
var errNoChannelCarrier = errors.New("this connection's carrier offers no channels")

// errBadChannelParams is an open this helper will not perform: a request that
// does not name a destination, a credential, or a kind it implements.
var errBadChannelParams = errors.New("channel params are incomplete")

// errNoSuchChannel is a close for an id this helper does not hold. It is
// reported as success rather than as a refusal (see closeChannel): the
// ordinary caller is a process shutting down.
var errNoSuchChannel = errors.New("this helper holds no such channel")

// mintChannelID mints one channel's identity.
//
// It lives HERE and not in proto because the minting is the HELPER's act — the
// helper is the end that owns the channel, and the coordinator only echoes what
// it was told. A minter in the wire package would be a function whose only
// caller is a build-tagged service, which is a function the dead-code ratchet
// reports as unreachable on every build that does not pass the tag.
//
// Random rather than sequential: the coordinator hands the id back to the
// helper it got it from, so a counter would do, but a value that is also
// unforgeable costs nothing here and removes a class of cross-connection
// mix-ups from anybody reading a log.
func mintChannelID() (proto.ChannelID, error) {
	var id proto.ChannelID
	if _, err := rand.Read(id[:]); err != nil {
		return proto.ChannelID{}, fmt.Errorf("mint a channel id: %w", err)
	}
	return id, nil
}

// openChannel is one live proxied channel.
type openChannel struct {
	id      proto.ChannelID
	conn    *host.Host
	service *Service
	// pool is the pooled reference this channel holds, released when the
	// channel ends. It is nil for a channel a FORWARD accepted: that
	// connection arrived on a listener, the listener holds the reference that
	// keeps the transport alive, and taking a second one per accepted
	// connection would make the listener's death and a stream's death two
	// states where the caller has one.
	pool *pooledConn
	// end is the far side of this channel: a subsystem's stream, or a
	// connection dialed for a direct-tcpip open, or an accepted forwarded
	// connection. Whichever it is, the bytes on it move the same way.
	end remoteEnd
	// owner is the listener this channel arrived on, nil for a channel an op
	// opened. A forwarded channel is registered in the same table an op-opened
	// one is — bytes are routed by id and close is close — and the owner is
	// what lets the listener end the streams it produced.
	owner *openForward

	closeOnce sync.Once
	closeErr  error
}

// remoteEnd is the far side of one proxied channel: where its bytes come from
// and go to, and how it is ended.
//
// It is an interface rather than x/crypto/ssh's Session because the two kinds
// this generation opens have nothing in common below the bytes. A subsystem
// arrives as two pipes on a session (and closing the SESSION is what unblocks a
// write wedged against a server that stopped reading); a direct-tcpip channel
// and a forwarded connection are both a net.Conn. The channel machinery —
// registration, the reader pump, the write path, the close — is identical for
// all three, which is exactly why it is written once against this.
type remoteEnd interface {
	io.Reader
	io.Writer
	Close() error
}

// exitReported is the optional half of a remoteEnd whose far end is a
// PROCESS rather than a stream, and a lane is the only one this generation
// has. It is asked exactly once, from the reader pump after the read loop has
// ended — never from finish's other callers, where the far end is still
// serving and waiting for it would park a close that a person asked for.
type exitReported interface {
	exitStatus() (int, bool)
}

// channelExit asks a channel's far end how it exited, for the closed event.
// A channel that is not a process reports none, and that absence is a fact on
// the wire rather than a zero: an sftp subsystem has no exit status at all.
func channelExit(end remoteEnd) *int32 {
	reported, ok := end.(exitReported)
	if !ok {
		return nil
	}
	code, ok := reported.exitStatus()
	if !ok {
		return nil
	}
	// The range is enforced where the status is READ (laneEnd.exitStatus), so
	// this conversion is total; gosec cannot see across the interface.
	exit := int32(code) // #nosec G115 -- bounded by maxExitStatus at the source
	return &exit
}

// subsystemEnd is a session channel carrying a subsystem.
type subsystemEnd struct {
	sess   *gossh.Session
	stdin  io.WriteCloser
	stdout io.Reader
}

func (e *subsystemEnd) Read(p []byte) (int, error)  { return e.stdout.Read(p) }
func (e *subsystemEnd) Write(p []byte) (int, error) { return e.stdin.Write(p) }
func (e *subsystemEnd) Close() error                { return e.sess.Close() }

// Ops adds the two channel ops to the service's own.
func (s *Service) channelOps() []string { return []string{proto.OpOpen, proto.OpClose} }

// openChannel performs one `ssh.open`.
//
// The handler does everything up to the point of reading bytes: it validates,
// acquires the pooled connection, opens the channel and registers it. The
// reader pump is NOT started here — it is started from ResponseWritten, once
// the caller can address what the pump will write about.
func (s *Service) openChannel(ctx context.Context, p proto.OpenChannelParams) (proto.OpenChannelResult, error) {
	conn, _ := host.ConnectionFrom(ctx).(*host.Host)
	if conn == nil {
		return proto.OpenChannelResult{}, errNoAuthChannel
	}
	if err := validateDestination(p); err != nil {
		return proto.OpenChannelResult{}, err
	}

	pool, end, err := s.dialChannel(ctx, conn, p)
	if err != nil {
		return proto.OpenChannelResult{}, err
	}

	id, err := mintChannelID()
	if err != nil {
		_ = end.Close()
		_ = pool.Close()
		return proto.OpenChannelResult{}, internalRefusal("mint a channel id: %v", err)
	}
	ch := &openChannel{id: id, conn: conn, pool: pool, end: end}

	if err := s.registerChannel(ch); err != nil {
		_ = end.Close()
		_ = pool.Close()
		return proto.OpenChannelResult{}, err
	}

	s.log.Info("ssh: channel opened",
		"channel", id.String(), "kind", string(p.Kind),
		"host", p.Destination.Host, "port", p.Destination.Port, "user", p.Destination.User)
	return proto.OpenChannelResult{Channel: id}, nil
}

// registerChannel puts one channel in the table bytes, closes and the reader
// pump are routed through. An id the helper already holds is refused rather
// than overwritten — two channels under one id is a stream whose bytes go
// somewhere nobody can predict — and with 128 random bits that is a bug in
// this process rather than a collision anybody will meet.
func (s *Service) registerChannel(ch *openChannel) error {
	s.mu.Lock()
	if s.channels == nil {
		s.channels = make(map[proto.ChannelID]*openChannel)
	}
	if _, exists := s.channels[ch.id]; exists {
		s.mu.Unlock()
		return internalRefusal("channel id collision")
	}
	ch.service = s
	s.channels[ch.id] = ch
	s.mu.Unlock()
	return nil
}

// channel leaves the channel registered until its remote close completes.
// A concurrent ssh.close must see the same close, not false absence.
func (s *Service) channel(id proto.ChannelID) *openChannel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.channels[id]
}

// dialChannel acquires the pooled connection and opens the requested kind of
// channel on it. On any failure the pooled reference is released before
// returning, so a refused subsystem does not leave a pool entry behind that
// nothing owns.
func (s *Service) dialChannel(ctx context.Context, conn *host.Host, p proto.OpenChannelParams) (*pooledConn, remoteEnd, error) {
	pool, err := s.acquirePooled(ctx, conn, p.Destination, p.AcceptOnTrust, p.HostKeyFingerprint, false, 0)
	if err != nil {
		return nil, nil, err
	}

	switch p.Kind {
	case proto.ChannelSFTP:
		end, err := openSubsystemStream(pool, "sftp")
		if err != nil {
			_ = pool.Close()
			return nil, nil, classifyChannelError(err)
		}
		return pool, end, nil
	case proto.ChannelDirectTCPIP:
		c, err := sshdial.DialDirectTCP(pool.Client(), net.JoinHostPort(p.Target.Host, strconv.Itoa(p.Target.Port)))
		if err != nil {
			_ = pool.Close()
			return nil, nil, classifyChannelError(err)
		}
		return pool, c, nil
	default:
		// validateDestination has already refused this, so reaching it means
		// the two disagree — which is a bug in this process and not a caller's
		// mistake, and saying so is cheaper than a silently refused channel.
		_ = pool.Close()
		return nil, nil, fmt.Errorf("%w: kind %q", errBadChannelParams, p.Kind)
	}
}

// acquirePooled dials or reuses the one pooled connection for a destination,
// with the client configuration this helper authenticates under.
//
// fingerprint is the CALLER's own expectation about the host key, empty when
// it has none: it is enforced in front of the coordinator's verdict, because a
// host that changed between the caller's own check and this dial satisfies the
// verdict's question and not the caller's (pinnedHostKey's own note). A pane's
// shell channel is the caller that pins one, which is why this is a parameter
// rather than a second acquisition function: one connection per destination is
// AD-4's rule and two paths to it would be two answers.
// keepalive and onLiveness are honoured regardless of whether THIS call
// dials or joins an already-pooled connection: ssh.PooledConn.ArmKeepalive
// is what decides, and it is safe to call on every acquisition because dial
// order is not the same question as "which caller wants a prober"
// (nocx-y6fh7 item 6 — measured against an integrated pane, where the
// shell-integration bundle's own sftp publish reliably dials the same
// destination first, which is what a cache-miss-only arm silently lost). A
// shell channel is the one caller that ever passes a non-nil onLiveness;
// every other caller passes zero and nil, which is a no-op through
// ArmKeepalive's own guard and never claims the connection's one prober.
func (s *Service) acquirePooled(ctx context.Context, conn *host.Host, d proto.SSHDestination, acceptOnTrust bool, fingerprint string, holdsPlainShell bool, probeInterval time.Duration) (*pooledConn, error) {
	release, err := s.holdDaemon()
	if err != nil {
		return nil, err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	// THE DESTINATION IS KEPT WHERE THE CONNECTION IS MADE, which is the one
	// funnel every holder goes through (a shell, a lane, a forward, a lease, a
	// probe op). A coordinator that restarted must redial what it finds, and a
	// connection id is a digest over the account, the credential principal and
	// the route — it names a connection and cannot be turned back into one.
	s.rememberDestination(d)
	attemptID := d.SignAttemptID
	d.SignAttemptID = ""
	// The supervisor keeps Prepare for later reconnects. Only the initial
	// dial for this acquisition may echo the pane-open attempt ID.
	var initialDial atomic.Bool
	initialDial.Store(attemptID != "")
	defer initialDial.Store(false)
	ep := endpointOf(d)
	cfg, err := s.clientConfig(ctx, conn, ep, acceptOnTrust, true)
	if err != nil {
		return nil, err
	}
	if fingerprint != "" {
		cfg.HostKeyCallback = pinnedHostKey(cfg.HostKeyCallback, fingerprint)
	}
	route, err := s.routeOf(ctx, conn, d, acceptOnTrust, true)
	if err != nil {
		return nil, err
	}
	var admit func(*ssh.PooledConn) error
	if fingerprint != "" {
		admit = func(pooled *ssh.PooledConn) error {
			if pooled.Fingerprint() != fingerprint {
				return &ssh.ErrHostKeyPinMismatch{Fingerprint: pooled.Fingerprint(), Expected: fingerprint}
			}
			return nil
		}
	}
	lease, err := s.client.Acquire(ctx, ssh.PooledSpec{
		Admit:    admit,
		Host:     ep.Host,
		Port:     ep.Port,
		User:     ep.User,
		Identity: ssh.WireConnectionIdentity(d.Identity),
		Config:   cfg,
		Route:    route,
		Prepare: func(attemptCtx context.Context) (*gossh.ClientConfig, []ssh.PooledHop, error) {
			dial := d
			if initialDial.Swap(false) {
				dial.SignAttemptID = attemptID
			}
			fresh, configErr := s.clientConfig(attemptCtx, conn, endpointOf(dial), acceptOnTrust, true)
			if configErr != nil {
				return nil, nil, configErr
			}
			if fingerprint != "" {
				fresh.HostKeyCallback = pinnedHostKey(fresh.HostKeyCallback, fingerprint)
			}
			hops, routeErr := s.routeOf(attemptCtx, conn, dial, acceptOnTrust, true)
			return fresh, hops, routeErr
		},
		HoldsPlainShell: holdsPlainShell,
		ProbeInterval:   probeInterval,
	})
	if err != nil {
		// THE STEP IS NAMED WHERE THE ERROR IS STILL TYPED. Classification
		// returns a refusal that carries no cause — it is a state, not a
		// wrapper (proto.Refusal.Unwrap) — so the endpoint the handshake
		// failed for has to be read off the dial's own error HERE, before it
		// becomes that state (ALX-3630 review).
		classified := classifyChannelError(err)
		var refusal *proto.Refusal
		if errors.As(classified, &refusal) {
			nameRefusedStep(refusal, err)
		}
		return nil, classified
	}
	pooled, ok := sshconn.Pooled(lease.Link())
	if !ok {
		// A carrier that offers no channels yet is a transport this service
		// cannot serve Files, Git, ports or tunnels over (design §5.1.2 defers
		// them); saying so is better than a nil dereference one call later.
		lease.Release()
		return nil, fmt.Errorf("%w: this connection's carrier offers no channels", errNoChannelCarrier)
	}
	held := &pooledConn{lease: lease, pool: pooled, releaseDaemon: release}
	release = nil
	// THE ONE READER the supervisor's state has until the wire carries it
	// (stage 3): which steps this connection passed, and how long it took. It
	// is Debug because it is per acquisition, and it is the line a developer
	// reads when a host is slow rather than broken.
	steps := lease.Steps()
	if len(steps) > 0 {
		log.From(ctx).Debug("ssh: pooled connection acquired",
			"host", ep.Host, "port", ep.Port, "user", ep.User,
			"path", stepPath(steps), "elapsed_ms", stepElapsed(steps))
	}
	return held, nil
}

// stepPath renders the connection's state path as the sentence a person reads:
// "opening(resolve) -> opening(tcp) -> connected".
func stepPath(steps []hostconn.Step) string {
	var b strings.Builder
	for i, step := range steps {
		if i > 0 {
			b.WriteString(" -> ")
		}
		b.WriteString(step.State.String())
	}
	return b.String()
}

// stepElapsed is the whole path's duration, in milliseconds, from the
// monotonic readings the supervisor recorded.
func stepElapsed(steps []hostconn.Step) int64 {
	if len(steps) < 2 {
		return 0
	}
	return int64(steps[len(steps)-1].At-steps[0].At) / int64(time.Millisecond)
}

// openSubsystemStream opens a session channel and starts one subsystem on it.
//
// The order matters and is the reason this is a function rather than four lines
// in the switch: the session is left open until the subsystem request is
// answered, because closing it while the request is in flight would turn a
// refusal into a transport error.
func openSubsystemStream(pool *pooledConn, subsystem string) (*subsystemEnd, error) {
	sess, err := pool.NewSession()
	if err != nil {
		return nil, err
	}
	if subErr := sess.RequestSubsystem(subsystem); subErr != nil {
		_ = sess.Close()
		return nil, subErr
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	return &subsystemEnd{sess: sess, stdin: stdin, stdout: stdout}, nil
}

// ResponseWritten starts the channel's reader pump, or a listener's accept
// loop, once the open's or the forward's answer is on the wire
// (host.ResponseObserver). It is the same edge for a LANE: a lane's bytes are
// keyed by the id its open answered with, so a pump started in the handler
// could write about a stream the caller cannot address yet.
//
// Both are deferred starts for the SAME reason, and it is worth saying once
// where both are dispatched: what either writes about is keyed by an id the
// coordinator learns FROM the response, so a pump or a loop started in the
// handler could put a frame on the wire describing something the caller cannot
// address yet — bytes dropped as orphaned, for the sftp handshake that is a
// hang, and for a forwarded connection a stream nobody can read.
func (s *Service) ResponseWritten(_ context.Context, op string, result any, delivery host.AnswerDelivery) {
	switch op {
	case proto.OpOpen, proto.OpLane:
		res, ok := result.(proto.OpenChannelResult)
		if !ok {
			return
		}
		s.mu.Lock()
		ch := s.channels[res.Channel]
		s.mu.Unlock()
		if ch == nil {
			return
		}
		if delivery.Withdrawn {
			// The caller withdrew before the answer reached it: the id never
			// arrived anywhere, so nobody can close this channel and a lane
			// must not publish the shell-or-exec fact farhelper installs on.
			// End the remote side and release the pooled reference here.
			ch.abandon()
			return
		}
		if op == proto.OpLane {
			// The server accepted the exec request and the caller holds the
			// channel id: this link now carries a live exec channel, the
			// shell-or-exec fact C9 and farhelper wait for.
			ch.pool.lease.SetShellReady(true)
		}
		go ch.pumpToCoordinator(s.log)
	case proto.OpForward:
		s.forwardResponseWritten(result)
	}
}

// pumpToCoordinator moves the remote end's bytes to the coordinator, and
// reports the end of the stream when it comes.
//
// The end is a NOTIFICATION and not a zero-length frame — a write of no bytes
// is a legitimate frame, so end-of-stream has to be said out loud
// (proto.EventChannelClosed). It is sent after the loop, so every byte that did
// arrive has already been written on the same wire: the coordinator's reader
// sees them all before the close, and never a hole it cannot name.
func (c *openChannel) pumpToCoordinator(log *slog.Logger) {
	buf := make([]byte, channelReadBuf)
	var cause string
	for {
		n, err := c.end.Read(buf)
		if n > 0 {
			// No copy: SendChannelData frames the bytes before it returns,
			// under the host's writer mutex.
			if werr := c.conn.SendChannelData(proto.ChannelFrame{Channel: c.id, Payload: buf[:n]}); werr != nil {
				cause = "the helper could not write to the coordinator: " + werr.Error()
				break
			}
		}
		if err != nil {
			// io.EOF leaves the cause EMPTY, and that is parity rather than a
			// gap: x/crypto/ssh reports a channel's end — including one whose
			// transport died under it — as io.EOF, and the coordinator's own
			// pooled lease read that same signal through this same library
			// before the dial moved here. What names a LOST TRANSPORT is a
			// watcher, and both of them are where they belong: the forward's
			// own (forward.go's pool.Wait) and the helper connection's (the
			// coordinator's lease).
			if !errors.Is(err, io.EOF) {
				cause = err.Error()
			}
			break
		}
	}
	// The close result remains on the channel for an explicit close request.
	_ = c.finish(cause, channelExit(c.end))
}

// ChannelData routes bytes the coordinator wrote to one channel. An id this
// helper does not hold is logged and dropped: the coordinator either closed it
// already or is writing to a stream that ended, and there is nothing on this
// side that could answer it.
func (s *Service) ChannelData(_ context.Context, f proto.ChannelFrame) {
	s.mu.Lock()
	ch := s.channels[f.Channel]
	s.mu.Unlock()
	if ch == nil {
		s.log.Warn("channel data dropped: no such channel", "channel", f.Channel.String(), "bytes", len(f.Payload))
		return
	}
	if _, err := ch.end.Write(f.Payload); err != nil {
		// A write that fails ends THIS channel and nothing else: the pool
		// holds one connection for many channels, and a stream the remote
		// end closed says nothing about the others.
		s.log.Info("ssh: channel write failed", "channel", f.Channel.String(), "error", err)
		_ = ch.finish(fmt.Sprint(err), nil)
	}
}

// closeChannel ends one channel: the far end is closed first — which is what
// unblocks a read or write wedged against a server that stopped talking — and
// the pooled reference is released after it.
//
// An id this helper does not hold is answered as CLOSED rather than refused.
// The caller is ordinarily a process shutting down, and a second close is not
// a disagreement about state; refusing it would make an idempotent act look
// like a failure, which is how a shutdown path starts logging errors nobody
// can act on. It is still not silent: errNoSuchChannel is logged.
func (s *Service) closeChannel(id proto.ChannelID) (proto.CloseChannelResult, error) {
	if id.IsZero() {
		return proto.CloseChannelResult{}, fmt.Errorf("%w: no channel id", errBadChannelParams)
	}
	ch := s.channel(id)
	if ch == nil {
		s.log.Debug("ssh: close for an unknown channel", "channel", id.String(), "err", errNoSuchChannel)
		return proto.CloseChannelResult{}, nil
	}
	// A close the COORDINATOR asked for carries no exit status, and that is
	// not an omission: asking for the far process's status here would wait for
	// a bridge that is still serving somebody, because nothing has ended it
	// yet — the close itself is what ends it.
	if err := ch.finish("", nil); err != nil {
		return proto.CloseChannelResult{}, fmt.Errorf("close remote channel: %w", err)
	}
	return proto.CloseChannelResult{}, nil
}

// finish ends a channel once: it tells the coordinator the stream is over
// (unless the coordinator is the one that ended it), closes the far end and
// releases the pooled reference.
//
// cause is the helper's sentence for an end nobody asked for, empty for an
// ordinary one.
func (c *openChannel) finish(cause string, exit *int32) error {
	c.closeOnce.Do(func() {
		c.closeErr = c.end.Close()
		if errors.Is(c.closeErr, io.EOF) {
			c.closeErr = nil // The peer already ended the stream.
		}
		// A forwarded channel's listener holds the pooled reference.
		_ = c.pool.Close()
		if c.owner != nil {
			c.owner.forget(c.id)
		}
		// Publish only after closing the remote end. Exposure of the event
		// cannot race a retry into false absence while that close blocks.
		_ = c.conn.SendNotification(proto.Notification{
			Service: proto.ServiceSSH,
			Event:   proto.EventChannelClosed,
			Params:  proto.ChannelClosedEvent{Channel: c.id, Error: cause, Exit: exit},
		})
		if c.closeErr == nil {
			c.service.forgetChannel(c)
		}
	})
	return c.closeErr
}

// abandon ends a channel whose open answer reached nobody. The caller never
// learned its id, so there is no one to address a closed notification to and
// no later close request to answer: the remote end is closed, the pooled
// reference released, and the table forgets it at once. A lane's readiness is
// never published for such a channel (laneEnd.Close clears it if it was set,
// and ResponseWritten publishes it only for a delivered answer).
func (c *openChannel) abandon() {
	c.closeOnce.Do(func() {
		c.closeErr = c.end.Close()
		if errors.Is(c.closeErr, io.EOF) {
			c.closeErr = nil // The peer already ended the stream.
		}
		_ = c.pool.Close()
		if c.owner != nil {
			c.owner.forget(c.id)
		}
		c.service.forgetChannel(c)
	})
}

func (s *Service) forgetChannel(c *openChannel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.channels[c.id] == c {
		delete(s.channels, c.id)
	}
}

// validateDestination refuses an open that cannot be performed before anything
// is dialed. It mirrors validateProbe field for field and adds the kind and
// its target, because the ops take the same destination and a difference
// between them would be a second answer to "is this dialable".
func validateDestination(p proto.OpenChannelParams) error {
	if err := validateDestinationAddress(p.Destination); err != nil {
		return err
	}
	switch p.Kind {
	case proto.ChannelSFTP:
		if p.Target != nil {
			// A target on a subsystem open is a caller that believes it is
			// getting something else, and the failure it would otherwise meet
			// is a working channel to the wrong thing.
			return fmt.Errorf("%w: kind %q takes no target", errBadChannelParams, p.Kind)
		}
	case proto.ChannelDirectTCPIP:
		if p.Target == nil {
			return fmt.Errorf("%w: kind %q needs a target", errBadChannelParams, p.Kind)
		}
		if err := validateTarget(*p.Target); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: kind %q is not one this helper opens", errBadChannelParams, p.Kind)
	}
	return nil
}

// validateDestinationAddress is the half of an open's validation that every op
// taking a destination shares.
//
// It checks the ROUTE as well as the destination, and it checks it here rather
// than at the dial for the reason every validator in this file exists: a hop
// with no address is a request this helper cannot perform, and discovering that
// at the second handshake would mean a connection to nowhere whose failure
// names the wrong machine.
func validateDestinationAddress(d proto.SSHDestination) error {
	if err := validateEndpointAddress(d.Host, d.Port, d.User); err != nil {
		return err
	}
	if err := validateIdentity(d.Identity); err != nil {
		return err
	}
	for i, hop := range d.Jumps {
		if err := validateEndpointAddress(hop.Host, hop.Port, hop.User); err != nil {
			return fmt.Errorf("route hop %d: %w", i, err)
		}
		if err := validateIdentity(hop.Identity); err != nil {
			return fmt.Errorf("route hop %d: %w", i, err)
		}
	}
	return nil
}

// validateEndpointAddress is the address half, shared by a destination and
// every hop of a route: they are the same three facts and a difference between
// them would be a second answer to "is this dialable".
func validateEndpointAddress(host string, port int, user string) error {
	switch {
	case host == "":
		return fmt.Errorf("%w: no host", errBadChannelParams)
	case port <= 0 || port > 65535:
		return fmt.Errorf("%w: port %d", errBadChannelParams, port)
	case user == "":
		return fmt.Errorf("%w: no user", errBadChannelParams)
	}
	return nil
}

// validateTarget refuses an address this helper will not connect to, before
// anything is dialed. A port of 0 is refused rather than passed on: the far
// side would answer a connection to port 0 with a refusal of its own, and "the
// server refused" is a worse sentence for a caller's own mistake than this one.
func validateTarget(t proto.ChannelTarget) error {
	switch {
	case t.Host == "":
		return fmt.Errorf("%w: no target host", errBadChannelParams)
	case t.Port <= 0 || t.Port > 65535:
		return fmt.Errorf("%w: target port %d", errBadChannelParams, t.Port)
	}
	return nil
}

// classifyChannelError types a channel's failure in the coordinator's own
// vocabulary: a far side that will not give the channel is channel_refused, a
// host key nobody has recorded or one that changed are their own two refusals
// with the evidence attached, and anything else is a lost connection.
//
// The dial half is classifyDialRefusal, which the LEASE classifies with as well
// (probeops.go): one vocabulary for "what a dial failed with", because a lease
// and a channel are two ways of asking the same connection for something.
//
// ONE refused code for the two refusal points — the session and the subsystem
// request — because a caller cannot act differently on them: either way this
// host will not serve that channel. The sentence carries which one it was, so
// the distinction survives for whoever reads the error.
//
// The two host-key arms are the load-bearing part and they come FIRST. A
// handshake that stopped at the host key is not a failed connection: it is the
// coordinator's own accept flow waiting to be asked, and reporting it as a
// transport failure would leave a person staring at "could not open a channel"
// while the sheet they needed was never raised.
func classifyChannelError(err error) error {
	var pinned *ssh.ErrHostKeyPinMismatch
	if errors.As(err, &pinned) {
		return &proto.Refusal{
			Code: proto.ErrCodeHostKeyPinMismatch, Message: pinned.Error(),
			Details: hostKeyEvidence(pinned.Addr, pinned.Addr, pinned.KeyAlgo, pinned.Key, pinned.Fingerprint, pinned.Expected),
		}
	}
	var refusal *proto.Refusal
	if errors.As(err, &refusal) {
		return refusal
	}
	// The channel-shaped refusals come first, because they are not dial
	// outcomes and no classifier for a handshake knows them: the server would
	// not open the channel at all, it would not start the subsystem on the one
	// it did open, or it answered a forward request with `false`.
	var openErr *gossh.OpenChannelError
	if errors.As(err, &openErr) {
		return &proto.Refusal{Code: proto.ErrCodeChannelRefused, Message: err.Error()}
	}
	if errors.Is(err, sshdial.ErrForwardRefused) {
		return &proto.Refusal{Code: proto.ErrCodeChannelRefused, Message: err.Error()}
	}
	// x/crypto/ssh answers a refused subsystem request with a fixed sentence
	// pinned by go.mod at v0.54.0 — the same string internal/ssh's own
	// openSFTPSubsystem partitions on. It is checked here rather than by
	// importing that package's sentinel because the sentinel means "the
	// subsystem was refused" to a caller that dialed itself, and the caller
	// here is one process away from that.
	if err.Error() == "ssh: subsystem request failed" {
		return &proto.Refusal{Code: proto.ErrCodeChannelRefused, Message: err.Error()}
	}

	// Everything else is a DIAL outcome, classified by the one function that
	// owns that vocabulary (`classifyDialRefusal`).
	if refusal, ok := classifyDialRefusal(err); ok {
		return refusal
	}
	// A failure nobody can classify stays this helper's own (`internal`)
	// rather than being folded into a class that would send somebody to
	// look at the host (the probe path's own rule, one op over).
	return fmt.Errorf("open a channel: %w", err)
}

// classifyDialRefusal types what a DIAL failed with, in the vocabulary the
// coordinator already switches on, and reports false when nothing could be
// said about it.
//
// It is the dial half of classifyChannelError, extracted for its second
// caller: the LEASE (probeops.go's `lease`) dials exactly as a channel open
// does, and before this it answered with an unclassified error — so a server
// that refused the credential reached the coordinator as `internal` rather
// than as `rejected`, which is the difference between "stop, the credential is
// wrong" and "something went wrong in the helper" (nocx-1ebrs.18). Two ops
// that dial must speak one vocabulary; that is why this is shared rather than
// copied.
//
// A refusal this coordinator sent back is returned first and unchanged: a
// sealed vault reaches a person as the state it is (the probe's own rule).
func classifyDialRefusal(err error) (*proto.Refusal, bool) {
	var refusal *proto.Refusal
	if errors.As(err, &refusal) {
		return refusal, true
	}
	if ssh.IsLocalNetworkUnreachable(err) {
		details, _ := json.Marshal(proto.SSHUnreachableDetails{DirectLocalNetwork: true})
		return &proto.Refusal{Code: string(proto.ProbeUnreachable), Message: fmt.Sprint(err), Details: details}, true
	}
	var knownHosts *ssh.ErrKnownHostsParse
	if errors.As(err, &knownHosts) {
		var details json.RawMessage
		if knownHosts.Path != "" {
			if raw, merr := json.Marshal(proto.KnownHostsFailure{Path: knownHosts.Path, Line: knownHosts.Line}); merr == nil {
				details = raw
			}
		}
		return &proto.Refusal{
			Code:    proto.ErrCodeKnownHostsInvalid,
			Message: fmt.Sprint(knownHosts),
			Details: details,
		}, true
	}
	outcome, detail, unclassified := ssh.ClassifyProbeError(err)
	if unclassified != nil {
		return nil, false
	}
	code := string(outcome)
	var details json.RawMessage
	var unknown *ssh.ErrUnknownHostKey
	var changed *ssh.ErrHostKeyMismatch
	switch {
	case errors.As(err, &unknown):
		details = hostKeyEvidence(unknown.Addr, unknown.KnownHostsAddr, unknown.KeyAlgo, unknown.Key, unknown.Fingerprint, "")
	case errors.As(err, &changed):
		details = hostKeyEvidence(changed.Addr, changed.KnownHostsAddr, changed.KeyAlgo, changed.Key, changed.Fingerprint, changed.Expected)
	}
	return &proto.Refusal{Code: code, Message: detail, Details: details}, true
}

// hostKeyEvidence marshals what the coordinator needs to rebuild its own typed
// error. A payload that will not marshal yields nil details rather than an
// error: the refusal is the answer, and losing the evidence degrades it to the
// less helpful half of itself rather than to no answer at all.
func hostKeyEvidence(addr, knownHostsAddr, algorithm string, key []byte, fingerprint, expected string) json.RawMessage {
	raw, err := json.Marshal(proto.HostKeyEvidence{
		Addr:           addr,
		KnownHostsAddr: knownHostsAddr,
		Algorithm:      algorithm,
		Key:            key,
		Fingerprint:    fingerprint,
		Expected:       expected,
	})
	if err != nil {
		return nil
	}
	return raw
}
