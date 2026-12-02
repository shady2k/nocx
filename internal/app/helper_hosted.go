package app

// The half of a hosted open that is the same wherever the helper is.
//
// A hosted open is three acts: spawn a shell on a helper this coordinator
// already holds, attach to it, and adopt the result into the session registry
// under the id the HELPER minted. Nothing in those three depends on whether
// the helper was reached over an ssh exec lane or over this machine's own
// socket — the carrier is decided before any of it runs and is not consulted
// again — so they live here once rather than twice.
//
// WHY THIS FILE EXISTS AT ALL. Until nocx-ie23r.3 there was one hosted opener
// and the three acts were inline in it. The local route needed the same three,
// and a copy would have been a second implementation of one concept: the two
// would have agreed on the day they were written and disagreed the first time
// either moved — over which failure closes the attachment, whether the
// lifecycle leg is aborted before or after the session is closed, whether a
// refused write lease is a failure. Each of those is a decision with an
// argument behind it (AGENTS.md, "look for the existing answer").
//
// WHAT IS DELIBERATELY NOT HERE is everything the two routes genuinely do not
// share: which helper to reach and how to get a connection to it, what the
// durable binding says, and who owns the connection afterwards. A remote open
// holds one helper process per session and closes it when the open fails; a
// local one holds a single connection to this machine's daemon for every pane
// and must not close it because one pane could not start. So this function
// NEVER closes the client it was handed — the caller owns it, on both sides of
// every return.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shady2k/nocx/internal/diagnostics"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclechannel"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
)

// remoteShellSetupTimeout is a deliberate spawn-to-first-PTY-output budget,
// not a longer hello deadline. CI 40237808138: adapter 22:24:56.589, bridge
// 57.368, old hello deadline 22:25:06.589, actual hello 09.430. About twelve
// seconds elapsed before the integrated shell spoke. Thirty seconds bounds
// setup that never produces a shell without charging it to the ten-second
// hello interval. No helper-ready wire message is added: older helper
// generations must remain attachable (ADR-0104).
const remoteShellSetupTimeout = 30 * time.Second

// hostedSpawn is the three acts, with the seams they need and nothing that
// names a carrier.
type hostedSpawn struct {
	client   *helperclient.Client
	registry *session.Reg
	// lifecycle is the authenticated-channel kernel (ADR-0024). Nil is a
	// legitimate wiring — a server built without lifecycle publishing — and
	// produces a conventional session rather than a failure.
	lifecycle lifecyclechannel.Kernel
	// loss carries the adapter's loss cause to the session integration axis.
	// Nil reports nowhere and the adapter still logs it.
	loss func(lifecycle.LaneID, lifecyclechannel.Loss)
	// reserveLifecycleLane and abandonLifecycleLane bracket the helper spawn
	// interval before its session id is known, so an early timeout can be
	// attached to the session once the open result arrives.
	reserveLifecycleLane func(lifecycle.LaneID)
	abandonLifecycleLane func(lifecycle.LaneID)
	// helloTimeout bounds how long a shell may take to prove itself before
	// the session falls back to conventional. It is passed rather than left
	// to the adapter's default because it is a PRODUCT decision and the
	// composition root is where product decisions belong — the same argument
	// internal/app's local pty factory made when it set the same bound on the
	// same adapter. Zero keeps the adapter's default, which is what the
	// remote hosted route has always used.
	helloTimeout time.Duration
	// publishScreen is the screen plane's transport half: one reassembled
	// session.frame document, published to the pane's subscriber on the
	// data plane's reserved seat. Nil is a legitimate wiring — a server
	// built without a transport — and registers no observer rather than
	// dropping frames nobody asked for.
	publishScreen func(sid session.ID, revision uint64, doc []byte) bool
	publishEffect func(sid session.ID, effect proto.EffectFrame) bool
	// blockRows is the streamed block output's transport half
	// (helper_block_rows.go): the rows that leave the screen and each
	// command's end become the command's block in history. Nil wires nothing.
	blockRows blockRowsSink
	// environmentEntries registers this pane's lane against its own
	// completion downlink (environment_entry.go, nocx-2v80t.3.21), so a
	// LATER child domain's hello — authenticated on a transport of its own
	// (an ssh child's forwarded listener, never this pane's own descriptor)
	// — can still be told down to the SAME runtime that owns this pane's
	// PTY. Nil wires nothing, the same shape blockRows and publishScreen
	// already have.
	environmentEntries *environmentEntryRegistry
	// cursors keeps the pane's lifecycle cursor (lifecycle_cursor.go,
	// ADR-0077) with its binding, for the coordinator that takes the session
	// back. Nil keeps nothing.
	cursors lifecycleCursorStore
	// stopping is the coordinator's stopping signal. Nil never stops.
	stopping *atomic.Bool
	// promptReady is told when a lifecycle frame this spawn's leg APPLIES is a
	// prompt_ready — the accepted domain's proof of itself (ADR-0024 §3). It is
	// the open order's readiness signal (design §5.2, nocx-oalo1.8.3) and it is
	// a callback rather than a channel because the caller that cares is a
	// candidate the spawn does not know.
	promptReady func()
	// lifecycleLoss is told which path ended THIS spawn's lifecycle leg, for
	// the same candidate: a leg lost before prompt_ready is an integration
	// attempt that failed, and the order falls back rather than waiting out a
	// shell that is healthy but will never integrate.
	lifecycleLoss func(lifecyclechannel.Loss)
	// bindSpawned records the session the spawn just minted, BEFORE anything
	// attaches to it or starts its lifecycle leg (design §5.2,
	// nocx-oalo1.8.3). The order's hidden candidate's frames are applied
	// against this row from the first one, and without it the leg halts on
	// ErrLifecycleCursorMissing. It is the caller's because only the caller
	// knows the route (host, account, generation, claim) the row records.
	// Nil leaves the binding to the open's own recordHostedBinding, which is
	// every single-spawn route.
	bindSpawned func(ctx context.Context, entry helperclient.SessionEntry) error
	// claimKey is the idempotency key THIS attempt carries, and writeClaim
	// records its durable claim row immediately before the spawn RPC
	// (ALX-2174). Two attempts of one open carry two keys, and each writes its
	// own row with the generation of the helper that will run it.
	claimKey   string
	writeClaim func(ctx context.Context) error
	// unbindSpawned removes the row bindSpawned wrote when the shell it names
	// could not be adopted. Called only after the far side CONFIRMED the end:
	// an unconfirmed end leaves the row for reconciliation, never a live
	// shell with nothing naming it.
	unbindSpawned func(ctx context.Context, sid session.ID) error

	log *slog.Logger
}

// hostedSpawnResult is what the three acts produced, as facts rather than as a
// half-filled wire shape: each caller composes its OWN
// transport.HostedSessionOpen from these plus what only it knows — the host,
// the account, the generation, the route back.
type hostedSpawnResult struct {
	BindingGeneration uint64
	Session           session.Session
	Entry             helperclient.SessionEntry
	LifecycleLane     lifecycle.LaneID
	// Reused says the spawn answered an idempotency key already held: this
	// result is an existing shell, not one this open made, and the open's
	// rollback must not end it (nocx-oalo1.8.8).
	Reused bool
	// Claim is the key this shell's spawn carried. The binding completes THIS
	// key's row and leaves the sibling attempt's claim to its own helper.
	Claim string
	// Hosted is the ready open answer for a candidate the far helper opened.
	// The far route builds the whole shape itself (helper command, generation,
	// address, lifecycle), and rebuilding it from local metadata would name a
	// machine that is not there.
	Hosted *transport.HostedSessionOpen
	// LifecycleTransport names the transport the lane rides, which is what a
	// nested sudo/su's grant is composed against (nocx-u7uh.11). Carried
	// beside the lane rather than derived from it because only the adapter
	// knows it, and a caller that guessed would compose a child bootstrap for
	// a transport the parent is not on.
	LifecycleTransport lifecycle.TransportID
	StartLifecycle     func()
	AbortLifecycle     func()
	// DetachLifecycle ends the pane's lifecycle leg as an ORDERLY HANDOVER —
	// the coordinator giving the session back to its helper (process
	// shutdown, a re-adopt that lost the write-lease) — with no loss
	// anywhere: the kernel is not told, the open attempts stay, and the
	// store's open entry and open block survive for whichever coordinator
	// re-adopts (ADR-0076). AbortLifecycle above is the failure rollback;
	// this is the departure.
	DetachLifecycle    func()
	ObserveOutputHoles func(func(lost uint64, reason string))
	// ConnectionID names the SSH connection this remote pane's shell rides
	// (design §5.6), so the adoption can be addressed to the connection it
	// belongs to. Empty for every local pane: it rides no connection.
	ConnectionID string
	// PublishFailure is why this pane's integration bundle did not reach the
	// host, when it did not (nocx-1kejz.4). EMPTY for a pane nothing was
	// published for and for one whose copy landed.
	//
	// It rides the RESULT rather than the error because a failed publish is
	// not this open's failure: the far side keeps any generation it already
	// had and the pane opens as an ordinary terminal (design §6.1 step 5,
	// ADR-0004). The result is therefore the only place the fact can be
	// carried to the party that tells the person.
	PublishFailure shellintegration.PublishFailureReason
	// IntegrationReason is a coordinator-side refusal before delivery.
	IntegrationReason ssh.RefusalReason
	// AcceptFirst is the open order's acceptance of the first shown shell
	// (nocx-oalo1.8.8). The order keeps that shell hidden — a candidate is not
	// a session until the open that raced for it is accepted — so the
	// transport calls this after it has committed the answer and installed the
	// shell's receiver, pump and exit monitor. Nil is an opener with no order
	// racing, and then nothing waits for it.
	AcceptFirst func() error
	// IntegrationProved says this shell's accepted domain reached
	// prompt_ready BEFORE the open returned (design §5.2, nocx-oalo1.8.3). It
	// exists because the open order pumps the integrated candidate's
	// lifecycle leg while the session is still hidden, so the fact that makes
	// a session `integrated` can arrive before the transport knows the
	// session — and a fact delivered to nobody is not a fact the axis may
	// wait on. The opener carries it out; the composition root registers the
	// axis resolved rather than `starting`.
	IntegrationProved bool
}

// spawnFunc is the ONE act that differs between the panes this opener hosts:
// which op carries the spawn request.
//
// It is a parameter rather than a second copy of run, on the file header's own
// argument. The lifecycle leg, the attach, the adoption and the rollback order
// between them are decisions with reasons behind them, and a second
// implementation would carry the code without the reasons. The op is a fourth
// member of the list of things that genuinely differ — beside which helper to
// reach, what the durable binding says, and who owns the connection afterwards
// — rather than a reason to fork the other three.
//
// Why the op differs at all is the wire's own rule (contracts/helper): every
// shape is `additionalProperties: false`, so a destination folded into `spawn`
// would be a payload an older generation REJECTS, while `spawn-ssh` is a new op
// it answers `unknown_op` to — which a coordinator already reads as "this
// machine's helper is older than this app". So the two params structs are two
// shapes on purpose, and life is handed to the caller because only the caller
// knows which of them carries the launch.
type spawnFunc func(ctx context.Context, life *proto.LifecycleLaunch) (helperclient.SessionEntry, error)

// run spawns, attaches and adopts.
//
// THE ORDER IS THE ROLLBACK and each step names what is true if the next one
// fails: a lifecycle leg that is established and then not used is aborted; a
// session that is spawned and then not attached is closed on the helper; a
// session that is attached and then not adopted is closed on both sides. The
// one thing no arm does is close the connection, for the reason the file
// header gives.
func (h hostedSpawn) run(ctx context.Context, cfg session.Config, spawn spawnFunc) (hostedSpawnResult, error) {
	var subscriberRaw [16]byte
	if _, err := rand.Read(subscriberRaw[:]); err != nil {
		return hostedSpawnResult{}, err
	}
	subscriber := proto.SubscriberID(hex.EncodeToString(subscriberRaw[:]))

	var lifecycleAdapter *lifecyclechannel.Adapter
	var lifecyclePeer net.Conn
	var reservedLifecycleLane lifecycle.LaneID
	// life is the launch the adapter mints, held here rather than written onto
	// a params struct this function no longer owns: which struct carries it is
	// the caller's business (see spawnFunc).
	var life *proto.LifecycleLaunch
	// THE COMPLETION DOWNLINK (owner decision 2026-09-19). The lifecycle
	// channel is authenticated HERE, in the coordinator's kernel; the
	// emulator and the rendezvous live in the helper. So the coordinator
	// carries each already-authenticated completion DOWN to the helper
	// session that owns the pane, over session.lifecycle-complete, and
	// authentication does not move: the observing wrapper adds no gate — an
	// err==nil from Ingest IS the kernel's acceptance, and a finish the
	// kernel refused is observed by nothing. The wrapper is built BEFORE
	// the spawn and the bind happens only when the spawn RPC has answered,
	// because a shell that completes a command inside that window is
	// accepted by the kernel while the helper session's identity is still
	// unknown; the downlink buffers what it accepted in that window and
	// delivers it, in acceptance order, the moment the bind names the
	// session.
	var downlink *helperclient.CompletionDownlink
	// stopDownlink ends the delivery context; nil with the downlink. Its
	// lifetime is the hosted session's, and the two ends are named below:
	// AbortLifecycle's rollback arms, and the session's own end.
	var stopDownlink context.CancelFunc
	// paneLife is that delivery context: the pane's own lifetime, which the
	// lane's registration below is tied to as well (nocx-2v80t.3.32).
	var paneLife context.Context
	// cursor is the leg's applied cursor (ADR-0077): built with the adapter
	// it is an option of, bound to the session once the helper names it.
	var cursor *lifecycleCursor
	if h.lifecycle != nil {
		// THE DELIVERY CONTEXT IS THE HOSTED SESSION'S LIFETIME, not the open
		// request's. The request context is cancelled the moment the
		// renderer's socket drops — while the PTY deliberately lives on
		// (AD-9) — and a completion the kernel accepts after that would die
		// with it instead of reaching the helper session that owns the pane.
		// WithoutCancel detaches from the request's cancellation and keeps
		// its values (the log fields); the cancel is hung off the session's
		// own end — bindDownlinkToSession below, and the rollback arms —
		// which is the lifetime's existing owner: the transport's teardown
		// goroutine waits on the same Done.
		// The destination snapshot belongs to the OPEN, not to the session this
		// context lives as long as (nocx-u0yy1): shadow it so a later step
		// cannot reuse an answer from an attempt that has ended.
		sessionCtx, cancelSession := context.WithCancel(context.WithoutCancel(withoutOpenSSHTarget(ctx)))
		stopDownlink, paneLife = cancelSession, sessionCtx
		// A delivery that fails is retried, and one that is lost is logged
		// by the downlink itself, through log.From on this same context.
		downlink = helperclient.NewCompletionDownlink(h.client, sessionCtx, boundaryLossTo(h.blockRows))
		driveKernel := helperclient.NewCompletionObservingKernel(h.lifecycle, downlink)

		coordinatorConn, peerConn := net.Pipe()
		cursor = newLifecycleCursor(h.cursors, h.stopping)
		cursor.onPromptReady = h.promptReady
		// THE ORDER'S FIFO IS THE SERVER'S, and a frame this leg applies is
		// applied inside it: the kernel, the store and the pane's own history
		// are one sequence, so a frame cannot pass another that was written
		// before it (nocx-oalo1.6.17).
		order, _ := h.lifecycle.(lifecyclechannel.FrameOrder)
		// ONE SINK, TWO READERS: the connection's integration axis (h.loss)
		// and, for an open-order candidate, the order itself. Neither replaces
		// the other — the axis still states a loss to the pane, and the order
		// still learns that this attempt will not prove itself.
		lossSink := h.loss
		var lossReport lifecyclechannel.LossReporter
		if h.lifecycleLoss != nil || lossSink != nil {
			lossReport = func(lane lifecycle.LaneID, loss lifecyclechannel.Loss) {
				if h.lifecycleLoss != nil {
					h.lifecycleLoss(loss)
				}
				if lossSink != nil {
					lossSink(lane, loss)
				}
			}
		}
		opts := []lifecyclechannel.Option{
			lifecyclechannel.WithFrameOrder(ctx, order),
			lifecyclechannel.WithLossReporter(lossReport),
			lifecyclechannel.WithFrameScope(cursor.applyFrame),
		}
		if h.helloTimeout > 0 {
			opts = append(opts, lifecyclechannel.WithHelloTimeout(h.helloTimeout))
		}
		if cfg.Kind == session.KindRemote {
			opts = append(opts, lifecyclechannel.WithSetupTimeout(remoteShellSetupTimeout))
		}
		// THE CAUSE LINE JOINS THE EXCHANGE (nocx-n14oo.3). The adapter's
		// loss is reported from a hello timer and a read pump, neither of
		// which holds a context — and a hello-timeout is the single most
		// diagnostic line a failed pane produces. Binding the caller's
		// exchange onto its logger HERE, where the identity exists, is what
		// puts it beside the wait it explains instead of a timestamp away.
		endChannel := diagnostics.Stage(ctx, diagnostics.StageLifecycle)
		adapter, err := lifecyclechannel.NewStream(
			log.NewSlogAdapter(h.log).WithContext(ctx), driveKernel, coordinatorConn, opts...)
		endChannel(err)
		if err != nil {
			_ = peerConn.Close()
			stopDownlink()
			return hostedSpawnResult{}, err
		}
		lifecycleAdapter, lifecyclePeer = adapter, peerConn
		launch := adapter.Launch()
		reservedLifecycleLane = launch.Lane
		if h.reserveLifecycleLane != nil {
			h.reserveLifecycleLane(launch.Lane)
		}
		life = &proto.LifecycleLaunch{
			Lane: string(launch.Lane), Domain: string(launch.Domain),
			Epoch: launch.Epoch, Capability: launch.Capability, Recovery: launch.Recovery, RecoveryEpisodeID: launch.RecoveryEpisodeID,
		}
	}
	// THE ROLLBACK ENDS THE DOWNLINK TOO: every arm below that aborts the
	// lifecycle leg is an open that never became a pane, and a delivery
	// context with no pane is exactly the lifetime this file refuses to keep.
	abortLifecycleNow := func(reason string) {
		if lifecycleAdapter != nil {
			diagnostics.NoteLifecycleClosed(ctx, reason)
			_ = lifecycleAdapter.CloseWith(reason)
			_ = lifecyclePeer.Close()
		}
		if h.abandonLifecycleLane != nil {
			h.abandonLifecycleLane(reservedLifecycleLane)
		}
		if stopDownlink != nil {
			stopDownlink()
		}
	}
	// The detach mirrors the rollback but ends the adapter with Detach, not
	// Close: the leg's adapter learns the handover from this side instead of
	// reading its own carrier's EOF as the loss it is not.
	detachLifecycleNow := func() {
		if lifecycleAdapter != nil {
			_ = lifecycleAdapter.Detach()
			_ = lifecyclePeer.Close()
		}
		if stopDownlink != nil {
			stopDownlink()
		}
	}

	if lifecycleAdapter != nil {
		lifecycleAdapter.BeginSetup()
	}
	endSpawn := diagnostics.Stage(ctx, diagnostics.StageSpawn)
	// THE CLAIM PRECEDES THE IRREVERSIBLE EFFECT. It is written here, after the
	// destination and the lifecycle leg exist and immediately before the op
	// that spends the key, so its ClaimGeneration names the helper that will
	// actually run the request.
	if h.writeClaim != nil {
		if cerr := h.writeClaim(ctx); cerr != nil {
			endSpawn(cerr)
			abortLifecycleNow("open-rollback:claim")
			return hostedSpawnResult{}, fmt.Errorf("record the pane's claim on this spawn: %w", cerr)
		}
	}
	entry, err := spawn(ctx, life)
	if err != nil {
		endSpawn(err)
		abortLifecycleNow("open-rollback:spawn")
		return hostedSpawnResult{}, err
	}
	// THE HIDDEN CANDIDATE'S BINDING IS THE SPAWN'S FIRST CONSEQUENCE, and it
	// is written before anything acts on the shell: before the completion
	// downlink is bound, before the attach, before the adoption, and therefore
	// before the lifecycle leg can deliver a frame. A leg whose first frame
	// has no row to apply against halts (content.ErrLifecycleCursorMissing),
	// and that halt is the defect this ordering exists to make unreachable.
	if h.bindSpawned != nil {
		if berr := h.bindSpawned(ctx, entry); berr != nil {
			endSpawn(berr)
			abortLifecycleNow("open-rollback:binding")
			// THE SHELL THIS SPAWN MADE HAS NO OTHER NAME. A refused binding
			// is not a reason to leave a shell nobody will ever show: it is
			// closed here, under the existing answer budget and detached from
			// the request's cancellation. An unconfirmed close keeps the
			// claim the spawn was asked under, which is the only record left
			// of a session that may still exist.
			// A REUSED SHELL IS NOT THIS OPEN'S TO END (nocx-oalo1.8.8). The
			// key answered with a session that ran before this request — the
			// repeat after a lost reply — and closing it here would end a
			// shell somebody is using. Only a shell THIS spawn made is
			// closed; a reused one keeps its row and its process.
			if !entry.Reused {
				rollbackCtx, cancelRollback := unacceptedSessionRollback(ctx)
				cerr := h.client.CloseSession(rollbackCtx, entry.HostSessionID)
				cancelRollback()
				if cerr != nil {
					log.From(ctx).Warn("local pane: the session whose binding was refused could not be closed; the claim and the helper's sweep are the remaining bound",
						"session", entry.HostSessionID.Session, "error", cerr)
				} else if h.unbindSpawned != nil {
					_ = h.unbindSpawned(context.WithoutCancel(ctx), session.ID(entry.HostSessionID.Session))
				}
			}
			return hostedSpawnResult{}, fmt.Errorf("record the spawned session's binding: %w", berr)
		}
	}
	if downlink != nil {
		downlink.Bind(entry.HostSessionID)
	}

	// The rows plane is held from the first frame, for the reason the
	// re-adopt's is (heldRows): the stream is bound below.
	holdOpt, held := holdRowsBeforeAttach(h.blockRows)
	attached, err := h.client.Attach(ctx, proto.AttachParams{
		Subscriber: subscriber,
		Session: proto.HostSessionID{
			Generation: proto.GenerationID(entry.HostSessionID.Generation),
			Session:    entry.HostSessionID.Session,
		},
		Offset: proto.StreamOffset(entry.Window.Base), Fresh: true,
		LifecycleOffset: 0, LifecycleFresh: true, RequestWrite: true,
	}, holdOpt)
	endSpawn(err)
	if err != nil {
		abortLifecycleNow("open-rollback:attach")
		// THE SESSION THIS SPAWN MADE HAS NO OTHER NAME, AND THE HELPER IS
		// ANSWERING. A cancelled open is the ordinary case here (shutdown, a
		// closed pane, a lost renderer), so the close must not inherit that
		// cancellation. Neither may a CALLER's deadline skip it: this helper is
		// on this machine and is answering, and a delivered spawn answer
		// assigned this coordinator both the id and the duty to close it
		// (ADR-02kc8c1j). Reading DeadlineExceeded as "the helper did not
		// answer" is the far route's rule and stays there, where a helper that
		// never answered the attach will not answer the close. The close is
		// bounded by the existing answer budget, and a refused one is reported
		// rather than swallowed.
		// AND A REUSED SHELL KEEPS ITS PROCESS. The failed attach is this
		// open's own attachment; there is nothing it created to close, and the
		// shell the key named belongs to whoever spawned it (nocx-oalo1.8.8).
		if !entry.Reused {
			rollbackCtx, cancelRollback := unacceptedSessionRollback(ctx)
			cerr := h.client.CloseSession(rollbackCtx, entry.HostSessionID)
			cancelRollback()
			if cerr != nil {
				log.From(ctx).Warn("local pane: the unaccepted session could not be closed; the helper's unclaimed-session sweep is the remaining bound",
					"session", entry.HostSessionID.Session, "error", cerr)
			} else if h.bindSpawned != nil && h.unbindSpawned != nil {
				// THE ROW THIS SPAWN WROTE GOES WITH THE SHELL it named, once the
				// far side confirmed the end. A row left behind would be pending
				// reconciliation for a session nobody will ever show.
				_ = h.unbindSpawned(context.WithoutCancel(ctx), session.ID(entry.HostSessionID.Session))
			}
		}
		return hostedSpawnResult{}, err
	}
	if cursor != nil {
		cursor.bind(entry.HostSessionID.Session, attached.LifecycleIngested())
	}

	// Register before Adopt starts its read pump: no first PTY byte can
	// pass between attachment and the adapter's transition to hello time.
	if lifecycleAdapter != nil && cfg.Kind == session.KindRemote {
		attached.OnFirstOutput(lifecycleAdapter.ObserveShellOutput)
	}

	// THE SCREEN DRAIN'S PUBLISH (nocx-zg3k3.2.2): every full snapshot the
	// runtime publishes for this subscriber goes to the transport's screen
	// plane, named by the session the pane is adopted under — which is this
	// helper session's own id, the one the adoption carries. The carrier's
	// own losses are not silent either: they are logged here, with the
	// assembler's named reason, at the one place that knows both ends.
	if h.publishScreen != nil {
		screenSid := session.ID(entry.HostSessionID.Session)
		attached.OnScreenFrame(func(revision uint64, doc []byte) {
			h.publishScreen(screenSid, revision, doc)
		})
		attached.OnScreenLost(func(reason string) {
			log.From(ctx).Warn("screen assembly lost on the carrier",
				"session", string(screenSid), "reason", reason)
		})
	}
	if h.publishEffect != nil {
		effectSid := session.ID(entry.HostSessionID.Session)
		attached.OnEffect(func(effect proto.EffectFrame) { h.publishEffect(effectSid, effect) })
	}

	// THE STREAMED BLOCK OUTPUT (nocx-2v80t.3.7): registered BEFORE the
	// adopt, like the screen drain, so no row the runtime streams from its
	// first output is dropped at a door nobody opened yet.
	stopBlockRows := bindHeldBlockRows(ctx, h.blockRows, session.ID(entry.HostSessionID.Session), attached, held)

	endAdopt := diagnostics.Stage(ctx, diagnostics.StageAdoption)
	sess, err := h.registry.Adopt(ctx, cfg, session.ID(entry.HostSessionID.Session), attached)
	endAdopt(err)
	if err != nil {
		stopBlockRows()
		_ = attached.Close()
		abortLifecycleNow("open-rollback:adopt")
		if !entry.Reused {
			rollbackCtx, cancelRollback := unacceptedSessionRollback(ctx)
			cerr := h.client.CloseSession(rollbackCtx, entry.HostSessionID)
			cancelRollback()
			if cerr != nil {
				log.From(ctx).Warn("local pane: the unaccepted session could not be closed after a failed adoption",
					"session", entry.HostSessionID.Session, "error", cerr)
			} else if h.bindSpawned != nil && h.unbindSpawned != nil {
				_ = h.unbindSpawned(context.WithoutCancel(ctx), session.ID(entry.HostSessionID.Session))
			}
		}
		return hostedSpawnResult{}, err
	}
	bindBlockEndToSession(sess, attached, h.blockRows, session.ID(entry.HostSessionID.Session), stopBlockRows)
	if stopDownlink != nil {
		// THE SESSION IS THE LIFETIME'S OWNER from here: the pane exists, and
		// the delivery context ends when it does.
		bindDownlinkToSession(sess, stopDownlink)
	}

	out := hostedSpawnResult{
		Session: sess, Entry: entry, Reused: entry.Reused,
		Claim:              h.claimKey,
		ObserveOutputHoles: attached.OnOutputHole,
	}
	if lifecycleAdapter != nil {
		out.LifecycleLane = lifecycleAdapter.Lane()
		out.LifecycleTransport = lifecycleAdapter.TransportID()
		if h.environmentEntries != nil && downlink != nil {
			// Forgotten when the pane's lifetime ends — its session's end or
			// the rollback's — the same context the downlink stops with.
			h.environmentEntries.register(paneLife, out.LifecycleLane, downlink)
		}
		var startOnce sync.Once
		out.StartLifecycle = func() {
			startOnce.Do(func() {
				bridgeLifecycle(log.NewSlogAdapter(h.log).WithContext(ctx),
					lifecycleAdapter.TransportID(), lifecyclePeer, attached.Lifecycle(), cursor, attached)
			})
		}
		var abortOnce sync.Once
		out.AbortLifecycle = func() { abortOnce.Do(func() { abortLifecycleNow("open-aborted:transport") }) }
		var detachOnce sync.Once
		out.DetachLifecycle = func() { detachOnce.Do(detachLifecycleNow) }
	}
	return out, nil
}

// bindDownlinkToSession ends a completion downlink's delivery context when
// the hosted session's own lifetime ends. sess.Done() is the signal the
// transport's teardown owner already waits on (monitorExit), so the downlink
// hangs off the existing edge rather than owning a lifetime of its own — two
// owners of one lifetime being the defect whichever wins. One goroutine per
// hosted pane, exactly like that monitor; it exits at the session's end.
// bindDownlinkToSession ends a completion downlink's delivery context when
// the hosted session's own lifetime ends. sess.Done() is the signal the
// transport's teardown owner already waits on (monitorExit), so the downlink
// hangs off the existing edge rather than owning a lifetime of its own — two
// owners of one lifetime being the defect whichever wins. One goroutine per
// hosted pane, exactly like that monitor; it exits at the session's end.
func bindDownlinkToSession(sess session.Session, stop context.CancelFunc) {
	go func() {
		<-sess.Done()
		stop()
	}()
}

// bindBlockEndToSession ends a hosted session's block-rows streaming when
// the session's own lifetime ends. sess.Done() is the helper-reported end
// of the shell (the same edge monitorExit waits on), so the block the
// helper still holds open settles HERE — the one detach that seals
// (ADR-0076) — and the coordinator-side teardown afterwards changes no
// block. One goroutine per hosted pane, exactly like monitorExit; it exits
// at the session's end.
func bindBlockEndToSession(sess session.Session, attached *helperclient.AttachedSession, sink blockRowsSink, sid session.ID, stop context.CancelFunc) {
	go func() {
		<-sess.Done()
		// sess.Done fires on coordinator wire loss too; only the HELPER'S
		// OWN exit report (recordExit, the status monitorExit reads) is
		// the session's end as the helper states it (ADR-0076). A wire
		// loss seals nothing: the open block and its cursor survive for
		// whichever coordinator re-adopts the session. No attached session
		// object means no helper-reported exit either.
		if attached != nil && sink != nil {
			if _, reported := attached.WaitErr(); reported {
				sink.HelperSessionEnded(sid)
			}
		}
		stop()
	}()
}
