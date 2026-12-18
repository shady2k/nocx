//go:build nocx_local_ssh

// Package sshsvc is the helper's `ssh` service: the ONE place an ssh
// connection is dialed on this machine.
//
// # Why it is build-tagged, and why that is the point rather than a detail
//
// The helper runs on every machine, including hosts nobody here controls, and
// the SAME BYTES are both deployed there and installed here (D11). An ssh
// client is the one thing the deployed copy must not carry, so the two are
// different builds and only a build flag can tell them apart: `make helpers`
// builds the deployable artifacts untagged, and nocx_local_ssh — what
// `make helper-local` passes — links a client into the copy installed here.
//
// A helper built without the tag therefore has NO ssh service at all, and this
// is deliberate rather than a gap: it answers `unknown_service` to every op,
// which is an answer a coordinator can act on and the honest one for a machine
// that cannot dial (nocx-50w7p.1, plan §1).
//
// # What the helper can and cannot do here
//
// It dials, and that is all. It holds no secret at rest, writes no
// known_hosts, links no `ssh/knownhosts` (a forbidden import in this binary,
// enforced by internal/helper/deploy's dependency test), and cannot decide
// anything a person decides:
//
//   - the password to present is asked for over the connection that asked for
//     the probe, one challenge at a time;
//   - a signature is asked for the same way, with the private key never
//     leaving the coordinator;
//   - a host key it has never seen is ASKED about, and the answer it acts on
//     is the coordinator's verdict rather than a rule it could apply itself.
//
// # Which connection, when there is more than one
//
// A helper daemon serves several coordinators at once (D12's same-UID trust),
// so "the coordinator" is not a property of the process — it is a property of
// the REQUEST. The connection a request arrived on travels with it
// (host.WithConnection), and that is the one this service asks: a reader
// attached by coordinator A must never have its credentials answered by
// coordinator B, which is the defect the request-scoped connection exists to
// make impossible. A request that arrives with no connection on it cannot be
// answered at all, and is refused by name rather than guessed at.
package sshsvc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/connkey"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/ssh"
	gossh "golang.org/x/crypto/ssh"
)

// Client is the daemon's ssh client, as this service uses it: dial a
// throwaway connection for a probe, and acquire a REF-COUNTED POOLED
// connection for a channel.
//
// Two methods rather than one because the two ops genuinely differ — a probe
// leaves nothing behind by design, a channel holds a pooled reference for its
// whole life — and one seam rather than two because both are the same
// question ("this machine's ssh client") asked of the same object. A helper
// given two seams could be wired with two clients, which is two pools for one
// host and the state AD-4 exists to prevent.
//
// It is an interface rather than the concrete *ssh.RealClient for the reason
// every seam in this repository is one — a test can then drive the service
// without a network — but NOT to hide the ssh package: the classification of a
// probe failure is ssh.ClassifyProbeError's, and the pool is ssh.RealClient's,
// on purpose, because a second vocabulary or a second pool for one fact is
// what AD-8 exists to prevent.
type Client interface {
	// DialAuth dials one RESOLVED destination — through its route when it has
	// one — and answers a borrowed connection the caller must close. It is the
	// probe's dial: nothing is pooled, so closing it closes the hops too.
	DialAuth(ctx context.Context, spec ssh.PooledSpec) (*ssh.PooledConn, error)
	// Acquire borrows a reference to the connection for a resolved
	// destination, dialing it if the supervisor holds none. The caller owns
	// the reference and must Close it; the connection itself closes when the
	// last reference does.
	Acquire(ctx context.Context, spec ssh.PooledSpec) (*hostconn.Lease, error)
	// WatchConnection subscribes to one connection's observations, starting
	// with the state it is in now, and answers the function that ends the
	// subscription. It is how a pane learns the dial's stages before its own
	// shell exists (design §5.5, §5.6): the supervisor is the one party that
	// knows, and a watcher holds no reference and closes nothing.
	WatchConnection(key connkey.Key, fn func(hostconn.Facts)) func()
	// ConnectionFacts answers every connection this helper's supervisors hold,
	// in the table's own stable order. It is how the `connections` op answers a
	// coordinator that restarted (design §5.10, scenario 7).
	ConnectionFacts() []hostconn.Facts
	// WatchConnections registers fn for every connection this helper holds and
	// every one it creates afterwards, starting with each existing connection's
	// current observation. It answers the function that ends the subscription.
	WatchConnections(fn func(hostconn.Facts)) func()
	// Disconnect implements the explicit wire disconnect operation. Pane
	// reconnection uses RegisterReconnect to register the attempt atomically.
	Disconnect(key connkey.Key) bool
	RetainConnection(key connkey.Key, policy string) func()
	RegisterReconnect(key connkey.Key, expectedSeq uint64) error
}

// ProbeTimeout bounds one probe's handshake. It is the same number the
// coordinator's own probe path uses when a profile names none (ReadyTimeout's
// default), so a probe does not silently change its budget by moving to the
// helper. The caller's context bounds it too: the dial and the handshake are
// both context-aware, and the tighter of the two wins.
const ProbeTimeout = 30 * time.Second

// The named refusals this service raises itself.
var (
	// errNoAuthChannel is the state the owner's plan calls by this name (plan
	// §2): a helper with no coordinator connection to ask. An open is always
	// coordinator-initiated, so a dial here never lacks one; a RE-DIAL after a
	// coordinator replacement can, and the answer is this refusal — never a
	// hang, never a stored fallback, never a retry loop.
	errNoAuthChannel = errors.New("this helper has no coordinator connected to ask for credentials")
	// errBadProbeParams is a probe the helper will not send: a request that
	// does not name a host, a port, a user and material to authenticate with.
	// It is refused before anything is dialed, because a dial that cannot
	// authenticate would report the server's refusal as if it were an answer
	// about the credential.
	errBadProbeParams = errors.New("probe params are incomplete")
)

// Service answers the `ssh` service's ops on this helper.
//
// One instance serves every connection (the daemon constructs it once, beside
// the sessions), which is why it holds no per-connection state: what a request
// needs from its connection is carried on the request's context, not here.
type Service struct {
	client   Client
	log      *slog.Logger
	admitSSH func() (func(), error)

	// mu guards channels and forwards: the proxied channels and remote
	// listeners this daemon holds, across every connection it serves. The
	// service is process-scoped (one per daemon, beside the sessions) while
	// the ssh connections are per-COORDINATOR, so the registry is one map and
	// the identity of a channel is its random 128-bit id rather than anything
	// derived from a connection.
	mu       sync.Mutex
	channels map[proto.ChannelID]*openChannel
	forwards map[proto.ForwardID]*openForward
	// toolSockets are the far-side tool sockets this helper serves: one per
	// pane whose shell runs on a far host (nocx-e2bws). They live in the same
	// registry as the forwards and for the same reason — the service is
	// process-scoped while the connections are per-coordinator, so identity is
	// a random id and not anything derived from a connection — and they are a
	// SECOND table rather than entries in the first because what they carry is
	// not the same thing: a forward hands its connections to the coordinator
	// as channels, while a tool socket pipes them into an endpoint itself,
	// with a pane record written first.
	toolSockets map[proto.ForwardID]*toolSocket
	// leases are the probe leases: pooled references held for a coordinator
	// that wants its probes answered on one transport. They live in the same
	// registry as the channels and for the same reason — the service is
	// process-scoped while the connections are per-coordinator, so identity is
	// a random id and not anything derived from a connection (lease_id.go).
	leases map[proto.LeaseID]*probeLease
	// connectionWatches is one observation subscription per (coordinator
	// connection, connection), started by the `connection` op — BEFORE the
	// publish that may dial — and ended by a failed write. One per connection
	// and not one per pane: panes share a connection, and duplicates would be
	// the same fact sent twice to one coordinator.
	connectionWatches map[connectionWatchKey]*connectionWatch
	// connectionsWatches is one subscription per COORDINATOR CONNECTION to the
	// whole connection table, started by the `connections` op (nocx-oalo1.6.2).
	// A coordinator that holds it needs no per-connection subscription: the
	// table covers every connection including the ones created later, and a
	// second subscription would put one observation on the wire twice. It ends
	// the same way — a failed write — and that failure releases every hold this
	// coordinator had, because nobody is listening at all.
	connectionsWatches map[*host.Host]*connectionWatch
	paneHolds          map[paneHoldKey]paneHold
	// destinations are the RESOLVED destinations this helper was asked to
	// acquire, keyed by the connection id they derive. They are kept because a
	// coordinator that restarted must redial what it finds and the connection id
	// is a digest: a digest names a connection and cannot be turned back into an
	// address, an account and a credential reference.
	//
	// The bound is the supervisor table's, and for the same reason: a supervisor
	// lives for the life of the process, one per connection a person caused, so
	// this map holds exactly as many entries as `connections` can report. It is
	// written where a destination is TURNED INTO a connection — the same place
	// the key is derived — so there is no second derivation to disagree with.
	destinations map[string]proto.SSHDestination
}

// Compile-time proof that this satisfies the host's registerable service and
// the refusal coder that puts its codes on the wire.
var (
	_ host.Service      = (*Service)(nil)
	_ host.RefusalCoder = (*Service)(nil)
)

// New builds the service over the daemon's ssh client.
func New(client Client, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{client: client, log: log}
}

// SetAdmission connects SSH resource ownership to the daemon lifecycle before serving.
func (s *Service) SetAdmission(admit func() (func(), error)) { s.admitSSH = admit }

func (s *Service) holdDaemon() (func(), error) {
	if s.admitSSH == nil {
		return func() {}, nil
	}
	return s.admitSSH()
}

// Name is the service name the coordinator addresses (proto.ServiceSSH).
func (s *Service) Name() string { return proto.ServiceSSH }

// Ops lists the ops THIS side answers. The reverse ops of the same service are
// answered by the coordinator, not here, and they are deliberately absent:
// host.Register refuses a service that declares an op with no params type, and
// a helper that claimed to answer `sign` would be claiming to hold key
// material it does not have.
func (s *Service) Ops() []string {
	ops := append(append(append([]string{proto.OpProbe, proto.OpConnection, proto.OpConnections, proto.OpDisconnect, proto.OpReconnect, proto.OpReleaseConnection}, s.channelOps()...), s.forwardOps()...), s.probeOps()...)
	ops = append(ops, s.laneOps()...)
	return append(ops, s.toolSocketOps()...)
}

// ParamsSchema declares the shape of each op. D3 is enforced off this table:
// no field here may be a free-form string list, and none is — a probe takes a
// host, a port, a user and a credential reference.
func (s *Service) ParamsSchema(op string) *host.Schema {
	switch op {
	case proto.OpProbe:
		return host.SchemaFor(proto.ProbeParams{})
	case proto.OpConnection:
		return host.SchemaFor(proto.ConnectionParams{})
	case proto.OpConnections:
		return host.SchemaFor(proto.ConnectionsParams{})
	case proto.OpReconnect:
		return host.SchemaFor(proto.ReconnectParams{})
	case proto.OpReleaseConnection:
		return host.SchemaFor(proto.ReleaseConnectionParams{})
	case proto.OpDisconnect:
		return host.SchemaFor(proto.DisconnectParams{})
	case proto.OpOpen:
		return host.SchemaFor(proto.OpenChannelParams{})
	case proto.OpClose:
		return host.SchemaFor(proto.CloseChannelParams{})
	case proto.OpForward:
		return host.SchemaFor(proto.ForwardParams{})
	case proto.OpUnforward:
		return host.SchemaFor(proto.UnforwardParams{})
	case proto.OpLease:
		return host.SchemaFor(proto.LeaseParams{})
	case proto.OpUnlease:
		return host.SchemaFor(proto.UnleaseParams{})
	case proto.OpUname:
		return host.SchemaFor(proto.UnameParams{})
	case proto.OpHome:
		return host.SchemaFor(proto.HomeParams{})
	case proto.OpCompletion:
		return host.SchemaFor(proto.CompletionParams{})
	case proto.OpCommandNames:
		return host.SchemaFor(proto.CommandNamesParams{})
	case proto.OpInflate:
		return host.SchemaFor(proto.InflateParams{})
	case proto.OpRetireGeneration:
		return host.SchemaFor(proto.RetireGenerationParams{})
	case proto.OpLane:
		return host.SchemaFor(proto.LaneParams{})
	case proto.OpToolSocket:
		return host.SchemaFor(proto.ToolSocketParams{})
	}
	return nil
}

// RefusesCancel: no. A probe is short, it half-applies nothing — it dials, it
// authenticates, it closes — and a probe that hangs is exactly the request a
// person wants to be able to give up on.
func (s *Service) RefusesCancel(string) bool { return false }

// Refusal names this service's refusals for the wire. The important one is a
// refusal the COORDINATOR sent back: the helper asked for material and the
// coordinator's vault is sealed, so the answer must return to the coordinator's
// caller as the state it is — the vault error the renderer already turns into
// an unlock — rather than as an opaque helper failure.
func (s *Service) Refusal(err error) (string, json.RawMessage) {
	var refusal *proto.Refusal
	if errors.As(err, &refusal) {
		return refusal.Code, refusal.Details
	}
	switch {
	case errors.Is(err, errNoAuthChannel):
		return proto.ErrCodeNoAuthChannel, nil
	case errors.Is(err, errBadProbeParams), errors.Is(err, errBadChannelParams),
		errors.Is(err, errBadLeaseParams), errors.Is(err, errBadLaneParams),
		errors.Is(err, errBadToolSocketParams):
		return proto.ErrCodeBadParams, nil
	}
	return "", nil
}

// Call dispatches one op.
func (s *Service) Call(ctx context.Context, op string, params json.RawMessage) (any, error) {
	switch op {
	case proto.OpProbe:
		var p proto.ProbeParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadProbeParams, err)
			}
		}
		return s.probe(ctx, p)
	case proto.OpConnection:
		var p proto.ConnectionParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadProbeParams, err)
			}
		}
		return s.connection(ctx, p)
	case proto.OpConnections:
		return s.connections(ctx)
	case proto.OpReconnect:
		var p proto.ReconnectParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if err := validateDestinationAddress(p.Destination); err != nil {
			return nil, err
		}
		if err := s.client.RegisterReconnect(s.rememberDestination(p.Destination), p.ExpectedSeq); err != nil {
			return nil, err
		}
		return proto.ReconnectResult{Registered: true}, nil
	case proto.OpReleaseConnection:
		var p proto.ReleaseConnectionParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return s.releaseConnection(ctx, p), nil
	case proto.OpDisconnect:
		var p proto.DisconnectParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadProbeParams, err)
			}
		}
		return s.disconnect(p)
	case proto.OpOpen:
		var p proto.OpenChannelParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadChannelParams, err)
			}
		}
		return s.openChannel(ctx, p)
	case proto.OpClose:
		var p proto.CloseChannelParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadChannelParams, err)
			}
		}
		return s.closeChannel(p.Channel)
	case proto.OpForward:
		var p proto.ForwardParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadChannelParams, err)
			}
		}
		return s.forward(ctx, p)
	case proto.OpUnforward:
		var p proto.UnforwardParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadChannelParams, err)
			}
		}
		return s.unforward(p.Forward)
	case proto.OpLease:
		var p proto.LeaseParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadLeaseParams, err)
			}
		}
		return s.lease(ctx, p)
	case proto.OpUnlease:
		var p proto.UnleaseParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadLeaseParams, err)
			}
		}
		return s.unlease(p.Lease)
	case proto.OpUname:
		var p proto.UnameParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadLeaseParams, err)
			}
		}
		return s.uname(ctx, p)
	case proto.OpHome:
		var p proto.HomeParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadLeaseParams, err)
			}
		}
		return s.home(ctx, p)
	case proto.OpCompletion:
		var p proto.CompletionParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadLeaseParams, err)
			}
		}
		return s.completion(ctx, p)
	case proto.OpInflate:
		var p proto.InflateParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadLeaseParams, err)
			}
		}
		return s.inflate(ctx, p)
	case proto.OpRetireGeneration:
		var p proto.RetireGenerationParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("%w: %w", errBadLeaseParams, err)
		}
		return s.retireGeneration(ctx, p)
	case proto.OpCommandNames:
		var p proto.CommandNamesParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadLeaseParams, err)
			}
		}
		return s.commandNames(ctx, p)
	case proto.OpLane:
		var p proto.LaneParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadLaneParams, err)
			}
		}
		return s.openLane(ctx, p)
	case proto.OpToolSocket:
		var p proto.ToolSocketParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadToolSocketParams, err)
			}
		}
		return s.toolSocket(ctx, p)
	}
	return nil, fmt.Errorf("ssh: no op %q on this service", op)
}

// probe dials one host, authenticates with the credential the coordinator
// named, reports how far it got, and closes. It leaves nothing behind: no
// pooled connection, no session, no shell — the same discipline the
// coordinator's own pool-bypassing probe has, and for the same reason. A probe
// answers "does this credential work here", and a connection held open to
// answer it would be a resource whose lifetime nothing owns.
func (s *Service) probe(ctx context.Context, p proto.ProbeParams) (proto.ProbeResult, error) {
	conn, _ := host.ConnectionFrom(ctx).(*host.Host)
	if conn == nil {
		return proto.ProbeResult{}, errNoAuthChannel
	}
	if err := validateProbe(p); err != nil {
		return proto.ProbeResult{}, err
	}
	ep := endpointOf(p.Destination)
	// A probe answers a question the product asked itself: it never stops to
	// ask a person, so its signatures carry no passphrase request
	// (ADR-zb1e12cx).
	route, err := s.routeOf(ctx, conn, p.Destination, p.AcceptOnTrust, false)
	if err != nil {
		return proto.ProbeResult{}, err
	}
	gcfg, err := s.clientConfig(ctx, conn, ep, p.AcceptOnTrust, false)
	if err != nil {
		return proto.ProbeResult{}, err
	}
	// The probe is the ONE op that must report WHICH host key it met, because
	// the coordinator stores it: `host-key-unknown` is first contact with a
	// machine, and a probe that could not say which key it saw would make two
	// machines indistinguishable in the settings surface's own record. So the
	// callback is wrapped — the verdict is still the coordinator's, and this
	// only watches what the verdict was about.
	seen := &seenHostKey{}
	gcfg.HostKeyCallback = observeHostKey(gcfg.HostKeyCallback, seen)

	// The probe dials the whole ROUTE — every hop and the destination — and
	// pools none of it: what it answers is whether this credential works here,
	// and a connection it left behind (a bastion's included) would be one whose
	// lifetime nothing owns. The hops' keys are verified by the coordinator
	// through the same asks the destination's is.
	pool, err := s.client.DialAuth(ctx, ssh.PooledSpec{
		Host: ep.Host, Port: ep.Port, User: ep.User,
		Identity: ssh.WireConnectionIdentity(p.Destination.Identity),
		Config:   gcfg,
		Route:    route,
	})
	if err != nil {
		// A refusal the COORDINATOR answered is separated FIRST, and that order
		// is the whole point of this branch rather than a detail of it.
		//
		// The refusal arrives inside the handshake — the password callback
		// returns it, x/crypto wraps what a callback returned as "handshake
		// failed", and the dial seam wraps that as an authentication failure —
		// so by the time it is here it LOOKS exactly like a rejected
		// credential. Classifying it as one is the defect this arm exists to
		// prevent: a sealed vault would reach a person as "wrong password",
		// and they would go and check the host while the sheet they needed was
		// never raised. The chain is preserved (`%w` the whole way), so the
		// refusal can be recovered rather than inferred from its text.
		var refusal *proto.Refusal
		if errors.As(err, &refusal) {
			if refusal.Code == proto.ErrCodeNeedsInteractive {
				// The one refusal that is really an ANSWER: the credential
				// exists and cannot be used without a person, which is what the
				// coordinator's own probe reports when it meets an encrypted key
				// with no passphrase (ssh.ErrEncryptedKey).
				return proto.ProbeResult{Outcome: proto.ProbeNeedsInteractive, Detail: refusal.Message}, nil
			}
			return proto.ProbeResult{}, refusal
		}
		outcome, detail, unclassified := ssh.ClassifyProbeError(err)
		if unclassified != nil {
			// Never collapsed into `rejected`: a failure nobody can classify
			// is not the server refusing a credential, and reporting it as one
			// would send a person to look at the host.
			return proto.ProbeResult{}, fmt.Errorf("probe: %w", unclassified)
		}
		return proto.ProbeResult{
			Outcome:     proto.ProbeOutcome(outcome),
			Detail:      detail,
			Fingerprint: seen.fingerprint,
			HostKey:     hostKeyEvidenceOf(err),
		}, nil
	}
	_ = pool.Close()
	return proto.ProbeResult{Outcome: proto.ProbeAccepted, Detail: "ok", Fingerprint: seen.fingerprint}, nil
}

// seenHostKey is what one handshake saw of the key it was offered, whether the
// verdict accepted it or refused it.
type seenHostKey struct {
	addr        string
	algorithm   string
	fingerprint string
	key         []byte
}

// observeHostKey wraps a host-key callback so the offered key is recorded
// before the verdict is decided.
//
// It watches and does not decide: the callback underneath is still the one
// that asks the coordinator, and an offer this process never answers still
// leaves the evidence behind — which is the case that matters, because a
// refused key is exactly the one a person is shown.
func observeHostKey(inner gossh.HostKeyCallback, seen *seenHostKey) gossh.HostKeyCallback {
	return func(addr string, remote net.Addr, key gossh.PublicKey) error {
		seen.addr = addr
		seen.algorithm = key.Type()
		seen.fingerprint = gossh.FingerprintSHA256(key)
		seen.key = key.Marshal()
		return inner(addr, remote, key)
	}
}

// hostKeyEvidenceOf is the evidence a host-key outcome carries, taken from the
// TYPED error the callback raised rather than rebuilt from what this function
// happened to see: the error is where the coordinator's verdict landed, and it
// is the only place the recorded fingerprint of a `changed` key exists.
//
// Nil for every other failure, and nil for success: an `accepted` probe carries
// a fingerprint and no evidence, because there is nothing to decide.
func hostKeyEvidenceOf(err error) *proto.HostKeyEvidence {
	var unknown *ssh.ErrUnknownHostKey
	if errors.As(err, &unknown) {
		return &proto.HostKeyEvidence{
			Addr: unknown.Addr, KnownHostsAddr: unknown.KnownHostsAddr,
			Algorithm: unknown.KeyAlgo, Key: unknown.Key, Fingerprint: unknown.Fingerprint,
		}
	}
	var changed *ssh.ErrHostKeyMismatch
	if errors.As(err, &changed) {
		return &proto.HostKeyEvidence{
			Addr: changed.Addr, KnownHostsAddr: changed.KnownHostsAddr,
			Algorithm: changed.KeyAlgo, Key: changed.Key,
			Fingerprint: changed.Fingerprint, Expected: changed.Expected,
		}
	}
	return nil
}

// validateProbe refuses a probe that cannot be dialed before anything is
// dialed. The declared schema is what the contract layer checks; this is what
// the running helper checks, and the reason both exist is that a schema is a
// document and this is a decision.
func validateProbe(p proto.ProbeParams) error {
	if err := validateDestinationAddress(p.Destination); err != nil {
		return fmt.Errorf("%w (probe)", err)
	}
	return nil
}

// validateIdentity refuses an identity this helper could not offer.
//
// It is one switch over the CLOSED SET of auth kinds, and each arm states what
// its kind needs rather than sharing a rule the kinds do not share: a password
// names material, a key names the QUEUE of keys it will declare — each with the
// public half it must present and a reference to sign through — and an
// interactive rung names NOTHING, because the person is the credential and a
// reference there would name something that does not exist.
//
// Each arm also refuses what belongs to another kind, in both directions. That
// is not defensive noise: `additionalProperties: false` means the schema
// decides what may be SENT, and this decides what may be DONE with it, so a
// payload the contract layer would accept as shaped correctly must still be
// refused here if it says two different things about how to authenticate.
func validateIdentity(id proto.SSHIdentity) error {
	switch id.Auth {
	case proto.SSHAuthInteractive:
		if id.Credential != nil || len(id.Keys) != 0 {
			// An interactive rung that carries material is a caller that
			// believes it is sending a credential, and answering it as a
			// prompt would ask a person for something already in hand.
			return fmt.Errorf("%w: interactive auth carries no credential", errBadProbeParams)
		}
		if id.PromptAfterKeys {
			// The flag follows KEYS; an interactive identity is already the
			// rung it would follow, so carrying it says two different
			// things about how to authenticate (the same rule the material
			// checks above enforce).
			return fmt.Errorf("%w: interactive auth cannot also ask for a rung after keys", errBadProbeParams)
		}
		return nil
	case proto.SSHAuthPassword:
		if id.Credential == nil || id.Credential.Ref == "" {
			return fmt.Errorf("%w: no credential reference", errBadProbeParams)
		}
		if len(id.Keys) != 0 {
			return fmt.Errorf("%w: password auth carries keys", errBadProbeParams)
		}
		if id.PromptAfterKeys {
			return fmt.Errorf("%w: password auth cannot also ask for a rung after keys", errBadProbeParams)
		}
		return nil
	case proto.SSHAuthKey:
		if id.Credential != nil {
			// A key identity carries its material in the queue, one reference
			// per key: a bare credential beside it would name a key with no
			// public half to declare, which is the shape that cannot be
			// offered at all.
			return fmt.Errorf("%w: key auth names its keys, not a credential", errBadProbeParams)
		}
		if len(id.Keys) == 0 {
			// A key identity with no key cannot be offered: the helper would
			// have to learn the key from somewhere, and the only somewhere is
			// the coordinator, whose answer to "which key" is the queue the
			// caller already built.
			return fmt.Errorf("%w: key auth with no public key", errBadProbeParams)
		}
		for i, key := range id.Keys {
			if key.Credential.Ref == "" {
				return fmt.Errorf("%w: key %d names no credential", errBadProbeParams, i)
			}
			if len(key.PublicKey) == 0 {
				return fmt.Errorf("%w: key %d carries no public key", errBadProbeParams, i)
			}
			if _, err := gossh.ParsePublicKey(key.PublicKey); err != nil {
				return fmt.Errorf("%w: key %d is not a public key: %w", errBadProbeParams, i, err)
			}
		}
		return nil
	}
	return fmt.Errorf("%w: auth %q is not one this helper knows", errBadProbeParams, id.Auth)
}

// dialEndpoint is one endpoint this helper is about to dial, in the shape the
// client configuration and the coordinator's asks need it: the address, the
// account, the identity, and the address this endpoint's host key is stored
// under.
//
// It exists because a destination and a hop are the same thing to every caller
// below this line — each is dialed, each is authenticated through the reverse
// channel and each has its key verified by the coordinator — and two parameter
// lists that agree by convention would eventually agree about the wrong one.
type dialEndpoint struct {
	Host string
	Port int
	User string
	// Identity is what to authenticate with here: this hop's own credential,
	// never the destination's.
	Identity proto.SSHIdentity
	// KnownHostsAddr is the storage identity the coordinator gave for this
	// endpoint; empty means the dial address.
	KnownHostsAddr    string
	HostKeyAlgorithms []string
	// ConnectionName and ProfileID correlate a password ask back to the
	// connection it is for (nocx-y6fh7 item 4, round 3), echoed unchanged
	// from proto.SSHDestination. Both empty for a hop, which carries no
	// such fields at all — a jump host is not a saved connection a person's
	// remember checkbox could bind to.
	ConnectionName string
	ProfileID      string
	SignAttemptID  string
}

// addr is the dial address of one endpoint.
func (e dialEndpoint) addr() string { return net.JoinHostPort(e.Host, strconv.Itoa(e.Port)) }

// storageAddr is the address the coordinator looks this endpoint's host key up
// under: what it sent, or the dial address when it sent nothing — which is what
// a direct connection's storage identity is, and the only one a hop can have.
func (e dialEndpoint) storageAddr() string {
	if e.KnownHostsAddr != "" {
		return e.KnownHostsAddr
	}
	return e.addr()
}

// endpointOf is the destination half of the conversion.
func endpointOf(d proto.SSHDestination) dialEndpoint {
	return dialEndpoint{
		Host: d.Host, Port: d.Port, User: d.User,
		Identity: d.Identity, KnownHostsAddr: d.KnownHostsAddr, HostKeyAlgorithms: d.HostKeyAlgorithms,
		ConnectionName: d.ConnectionName, ProfileID: d.ProfileID, SignAttemptID: d.SignAttemptID,
	}
}

// hopEndpointOf is the hop half. A hop carries the same five facts, because a
// route is a chain of ordinary handshakes rather than one longer address.
func hopEndpointOf(h proto.SSHHop) dialEndpoint {
	return dialEndpoint{
		Host: h.Host, Port: h.Port, User: h.User,
		Identity: h.Identity, KnownHostsAddr: h.KnownHostsAddr, HostKeyAlgorithms: h.HostKeyAlgorithms,
	}
}

// routeOf builds the hops a dial passes through, each with the client
// configuration the coordinator's own answers produce: the identity's one auth
// method, and the host-key callback that asks the coordinator about THIS hop's
// key.
//
// The order is the wire's, which is the coordinator's: Jumps[0] is the hop
// adjacent to the destination and the LAST one is dialed first from this
// machine (ssh.PooledSpec.Route). Nothing is re-ordered or re-derived here — a
// helper that sorted or de-duplicated a route would be deciding which machines
// a connection passes through.
//
// THE ONE THING STAMPED IS THE DIAL POSITION (ALX-3630 review): the dial
// connects Jumps[0] first (dialRouteOnce and acquireHop recurse into the prefix
// before dialing the endpoint they were asked for), so Jumps[0] is step 1. A
// refusal reports the position it dialed, which is the number a person reads,
// instead of a reader trying to recover a step from an address two steps can
// share.
func (s *Service) routeOf(ctx context.Context, conn *host.Host, d proto.SSHDestination, acceptOnTrust, askPerson bool) ([]ssh.PooledHop, error) {
	if len(d.Jumps) == 0 {
		return nil, nil
	}
	route := make([]ssh.PooledHop, 0, len(d.Jumps))
	for i, hop := range d.Jumps {
		ep := hopEndpointOf(hop)
		ep.SignAttemptID = d.SignAttemptID
		cfg, err := s.clientConfig(ctx, conn, ep, acceptOnTrust, askPerson)
		if err != nil {
			return nil, fmt.Errorf("route hop %d: %w", i, err)
		}
		route = append(route, ssh.PooledHop{
			Host: hop.Host, Port: hop.Port, User: hop.User,
			Identity: ssh.WireConnectionIdentity(hop.Identity),
			Config:   cfg,
			Jump:     i + 1,
		})
	}
	return route, nil
}

// clientConfig builds the ONE client configuration this helper dials with.
//
// Shared by the probe and by every channel op, and by the forward op, because a
// second builder would be a second answer to "how does this helper
// authenticate" — and the two would first disagree about the arm that matters:
// a config offering more than one method for a STORED secret is password
// spraying against somebody else's host, and a config with no host-key
// callback is one that trusts whatever answers.
//
// A STORED secret (password or key) still offers exactly one method — that
// half of the rule is unchanged. The interactive rung is the one exception,
// and it is not spraying: nothing stored is repeated under a second name,
// every method asks the SAME live person the SAME question, and the server
// only ever sees an answer once a person has given one. Offering both is what
// "ask a person, whichever method the server speaks" means when the server's
// own supported set (`password`, `keyboard-interactive`) is unknown until the
// handshake states it. Which RELAY a method asks through differs, and it is
// the point rather than an inconsistency: `keyboard-interactive` carries the
// server's own questions with no connection behind them (OpPrompt), while a
// bare `password` challenge is a question about THIS connection's own
// credential and is asked through the coordinator's connection-password
// requester instead (OpPasswordPrompt, round 3) — one relay per subject, not
// two relays for one.
func (s *Service) clientConfig(ctx context.Context, conn *host.Host, ep dialEndpoint, acceptOnTrust, askPerson bool) (*gossh.ClientConfig, error) {
	cfg := &gossh.ClientConfig{
		User:              ep.User,
		HostKeyCallback:   s.hostKeyCallback(ctx, conn, acceptOnTrust, ep.storageAddr()),
		HostKeyAlgorithms: ep.HostKeyAlgorithms,
		Timeout:           ProbeTimeout,
	}
	if err := s.configureAuth(ctx, conn, ep, cfg, askPerson); err != nil {
		return nil, err
	}
	return cfg, nil
}

// configureAuth builds the authentication policy for one handshake.
// Credentials are resolved lazily at the server's challenge.
func (s *Service) configureAuth(ctx context.Context, conn *host.Host, ep dialEndpoint, cfg *gossh.ClientConfig, askPerson bool) error {
	switch ep.Identity.Auth {
	case proto.SSHAuthPassword:
		cfg.Auth = []gossh.AuthMethod{gossh.PasswordCallback(func() (string, error) {
			var out proto.SecretResult
			err := conn.Ask(ctx, proto.ServiceSSH, proto.OpSecret, proto.SecretParams{
				Credential: ep.Identity.CredentialOf(),
				Purpose:    proto.PurposePassword,
			}, &out)
			if err != nil {
				return "", askRefusal(err)
			}
			return string(out.Secret), nil
		})}
		return nil

	case proto.SSHAuthInteractive:
		cfg.Auth = s.interactiveMethods(ctx, conn, ep)
		return nil

	case proto.SSHAuthKey:
		signers := make([]*reverseSigner, 0, len(ep.Identity.Keys))
		for i, offer := range ep.Identity.Keys {
			pub, err := gossh.ParsePublicKey(offer.PublicKey)
			if err != nil {
				// Unreachable through validateIdentity, which parses every
				// entry before anything is dialed; kept because the alternative
				// is a nil signer inside the method, which the handshake would
				// answer for with a panic rather than a refusal.
				return fmt.Errorf("%w: key %d: public key: %w", errBadProbeParams, i, err)
			}
			// EVERY IDENTITY IS NAMED AS IT IS OFFERED, by FINGERPRINT and
			// never by material (nocx-1ebrs.18). The line exists because "the
			// server refused a public key" says nothing about WHICH key was
			// offered: the right key refused and the wrong key offered are two
			// different defects with one log line otherwise, and telling them
			// apart cost a night of bisection. A fingerprint is a one-way
			// function of a public key, which the server sees anyway.
			//
			// It is one line per identity per handshake, so a burst of
			// re-authentications is counted rather than hidden: that is the
			// visible bound nocx-1ebrs.18 asks for.
			s.log.Info("ssh: offering an identity",
				"host", ep.Host, "user", ep.User, "index", i,
				"fingerprint", gossh.FingerprintSHA256(pub), "keyType", pub.Type())
			signers = append(signers, &reverseSigner{
				ctx: ctx, conn: conn, cred: offer.Credential, pub: pub, log: s.log,
				// The attempt the signature belongs to, echoed from the
				// destination the coordinator handed this dial, and whether
				// this dial may stop to ask a person (ADR-zb1e12cx). The
				// coordinator decides whether it actually asks.
				attempt: proto.SignAttempt{
					ID:          ep.SignAttemptID,
					Connection:  ep.ConnectionName,
					ProfileID:   ep.ProfileID,
					Host:        ep.Host,
					Port:        ep.Port,
					User:        ep.User,
					Interactive: askPerson,
				},
			})
		}
		if ep.Identity.PromptAfterKeys {
			cfg.Auth = s.interactiveMethods(ctx, conn, ep)
		}
		cfg.AuthCallback = keyAuthCallback(signers)
		return nil
	}
	return fmt.Errorf("%w: auth %q is not one this helper knows", errBadProbeParams, ep.Identity.Auth)
}

// keyAuthCallback gives each signer its own publickey attempt on the same
// connection. PublicKeys aborts the method on a signing error, and the static
// method list cannot retry a name it already tried.
func keyAuthCallback(signers []*reverseSigner) gossh.ClientAuthCallback {
	return func(auth *gossh.ClientAuthContext) (gossh.AuthMethod, error) {
		const method = "publickey"
		next := 0
		for _, completed := range [][]string{auth.TriedMethods, auth.PartialSuccessMethods} {
			for _, name := range completed {
				if name == method {
					next++
				}
			}
		}
		if next < len(signers) && slices.Contains(auth.AllowedMethods, method) {
			return gossh.PublicKeys(signers[next]), nil
		}
		// A later key rejected on its query can erase x/crypto's last signing
		// error. Once keys are exhausted, preserve the passphrase request
		// ahead of the account-password fallback in ClientConfig.Auth.
		for _, signer := range signers[:next] {
			if signer.needsPassphrase != nil {
				return nil, signer.needsPassphrase
			}
		}
		return nil, nil
	}
}

// interactiveMethods is the prompt rung, spelled once: the method pair a
// PERSON answers, on whichever of the server's two password-shaped methods it
// actually offers — each through its OWN relay, because the two are different
// questions with different owners (clientConfig's own comment): the server's
// own keyboard-interactive questions travel to the coordinator verbatim
// through OpPrompt, and a bare `password` challenge — which carries
// no question of its own, RFC 4252 §8's challenge is bare — is asked
// through the coordinator's own connection-password ask
// (askPassword, OpPasswordPrompt), the same one a direct dial's
// prompt rung uses, so it reaches the "Password for {profile}"
// dialog with its remember checkbox rather than a bare box with no
// connection to name (nocx-y6fh7 item 4, round 3).
//
// One definition, two carriers: the interactive identity offers it alone, and
// a key identity with PromptAfterKeys offers it after its keys
// (nocx-1ebrs.44). A second spelling of the pair would be two answers to
// "how does a person answer this host".
func (s *Service) interactiveMethods(ctx context.Context, conn *host.Host, ep dialEndpoint) []gossh.AuthMethod {
	return []gossh.AuthMethod{
		gossh.KeyboardInteractive(func(_, _ string, questions []string, echos []bool) ([]string, error) {
			return s.askInteractive(ctx, conn, ep, questions, echos)
		}),
		gossh.PasswordCallback(func() (string, error) {
			return s.askPassword(ctx, conn, ep)
		}),
	}
}

// askInteractive relays one keyboard-interactive challenge to the coordinator
// and answers what a person said.
//
// The order and the count are the protocol's: the answers go back in the order
// the questions arrived, one per question. A coordinator that answers a
// different number of them has answered a different question, which is a
// refusal and not something to pad — a handshake that sent a short list would
// have the library answer the missing ones with empty strings, i.e. try an
// empty password.
func (s *Service) askInteractive(ctx context.Context, conn *host.Host, ep dialEndpoint, questions []string, echos []bool) ([]string, error) {
	hostconn.ReportAttempt(ctx, hostconn.Event{Kind: hostconn.NeedsPerson, Wait: hostconn.WaitPassword})
	defer hostconn.ReportAttempt(ctx, hostconn.Event{Kind: hostconn.PersonAnswered})
	if len(questions) == 0 {
		return nil, internalRefusal("the server asked a keyboard-interactive challenge with no questions")
	}
	if len(echos) != len(questions) {
		// The protocol pairs them — x/crypto builds both lists from the
		// server's own request — so a mismatch is this process's bug rather
		// than a hostile peer's. It is refused as this helper's own failure
		// rather than answered with a default, because "which questions are
		// secret" is exactly the fact a default gets silently wrong: it either
		// hides an answer a person needs to read, or prints one they do not.
		return nil, internalRefusal(
			"the server asked %d question(s) with %d echo flag(s)", len(questions), len(echos))
	}
	prompts := make([]proto.Prompt, len(questions))
	for i, q := range questions {
		prompts[i] = proto.Prompt{Prompt: q, Echo: echos[i]}
	}
	var out proto.PromptResult
	if err := conn.Ask(ctx, proto.ServiceSSH, proto.OpPrompt, proto.PromptParams{
		Host: ep.Host, Port: ep.Port, User: ep.User,
		Prompts: prompts,
	}, &out); err != nil {
		return nil, askRefusal(err)
	}
	if len(out.Answers) != len(prompts) {
		return nil, internalRefusal(
			"the coordinator answered %d of %d prompts", len(out.Answers), len(prompts))
	}
	return out.Answers, nil
}

// askPassword asks the coordinator's OWN connection-password ask for the one
// live person who is this connection's credential, over the interactive
// rung's bare `password` method (nocx-y6fh7 item 4, round 3).
//
// It is a DIFFERENT reverse op from askInteractive/OpPrompt on purpose: a
// password ask correlates to the connection it belongs to (ep.ConnectionName,
// ep.ProfileID, both echoed from the destination the coordinator itself
// resolved), so the coordinator answers it through the SAME requester a
// direct dial's own prompt rung uses — the "Password for {profile}" dialog
// with its remember checkbox (ADR-0017) — rather than inventing a second,
// profile-blind box for one question. OpPrompt stays the server's own
// keyboard-interactive questions, which carry no profile and no remember
// concept at all.
func (s *Service) askPassword(ctx context.Context, conn *host.Host, ep dialEndpoint) (string, error) {
	hostconn.ReportAttempt(ctx, hostconn.Event{Kind: hostconn.NeedsPerson, Wait: hostconn.WaitPassword})
	defer hostconn.ReportAttempt(ctx, hostconn.Event{Kind: hostconn.PersonAnswered})
	var out proto.PasswordPromptResult
	if err := conn.Ask(ctx, proto.ServiceSSH, proto.OpPasswordPrompt, proto.PasswordPromptParams{
		Connection: ep.ConnectionName,
		ProfileID:  ep.ProfileID,
		Host:       ep.Host, Port: ep.Port, User: ep.User,
	}, &out); err != nil {
		return "", askRefusal(err)
	}
	return out.Password, nil
}

// reverseSigner is a gossh.Signer whose private half is the coordinator's.
//
// It is the whole reason `sign` exists, and the reason the public key travels
// in the probe identity rather than being discovered: x/crypto/ssh asks
// PublicKey() BEFORE it asks for a signature, so the helper must be able to
// declare which key it is offering without ever possessing it. Signing is then
// one round trip per challenge, and the bytes that cross are the challenge and
// a signature.
type reverseSigner struct {
	ctx  context.Context
	conn *host.Host
	cred proto.SSHCredential
	pub  gossh.PublicKey
	// log is this helper's logger, and it is here for the one line that
	// answers "which identity was offered, and signed how" without a rebuild
	// (nocx-1ebrs.18). Nil is allowed and means the line is skipped, which is
	// how a test's signer needs nothing wired.
	log *slog.Logger

	// Set only when a server accepted this public key and signing needs a passphrase.
	needsPassphrase *proto.Refusal

	// attempt is the dial this signature belongs to, as the coordinator named
	// it on the destination, and whether this dial may ask a person
	// (ADR-zb1e12cx). The coordinator binds it to the attempt it has in
	// flight; this side only states it.
	attempt proto.SignAttempt
}

// AND IT IS AN AlgorithmSigner, which is the whole of nocx-1ebrs.17's fix.
//
// # Why `Sign` alone was a defect rather than an omission
//
// x/crypto/ssh chooses a signature algorithm per signer: an AlgorithmSigner is
// asked for the one it negotiated with the server (from the server's own
// `server-sig-algs`), and a plain Signer gets its public key's TYPE and nothing
// else (client_auth.go's pickSignatureAlgorithm). For an RSA key that type is
// `ssh-rsa`, SHA-1, which OpenSSH 8.8+ excludes by default — so a helper
// offering a correct vault-held RSA key had every signature refused, with the
// server's journal saying `signature algorithm ssh-rsa not in
// PubkeyAcceptedAlgorithms` while the credential was never the problem.
//
// Implementing this interface makes the library negotiate `rsa-sha2-512` or
// `rsa-sha2-256` and ask for it BY NAME, and the name travels to the
// coordinator, which is the only party holding the key. ed25519 is unaffected:
// its type IS its algorithm, which is why one machine's report of "it works
// here" was half right rather than wrong.
var _ gossh.AlgorithmSigner = (*reverseSigner)(nil)

// PublicKey is the public half the coordinator PUT in the identity. It is not
// fetched and not derived: the party that holds both halves said which one it
// is about to sign with, and a helper that invented a different answer here
// would offer a key the coordinator would then refuse to sign for.
func (s *reverseSigner) PublicKey() gossh.PublicKey { return s.pub }

// Sign asks the coordinator for one signature over data, made with this key's
// own TYPE.
//
// It is the interface's fallback and not the ordinary path: x/crypto calls it
// only for a signer it cannot negotiate with, and Signer's contract is that the
// signature matches the public key's type (`ssh-ed25519`, `ssh-rsa`, …). For an
// RSA key that is SHA-1, which is exactly what a modern server refuses — see
// SignWithAlgorithm, which is what a real handshake asks for.
func (s *reverseSigner) Sign(_ io.Reader, data []byte) (*gossh.Signature, error) {
	return s.sign(data, s.pub.Type())
}

// SignWithAlgorithm asks the coordinator for one signature over data, made with
// the algorithm the HANDSHAKE negotiated.
//
// The algorithm travels with the request, and the coordinator signs with it and
// answers the one it actually used, so a key that cannot produce the negotiated
// algorithm is refused where the key is rather than producing a signature the
// peer would reject with a message about algorithms (nocx-1ebrs.17).
//
// Nothing about the private key crosses: what crosses is a challenge and a
// signature, and the algorithm is the name of a hash rather than of a secret.
func (s *reverseSigner) SignWithAlgorithm(_ io.Reader, data []byte, algorithm string) (*gossh.Signature, error) {
	return s.sign(data, algorithm)
}

// sign is the one reverse request both entry points make.
//
// The line it logs is the one nocx-1ebrs.18 asked for: the FINGERPRINT of the
// identity being offered and the algorithm it is signed with, never the key.
// "The server refused a public key" cannot be told apart from "the wrong key
// was offered" without it, and it is also how a burst of authentications shows
// up as more than one line.
func (s *reverseSigner) sign(data []byte, algorithm string) (*gossh.Signature, error) {
	if s.log != nil {
		s.log.Info("ssh: signing a challenge with an offered identity",
			"fingerprint", gossh.FingerprintSHA256(s.pub),
			"keyType", s.pub.Type(),
			"algorithm", algorithm)
	}
	var out proto.SignResult
	params := proto.SignParams{
		Credential: s.cred,
		Challenge:  data,
		Algorithm:  algorithm,
	}
	if s.attempt.Host != "" {
		attempt := s.attempt
		params.Attempt = &attempt
	}
	err := s.conn.Ask(s.ctx, proto.ServiceSSH, proto.OpSign, params, &out)
	if err != nil {
		var refusal *proto.Refusal
		message := "ssh: offered identity could not sign"
		if errors.As(err, &refusal) && refusal.Code == proto.ErrCodeNeedsInteractive {
			s.needsPassphrase = refusal
			message = "ssh: offered identity needs a passphrase"
		}
		log.From(s.ctx).Info(message,
			"fingerprint", gossh.FingerprintSHA256(s.pub), "error", err)
		return nil, askRefusal(err)
	}
	var sig gossh.Signature
	if err := gossh.Unmarshal(out.Signature, &sig); err != nil {
		return nil, internalRefusal("the coordinator's signature is not an ssh signature: %v", err)
	}
	return &sig, nil
}

// knownHostsErrorFromRefusal re-types the coordinator's "the store does not
// parse" refusal into the typed error this package's carrier already refuses
// on.
//
// IT IS THE MIRROR OF hostKeyErrorFromHelperRefusal (internal/app), and it
// exists for the same reason: Go values do not cross the helper's wire, so a
// fact the coordinator decided arrives as a code and is REBUILT here rather
// than forwarded. Without it the helper's handshake would fail with an opaque
// refusal, the carrier would read that as a lost link, and a file nobody can
// read would be retried until somebody stopped it — the one outcome a trust
// store that does not parse must never produce.
//
// Every other error, including a refusal with a different code, is returned
// unchanged.
func knownHostsErrorFromRefusal(err error) error {
	var refusal *proto.Refusal
	if !errors.As(err, &refusal) || refusal.Code != proto.ErrCodeKnownHostsInvalid {
		return err
	}
	var details proto.KnownHostsFailure
	if len(refusal.Details) > 0 {
		// A refusal whose details do not decode still means the store is
		// unusable; the sentence that carries the path is the report then.
		_ = json.Unmarshal(refusal.Details, &details)
	}
	if details.Path == "" {
		return &ssh.ErrKnownHostsParse{Err: refusal}
	}
	return &ssh.ErrKnownHostsParse{Path: details.Path, Line: details.Line, Err: refusal}
}

// hostKeyCallback answers x/crypto/ssh's host-key question with the
// coordinator's verdict.
//
// It returns THIS PACKAGE's error types — ssh.ErrUnknownHostKey,
// ssh.ErrHostKeyMismatch — rather than something of its own, and that is the
// whole reason the classification still works one process away: ssh's own
// ClassifyProbeError reads those two types, so the outcome a coordinator sees
// from a helper's probe is the outcome it saw when it dialed itself.
//
// knownHostsAddr is the STORAGE identity the coordinator resolved for this
// endpoint, and it is passed through rather than derived: for a host reached
// through a jump it is a route digest only the coordinator can compute, and a
// helper that used the dial address instead would look for a line nobody ever
// wrote.
func (s *Service) hostKeyCallback(ctx context.Context, conn *host.Host, acceptOnTrust bool, knownHostsAddr string) gossh.HostKeyCallback {
	return func(addr string, _ net.Addr, key gossh.PublicKey) error {
		return s.verifyHostKey(ctx, conn, acceptOnTrust, addr, knownHostsAddr, key)
	}
}

// verifyHostKey asks what to make of one offered key and acts on the answer.
//
// The accept-on-trust path is BOUNDED BY CONSTRUCTION: one verification, at
// most one trust request, and no re-verification — there is no loop here to
// bound because there is no branch that returns to the top. The trust request
// is only ever sent when the coordinator's own verdict says the key is unknown
// AND the caller that started this probe said it may be accepted; a `changed`
// verdict never reaches it, whatever the caller asked for, because a changed
// key is the one signature of a machine in the middle.
func (s *Service) verifyHostKey(ctx context.Context, conn *host.Host, acceptOnTrust bool, addr, knownHostsAddr string, key gossh.PublicKey) error {
	blob := key.Marshal()
	var out proto.VerifyHostKeyResult
	err := conn.Ask(ctx, proto.ServiceSSH, proto.OpVerifyHostKey, proto.VerifyHostKeyParams{
		Host:           addr,
		KnownHostsAddr: knownHostsAddr,
		Algorithm:      key.Type(),
		Key:            blob,
	}, &out)
	if err != nil {
		return knownHostsErrorFromRefusal(err)
	}

	switch out.Verdict {
	case proto.HostKeyTrusted:
		return nil
	case proto.HostKeyChanged:
		return &ssh.ErrHostKeyMismatch{
			Addr: addr, KnownHostsAddr: knownHostsAddr, KeyAlgo: key.Type(),
			Fingerprint: out.Fingerprint, Expected: out.Expected, Key: blob,
		}
	case proto.HostKeyUnknown:
		if !acceptOnTrust {
			return &ssh.ErrUnknownHostKey{
				Addr: addr, KnownHostsAddr: knownHostsAddr, KeyAlgo: key.Type(),
				Fingerprint: out.Fingerprint, Key: blob,
			}
		}
		// The coordinator records it — known_hosts is the coordinator's file
		// and the coordinator is the party that decided this may happen — and
		// its answer IS the trust: the key is recorded, so the handshake
		// proceeds. Asking again would be a second round trip whose only
		// possible outcome is the answer just given.
		//
		// The write names the STORAGE identity, not the offered address: that
		// is the line the next connection will look for, and writing the dial
		// address instead would record a host nobody verifies against.
		hostconn.ReportAttempt(ctx, hostconn.Event{Kind: hostconn.NeedsPerson, Wait: hostconn.WaitHostKey})
		defer hostconn.ReportAttempt(ctx, hostconn.Event{Kind: hostconn.PersonAnswered})
		var trusted proto.TrustHostKeyResult
		if terr := conn.Ask(ctx, proto.ServiceSSH, proto.OpTrustHostKey, proto.TrustHostKeyParams{
			Host:      knownHostsAddr,
			Algorithm: key.Type(),
			Key:       blob,
		}, &trusted); terr != nil {
			return terr
		}
		return nil
	default:
		// A verdict this helper does not know is refused rather than treated
		// as one of the three: the value that arrived is whatever the peer
		// wrote, and a default arm that accepted it would accept a spelling
		// invented by a generation nobody has written yet.
		//
		// It is a TYPED refusal and not a plain error, and that is not
		// decoration: x/crypto wraps whatever a callback returned as
		// "handshake failed", the dial seam classifies that as an
		// authentication failure, and a plain error here would reach a person
		// as "the server refused this credential" — about a protocol mistake
		// this process made. See internalRefusal.
		return internalRefusal("host key verdict %q is not one this helper knows", out.Verdict)
	}
}

// internalRefusal names a failure of THIS helper's own machinery rather than
// anything the peer said, on the wire and in the vocabulary the caller already
// switches on.
//
// The need for it is exact. Every error a callback raises during a handshake
// comes back wrapped as "ssh: handshake failed", which the dial seam's own
// classifier reads as an authentication failure — so an unrecognised verdict, a
// signature that is not an ssh signature, or a coordinator that could not
// answer at all would all be reported as a rejected credential. That is the
// same conflation the sealed-vault arm above exists to prevent, one class
// wider, and typing these is how it stops.
func internalRefusal(format string, args ...any) error {
	return &proto.Refusal{Code: proto.ErrCodeInternal, Message: fmt.Sprintf(format, args...)}
}

// askRefusal keeps a coordinator's named refusal as itself and types anything
// else as this helper's own failure. The two must not be merged: the first is
// an answer the caller acts on (a sealed vault), the second is a bug in this
// process that nobody can act on.
func askRefusal(err error) error {
	var refusal *proto.Refusal
	if errors.As(err, &refusal) {
		return refusal
	}
	return internalRefusal("the coordinator could not answer: %v", err)
}
