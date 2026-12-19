// Package local is this machine as a helper host.
//
// The machine you are sitting at is an ordinary entry in the helper inventory
// (L1 of the local-helper design, D11 of level 1), and it differs from a
// remote host in exactly one thing: the carrier is a private Unix socket
// rather than an ssh exec lane. Everything above the carrier is the same code
// — the same client.Dial, the same hello / sentinel / hello-ok, the same
// session service — because a second mechanism for one machine is a second
// answer to every question the first one already answers.
//
// # The handshake is not skipped here
//
// The obvious local shortcut is to trust the socket: we installed the binary,
// we started it, why ask it what it is. Because the hello-ok is the only thing
// that proves the process answering is the generation we installed (D21), and
// a stale binary under ~/.nocx is likelier on the machine where builds land
// than on a server. The socket's NAME carries only the first 64 bits of the
// generation; the handshake carries the whole content hash, and it is the
// handshake that decides.
//
// # One installer, two transports
//
// The artifact ships embedded in the app, so locally there is nothing to
// upload: Install writes the same content-addressed directory the sftp
// installer writes, from the same bytes, keyed by the same content hash. A
// second local-only install path would be a second answer to "which build is
// serving", which is the question the content hash exists to answer once.
//
// # What this package deliberately does not do
//
// It does not PRUNE. The remote installer prunes every generation but the one
// it just installed, which is safe there because the install is followed by
// the only helper that host runs; locally a previous generation may still be
// serving somebody's shells. RetireStale uses the daemon lifecycle (D2) to
// remove dead socket entries and retire empty local processes. It keeps the
// installed binaries that a recorded session binding may still need.
//
// It does not embed the artifact either: the bytes come in through
// deploy.ArtifactSource, so the helper binary can link this package for its
// own endpoint probe without embedding its previous builds.
package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/version"
)

// Platform is this machine's build target. It is what the remote path learns
// by running `uname -s -m` over the exec lane — locally the process asking is
// the process running, so the answer is already in the binary and a probe
// would be a second, worse source for it.
func Platform() deploy.Platform {
	return deploy.Platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
}

// Installed is one complete install: where the binary is, and which generation
// it IS. The two travel together because they are one fact — the generation is
// the content hash of that file — and separating them is how a caller ends up
// dialling one generation's socket while starting another's binary.
type Installed struct {
	Binary     string
	Generation proto.GenerationID
}

// Install writes the artifact for this platform into ~/.nocx/helper, in the
// D7 content-addressed layout, and answers with the binary and its generation.
// A complete directory for the same generation is reused and nothing is
// written.
//
// home is a parameter rather than something this package reads from the
// environment, and that is the same discipline endpoint.Dir applies for the
// same reason: the coordinator, the daemon and the bridge must agree on one
// path without sharing an environment.
//
// What each of the install's failure boundaries leaves behind, and which trees
// the next attempt may reuse, is stated where the sequence lives — see the
// interval on deploy.Ensure. It holds unchanged with the filesystem as the
// transport: the local errors differ (ENOSPC, EACCES, a read-only mount) and
// the two states they can leave do not.
//
// THE ARTIFACT IT WRITES IS THIS MACHINE'S OWN when the source carries one (see
// preferredLocal): the helper that runs here links an ssh client, and the
// artifact that is written to somebody else's host must not.
func Install(ctx context.Context, src deploy.ArtifactSource, home string) (Installed, error) {
	binary, contentHash, err := deploy.Ensure(ctx, FS{}, preferredLocal{src: src, platform: Platform()}, home, Platform(), nil)
	if err != nil {
		return Installed{}, err
	}
	return Installed{Binary: binary, Generation: proto.GenerationID(contentHash)}, nil
}

// preferredLocal answers the host-local variant of a source that carries one
// (deploy.LocalArtifactSource), and the source's own artifact when it does not.
//
// THE CHOICE LIVES HERE, and here rather than at the call site, because this is
// the only place that installs a helper for THIS machine: the remote install
// goes through deploy.Ensure with the raw source and can never reach the local
// variant at all, which is what keeps the ssh-linked bytes off a host nobody
// here controls. A caller passes the one artifact source it has and does not
// have to know which variants its build carries.
//
// THERE IS NO FALLBACK (nocx-50w7p.7). The variant IS what this machine runs,
// so a build that carries none for its own platform has no helper to install:
// the install propagates the source's own "not built" error
// (deploy/artifacts.ErrLocalArtifactsNotBuilt for the embedded source, which
// names the recovery `make helper-local`) and the pane open refuses with that
// reason — ADR-0057, there is no Tier A behind the local helper.
//
// What it used to do is this bead. It installed the DEPLOYABLE artifact
// instead: a different build for the same platform, the one with no ssh client
// in it, so the app worked, the ssh route could never work, and no surface
// could tell those two states apart. What answers for it now is the BUILD —
// the Makefile's require-local-helper and the release workflow's gate — because
// "this build cannot serve a pane" is a fact about the binary, and it belongs
// where that binary is made rather than at the terminal somebody is trying to
// open.
//
// The `!ok` branch is the INJECTION SEAM, not a fallback. A caller may hand
// this package a source with no local companion at all — internal/app's tests
// and this package's own do, with synthetic bytes, so that a wiring test does
// not depend on `make helper-local` having run — and that caller is asking for
// its own bytes, not for the deployable variant smuggled in beside them.
// Production cannot take the branch: artifacts.DefaultSource is what the
// composition root passes and it carries the companion, which
// TestTheProductionArtifactSourceCarriesTheLocalVariant holds down.
type preferredLocal struct {
	src      deploy.ArtifactSource
	platform deploy.Platform
}

// Artifact answers for THIS machine's platform — the only one deploy.Ensure is
// asked for on this path, because that is what Platform() returns — from the
// local variant's source when the source carries one, and from the source
// itself when it does not (see the type's own doc for why that branch is a
// seam rather than a fallback).
func (s preferredLocal) Artifact(p deploy.Platform) (data []byte, contentHash string, err error) {
	local, ok := s.src.(deploy.LocalArtifactSource)
	if !ok {
		return s.src.Artifact(p)
	}
	return local.LocalArtifact(s.platform)
}

// Config is everything Open needs to reach one generation on this machine.
type Config struct {
	// Dir is the endpoint directory — endpoint.Dir(home).
	Dir string
	// Generation is the generation to reach. It names the socket and it is
	// the content hash the handshake must come back with.
	Generation proto.GenerationID
	// Binary is the installed helper Open may start when nothing is serving.
	// EMPTY MEANS THIS CALLER MAY NOT START ONE, and that is a real caller
	// rather than a degenerate case: the daemon's own pre-bind probe asks
	// whether a helper of its generation is already serving, and a process
	// about to bind the endpoint must not spawn a competitor for it.
	Binary  string
	Release version.BuildIdentity
	// SentinelTTL bounds the handshake; zero is client.DefaultSentinelTTL.
	SentinelTTL time.Duration
	Log         *slog.Logger
	// Reverse is the closed set of ops this coordinator answers when the
	// helper on this machine asks it something (client.Config.Reverse). It is
	// carried here because the local carrier is where the coordinator's own
	// connection is built, and a helper that dials has nobody else to ask.
	Reverse *client.ReverseRegistry
	// OnConnectionEvent receives an ssh connection's observations from the
	// helper (client.Config.OnConnectionEvent), stamped with the helper
	// instance that produced them. It is carried here for the same reason
	// Reverse is: this is where the coordinator's own connection is built, and
	// a connection's state has no other route back.
	OnConnectionEvent func(sourceInstance string, ev proto.ConnectionStateEvent)
}

// Open reaches the helper for one generation on this machine: it dials the
// endpoint (starting the installed binary when nothing is serving and the
// caller supplied one), then performs the full handshake over that socket.
//
// The failures are told apart by sentinel, because the product renders them
// as different sentences: endpoint.ErrNoEndpoint is "nothing is serving and
// this caller may not start one"; an error from the start says no helper came
// up — the process failed, or every helper this call started yielded to
// another that then left the endpoint unserved (endpoint.Ensure makes the
// start again before it concludes that); client.ErrHashMismatch,
// ErrNotOurHelper, ErrSentinelTimeout and ErrLost are all answers from
// something that is not the generation we installed or that went away as it
// was being asked — and the last of those, alone, is the one this function
// does not take as final (see below).
//
// A PEER THAT WENT AWAY BEFORE IT ANSWERED COSTS ONE REACH (nocx-xn63t.6.41).
//
// The endpoint can be answered and then leave under the handshake. A daemon
// whose last session has ended retires and shutdown closes the connections it
// accepted — the listener first, then every connection in flight
// (endpoint.Serve) — and a daemon that dies does the same by dying. What the
// caller sees is the end that produced the pane refusal "did not answer as the
// build that installed it: helper: connection lost: EOF" on CI run
// 39149340188 (ci-e2e webkit-1): one pane open, refused, with no helper op
// ever sent.
//
// THAT IS NOT A VERDICT ABOUT THE GENERATION, and this is where the answer to
// it belongs: reaching this machine's helper — the dial, the start when
// nothing is serving, the handshake — is this package's, and a peer that was
// there and then was not is a fact about the ENDPOINT, not about the build
// installed on disk. So the reach is made again, up to openAttempts: if the
// endpoint is unserved the start boundary runs again, and if a helper is
// already coming up the dial waits on the socket's creation event, which is
// what endpoint.Ensure does and why nothing here holds a timer of its own.
//
// WHAT IS NOT RETRIED is every answer that IS a verdict, and they are the
// majority: a peer whose hello-ok carries another content hash (ErrHashMismatch)
// or that answers some other protocol entirely (ErrNotOurHelper) is a fact
// about what is installed, which retrying cannot change (ADR-0057), and a peer
// that answers and then says nothing (ErrSentinelTimeout) is not going away —
// it is there, and asking it twice would only spend a second budget on it.
//
// The last attempt's error is returned UNCHANGED, so the classifier above this
// package keeps its closed set and its sentence: a start-up race that survived
// every attempt is still shown to a person as the handshake failure it is, with
// the action that reason names.
//
// NOTHING IS REPAIRED ON A REFUSAL. A socket that accepts and then answers
// something unexpected stays exactly where it is: it may be somebody's live
// daemon speaking a protocol this build does not understand, and unlinking it
// would end their sessions to tidy up our own confusion. Only a helper about
// to BIND removes a socket, and only after a dial to it was refused
// (endpoint.Listen). A daemon this call started and then failed to handshake
// with is left running for the same reason — it may already hold a PTY, and
// the next attempt will ask it again rather than guess.
//
// WHAT REMAINS OF THE THREE-OBSERVER GAP (nocx-d2nqo). A peer that answers and
// then hangs up is ONE event with three observers, and two of them are now
// the same answer: the carrier answers the loss WITH its reason (SocketConn.
// Wait), so the pump's classification and the loss watcher's agree and a
// caller can switch on ErrLost. A bare EPIPE from the hello write is the third
// observer of that same event, and peerWentAway carries it here for exactly
// that reason. Over a socket a peer that said something wrong and then left is
// still indistinguishable from one that said nothing and left — a socket
// carries no exit status — and that residue is nocx-d2nqo's, not this fix's.
//
// THE RECOVERY IS LOGGED, and that is part of the fix rather than a courtesy.
// On CI run 39149340188 this event left NOTHING anywhere to diagnose it from:
// the pane was refused, the coordinator's log carried the dispatch and no
// helper op, and the helper's own log is not collected for a stand the suite
// shares (nocx-ln4o5). A retry that recovered in silence would put the next
// occurrence in exactly the same place, so each one names the generation, the
// attempt and the reason — through log.From(ctx), which is what carries the
// trace and request id the coordinator's own lines are read by.
func Open(ctx context.Context, cfg Config) (*client.Client, error) {
	return open(ctx, cfg, reach)
}

// PrepareRollback reaches an authenticated rollback target, starting its
// installed helper if necessary. Keep the client open until Restore finishes.
// Preparation leaves spawn admission with the selected helper.
func PrepareRollback(ctx context.Context, cfg Config) (*client.Client, error) {
	return open(ctx, cfg, func(ctx context.Context, cfg Config) (net.Conn, error) {
		if cfg.Binary == "" {
			return endpoint.Dial(ctx, cfg.Dir, cfg.Generation)
		}
		return endpoint.EnsureRollback(ctx, cfg.Dir, cfg.Generation, cfg.Binary)
	})
}

func open(ctx context.Context, cfg Config, dial func(context.Context, Config) (net.Conn, error)) (*client.Client, error) {
	for attempt := 1; ; attempt++ {
		c, err := openOnce(ctx, cfg, dial)
		if err == nil || !peerWentAway(err) {
			return c, err
		}
		if attempt == openAttempts {
			nocxlog.From(ctx).Error("the endpoint answered and then went away under every handshake for this generation",
				"generation", short(cfg.Generation), "attempts", attempt, "err", err)
			return nil, err
		}
		nocxlog.From(ctx).Warn("the endpoint answered and then went away mid-handshake; reaching this machine's helper again",
			"generation", short(cfg.Generation), "attempt", attempt, "of", openAttempts, "err", err)
	}
}

// openAttempts bounds how many times ONE Open may reach for this generation's
// endpoint. Each attempt after the first is made only when the previous one
// ended because the peer went away, and each one is a dial — plus a start, and
// only when nothing is serving. Three, because the events behind it are rare
// and a peer that goes away twice is already a machine in trouble; the bound
// is here so that a machine which NEVER answers the handshake ends in the
// refusal it earned rather than in a loop.
const openAttempts = 3

// peerWentAway answers whether a failed handshake failed because the peer
// accepted and then left, rather than because of anything it SAID. It is
// deliberately two sentinels and not a set of messages: ErrLost is the
// carrier's own answer for a stream that ended under us — with its reason
// inside, which is what the pump reports too — and EPIPE is the same event
// seen by the hello write, where the caller never gets as far as reading.
//
// The refusal a person is shown groups these two the same way, one layer up
// (internal/app's helper-arm lists ErrLost beside EPIPE), and it is stated
// here rather than imported because the helper binary links this package and
// must not link the coordinator's refusal vocabulary.
func peerWentAway(err error) bool {
	return errors.Is(err, client.ErrLost) || errors.Is(err, syscall.EPIPE)
}

// openOnce makes ONE reach: dial (starting the installed binary when nothing
// is serving and this caller supplied one), then perform the full handshake
// over that socket.
func openOnce(ctx context.Context, cfg Config, dial func(context.Context, Config) (net.Conn, error)) (*client.Client, error) {
	conn, err := dial(ctx, cfg)
	if err != nil {
		return nil, err
	}
	// The carrier owns the connection from here: on every failure below it is
	// the carrier that closes, so there is exactly one owner of the socket
	// from this line until the returned client is closed.
	carrier := client.NewSocketConn(conn)
	c, err := client.Dial(ctx, client.Config{
		Exec: carrier,
		// No command, deliberately: the exec lane LAUNCHES the helper and the
		// command names which binary, while this socket is already being
		// served and the generation was decided by which socket was dialled.
		// The carrier refuses a command outright rather than ignoring one.
		ExpectHash:        string(cfg.Generation),
		SentinelTTL:       cfg.SentinelTTL,
		Log:               cfg.Log,
		Reverse:           cfg.Reverse,
		OnConnectionEvent: cfg.OnConnectionEvent,
	})
	if err != nil {
		_ = carrier.Close()
		return nil, err
	}
	return c, nil
}

// reach gets a connection to the endpoint, starting a helper when the caller
// supplied a binary to start.
func reach(ctx context.Context, cfg Config) (net.Conn, error) {
	if cfg.Binary == "" {
		return endpoint.Dial(ctx, cfg.Dir, cfg.Generation)
	}
	// Both generations are cfg.Generation, and they are the same value for a
	// reason rather than by omission: locally the binary we may start IS the
	// generation we are reaching for, because Install put it there under its
	// own content hash. The two arguments differ only for the bridge, which
	// runs one generation's binary and may be asked for another's.
	conn, err := endpoint.EnsureRelease(ctx, cfg.Dir, cfg.Generation, cfg.Binary, cfg.Release)
	if err != nil {
		return nil, fmt.Errorf("local helper %s: %w", short(cfg.Generation), err)
	}
	return conn, nil
}

// short names a generation in a message; the whole content hash says nothing
// more to a reader than its head does.
func short(gen proto.GenerationID) string {
	const head = 16
	if len(gen) <= head {
		return string(gen)
	}
	return string(gen[:head])
}
