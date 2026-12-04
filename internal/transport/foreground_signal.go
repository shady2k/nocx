package transport

// ONE OWNER FOR "SIGNAL WHAT IS RUNNING IN THIS SESSION" (nocx-23rph).
//
// The escalation ladder INT → TERM → KILL was written for the agent's run
// lease (ADR-0020 decision 2) and lived inside it. It has a second caller
// now: a person's Stop on a running block's ⋮ menu asks exactly the same
// question the lease's timeout asks — how do you stop a process, and how
// long do you wait for it to go quietly — and a second answer would be two
// policies that agree on every command anyone tries and disagree on the one
// that traps SIGTERM. So the ladder moved here, the lease calls it, and the
// wire method calls it.
//
// The two intents over that one policy:
//
//   - interrupt is ONE SIGINT. It is what the byte 0x03 causes through the
//     line discipline, and what a keyboard Ctrl+C means: interrupt this, and
//     I may press it again. It does not wait, and it does not escalate — a
//     program that chooses to ignore SIGINT has made a decision the person
//     pressing Ctrl+C has not overruled.
//   - stop is the ladder. It is what a menu item called Stop promises: when
//     it answers, the execution is gone rather than merely asked to leave.
//
// ONE POLICY, TWO MECHANISMS — never two policies (nocx-7l4ex.10/.12). The
// kernel's answer about foreground TOPOLOGY chooses the mechanism, and
// nothing else does; there is no mode string and no caller preference.
//
//   - An INDEPENDENT foreground group is the ordinary case. The signal goes
//     to that group with kill(2), and stop escalates through it.
//   - A PROTECTED group — the launcher shell's own, which job control off
//     (`set +m`) or `exec` produces, which a builtin runs in, which is in
//     front for the moment the shell hands a just-started program the
//     terminal (nocx's shells run with job control on), and which is also
//     what an idle prompt looks like — may hold a running program, and it
//     may never be killed. Over it the mechanism is the terminal's own interrupt byte,
//     0x03, written to the pty exactly as a focused Ctrl+C writes it, and it
//     is available only while an authenticated lifecycle attempt says a
//     program is there (protectedForeground below). There is no escalation
//     over a protected group: nothing here will ever send TERM or KILL into
//     the shell's group, so `stop` keeps its promise by WAITING for that
//     exact attempt to end and says `unreconciled` when it cannot.
//
// Two honesty rules the split exists to keep. A kill(2) that FAILED is never
// reported as delivery and never selects the fallback — it is not evidence
// about topology, only about the call. And 0x03 is a byte, not a signal: the
// line discipline turns it into SIGINT for the whole foreground group while
// ISIG is set, which in the protected case includes the launcher shell (it
// ignores it), and a program that has cleared ISIG receives it as input. So
// the promise is "the terminal's own interrupt was written", never "a SIGINT
// arrived" — see contracts/session.signal.schema.json.
//
// THE TWO INTENTS DIFFER IN THEIR ADDRESSEE, AND THAT IS THE DISTINCTION
// (nocx-uvac6.11). An interrupt is about the present moment, so it asks the
// kernel what is in front and signals that. A stop is a conversation with one
// job across several seconds, so it names that job's process group ONCE and
// keeps it for every rung and for the existence poll. Built out of repeated
// "what is in front" questions instead, the ladder walked onto whatever the
// person started after the job it was stopping had already exited.
//
//
// Nothing here reads the byte stream to decide anything (AD-6): the
// foreground process group comes from the kernel through TIOCGPGRP, and
// whether a program is inside the protected group is answered by the
// authenticated lifecycle (ADR-0024), never inferred from output.

import (
	"errors"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
)

// foregroundOutcome is what a signal actually did, in the wire's words.
// The contract (contracts/session.signal.schema.json) carries the same set,
// which is deliberate: the handler translates nothing, so the words a
// person is shown are the words this decided.
type foregroundOutcome string

const (
	// foregroundDelivered — the foreground group existed and the signal
	// reached it.
	foregroundDelivered foregroundOutcome = "delivered"
	// foregroundNothingRunning — the pty's foreground group is the
	// interactive shell's own, so there is no execution to signal.
	foregroundNothingRunning foregroundOutcome = "nothing-running"
	// foregroundUnsupported means the session has no local process group the
	// backend can signal, notably a remote host. It is distinct from
	// foregroundNothingRunning so a caller cannot claim a command was stopped.
	foregroundUnsupported foregroundOutcome = "unsupported"
	// foregroundUnreconciled means lifecycle still names an execution after
	// the shell-group guard prevented direct signalling and the safe terminal
	// interrupt could not prove that exact attempt ended.
	foregroundUnreconciled foregroundOutcome = "unreconciled"
	// foregroundHeld means the Stop was ACCEPTED and not yet delivered: the
	// attempt it addresses is open and the shell has not authenticated its
	// start, so the interrupt is held for that attempt and goes in the moment
	// the start arrives (nocx-zas0d). It is deliberately not delivered — a
	// byte written now lands while bash is still consuming the line, which is
	// the window bash resumes a line's SUFFIX in (nocx-xn63t.6.11). Nothing
	// has been signalled when this is the outcome, and nothing ever will be if
	// that attempt closes without starting.
	foregroundHeld foregroundOutcome = "held"
)

// protectedForeground is what this package cannot answer for itself over a
// protected group: whether a program is in there, and how to reach it
// without kill(2). The caller that holds the lifecycle projection and the
// session's input queue supplies it (ws_signal.go); a caller that holds
// neither passes nil and gets the honest refusal, which is what the run
// lease does — it has no authenticated attempt to name, and inventing one
// would be exactly the guess AD-6 forbids.
//
// The request's context is captured by the implementation rather than passed
// through here, because it belongs to one request and this policy is shared
// by callers that have no request at all.
type protectedForeground interface {
	// Attempt names the single authenticated, STARTED execution the backend
	// projects for this session, or reports that there is not exactly one.
	// Started is load-bearing: an app attempt is open from SUBMIT, before
	// the bytes that could cause it are written (lifecycle-protocol §7), so
	// a merely-submitted attempt is not evidence that anything is running.
	Attempt() (lifecycle.AttemptID, bool)
	// StopTarget names what a Stop over a protected group must address, in ONE
	// read: the started attempt if the session has one, and otherwise the
	// attempt that is open and NOT started — the command the shell has not
	// begun yet.
	//
	// IN THAT SECOND CASE THE READ ARMS THE HOLD, and that is why the question
	// is one call rather than two (nocx-zas0d): a read that merely reported
	// "not started" would leave the window between itself and the record open,
	// and a start landing there is a Stop nobody would ever deliver. The caller
	// that holds no obligation to leave — the run lease — passes no answer for
	// it and gets the started attempt or nothing, exactly as before.
	StopTarget() (foregroundTarget, bool)
	// Interrupt puts the terminal's own interrupt byte on the session's
	// ordinary input path for THAT attempt, and reports what happened to it.
	// The implementation checks the attempt at the WRITE, not at this call:
	// the byte waits in a queue, and by the time it is written its addressee
	// may have gone (see internal/session.EnqueueInputIf).
	Interrupt(attempt lifecycle.AttemptID) interruptResult
	// Ended reports whether that exact attempt has left `open`, waiting at
	// most the cooperative bound. It observes the backend's own lifecycle
	// read model; it never reads the terminal.
	Ended(attempt lifecycle.AttemptID, grace time.Duration) bool
	// LeftOpen reports, without waiting, whether that exact attempt is no
	// longer `open` in the backend's lifecycle read model. It is Ended's
	// single read, given its own name because one caller must ask it BEFORE
	// and AFTER the ladder: nothing-running is a confirmed end only over an
	// execution that is known to have left `open`, and "the projection named
	// nothing" cannot tell a closed attempt from one the shell has not begun.
	LeftOpen(attempt lifecycle.AttemptID) bool
	// Pinned names the ONE execution this caller's Stop is addressed to, when
	// the caller can name it: the run lease pins the attempt its run owns
	// before the broker bridge goes (ALX-2836). ok=false is a caller that
	// stops "whatever is running" — the wire's manual Stop — and for it the
	// kernel's foreground group is the only addressee there is, so nothing
	// below may refuse it on an attempt's account.
	//
	// THIS IS WHAT STOPS A LATER COMMAND BEING SIGNALLED. The kernel answers
	// "who is in front", and a parked run whose own command ended can still
	// be asked to stop while a person's `top` holds the terminal: without this
	// question the ladder would walk onto `top` and report the assistant's
	// command stopped (review finding 1 of 66de4d10a).
	Pinned() (lifecycle.AttemptID, bool)
}

// foregroundTarget is which attempt a protected-group interrupt reaches, as
// one read of the backend's projection decided it.
type foregroundTarget struct {
	Attempt lifecycle.AttemptID
	// Started is false for the attempt the shell has not begun: the app opened
	// it at submit, its bytes may still be on their way to the pty, and the
	// only safe moment to interrupt it is the authenticated start.
	Started bool
}

// interruptResult is what the terminal interrupt actually did, and the three
// answers are what the policy needs: the byte is in (wait for it), the byte was
// discarded because its addressee had gone (there is nothing to stop any more),
// or the byte was not written at all (the command may still be running, and
// nocx cannot prove it was stopped).
type interruptResult uint8

const (
	// interruptWritten: the channel took the byte.
	interruptWritten interruptResult = iota
	// interruptDiscarded: the addressee left `open` before the write reached
	// it, so nothing was written. NOT a failure — a command that is gone.
	interruptDiscarded
	// interruptRefused: the byte was not written for any other reason — the
	// queue refused it, the session is closed, the channel failed, or the
	// channel never answered within the cooperative grace.
	interruptRefused
	// interruptQueued: the byte is ON the queue and its verdict will arrive
	// through the caller's settle callback, not through this call. It is the
	// only honest answer for a caller that must not wait — "I have handed it
	// over" — and the policy treats it as the held case, because that is what
	// it is: accepted, not yet delivered.
	interruptQueued
)

// foregroundReach is what one SignalForeground call actually established,
// which is four things and used to be collapsed into two (nocx-7l4ex.10).
type foregroundReach int

const (
	// reachDelivered: the group existed, was not the shell's, and the
	// signal was accepted by the kernel.
	reachDelivered foregroundReach = iota
	// reachProtected: the foreground group is the launcher shell's own. A
	// program may be running inside it; the kernel cannot say.
	reachProtected
	// reachGone: there is no foreground group left to signal.
	reachGone
	// reachFailed: the call itself failed. It says nothing about what is
	// running, so it may not select a mechanism and may not claim delivery.
	reachFailed
)

func classifyForeground(err error) foregroundReach {
	switch {
	case err == nil:
		return reachDelivered
	case errors.Is(err, pty.ErrProtectedForeground), errors.Is(err, pty.ErrForegroundUnobservable):
		// An unobservable group is the same decision as a protected one: the
		// kernel here cannot say what runs, so the authenticated attempt
		// decides whether the terminal interrupt goes in. An ssh session the
		// local helper hosts answered this, and Stop on it said
		// "unreconciled" without writing a byte (nocx-xn63t.7).
		return reachProtected
	case errors.Is(err, pty.ErrNoForeground):
		return reachGone
	default:
		return reachFailed
	}
}

// interruptForeground sends one SIGINT to the session's foreground process
// group, or the terminal's own interrupt byte when that group is protected
// and lifecycle names a started execution inside it. It does not wait and
// does not escalate; see the package comment for why.
func interruptForeground(lg log.Logger, sid session.ID, sess runLeaseSession, fb protectedForeground) foregroundOutcome {
	err := sess.SignalForeground(syscall.SIGINT)
	switch classifyForeground(err) {
	case reachDelivered:
		return foregroundDelivered
	case reachProtected:
		attempt, ok := protectedAttempt(lg, sid, fb)
		if !ok {
			// The ordinary prompt: the shell is waiting and nothing is
			// running. This is the refusal a person can act on.
			return foregroundNothingRunning
		}
		switch fb.Interrupt(attempt) {
		case interruptDiscarded:
			// The addressee went before the write: nothing was sent, and there
			// is nothing left in front of the prompt.
			lg.Info("foreground signal: the attempt was gone before the terminal interrupt was written",
				"session_id", string(sid), "attempt", string(attempt))
			return foregroundNothingRunning
		case interruptRefused:
			lg.Warn("foreground signal: the session refused the terminal interrupt",
				"session_id", string(sid), "attempt", string(attempt))
			return foregroundUnreconciled
		}
		lg.Info("foreground signal: terminal interrupt written to a protected group",
			"session_id", string(sid), "attempt", string(attempt))
		return foregroundDelivered
	case reachGone:
		return foregroundNothingRunning
	default:
		// The group was there and the call failed — a permission error or a
		// race we cannot describe better than "it did not arrive". NOT
		// nothing-running, which would be a lie a person acts on, and NOT
		// the fallback, which this failure is no evidence for.
		lg.Warn("foreground signal: interrupt failed",
			"session_id", string(sid), "error", err)
		return foregroundUnreconciled
	}
}

// stopForeground keeps Stop's promise, and WHICH promise it can keep is
// decided by the kernel's answer about foreground topology — never by a
// caller's preference. This is where nocx-uvac6.11 and nocx-7l4ex.10 meet.
//
// Over an INDEPENDENT group it runs the ladder INT → TERM → KILL against ONE
// process group, NAMED ONCE before the first signal, and returns only when
// that group is gone, the KILL is sent, or there was nothing to signal.
// Over a PROTECTED group there is no ladder at all — every rung would reach
// the launcher shell — so it writes the terminal's interrupt once and waits
// for that exact authenticated attempt to leave `open`, saying
// `unreconciled` when it cannot. Runs on the caller's goroutine and spawns
// nothing (ADR-0026).
//
// IT CLASSIFIES THE ERROR ITSELF RATHER THAN GOING THROUGH foregroundJob,
// and that is load-bearing rather than a refactor. ErrProtectedForeground
// WRAPS ErrNoForeground, so a plain errors.Is(err, ErrNoForeground) is true
// for BOTH and would fold the protected case into "nothing is running" —
// the exact lie the incident was reported as (nocx-7l4ex.12), leaving the
// protected branch unreachable with the compiler silent about it. Specific
// before general, and the order is the correctness.
func stopForeground(lg log.Logger, sid session.ID, sess runLeaseSession, grace time.Duration, fb protectedForeground) foregroundOutcome {
	// A COMMAND THE SHELL HAS NOT STARTED IS HELD, WHATEVER THE KERNEL NAMES
	// IN FRONT (nocx-zg3k3.14.16, measured in CI).
	//
	// The kernel's foreground group answers "who is in front", and while the
	// person's command is still on its way to the pty the answer is somebody
	// ELSE: a job the shell runs at a prompt — a prompt-context command, the
	// tail of the previous line — or no group at all. Signalling that group is
	// the ladder walking onto a program the person was not stopping, which is
	// the failure nocx-uvac6.11 exists to prevent; and the record said
	// delivered over a command that had not begun (CI run 39149340188: the
	// Stop at 17:37:26.521Z, `sleep 30` forked at 26.576Z and still running
	// when the 15 s window closed).
	//
	// The projection is the authority on the person's OWN command (ADR-0024
	// §5), so it is asked first: an attempt it names as open and NOT started is
	// not interruptible yet, and the gesture is held for that attempt's start
	// exactly as it is over the shell's own group. A caller that may not hold —
	// the run lease, whose cancellation is about the present moment — gets no
	// unstarted target here and falls through to the kernel as before.
	if fb != nil {
		if target, ok := fb.StopTarget(); ok && !target.Started {
			lg.Info("foreground signal: stop held for a command the shell has not started",
				"session_id", string(sid), "attempt", string(target.Attempt))
			return foregroundHeld
		}
	}
	pgid, err := sess.ForegroundJob()
	switch classifyForeground(err) {
	case reachDelivered:
		// A RUN THAT NAMED ITS EXECUTION IS NOT STOPPED THROUGH SOMEBODY
		// ELSE'S GROUP (review finding 1 of 66de4d10a). The kernel answers
		// "who is in front", which is the right question only while the
		// run's own command still owns the terminal: a parked run whose
		// command ended by itself — its resolution still buffered, the run
		// still waiting — can be asked to stop while a person's `top` runs in
		// that pane. Walking the ladder onto `top` would stop a command the
		// model never started and report its own as ended. So when this
		// caller pins an attempt and the projection no longer names it as a
		// started execution, the honest answer is that the run's command is
		// gone and NOTHING is signalled.
		if fb != nil {
			if _, pinned := fb.Pinned(); pinned {
				if _, started := fb.Attempt(); !started {
					lg.Info("foreground signal: the run's own execution is not a started one; nothing in front is signalled",
						"session_id", string(sid), "pgid", pgid)
					return foregroundNothingRunning
				}
			}
		}
		// THIS BRANCH USED TO BE SILENT ON SUCCESS, and that is why the failure
		// it produced could not be diagnosed: the per-test failure context
		// filters the backend log by trace, and for the Stop's trace it held 49
		// lines and not one from here (nocx-zg3k3.14.16, CI run 39149340188).
		// Which group was addressed is the first thing a stranger needs.
		lg.Info("foreground signal: stop is addressed to the foreground job's group",
			"session_id", string(sid), "pgid", pgid)
		outcome, proven := stopProcessGroup(lg, sid, sess, pgid, grace)
		lg.Info("foreground signal: stop over the foreground job settled",
			"session_id", string(sid), "pgid", pgid, "outcome", string(outcome), "group_proven_gone", proven)
		// A CALLER THAT NAMED ITS EXECUTION MUST HEAR THAT EXECUTION'S END, not
		// the kernel's acceptance of a signal (confirmPinnedLadderStop); a
		// caller that names nothing — the wire's manual Stop — keeps the
		// ladder's own answer, because there is nothing else to ask.
		if fb != nil {
			if attempt, pinned := fb.Pinned(); pinned {
				return confirmPinnedLadderStop(lg, sid, fb, attempt, outcome, proven, grace)
			}
		}
		return outcome
	case reachProtected, reachGone:
		// NOTHING MAY BE SIGNALLED DIRECTLY, and the two kernel answers that
		// say so are the same answer here. reachProtected: the foreground group
		// is the launcher shell's own (job control off, or `exec`), and every
		// rung of a ladder would reach the shell. reachGone: there is no
		// foreground group at all — TIOCGPGRP has no job to name because none
		// has ever been made the foreground one — which is EXACTLY what a Stop
		// arrives to when it is pressed before the shell has begun the line
		// (nocx-zas0d; measured 2026-09-17: pgid 0 at a prompt, the shell's own
		// group once a job runs). Reading that as "nothing is running" would
		// make the fix depend on which side of an unrelated kernel state the
		// pane happened to be in, so both go where the authenticated attempt
		// — not the kernel's group — decides what may be done.
		return stopByTerminalInterrupt(lg, sid, sess, errors.Is(err, pty.ErrProtectedForeground), fb, grace)
	default:
		// The call itself failed. Something may well be there and nocx
		// cannot prove it stopped — never nothing-running, which is a
		// refusal a person acts on.
		lg.Warn("foreground signal: could not name the foreground job",
			"session_id", string(sid), "error", err)
		return foregroundUnreconciled
	}
}

// stopByTerminalInterrupt is Stop over a session whose foreground group may not
// — or cannot — be signalled directly: the launcher shell's own group (every
// rung of a ladder would reach the shell), or no group at all (see
// stopForeground). What is left is the terminal's own interrupt byte, and the
// ONLY thing that may justify writing it is the authenticated lifecycle: the
// kernel cannot say what is in there, and over a group that is the shell's the
// shell's group is the foreground group whether the program lives or dies
// (which is what made the incident's contradiction possible).
//
// AND WHEN THE SHELL HAS NOT BEGUN THE LINE YET, NOTHING GOES IN (nocx-zas0d).
// An attempt that is open and unstarted is a command on its way to the pty,
// and a byte written into that window is a byte bash's parser eats: upstream
// bash 5.2 resumes an accepted line at the index readline had reached, so
// SIGINT arriving while it consumes the line makes it execute the line's
// SUFFIX (measured, nocx-xn63t.6.11/.6.12). The gesture is therefore accepted
// and held for that attempt's start, and the transport delivers it when the
// shell authenticates one — by then the line is parsed and the program is the
// one in front. That answer is given BEFORE this function is reached
// (stopForeground asks the projection first, nocx-zg3k3.14.16), so every
// target here is a started one; the check is kept because a target that is
// not started must never be interrupted whatever the caller did.
//
// A STARTED COMMAND WITH THE SHELL STILL IN FRONT IS USUALLY ONE THE SHELL IS
// HANDING THE TERMINAL TO (nocx-zg3k3.14.16). The start is reported from bash's
// preexec, before the program is forked; interactive bash runs with job control
// on, so a few milliseconds later the program is the foreground job in a group
// of its own. An interrupt written in between reaches the shell, not the
// program, and is lost — measured in CI: written 18 ms after the start, with
// `sleep 30` still running 15 s later. So when the kernel can SEE the shell in
// front (shellInFront — not an unobservable group, which says nothing about
// who is there), the policy first waits for the job: once it is in front the
// ladder runs against its group, and if the command ends meanwhile nothing is
// sent. Only a command the shell runs itself — a builtin, a loop, a function,
// which never becomes a job — keeps the shell in front past the bound, and it
// is the shell that must then be interrupted, through the terminal.
func stopByTerminalInterrupt(lg log.Logger, sid session.ID, sess runLeaseSession, shellInFront bool, conv protectedForeground, grace time.Duration) foregroundOutcome {
	if conv == nil {
		// A caller holding no lifecycle projection at all (the run lease whose
		// session carries none). Nothing can say what is in the group, and the
		// honest answer there is the prompt's — the same refusal
		// protectedAttempt gives the interrupt path. The run lease reads its
		// own ending through stopConfirmed, which refuses to call a stop
		// confirmed unless the ending NAMED an execution (review finding 7 of
		// 66de4d10a is about that word, not about this answer: the sentence
		// for an unnamed stop may no longer claim "nothing was signalled",
		// because the core branch may have signalled the group in front).
		return foregroundNothingRunning
	}
	// THE COMMAND THE SHELL HAS NOT BEGUN NEVER REACHES HERE: stopForeground
	// asks the projection before it asks the kernel and holds the gesture
	// there (nocx-zg3k3.14.16), so every target named below is a STARTED one.
	target, ok := conv.StopTarget()
	if !ok || !target.Started {
		return foregroundNothingRunning
	}
	attempt := target.Attempt
	if shellInFront {
		switch pgid, handover := awaitJobHandover(sess, conv, attempt, grace); handover {
		case handoverJob:
			lg.Info("foreground signal: the started command became the foreground job; stopping its group",
				"session_id", string(sid), "attempt", string(attempt), "pgid", pgid)
			// THE GROUP THE SHELL HANDS OVER BELONGS TO THE ATTEMPT ONLY WHILE
			// THAT ATTEMPT IS A STARTED ONE (ALX-2885). awaitJobHandover names
			// a group the moment the kernel shows one, and the command that
			// start was reported for can end in that same poll: the group in
			// front is then whatever the person started next, and signalling it
			// would stop a command nobody asked to stop — the walk-on the
			// direct branch refuses before its ladder.
			pinnedAttempt, pinned := conv.Pinned()
			if pinned {
				if _, started := conv.Attempt(); !started {
					lg.Info("foreground signal: the command ended before its job's group could be signalled",
						"session_id", string(sid), "attempt", string(pinnedAttempt))
					return foregroundNothingRunning
				}
			}
			// AND A GROUP THAT MERELY TOOK THE LADDER IS NOT A STOP OF THE
			// ATTEMPT: the ladder's word is confirmed against the execution the
			// caller named, exactly as the direct branch does (ALX-2885). A
			// caller that names no execution — the manual Stop — keeps it.
			outcome, proven := stopProcessGroup(lg, sid, sess, pgid, grace)
			if !pinned {
				return outcome
			}
			return confirmPinnedLadderStop(lg, sid, conv, pinnedAttempt, outcome, proven, grace)
		case handoverEnded:
			lg.Info("foreground signal: the command ended before it could be stopped",
				"session_id", string(sid), "attempt", string(attempt))
			return foregroundNothingRunning
		}
	}
	switch conv.Interrupt(attempt) {
	case interruptDiscarded:
		// The addressee left `open` between the read that named it and the
		// write: nothing was put into the terminal, and the command it was
		// about is gone. The prompt's answer is the honest one — and the
		// whole reason the check runs at the write is that this is exactly
		// the byte that must never land in whatever came next.
		lg.Info("foreground signal: the attempt was gone before the terminal interrupt was written",
			"session_id", string(sid), "attempt", string(attempt))
		return foregroundNothingRunning
	case interruptRefused:
		lg.Warn("foreground signal: the session refused the terminal interrupt",
			"session_id", string(sid), "attempt", string(attempt))
		return foregroundUnreconciled
	case interruptQueued:
		// The byte is queued and the caller's own settlement owns the verdict
		// from here: there is nothing to wait for on this lane, and waiting
		// would be the timeout this shape exists to avoid.
		return foregroundHeld
	}
	if conv.Ended(attempt, grace) {
		lg.Info("foreground signal: the terminal interrupt ended the command",
			"session_id", string(sid), "attempt", string(attempt))
		return foregroundDelivered
	}
	lg.Warn("foreground signal: the attempt stayed open after the terminal interrupt",
		"session_id", string(sid), "attempt", string(attempt))
	return foregroundUnreconciled
}

// confirmPinnedLadderStop turns the process-group ladder's own word into
// Stop's answer for a caller that NAMED the execution it is stopping.
//
// A KILL THE KERNEL ACCEPTED IS NOT PROOF THAT THE WHOLE GROUP DIED (review
// finding 2 of 66de4d10a). kill(-pgid) reports success when it reached AT LEAST
// one process in the group, so over `sudo du | sort | head` it can kill the
// person's `sort` and `head` while the root `du` runs on — and `delivered`
// there is exactly the word that let the model start the next command into a
// busy terminal. When the group's death was PROVEN (the probe answered gone, or
// a later rung found no group at all) the execution is gone with it and there
// is nothing left to ask. Otherwise the caller must hear that execution's own
// end, through the same read the protected path uses; a caller that names
// nothing (the wire's manual Stop) never reaches here, because there is nothing
// else to ask.
//
// IT IS ONE CHECK FOR EVERY LADDER (ALX-2885), and that is the point: the
// direct branch had it inline, so the HANDOVER branch — a started command the
// shell was still handing the terminal to, stopped through its job's group —
// returned the ladder's word and answered `delivered` over an attempt that was
// still open. Both branches ask this now, and a later one must ask it too.
func confirmPinnedLadderStop(lg log.Logger, sid session.ID, conv protectedForeground, attempt lifecycle.AttemptID, outcome foregroundOutcome, proven bool, grace time.Duration) foregroundOutcome {
	if outcome != foregroundDelivered || proven {
		return outcome
	}
	if conv.Ended(attempt, grace) {
		lg.Info("foreground signal: the stop's execution has left the lifecycle",
			"session_id", string(sid), "attempt", string(attempt))
		return outcome
	}
	lg.Warn("foreground signal: the group took the ladder but the attempt is still open",
		"session_id", string(sid), "attempt", string(attempt))
	return foregroundUnreconciled
}

// jobHandoverBound is the longest the policy waits for a started command to
// become the foreground job. The handover itself is a fork and a tcsetpgrp,
// milliseconds even on a loaded runner; the bound is what a command the shell
// runs ITSELF pays before its interrupt is written, so it is kept short, and
// never longer than the caller's own grace.
const jobHandoverBound = 250 * time.Millisecond

// jobHandoverPoll is how often the foreground is asked again while waiting.
const jobHandoverPoll = 5 * time.Millisecond

type jobHandover int

const (
	// handoverNone: the shell kept the terminal for the whole bound.
	handoverNone jobHandover = iota
	// handoverJob: a group other than the shell's is in front.
	handoverJob
	// handoverEnded: the attempt left open first; there is nothing to stop.
	handoverEnded
)

// awaitJobHandover waits, at most min(grace, jobHandoverBound), for the
// command the shell has started to become the foreground job, and names that
// job's group. It watches two observable states — the kernel's foreground
// group and the attempt's own lifecycle — and never a byte (AD-6).
func awaitJobHandover(sess runLeaseSession, conv protectedForeground, attempt lifecycle.AttemptID, grace time.Duration) (int, jobHandover) {
	bound := jobHandoverBound
	if grace > 0 && grace < bound {
		bound = grace
	}
	deadline := time.Now().Add(bound)
	for {
		pgid, err := sess.ForegroundJob()
		switch {
		case err == nil:
			return pgid, handoverJob
		case !errors.Is(err, pty.ErrProtectedForeground):
			// The group vanished or could not be read: no evidence of a job,
			// and the terminal interrupt decides as before.
			return 0, handoverNone
		}
		if conv.Ended(attempt, jobHandoverPoll) {
			return 0, handoverEnded
		}
		if !time.Now().Before(deadline) {
			return 0, handoverNone
		}
		time.Sleep(jobHandoverPoll)
	}
}

// protectedAttempt asks the caller's projection whether a program is inside
// the protected group. A nil fallback is not a failure: it is a caller that
// holds no lifecycle, and the honest answer there is the prompt's.
func protectedAttempt(lg log.Logger, sid session.ID, fb protectedForeground) (lifecycle.AttemptID, bool) {
	if fb == nil {
		return "", false
	}
	attempt, ok := fb.Attempt()
	if !ok {
		// Warn rather than Debug: this line is the difference between "the
		// pane really was at a prompt" and "a program was in there and nocx
		// would not touch it", and the second is a person's Stop doing
		// nothing. It is the first thing to read when that is reported.
		lg.Warn("foreground signal: protected group, no authenticated started attempt — reporting the prompt",
			"session_id", string(sid))
		return "", false
	}
	return attempt, true
}

// foregroundJob names the group a stop is about to address, or reports why
// there is none. Separate from the ladder because a caller can need the NAME
// earlier than the signals: withdrawing an assistant request can let its
// command exit, and after that "what is in front" is somebody else's
// (nocx-uvac6.11).
func foregroundJob(lg log.Logger, sid session.ID, sess runLeaseSession) (int, foregroundOutcome, bool) {
	pgid, err := sess.ForegroundJob()
	switch classifyForeground(err) {
	case reachDelivered:
		return pgid, foregroundDelivered, true
	case reachProtected, reachGone:
		// A protected group is "not named" here, and that is honest rather
		// than a fold: this seam hands back a pgid to signal, and a
		// protected group has none that may be signalled. It is NOT a claim
		// that nothing runs — a caller holding a lifecycle projection can
		// still reach in, which is why stopForeground classifies the error
		// itself instead of coming through here. The one caller that does
		// (run_lease's cancelExecution) holds no projection, and the
		// prompt's answer is what a nil fallback already gave it.
		return 0, foregroundNothingRunning, false
	default:
		lg.Warn("foreground signal: could not name the foreground job",
			"session_id", string(sid), "error", err)
		return 0, foregroundNothingRunning, false
	}
}

// stopProcessGroup runs the ladder against ONE group, named by an earlier
// foregroundJob. Everything the package comment says about a stop's addressee
// is enforced here: this function never asks what is in front.
// The second answer is whether the GROUP'S DEATH WAS PROVEN — the probe
// answered gone, or a later rung found no group at all — as opposed to the
// kernel merely accepting a signal. It is what a caller that can name the
// execution uses to decide whether anything more needs confirming (review
// finding 2 of 66de4d10a): a group proven gone is evidence its processes are
// gone, while an accepted KILL is evidence of nothing beyond delivery.
func stopProcessGroup(lg log.Logger, sid session.ID, sess runLeaseSession, pgid int, grace time.Duration) (foregroundOutcome, bool) {
	if grace <= 0 {
		grace = defaultRunSignalGrace
	}
	escalation := []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGKILL}
	delivered := false
	for i, sig := range escalation {
		err := sess.SignalProcessGroup(pgid, sig)
		if err != nil {
			if errors.Is(err, pty.ErrNoForeground) {
				// The group is gone — either from the start or because an
				// earlier rung already ended it.
				if delivered {
					return foregroundDelivered, true
				}
				return foregroundNothingRunning, true
			}
			lg.Warn("foreground signal: escalation step failed",
				"session_id", string(sid), "signal", int(sig), "error", err)
			continue
		}
		delivered = true
		lg.Info("foreground signal: stop signal sent to the execution's group",
			"session_id", string(sid), "signal", int(sig), "pgid", pgid)
		if i == len(escalation)-1 {
			lg.Info("foreground signal: the execution is gone",
				"session_id", string(sid), "signal", int(sig), "pgid", pgid)
			// KILL — nothing can ignore it, but the kernel accepting it is not
			// proof the whole group died (a partial-permission group keeps the
			// processes it may not signal).
			return foregroundDelivered, false
		}
		if groupGone(lg, sid, sess, pgid, grace) {
			lg.Info("foreground signal: the execution is gone",
				"session_id", string(sid), "signal", int(sig), "pgid", pgid)
			return foregroundDelivered, true
		}
		lg.Info("foreground signal: execution did not cooperate, escalating",
			"session_id", string(sid), "signal", int(sig), "pgid", pgid)
	}
	if delivered {
		// A rung the kernel ACCEPTED is this ladder's own word, and it stays
		// its word for the caller that names nothing (the wire's manual Stop).
		// Being sure the whole GROUP died is a different question — kill(-pgid)
		// succeeds when it reaches one member, so `sudo du | sort | head` can
		// lose `sort` while root's `du` lives on — and it is answered where it
		// can be answered: the run lease pins its attempt, and stopForeground
		// confirms `delivered` against that attempt's own end (review finding 2
		// of 66de4d10a). Deciding it here instead would re-decide the manual
		// Stop's vocabulary, which PR #958 (ALX-2804) is changing in the same
		// file; that agreement is not this commit's to make.
		return foregroundDelivered, false
	}
	// Every rung failed and none of them was the guard: something is there
	// and nocx cannot prove it stopped. NOT nothing-running — that sentence is
	// shown to a person beside a block that is still running (nocx-7l4ex.12),
	// and it is the lie the incident was reported as. Reachable:
	// SignalProcessGroup folds only ESRCH and pgid <= 0 into ErrNoForeground,
	// so an EPERM from kill(-pgid) — a group the backend may not signal, which
	// is what `sudo` inside the execution produces — lands here three times
	// over.
	return foregroundUnreconciled, false
}

// groupGone polls ONE process group until the probe PROVES it gone — the
// sentinel the transport folds ESRCH and `pgid <= 0` into — or `grace`
// elapses. A zombie waits for its parent's reap, so the poll has to outlive
// it; the shell reaps promptly.
//
// It asks about the group the ladder addressed, never about "is anything in
// the foreground": the second question answers yes for a command the person
// started afterwards, which is how the escalation used to walk onto it.
//
// A PROBE THAT FAILED IS NOT PROOF, AND THIS RETURNED TRUE ON ANY ERROR
// (nocx-01um8). Every error that is not the guard read as "the execution is
// gone" — the one sentence this ladder exists not to say without evidence.
// Over a HELPER-hosted session the probe cannot succeed AT ALL: kill(2) is not
// what carries it, the helper's signal op is, and the helper refuses a
// non-positive signal on purpose —
//
//	if p.Signal <= 0 || p.Signal > maxSignal {
//		return fmt.Errorf("%w: %d is outside 1..%d", ErrSignal, p.Signal, maxSignal)
//	}
//
// (internal/helper/session/service.go) — so the FIRST poll answered "gone",
// stopProcessGroup returned delivered after its FIRST rung, and INT → TERM →
// KILL was never walked. EVERY LOCAL PANE IS SUCH A SESSION (ADR-0057): its
// helper observes the host's own foreground group, so ForegroundJob names one
// and the ladder is what a Stop takes. (An ssh pane's helper has no local
// record to observe, so its ForegroundJob answers "nobody could look" and the
// stop goes to the terminal interrupt instead — a different path, and the one
// this fold does not sit on.) Measured over a real helper, 2026-10-18: the
// probe comes back as `helper: bad_params: session: signal is invalid or
// unavailable: 0 is outside 1..64`, a *helper/client.RefusalError with no
// unwrap to pty.ErrNoForeground, and it is the SAME answer whether the group
// is alive or not — "gone" and "the helper would not take that signal" are two
// facts wearing one answer here, and neither of them is evidence.
//
// So this returns a proof and only a proof — and when it has none it waits the
// rung's WHOLE grace rather than answering early. The process that rung just
// signalled may be dying of it, and reporting "not gone" the moment the probe
// refuses would send the next rung to a command that was about to cooperate.
// The price is paid in the open: on a transport whose probe cannot answer, a
// Stop walks the ladder and pays the grace per rung instead of claiming after
// one rung that the execution is gone — measured at 2 x SignalGrace, one grace
// after INT and one after TERM, with the shipped default of one second each.
// What the answer MOVES is the rung count and never the promise: the outcome a
// person reads still comes from stopProcessGroup, which says delivered only
// when a rung reached the group and unreconciled when none did.
func groupGone(lg log.Logger, sid session.ID, sess runLeaseSession, pgid int, grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	warned := false
	for time.Now().Before(deadline) {
		err := sess.SignalProcessGroup(pgid, 0)
		switch {
		case err == nil:
			// The group is still there: this is the grace the rung is being
			// given to be obeyed.
		case errors.Is(err, pty.ErrNoForeground):
			return true
		default:
			// Warned ONCE per rung and not once per poll: the poll is every
			// 50 ms and twenty identical lines would say less than one.
			if !warned {
				warned = true
				lg.Warn("foreground signal: the probe could not say whether the execution's group is gone",
					"session_id", string(sid), "pgid", pgid, "error", err)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}
