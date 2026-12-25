package app

// The composition root's half of restart reconciliation (nocx-k6p18.5;
// internal/content/reconcile.go carries the decision).
//
// THE ORDER IS THE WHOLE DESIGN. `Open` cannot ask whether an inherited
// session still exists, because asking needs a carrier, the carrier may need
// the vault, and the vault needs the store. So the store opens and judges
// nothing, the carriers come up, an inventory is asked, and each session is
// reconciled here — on the store's one connection, so ADR-0043 is untouched.
//
// A FAILURE IS NEVER A VERDICT. Everything in this file exists to make the
// honest answer the easy one: an inventory that could not be reached produces
// `unknown` with the cause it failed for, and the only path to `absent` runs
// through an inventory that ANSWERED. `absent` deletes a recording and closes
// a block; `unknown` costs a week of disk. They are not symmetric and the code
// must not treat them as though they were.

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/content"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/vault"
)

// sessionInventory answers, for one id space, which sessions a reachable
// generation still holds. It is the seam the helper's `sessions` op fills
// (internal/helper/proto.OpSessions, nocx-k6p18.3) once a coordinator records
// WHICH generation a stored session belongs to.
//
// Two methods rather than one, and the split is the safety property: `Owns`
// says whether this inventory is entitled to judge that id at all, and
// `LiveSessions` is asked only about ids it owns. An inventory answering about
// an id space it does not own would turn "I do not hold that" — a true
// statement about a helper's own sessions — into `absent` for somebody else's,
// which deletes live work.
type sessionInventory interface {
	Owns(sessionID string) bool
	// LiveSessions is the ids this generation reports. An error is NEVER a
	// verdict: the caller turns it into `unknown` with a cause.
	LiveSessions(ctx context.Context) (map[string]struct{}, error)
}

// claimedSessionCloser is the optional half of a sessionReadopter: it can ask
// the generation a durable claim named whether the request that claim recorded
// is over (nocx-oalo1.8.7, design §5.2). It is asserted rather than added to
// sessionReadopter because it answers about a CLAIM and not about a session —
// the readopter's own three answers are all about id spaces — and because a
// readopter built without a local route has nothing to ask on this machine's
// behalf, which is the state every double that predates the claims is in.
type claimedSessionCloser interface {
	// CloseClaimedSession asks the helper the ROW names, at the generation it
	// names. The whole row travels because a claim is settled on ONE machine:
	// this machine's helper for a local claim, the far helper's installed
	// command for a far one, and only the row says which (ALX-2174).
	CloseClaimedSession(ctx context.Context, p content.PendingSession) (helperclient.ClaimOutcome, error)
}

// isSpawnClaim reports whether a carried-over row names a REQUEST rather than a
// session: it records the install generation it was written under
// (ClaimGeneration) and no session id space of its own (Generation), which is
// the distinction claimSpawn's own comment makes by leaving the binding fields
// empty. A claim is never judged by an inventory and never re-adopted.
func isSpawnClaim(p content.PendingSession) bool {
	return p.Generation == "" && p.ClaimGeneration != ""
}

// reconcileSpawnClaims settles every durable claim the previous incarnation
// left behind, and the work is proportional to the number of them — on a
// healthy host, zero or one. There is no inventory scan in it and no new
// deadline: each ask carries the readopt pass's own per-attempt bound.
//
// THIS IS THE ONE PATH THAT MAY REMOVE A CLAIM, and both its ends are named:
// the row exists from before the spawn's first irreversible effect until the
// helper whose generation it records has CONFIRMED that no request under the
// key is running. `closed` and `absent` are those confirmations. `unknown`, a
// refused connection, and a generation that answers `unknown_op` (an older
// helper) are all "not confirmed" and leave the row exactly as it was — the
// next start asks again, and the age bound is the last resort.
func reconcileSpawnClaims(
	ctx context.Context,
	rec content.SessionReconciler,
	closer claimedSessionCloser,
	pending []content.PendingSession,
) {
	// THE EXCHANGE'S OWN LOGGER, not one handed in: every line below is about
	// this start's attempt at this row, and log.From carries the module and
	// the trace a later reader needs to find the rest of the pass.
	logger := log.From(ctx)
	for _, p := range pending {
		if !isSpawnClaim(p) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return
		}
		attemptCtx, cancel := context.WithTimeout(ctx, readoptAttemptTimeout)
		outcome, err := closer.CloseClaimedSession(attemptCtx, p)
		cancel()
		switch {
		case err != nil:
			logger.Debug("a durable spawn claim could not be settled; it stays for a later start",
				"claim", p.SessionID, "generation", p.ClaimGeneration, "error", err)
		case outcome == helperclient.ClaimClosed || outcome == helperclient.ClaimAbsent:
			if dropErr := rec.DropSpawnClaim(ctx, p.SessionID); dropErr != nil {
				logger.Warn("a settled spawn claim could not be removed",
					"claim", p.SessionID, "outcome", string(outcome), "error", dropErr)
				continue
			}
			logger.Info("a durable spawn claim was settled with the helper that held it",
				"claim", p.SessionID, "outcome", string(outcome))
		default:
			logger.Debug("a durable spawn claim is not confirmed over; it stays",
				"claim", p.SessionID, "generation", p.ClaimGeneration, "outcome", string(outcome))
		}
	}
}

// generationOwnedInventory identifies the helper generation this inventory
// answers for. It is optional so existing coordinator-local inventories keep
// their Owns decision, while persisted helper generations are matched before
// any helper call is made.
type generationOwnedInventory interface {
	Generation() string
}

// targetOwnedInventory identifies the execution host and account answered by
// an inventory. Generation alone is not enough: the same helper build can run
// on multiple hosts.
type targetOwnedInventory interface {
	Host() string
	Account() string
}

func inventoryMatchesSession(inv sessionInventory, p content.PendingSession) bool {
	if typed, ok := inv.(generationOwnedInventory); ok {
		if p.Generation == "" || typed.Generation() != p.Generation {
			return false
		}
	}
	if typed, ok := inv.(targetOwnedInventory); ok {
		if p.Host != typed.Host() || p.Account != typed.Account() {
			return false
		}
	} else if p.Host != "" || p.Account != "" {
		// A stored target must not be judged by an inventory that
		// cannot prove it answers that target.
		return false
	}
	return inv.Owns(p.SessionID)
}

func hasMatchingInventory(inventories []sessionInventory, p content.PendingSession) bool {
	for _, inv := range inventories {
		if inventoryMatchesSession(inv, p) {
			return true
		}
	}
	return false
}

// ledgerReconciledNotifier invalidates a pane's reconciliation notice once its
// carried-over session reaches a concrete verdict (live or absent) so an
// attached tab clears any stale "vault is locked" banner (nocx-6ouza).
type ledgerReconciledNotifier interface {
	NotifyLedgerReconciled(ctx context.Context, paneID string)
}

type permanentUnreconciledObserver interface {
	NotePermanentUnreconciled(sessionID string)
}

// reconciliationInventories memoizes inventory LiveSessions answers across one
// reconciliation pass so each matching inventory is queried at most once.
type reconciliationInventories struct {
	list     []sessionInventory
	answers  []map[string]struct{}
	failures []error
	asked    []bool
}

func newReconciliationInventories(inventories []sessionInventory) *reconciliationInventories {
	return &reconciliationInventories{
		list:     inventories,
		answers:  make([]map[string]struct{}, len(inventories)),
		failures: make([]error, len(inventories)),
		asked:    make([]bool, len(inventories)),
	}
}

// judgeFromInventory turns ONE inventory's answer into ONE verdict, and it is
// the only place in this file that does. Two callers — an inventory this
// coordinator already held, and one a re-adoption brought into existence — and
// one rule for both, because "an error is unknown, an answer that names the
// session is live, an answer that does not is absent" is a single decision and
// two copies of it would be two decisions that agree until they do not (AD-8).
func judgeFromInventory(j *content.SessionJudgement, sessionID string, live map[string]struct{}, err error) {
	switch {
	case err != nil:
		j.Verdict = content.VerdictUnknown
		j.Cause = causeFor(err)
		j.Detail = err.Error()
	default:
		if _, isLive := live[sessionID]; isLive {
			j.Verdict = content.VerdictLive
		} else {
			// The one path to absent: an inventory that owns this id
			// space was asked, answered, and does not report it.
			j.Verdict = content.VerdictAbsent
		}
	}
}

// reconcilePendingSession evaluates, applies, and notifies for one pending
// session within a larger pass, without re-reading Pending or running
// SweepStale mid-queue (nocx-xzi2t).
func reconcilePendingSession(
	ctx context.Context,
	rec content.SessionReconciler,
	p content.PendingSession,
	invs *reconciliationInventories,
	readopt sessionReadopter,
	logger *slog.Logger,
) {
	if ctx.Err() != nil {
		return
	}
	if isSpawnClaim(p) {
		// A CLAIM IS NOT A SESSION. It has no id space, so no inventory
		// owns it, and `unknown` here would put "a command may still be
		// running" in front of a person for a request nobody ever named.
		// Its own pass above is where its fate is decided; a claim that
		// could not be settled stays carried over and is asked about again.
		return
	}
	j := content.SessionJudgement{SessionID: p.SessionID}
	var incompatibleErr error
	owner := -1
	matches := 0
	for i, inv := range invs.list {
		if inventoryMatchesSession(inv, p) {
			owner = i
			matches++
		}
	}
	switch {
	case matches > 1:
		// Multiple owners indicate duplicate registration. Choosing one
		// would make a broken ownership map silently first-wins.
		j.Verdict = content.VerdictUnknown
		j.Cause = content.CauseAmbiguousInventory
		j.Detail = "multiple inventories claim this session id space"
	case matches == 1:
		if !invs.asked[owner] {
			invs.answers[owner], invs.failures[owner] = invs.list[owner].LiveSessions(ctx)
			invs.asked[owner] = true
		}
		incompatibleErr = invs.failures[owner]
		judgeFromInventory(&j, p.SessionID, invs.answers[owner], invs.failures[owner])
	case readopt == nil:
		j.Verdict = content.VerdictUnknown
		j.Cause = content.CauseNoInventory
	default:
		// NOBODY THIS COORDINATOR ALREADY HOLDS CAN JUDGE IT — which on a
		// cold start is every carried-over session, because helper channels
		// are opened by tabs and a process that has opened no tab has none.
		// This is where the binding stops being only a fact and becomes a
		// connection: the readopter dials the generation the binding names,
		// asks it once, and takes the session back if it is there
		// (nocx-k6p18.30).
		//
		// THE ANSWER IS NOT REUSED FOR THE NEXT SESSION, deliberately. Each
		// carried-over session is offered to the readopter on its own, so
		// two sessions on one host are two re-adoptions rather than one
		// re-adoption and one session judged live and left behind. The cost
		// is one helper channel per session, which is what OpenHosted
		// already spends and for the same reason.
		inv, readoptErr := readopt.Readopt(ctx, p)
		switch {
		case readoptErr != nil:
			// A failure is never a verdict, here least of all: this is the
			// branch a host that is simply switched off arrives on, and
			// `absent` would delete the recording of a build that is merely
			// out of reach.
			incompatibleErr = readoptErr
			j.Verdict = content.VerdictUnknown
			j.Cause = causeFor(readoptErr)
			j.Detail = readoptErr.Error()
		case inv == nil || !inv.Owns(p.SessionID):
			// No route was recorded, or what answered does not own this id
			// space. Either way nobody may judge it, which is exactly the
			// answer that stood before re-adoption existed.
			j.Verdict = content.VerdictUnknown
			j.Cause = content.CauseNoInventory
		default:
			live, liveErr := inv.LiveSessions(ctx)
			incompatibleErr = liveErr
			judgeFromInventory(&j, p.SessionID, live, liveErr)
		}
	}
	if applyErr := rec.Apply(ctx, j); applyErr != nil {
		// The session stays pending and the next pass repeats it.
		logger.Warn("a carried-over session could not be reconciled",
			"session", p.SessionID, "verdict", string(j.Verdict), "error", applyErr)
		return
	}
	if j.Verdict == content.VerdictUnknown && isIncompatibleHelperError(incompatibleErr) {
		if observer, ok := readopt.(permanentUnreconciledObserver); ok {
			observer.NotePermanentUnreconciled(p.SessionID)
		}
	}
	if p.PaneID != "" && (j.Verdict == content.VerdictAbsent || j.Verdict == content.VerdictLive || j.Cause != p.Cause) {
		if notifier, ok := readopt.(ledgerReconciledNotifier); ok {
			notifier.NotifyLedgerReconciled(ctx, p.PaneID)
		}
	}
}

// sweepStaleRecordings runs the replacement age bound once after an entire
// reconciliation pass has attempted every queued session.
func sweepStaleRecordings(ctx context.Context, rec content.SessionReconciler, retention time.Duration, logger *slog.Logger) {
	if ctx.Err() != nil {
		return
	}
	// The replacement bound, and it runs every pass rather than only at
	// startup: `dropDeadSessions` was the ONLY bound on session recordings,
	// and the absent path restores it only for hosts that come back. This is
	// the other half, for the ones that never do.
	if swept, sweepErr := rec.SweepStale(ctx, retention); sweepErr != nil {
		logger.Warn("the recordings of unreachable hosts could not be bounded by age", "error", sweepErr)
	} else if swept > 0 {
		logger.Info("recordings of sessions nobody could ask about were removed by age",
			"sessions", swept, "age", retention.String())
	}
}

// reconcileSessions is one pass: every session the store carried over gets
// exactly one verdict, and then the age bound runs.
//
// It is idempotent and resumable by construction — it reads the pending set
// each time and a session that fails to be swept stays pending — so calling it
// again is always safe and is what a later carrier does.
func reconcileSessions(
	ctx context.Context,
	rec content.SessionReconciler,
	inventories []sessionInventory,
	readopt sessionReadopter,
	retention time.Duration,
	logger *slog.Logger,
) {
	pending, err := rec.Pending(ctx)
	if err != nil {
		logger.Warn("the sessions carried over from the last start could not be listed", "error", err)
		return
	}
	if len(pending) == 0 {
		return
	}

	// CLAIMS FIRST, AND BEFORE ANY INVENTORY IS ASKED (nocx-oalo1.8.7). A claim
	// names a request, not a session, so nothing below can judge it — and the
	// helper that holds the key table is the only party that can say whether
	// the shell such a request may have started exists. Settling it here, at
	// startup and before the server listens, is what keeps a live PTY nobody
	// claims from being inherited by every later start.
	if readopt != nil {
		if closer, ok := readopt.(claimedSessionCloser); ok {
			reconcileSpawnClaims(ctx, rec, closer, pending)
		}
	}

	// Answers are memoized per inventory, but an inventory is queried only
	// after a pending session's persisted generation has selected it. This
	// ordering is the safety property: asking a helper about another
	// generation's id space could turn its truthful absence into deletion.
	invs := newReconciliationInventories(inventories)
	for _, p := range pending {
		if ctx.Err() != nil {
			return
		}
		reconcilePendingSession(ctx, rec, p, invs, readopt, logger)
	}
	sweepStaleRecordings(ctx, rec, retention, logger)
}

// causeFor classifies why an inventory could not answer, into the closed
// vocabulary the renderer picks its sentence from.
//
// EVERY BRANCH RETURNS AN UNKNOWN CAUSE. There is deliberately no path from an
// error to `absent`, and this function's type is what says so: it cannot
// return a verdict at all. A refused connection, a timeout, a sealed vault and
// an unreachable host are four different sentences and one verdict.
//
// The default is `hostUnreachable` rather than anything more specific: an
// error this build cannot classify is still an error, and an unclassified
// failure must not fall through to something that reads as an answer.
//
// THE LOCAL BRANCH IS FIRST AND IT OUTRANKS THE REST (nocx-ie23r.2). Asking
// this machine is a different act from asking a host: the failure it can
// produce is a missing, stale or silent socket in the person's own home, and
// every generic branch below would describe it as somebody else's problem —
// `connectionRefused` most of all, since a dial to a socket nothing serves is
// refused by the kernel. The marker is attached at the one place that dials,
// so an error that carries it is an error about the local endpoint by
// construction rather than by inspection.
func causeFor(err error) content.UnreconciledCause {
	switch {
	case err == nil:
		return content.CauseNotYetAsked
	case isIncompatibleHelperError(err):
		return content.CauseNoInventory
	case errors.Is(err, errLocalEndpointUnreachable):
		return content.CauseLocalEndpointUnreachable
	case errors.Is(err, vault.ErrVaultSealed), errors.Is(err, vault.ErrVaultUninitialized),
		errors.Is(err, vault.ErrNoUnlockClient), errors.Is(err, vault.ErrUnlockSuspended):
		return content.CauseVaultSealed
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return content.CauseTimedOut
	case errors.Is(err, syscall.ECONNREFUSED):
		return content.CauseConnectionRefused
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return content.CauseTimedOut
	}
	// The string check is the LAST resort and it is honest about being one:
	// SSH and the helper lane wrap their failures in errors that carry no
	// sentinel, so the alternative to reading the words is reporting every
	// one of them as the same thing. Either way the verdict is unknown, so the
	// worst a wrong guess costs is a less precise sentence.
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "connection refused") {
		return content.CauseConnectionRefused
	}
	// The vault sentinels reached the same way (nocx-xn63t.6.10, round 2):
	// a REMOTE re-adoption's credential ask crosses the ssh lane's own
	// reverse-request boundary — this machine's local helper daemon, then
	// the coordinator's reverse handler, then back — and nothing on that
	// round trip is a Go error any more by the time it reaches here, only
	// its message (helper_reverse.go answers a JSON-RPC-shaped error; the
	// lane's own client reconstructs a string from it). So the
	// errors.Is(...vault.ErrX) branch above catches a LOCAL session's
	// direct EnsureUnsealed call and nothing that went out over a lane —
	// which was every password-authenticated REMOTE session, and is why
	// retryReconciler's own filter silently retried nothing: every one of
	// them read as CauseHostUnreachable instead, this test's own words are
	// the vault's (ErrNoUnlockClient, ErrVaultSealed, ErrUnlockSuspended)
	// verbatim, so matching them here is the same last resort the line
	// above already is, not a new risk.
	switch {
	case strings.Contains(msg, "no client connected to show unlock prompt"),
		strings.Contains(msg, "no client attached to unlock the vault"),
		strings.Contains(msg, "vault is sealed"):
		return content.CauseVaultSealed
	}
	return content.CauseHostUnreachable
}

// retryReconciler narrows a SessionReconciler's Pending to a FIXED set of
// session ids, decided once by App.Start's retry (nocx-xn63t.6.10, round 2)
// from whichever sessions the pre-listen pass left pending with
// CauseVaultSealed — "the one cause on this list that a person clears in one
// gesture" (content/reconcile.go). Pending, asked again unfiltered, would
// otherwise repeat EVERY session still on the pending row, including ones
// already judged VerdictLive (the sqlite reconciler keeps a live session's
// row pending on purpose) — and helperRegistry.inventories() does not cover
// every carrier a session might be judged through, a LOCAL one least of all,
// so a second Readopt attempt against an already-attached session is a
// second Attach racing the first for its one write lease (nocx-k6p18.16),
// not a no-op; TestASessionsScreenOutlivesTheCoordinatorThatOpenedIt is what
// caught the retry doing exactly that before this filter existed.
//
// THE SET IS FIXED RATHER THAN RE-READ BY CAUSE ON EVERY POLL, and that is
// the second thing this type had to get right, not a simplification of the
// first: a retry ATTEMPT's own per-try bound can itself expire while still
// waiting on the vault (Vault.EnsureUnsealed's suspend, cut off by
// readoptPass's own ctx), and that "context deadline exceeded" crosses the
// same ssh-lane reverse-request boundary the original refusal did, arriving
// at causeFor as a bare string with no surviving Go sentinel — so it can
// read back as CauseTimedOut or CauseHostUnreachable on the very next Pending
// call. A cause-filtered Pending would then drop the session from its own
// retry the moment one attempt was unlucky about when in its window the
// person answered — measured directly: the retry's first attempt timed out
// one second after the container's own log showed the vault unsealed, its
// cause read back as something other than vaultSealed, and an earlier,
// per-cause-filtered version of this type stopped retrying for good, one
// attempt short of the fix actually working. The fixed id set does not need
// to shrink for correctness either: once a session is live,
// reconcileSessions finds it through helperRegistry.inventories() and asks
// LiveSessions rather than re-running Readopt, which is cheap — retrying a
// resolved id for the rest of the budget costs one inventory lookup, not a
// re-adoption attempt. retryVaultSealedSessions still removes an id once an
// inventory owns it, so the loop can stop early rather than spending the
// whole budget once everything is settled.
type retryReconciler struct {
	content.SessionReconciler
	ids map[string]struct{}
}

func (r retryReconciler) Pending(ctx context.Context) ([]content.PendingSession, error) {
	all, err := r.SessionReconciler.Pending(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, p := range all {
		if _, ok := r.ids[p.SessionID]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// vaultSealedSessionIDs reads Pending ONCE, right after the pre-listen pass,
// and answers the fixed set retryVaultSealedSessions polls for the rest of
// this run's startup — see retryReconciler's own comment for why fixed,
// read once, beats re-filtering by cause on every later poll.
func vaultSealedSessionIDs(ctx context.Context, rec content.SessionReconciler, logger *slog.Logger) map[string]struct{} {
	pending, err := rec.Pending(ctx)
	if err != nil {
		logger.Warn("could not read which sessions are pending for the vault-sealed retry", "error", err)
		return nil
	}
	ids := make(map[string]struct{})
	for _, p := range pending {
		if p.Cause == content.CauseVaultSealed {
			ids[p.SessionID] = struct{}{}
		}
	}
	return ids
}
