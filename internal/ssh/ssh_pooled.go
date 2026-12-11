//go:build nocx_local_ssh

package ssh

// AcquirePooled is the local helper's ref-counted connection pool (AD-4).
// The coordinator resolves the route and authorizes credentials before
// handing the helper the destination. The pool keys the resulting identity
// in PooledSpec.Key and RouteKeys, and passes it to the connection supervisor
// unchanged (nocx-oalo1.4.4). All channels for a live connection share its dial.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shady2k/nocx/internal/connkey"
	gossh "golang.org/x/crypto/ssh"
)

// PooledSpec is one connection to acquire: a destination the CALLER has
// already resolved, the route it is reached through, the identity component of
// the pool key, and the client configuration to dial with.
//
// Host, Port and User are resolved values — an address and an account, never
// an alias — for the reason proto.ProbeParams states: alias resolution and
// ~/.ssh/config merging stay in the coordinator, which is the party that reads
// the config.
type PooledSpec struct {
	// Host is the resolved dial target.
	Host string
	// Port is the resolved port (1-65535).
	Port int
	// User is the resolved account.
	User string
	// Identity is the pool key's credential component: what tells two
	// principals apart on one host+port+user. It is the caller's value and
	// never a derivation of the address — a pool keyed without it would let
	// one credential's transport carry another's traffic, which is the
	// authorization hole AD-4's key exists to close.
	Identity string
	// Config is the client configuration to dial with, complete: its Auth and
	// its HostKeyCallback are the caller's, because the caller is the party
	// that can answer the handshake's two questions (the helper asks the
	// coordinator over the reverse channel and builds this from the answers).
	Config *gossh.ClientConfig
	// Prepare rebuilds request-bound callbacks for each supervisor-owned attempt.
	Prepare func(context.Context) (*gossh.ClientConfig, []PooledHop, error)
	// Admit is the caller's pure, nonblocking check before a supervised lease
	// is issued, including when the transport is already warm.
	Admit func(*PooledConn) error
	// Route is the hosts this destination is reached THROUGH, in dial order:
	// Route[0] is dialed from this machine, each next hop through the one
	// before it, and this spec's own destination through the last. Empty for a
	// direct connection.
	//
	// Its index is also a hop's dial position (PooledHop.Jump = index+1), but
	// only the dial gets to state it: a refusal names the step the failed
	// handshake was dialing, never a reader's guess at the index (ALX-3630
	// review).
	//
	// Each hop carries its own resolved address, its own identity and its own
	// client configuration, because a route is a chain of independent
	// handshakes: the hop's credential and the hop's host key are the
	// coordinator's answers, one hop at a time, exactly as they are for the
	// destination.
	Route []PooledHop
	// Jump is the position of THIS spec's own endpoint in the route's DIAL
	// order: 1 is the endpoint connected first from this machine, and 0 is
	// the destination (or an endpoint whose route nobody numbered).
	//
	// It exists because the position a person reads ("the first jump host of
	// this route") and the position a refusal is about must be the SAME
	// number, and only the DIAL knows which endpoint refused — reconstructing
	// it from the refused address is wrong the moment two steps share a host
	// and account (ALX-3630 review). So the number travels with the endpoint
	// being dialed, set once where the route is built (sshsvc's routeOf),
	// and a hop's own supervised dial carries it in the spec built for it.
	Jump int
	// ProbeInterval is how often the connection should be asked to answer, or
	// zero for the connection manager's default (15 s). It is a request for
	// the one prober's cadence, not an arming: a zero never means "do not
	// probe" (design §5.3, nocx-oalo1.4.3).
	ProbeInterval time.Duration
	// HoldsPlainShell is what this acquire declares: the connection carries
	// the person's terminal, so silence may never end it (design §5.3). Every
	// other holder — sftp, a lane, a forward, a lease — declares false, and the
	// supervisor counts what it is told.
	HoldsPlainShell bool
	// WrapConn, when non-nil, wraps the DESTINATION's network connection after
	// the TCP dial and before the SSH version exchange. It is the seam a caller
	// observes the handshake's stages through (design §5.3): x/crypto has no
	// stage callback, and the connection's first bytes are the first boundary
	// it offers — the server's version line. Nothing is read here beyond "a
	// read happened": the wrapper forwards every byte untouched, and no part of
	// this package inspects what it carries (AD-6).
	WrapConn func(net.Conn) net.Conn
	// HopAcquire, when set, dials ONE hop of Route and answers a borrowed
	// reference to it. The connection manager supplies it, so a hop is a
	// SUPERVISED connection like any other — its own link, watcher, prober and
	// wake probe — instead of a bare pool entry nothing owns (design §5.1.1's
	// second trap; review finding 4). It receives the route BEFORE the hop, in
	// dial order, because a hop is itself reached through the ones above it.
	//
	// Nil keeps this package's own pooling of hops, which is what a probe's
	// unpooled dial and the tests use.
	HopAcquire func(ctx context.Context, hop PooledHop, prefix []PooledHop) (*PooledConn, error)
	// Barrier, when set, asks the connection manager for evidence that the far
	// side is answering, bounded by the context: the release barrier's wait
	// between the two attempts newSession makes. It is a function value
	// because the pool may not import the connection manager, and the answer —
	// one probe, reused if one is already parked — belongs to the party that
	// owns the connection's one prober.
	//
	// Nil means this connection has no prober to ask (a direct dial, a test
	// fake), and the barrier then fails the channel's open rather than sending
	// a second keepalive.
	Barrier func(ctx context.Context) error
}

// PooledHop is one intermediate host a connection is dialed through. It is the
// same four facts the destination is — address, account, pool identity, client
// configuration — because a hop authenticates and is verified exactly as the
// destination is; only its POOLING differs, and that is this package's decision
// rather than the caller's.
type PooledHop struct {
	Host     string
	Port     int
	User     string
	Identity string
	Config   *gossh.ClientConfig
	// Jump is this hop's position in the route's DIAL order (1 = connected
	// first from this machine), as PooledSpec.Jump defines it. It travels
	// with the hop so that the handshake that fails can say which step it
	// was, rather than a reader guessing from the address afterwards.
	Jump int
}

// routeHop is one endpoint this package is about to dial: a PooledHop and the
// destination share this shape, and it exists so the dialing code has one
// parameter type rather than two that agree by convention.
type routeHop struct {
	host     string
	port     int
	user     string
	identity string
	config   *gossh.ClientConfig
	// jump is the endpoint's position in the route's dial order, or 0 for
	// the destination. It is carried into ErrAuthFailed so a refusal names
	// the step the handshake happened on.
	jump int
	// wrap is set on the DESTINATION only: a hop's version exchange is not a
	// stage a person is shown, and reporting one would move the stage path
	// backwards.
	wrap func(net.Conn) net.Conn
}

func (h PooledHop) routeHop() routeHop {
	return routeHop{host: h.Host, port: h.Port, user: h.User, identity: h.Identity, config: h.Config, jump: h.Jump}
}

// addr is the dial address of one endpoint.
func (h routeHop) addr() string { return net.JoinHostPort(h.host, strconv.Itoa(h.port)) }

// Key answers the identity this spec's connection is shared under — THE one
// derivation (nocx-oalo1.4.4). The pool keys its table by it, the supervisor
// keys its state by it, and the carrier passes it across without reassembling
// it, so "which connections are one" has exactly one answer.
//
// The components are the documented rule of poolKey's field list: the resolved
// endpoint, the account, the credential principal and the rendered route. Two
// connections differing in any of them are two connections.
func (s PooledSpec) Key() connkey.Key {
	return connkey.Key{
		Host:     s.Host,
		Port:     s.Port,
		User:     s.User,
		Identity: s.Identity,
		Route:    routeKeyOf(s.Route),
	}
}

// RouteKeys answers the identity of every hop of a route, in dial order: each
// hop's own endpoint plus the route before it, which is exactly the key
// acquireHop has always pooled a hop under. It is the same derivation as Key's,
// applied to each hop.
func RouteKeys(route []PooledHop) []connkey.Key {
	keys := make([]connkey.Key, 0, len(route))
	for i, hop := range route {
		keys = append(keys, connkey.Key{
			Host:     hop.Host,
			Port:     hop.Port,
			User:     hop.User,
			Identity: hop.Identity,
			Route:    routeKeyOf(route[:i]),
		})
	}
	return keys
}

// poolKeyOf is the pool's table key for a derived identity. It is a field
// mapping and carries no rule: the rules — which components, how a route is
// rendered — are PooledSpec.Key's and RouteKeys'.
func poolKeyOf(k connkey.Key) poolKey {
	return poolKey{host: k.Host, port: k.Port, user: k.User, identity: k.Identity, jumpRoute: k.Route}
}

// routeKeyOf renders an ordered route into the pool key's route component.
//
// It is built out of poolKey.jumpRouteKey — the same rendering the
// coordinator's own pool keys use for their bastion — joined the same way the
// coordinator joins a multi-hop chain, so the two pools identify a route by the
// same string and a connection cannot be shared between two different routes.
// An empty route renders empty, which is how a direct connection is spelled.
func routeKeyOf(route []PooledHop) string {
	if len(route) == 0 {
		return ""
	}
	parts := make([]string, 0, len(route))
	for _, hop := range route {
		parts = append(parts, routeComponent(hop.Host, hop.Port, hop.User, hop.Identity))
	}
	return strings.Join(parts, ">")
}

// Borrow answers a borrowed reference over an existing client, whose Close runs
// release instead of a pool release.
//
// It is how a hop's reference is handed to the dialler that rides it: the hop's
// pooled reference belongs to its own supervisor (the connection manager owns
// the hop as a connection), and what the dialler releases when it closes is its
// lease. A nil client is refused by the same callers that refuse a nil
// connection anywhere else.
func Borrow(client *gossh.Client, release func()) *PooledConn {
	return &PooledConn{client: client, release: release}
}

// PooledConn is a borrowed reference to a pooled connection: the caller may
// open channels on Client() for as long as it holds this, and MUST call Close
// when it is done — the connection itself closes when the last reference is
// released (AD-4).
//
// Client() hands out the RAW *gossh.Client on purpose. This seam exists for a
// caller whose whole job is to open channels of kinds this package has no
// lease for (a subsystem stream today, a forward later); wrapping each kind in
// its own interface here would put the helper's channel vocabulary inside the
// coordinator's ssh package, which is the direction AD-8 forbids.
type PooledConn struct {
	client      *gossh.Client
	fingerprint string
	release     func()
	once        sync.Once

	// taint and taintReason bridge to the owning pool's own bookkeeping
	// (ConnPool.Taint / poolHandle.closeReason, spec §5.7, nocx-6q1uh.3).
	// Both are nil for a connection dialed outside the pool (DialAuth):
	// there is no pool entry to taint, and Taint is then a documented no-op
	// rather than a caller error — a probe never carries a writer this
	// mechanism exists for.
	taint       func()
	taintReason func() string
	// dead and tainted are the transport's own facts, read synchronously:
	// whether the library has closed the socket, and whether the pool has
	// retired this connection from new admission.
	dead    func() bool
	tainted func() bool
	// newSession is newSession on the pooledSSHConn this handle borrows: the
	// session-open act with the far side's release of the previous session
	// awaited first. Nil for a connection dialed outside the pool (DialAuth),
	// which is exclusive to its one caller and holds no second caller's
	// session history — see PooledConn.NewSession.
	newSession func() (*gossh.Session, error)
}

// Taint marks this borrowed connection so the pool hands it to no new
// caller again (spec §5.7's first detach): existing siblings — including
// this reference — run to their own end, and it closes when the last of
// them releases, or at once past the helper's detached-writer cap. A no-op
// for a connection this package dialed outside the pool.
func (p *PooledConn) Taint() {
	if p == nil || p.taint == nil {
		return
	}
	p.taint()
}

// TaintReason is the name this connection was closed under by the pool's
// cap (ReasonDetachedWriterCap), or "" otherwise — read by a sibling channel
// to report why ITS OWN session ended (spec §5.7: "the sibling sessions on
// that connection report that reason on exit").
func (p *PooledConn) TaintReason() string {
	if p == nil || p.taintReason == nil {
		return ""
	}
	return p.taintReason()
}

// Fingerprint is the SHA256 fingerprint of the TARGET host's public key as
// presented and verified when this connection was dialed.
//
// It is carried on the reference rather than looked up, because the party that
// reads it is one process away and cannot enumerate the pool: the helper's
// `lease` op answers it, and the coordinator's install path keys CONSENT by it
// (ADR-0023 — the host key is the machine, where a route name is only a proxy
// for one). A connection whose key was never established reports the empty
// string, and the helper refuses an empty one rather than handing out a lease
// whose identity nobody can state.
func (p *PooledConn) Fingerprint() string {
	if p == nil {
		return ""
	}
	return p.fingerprint
}

// Client is the underlying connection.
func (p *PooledConn) Client() *gossh.Client { return p.client }

// Dead reports whether the transport has ended. It is answered synchronously
// from the marker the library's own close sets, not from a watcher: admission
// must refuse a connection that has ended even in the window before any
// goroutine runs (review finding 5).
func (p *PooledConn) Dead() bool {
	if p == nil || p.dead == nil {
		return false
	}
	return p.dead()
}

// Tainted reports whether the pool has retired this connection from new
// admission (a detached writer's cap, a credential rotation).
func (p *PooledConn) Tainted() bool {
	if p == nil || p.tainted == nil {
		return false
	}
	return p.tainted()
}

// NewSession opens a session channel on this connection, re-asking once when
// the far side refuses the request because it is still holding the session this
// connection carried a moment ago.
//
// It is the ONLY place this repository opens a session on a connection more
// than one caller can reach, because the far side's rule is a property of the
// connection rather than of the caller: a host bounds the sessions it grants
// one connection (OpenSSH's MaxSessions, a subsystem included), it releases a
// session the client has just closed only on a later pass of its own event
// loop, and the next request in the same wake-up is refused — which reaches a
// person as `connect failed (open failed)`. A pool that hands out one
// connection to several callers therefore owns the sequencing, and newSession's
// own comment carries the measurements and why a re-ask gated on the refusal,
// rather than a wait before every session, is what closes it without taxing the
// ordinary case.
//
// A connection dialed OUTSIDE the pool (DialAuth) is exclusive to its one
// caller, so it opens its session directly and keeps that behaviour.
func (p *PooledConn) NewSession() (*gossh.Session, error) {
	if p == nil || p.client == nil {
		return nil, errors.New("ssh: pooled connection: no client")
	}
	if p.newSession != nil {
		return p.newSession()
	}
	return p.client.NewSession()
}

// Close releases this reference. The connection stays open for every other
// reference; it closes when the last one goes. Idempotent.
func (p *PooledConn) Close() error {
	if p == nil {
		return nil
	}
	p.once.Do(func() {
		if p.release != nil {
			p.release()
		}
	})
	return nil
}

// AcquirePooled returns a reference to the pooled connection for a resolved
// spec, dialing it if no live connection with the same key exists.
//
// The dial runs through the same dialer the coordinator's own path uses, so the
// context-aware handshake watchdog, the classification of an authentication
// refusal and the known_hosts-free configuration all behave identically — one
// implementation, two callers, which is the whole point of the seam rather than
// a second dialer beside the first.
//
// A ROUTED spec dials its hops the way the coordinator's own jump path does:
// each hop is itself acquired from this same pool (AD-4), so two destinations
// behind one bastion share that bastion's authenticated connection, and the
// bastion's reference is released when the last connection through it is. The
// destination's key is what the pool entry carries — a hop's own fingerprint is
// not what anybody keys consent by (ADR-0023 keys it by the machine a person
// is connecting TO).
func (rc *RealClient) AcquirePooled(ctx context.Context, spec PooledSpec) (*PooledConn, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}

	key := poolKeyOf(spec.Key())

	dial := func(poolKey) (sshClientConn, error) {
		// The TARGET host's fingerprint is captured here, at the one place a
		// helper's dial passes through, because the callback that sees the key
		// is the caller's own (the helper's asks the coordinator what to make
		// of it) and the pool entry is what must carry the answer: a LATER
		// acquisition is a cache hit and runs no handshake at all, so a
		// fingerprint remembered per-acquire would be empty for every lease
		// but the first — and the install path keys consent by it (ADR-0023).
		//
		// The HOPS are deliberately not captured: their keys are verified by
		// the coordinator through the same ask, but the identity a lease
		// reports is the destination's, which is the machine the consent
		// decision is about.
		var fingerprint string
		cfg := *spec.Config
		inner := cfg.HostKeyCallback
		cfg.HostKeyCallback = func(hostname string, remote net.Addr, key gossh.PublicKey) error {
			fingerprint = gossh.FingerprintSHA256(key)
			if inner == nil {
				return errors.New("ssh: pooled connection: no host-key callback")
			}
			return inner(hostname, remote, key)
		}
		conn, err := rc.dialRoute(ctx, spec.Route, routeHop{
			host: spec.Host, port: spec.Port, user: spec.User, identity: spec.Identity, config: &cfg,
			jump: spec.Jump, wrap: spec.WrapConn,
		}, spec.HopAcquire)
		if err != nil {
			if len(spec.Route) == 0 {
				err = classifyLocalNetworkDial(ctx, err, localPrivacyRoute)
			}
			return nil, err
		}
		conn.fingerprint = fingerprint
		conn.barrier = spec.Barrier
		return conn, nil
	}

	handle, err := rc.dial.pool.AcquireDial(ctx, key, dial)
	if err != nil {
		return nil, err
	}
	return rc.borrowPooled(handle)
}

// DialAuth dials a resolved spec ONCE and hands back the connection, without
// touching the pool: the caller owns the whole chain — the hops and the
// destination alike — and closing it closes all of them.
//
// It is what a PROBE rides. A probe answers "does this credential work here",
// it half-applies nothing, and the connection it left behind would be one whose
// lifetime nothing owns; that is why the coordinator's own probe path bypasses
// its pool too, and why this is a method of its own rather than a mode of
// AcquirePooled. A routed probe dials each hop for itself and closes it, which
// is the honest reading of "leaves nothing behind" — including the bastion.
//
// The caller must Close what it is given, as with every PooledConn.
func (rc *RealClient) DialAuth(ctx context.Context, spec PooledSpec) (*PooledConn, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}
	var fingerprint string
	cfg := *spec.Config
	inner := cfg.HostKeyCallback
	cfg.HostKeyCallback = func(hostname string, remote net.Addr, key gossh.PublicKey) error {
		fingerprint = gossh.FingerprintSHA256(key)
		if inner == nil {
			return errors.New("ssh: probe: no host-key callback")
		}
		return inner(hostname, remote, key)
	}
	client, release, err := rc.dialRouteOnce(ctx, spec.Route, routeHop{
		host: spec.Host, port: spec.Port, user: spec.User, identity: spec.Identity, config: &cfg,
		jump: spec.Jump, wrap: spec.WrapConn,
	})
	if err != nil {
		return nil, err
	}
	return &PooledConn{
		client:      client,
		fingerprint: fingerprint,
		release:     release,
	}, nil
}

// validate refuses a spec that cannot be dialed, before anything is dialed. The
// destination and every hop are checked the same way: a hop that is missing an
// address is a route the caller built wrongly, and discovering that at the
// second handshake would mean a connection to nowhere whose failure names the
// wrong thing.
func (s PooledSpec) validate() error {
	if err := validateEndpoint(s.Host, s.Port, s.User, s.Config); err != nil {
		return err
	}
	for i, hop := range s.Route {
		if err := validateEndpoint(hop.Host, hop.Port, hop.User, hop.Config); err != nil {
			return fmt.Errorf("route hop %d: %w", i, err)
		}
	}
	return nil
}

func validateEndpoint(host string, port int, user string, cfg *gossh.ClientConfig) error {
	switch {
	case host == "":
		return fmt.Errorf("ssh: pooled connection: no host")
	case port <= 0 || port > 65535:
		return fmt.Errorf("ssh: pooled connection: port %d", port)
	case user == "":
		return fmt.Errorf("ssh: pooled connection: no user")
	case cfg == nil:
		return fmt.Errorf("ssh: pooled connection: no client configuration")
	}
	return nil
}

// dialRoute answers a pooled reference to an endpoint reached through route,
// acquiring each hop from this same pool.
//
// The recursion is the structure rather than an accident: the last hop is
// acquired with its own pool key and its dial, in turn, acquires the hop before
// it, so the chain is pooled at every level and a second destination through
// the same bastion finds it already there. The reference the destination holds
// releases the hop's, which releases the one before it — the same ownership
// chain the coordinator's own jump dial keeps, one caller out.
func (rc *RealClient) dialRoute(ctx context.Context, route []PooledHop, last routeHop, hopAcquire func(context.Context, PooledHop, []PooledHop) (*PooledConn, error)) (*pooledSSHConn, error) {
	var upstream *PooledConn
	if len(route) > 0 {
		var err error
		if hopAcquire != nil {
			upstream, err = hopAcquire(ctx, route[len(route)-1], route[:len(route)-1])
		} else {
			upstream, err = rc.acquireHop(ctx, route)
		}
		if err != nil {
			// A supervisor can acquire the first hop as a direct destination.
			// Its LAN evidence applies to the hop, not to this routed open.
			var local *localNetworkDialError
			if errors.As(err, &local) {
				return nil, local.Unwrap()
			}
			return nil, err
		}
	}
	var upClient *gossh.Client
	if upstream != nil {
		upClient = upstream.Client()
	}
	client, ended, err := rc.dialEndpoint(ctx, upClient, last)
	if err != nil {
		if upstream != nil {
			_ = upstream.Close()
		}
		return nil, err
	}
	var release func()
	if upstream != nil {
		release = func() { _ = upstream.Close() }
	}
	return &pooledSSHConn{client: client, release: release, ended: ended}, nil
}

// acquireHop answers a pooled reference to the LAST hop of route.
func (rc *RealClient) acquireHop(ctx context.Context, route []PooledHop) (*PooledConn, error) {
	hop := route[len(route)-1]
	hopEndpoint := hop.routeHop()
	key := poolKeyOf(RouteKeys(route)[len(route)-1])
	dial := func(poolKey) (sshClientConn, error) {
		// A hop's own prefix is pooled, not supervised: this is the path a
		// caller that did not supply HopAcquire takes (a probe, a test).
		return rc.dialRoute(ctx, route[:len(route)-1], hopEndpoint, nil)
	}
	handle, err := rc.dial.pool.AcquireDial(ctx, key, dial)
	if err != nil {
		return nil, err
	}
	return rc.borrowPooled(handle)
}

// dialRouteOnce dials an endpoint through route WITHOUT pooling anything, and
// answers a client whose release closes the destination and every hop under it.
func (rc *RealClient) dialRouteOnce(ctx context.Context, route []PooledHop, last routeHop) (*gossh.Client, func(), error) {
	if len(route) == 0 {
		client, _, err := rc.dialEndpoint(ctx, nil, last)
		if err != nil {
			return nil, nil, err
		}
		return client, func() { _ = client.Close() }, nil
	}
	upClient, closeUpstream, err := rc.dialRouteOnce(ctx, route[:len(route)-1], route[len(route)-1].routeHop())
	if err != nil {
		return nil, nil, err
	}
	client, _, err := rc.dialEndpoint(ctx, upClient, last)
	if err != nil {
		closeUpstream()
		return nil, nil, err
	}
	return client, func() {
		_ = client.Close()
		closeUpstream()
	}, nil
}

// dialEndpoint performs the TCP dial and the handshake for ONE endpoint: to the
// address directly when there is no upstream, and through the network of the
// connection before it when there is.
//
// It returns the connection's end marker with the client so holders can
// observe a failed read or close without waiting for the client watcher.
func (rc *RealClient) dialEndpoint(ctx context.Context, upstream *gossh.Client, ep routeHop) (*gossh.Client, *atomic.Bool, error) {
	ended := &atomic.Bool{}
	d := &dialer{client: rc}
	if upstream == nil {
		client, err := d.dialDirect(ctx, ep.addr(), ep.config, ep.host, ep.user, ep.wrap, ended)
		// THE STEP THE HANDSHAKE WAS ON travels with the refusal (ALX-3630
		// review): the direct dial builds the typed error without a route, and
		// this is the one place that knows which endpoint it just dialed.
		var failed *ErrAuthFailed
		if errors.As(err, &failed) {
			failed.Jump = ep.jump
		}
		return client, ended, err
	}
	conn, err := upstream.DialContext(ctx, "tcp", ep.addr())
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("dial %s through the host before it: %w", ep.addr(), err)
	}
	if ep.wrap != nil {
		conn = ep.wrap(conn)
	}
	conn = &endMarked{Conn: conn, ended: ended}
	client, err := d.handshakeOver(ctx, conn, ep.addr(), ep.config)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		// A REFUSED CREDENTIAL IS TYPED HERE TOO (ALX-3630 review). The
		// direct dial answers a rejected sign-in with ErrAuthFailed, and the
		// routed one used to answer a bare handshake failure — so a
		// DESTINATION behind a bastion had its refusal classified as
		// "unclassifiable", the caller that must not dial a refused
		// credential again could not see it, and the open went on to the
		// spawn for a second, identical failed authentication
		// (nocx-1ebrs.18). One shape for one fact, whichever side of a hop
		// the handshake happens on.
		if isAuthError(err) {
			return nil, nil, fmt.Errorf("ssh client conn through a hop: %w",
				&ErrAuthFailed{User: ep.user, Host: ep.host, Jump: ep.jump, Err: err})
		}
		return nil, nil, fmt.Errorf("ssh client conn through a hop: %w", err)
	}
	return client, ended, nil
}

// endMarked makes the transport's end observable to the pool synchronously.
type endMarked struct {
	net.Conn
	ended *atomic.Bool
}

func (c *endMarked) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		// x/crypto can release Session.Wait before either Client.Wait or
		// Close. Publish the failure before handing it to the SSH reader.
		c.ended.Store(true)
	}
	return n, err
}

func (c *endMarked) Close() error {
	// THE MARK GOES FIRST (review verification, finding 5): between the
	// physical close and the store, admission would otherwise see a socket
	// that is closed but a connection that is not. Marking first means the
	// honest answer is never later than the true one.
	c.ended.Store(true)
	return c.Conn.Close()
}

// borrowPooled wraps a pool handle as the borrowed reference callers hold. A
// pool entry that is not this package's own wrapper cannot be handed out as a
// *gossh.Client, and guessing at it would be a type assertion standing in for a
// guarantee.
func (rc *RealClient) borrowPooled(handle *poolHandle) (*PooledConn, error) {
	client, ok := handle.conn.(*pooledSSHConn)
	if !ok {
		rc.dial.pool.Release(handle)
		return nil, fmt.Errorf("ssh: pooled connection: unexpected connection type %T", handle.conn)
	}
	gclient, ok := client.client.(*gossh.Client)
	if !ok {
		rc.dial.pool.Release(handle)
		return nil, fmt.Errorf("ssh: pooled connection: unexpected client type %T", client.client)
	}
	return &PooledConn{
		client:      gclient,
		fingerprint: client.HostKeyFingerprint(),
		release:     func() { rc.dial.pool.Release(handle) },
		taint:       func() { rc.dial.pool.Taint(handle) },
		// The pool's own tainted reason (the detached-writer cap) wins when
		// both could apply; either is a name for "this connection died for
		// a reason a sibling's own Wait() cannot see", and there is exactly
		// one at a time in practice (nocx-y6fh7 item 6, round 3).
		taintReason: handle.closeReason,
		// The session-open act, so every caller that opens one goes through
		// the connection's own record of what it has already carried.
		newSession: client.newSession,
		dead:       client.isDead,
		tainted:    client.Tainted,
	}, nil
}
