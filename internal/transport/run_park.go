package transport

// The parked run (nocx-6dzxq): a command the quiet bound asked the model
// about, still running, with nobody currently waiting on its answer.
//
// WHY THE QUESTION TRAVELS AS A TOOL RESULT. The model learns everything
// through tool results, and a tool call is the only moment the backend holds
// the model's attention. The alternative considered and refused was a new
// mid-run push — a backend→model channel that would interrupt the stream
// with a question — and it was refused for two reasons: it would be a second
// way for the backend to speak to the model beside the tool loop that
// already exists (AD-8), and it would have to be built into every carrier
// separately, while a tool result is carrier-neutral by construction. So the
// attempt ENDS, saying the command is still running and naming the handle to
// continue with, and the continuation is an ordinary tool call
// (session.wait).
//
// WHAT "KEEP WAITING" IS, MECHANICALLY. It is a second call that RE-ATTACHES
// to the same broker request, never a re-submission: the renderer was never
// told to cancel, the pending request keeps its recipients, and the command
// in the pane has been running unbroken the whole time. A renewed lease over
// a re-run command would be a different command with the same text, which is
// exactly what the bead forbids — `df` would be started twice against the
// stuck mount.
//
// WHERE THE CEILING IS ENFORCED, IN ONE PLACE. The lease's own wall timer,
// armed once in supervise at the first submission and never re-armed by any
// continuation. A park does not disarm it (run_lease.go's supervise), and a
// resumption only re-opens the QUIET interval (resumeQuiet). So a model that
// answers "keep waiting" a hundred times still meets the person's number at
// the same instant it would have met it if it had never been asked, and
// nothing here counts renewals in order to stop them — there is no number to
// get wrong.
//
// AND A PARKED RUN IS STILL BOUNDED WHEN NOBODY COMES BACK. A model that is
// asked and simply never calls again leaves the run parked; the wall timer
// is still armed, so the ceiling terminalizes it exactly as it would have
// terminalized a run somebody was waiting on. That is the whole reason the
// lease is not torn down at the park.

import (
	"context"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/sudoask"
)

// parkedRun is one run the model was asked about and has not yet answered
// for. It holds what a continuation needs and nothing else: the lease (which
// owns the bounds, including the still-running ceiling), the kind (to
// withdraw with the right cancel notification) and the session.
type parkedRun struct {
	sid       session.ID
	requestID string
	kind      RequestKind
	lease     *runLease
}

// parkedRunRegistry is the WSServer's set of parked runs. Keyed by the
// broker request id, which is the handle the model is given: it is already
// minted, already bounded (maxIDRunes), and already the identity the
// renderer and the lifecycle attempt bridge correlate on, so there is no
// second id to invent or to keep in step.
type parkedRunRegistry struct {
	mu   sync.Mutex
	runs map[string]*parkedRun
	// expired keeps the ending of a park that ended while nobody was waiting
	// on it. Without it the model's answer about that SAME run id would read
	// as "nothing is waiting here", which says the command is gone — a claim
	// about a command that may still be running (review finding 1 of ALX-2919).
	expired map[string]*expiredParkedRun
}

// expiredParkedRun is a park's ending, kept for the answer that still owes it.
//
// It holds the LEASE and the bound that ended the waiting, never a verdict: the
// verdict is the Stop policy's answer about the lease's original attempt, and
// asking that policy again when the answer arrives is what lets a command the
// lifecycle has authenticated as finished in the meantime read as ended. An
// attempt still open, or one nocx has lost sight of, stays unconfirmed — a
// recorded verdict could not tell those two apart from a completed one.
type expiredParkedRun struct {
	lease  *runLease
	reason content.TerminationReason
}

func (r *parkedRunRegistry) put(p *parkedRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runs == nil {
		r.runs = make(map[string]*parkedRun)
	}
	r.runs[p.requestID] = p
}

// takeAnswer reads what one run id means for the model's answer — the live
// park, or the ending recorded for it when a bound fired before the answer
// arrived — in ONE critical section.
//
// ASKING THE TWO SETS SEPARATELY WAS THE DEFECT (review finding of ALX-2920).
// The ending removed the live park and recorded itself in two steps, so an
// answer arriving between them read neither map and answered "nothing is
// waiting here", which the kernel repeats to the model as "the command
// finished or was stopped" — a claim about a command that may still run. A
// reader that takes both under one lock can only see the park or its ending,
// never the gap between them.
func (r *parkedRunRegistry) takeAnswer(requestID string, sid session.ID) (*parkedRun, *expiredParkedRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.expired[requestID]; ok {
		if sid == "" || e.lease.sid != sid {
			return nil, nil, false
		}
		delete(r.expired, requestID)
		return nil, e, true
	}
	p, ok := r.runs[requestID]
	if !ok || sid == "" || p.sid != sid {
		return nil, nil, false
	}
	delete(r.runs, requestID)
	return p, nil, true
}

// end takes the park out of the live set and, when its ending owes an answer,
// records that ending — in ONE critical section. The park and its ending are
// therefore never both absent for one id: a live park, its ending, or neither
// after BOTH have been consumed or released.
//
// retain is false when the ending owes nobody an answer at all: a turn
// cancellation, which already ended the model's run. The lease's own turn
// state is read HERE, under the same lock that decides, so a turn closing in
// this instant can neither be missed nor leave an ending behind it (see
// releaseLease). Both locks are taken in the order registry → lease; no caller
// holds a lease lock while asking this registry anything.
func (r *parkedRunRegistry) end(requestID string, lease *runLease, reason content.TerminationReason, retain bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, present := r.runs[requestID]
	if present && p.lease == lease {
		delete(r.runs, requestID)
	}
	if !present || p.lease != lease || !retain || lease.turnIsOver() {
		return
	}
	if r.expired == nil {
		r.expired = make(map[string]*expiredParkedRun)
	}
	r.expired[requestID] = &expiredParkedRun{lease: lease, reason: reason}
}

// releaseLease gives back everything a closing turn's lease owns — a live park
// nobody is left to answer, and the ending recorded for it — and records that
// the turn is over, all in ONE critical section. Once that turn has closed the
// answer can no longer arrive, and keeping the record would retain the lease
// for the life of the server for a question nobody can ask (review finding of
// ALX-2920). Marking and removing together is what makes the promise exact: an
// ending recorded after this call finds the turn closed, and one recorded
// before it is removed here.
func (r *parkedRunRegistry) releaseLease(lease *runLease) {
	r.mu.Lock()
	defer r.mu.Unlock()
	lease.endTurn()
	for id, p := range r.runs {
		if p.lease == lease {
			delete(r.runs, id)
		}
	}
	for id, e := range r.expired {
		if e.lease == lease {
			delete(r.expired, id)
		}
	}
}

// parkRun records a run whose quiet bound asked the model, and installs the
// lease's parked termination path. From here until a continuation takes the
// run back, a bound that fires does not merely cancel a context nobody is
// selecting on: it withdraws the request and runs the escalation itself.
func (s *WSServer) parkRun(sid session.ID, requestID string, kind RequestKind, lease *runLease) {
	p := &parkedRun{sid: sid, requestID: requestID, kind: kind, lease: lease}
	// THE ENDING IS INSTALLED BEFORE THE PARK IS PUBLISHED. A ceiling that
	// fires in the other order finds no parked path, withdraws nothing, and
	// leaves a park nobody will ever finish — the answer takes it, believes
	// the ending already withdrew the request, and the broker keeps a bridge
	// to a lease that no longer has an owner (review finding of nocx-koa81).
	// The closure holds the LEASE, not a registry key, so an ending never
	// depends on a lookup that a concurrent continuation may already have
	// consumed.
	lease.setParkedEnd(func(reason content.TerminationReason) foregroundOutcome {
		return s.finishParkedRun(requestID, lease, reason)
	})
	s.parkedRuns.put(p)
}

// finishParkedRun withdraws a parked request, disarms the lease and reports
// whether its original attempt is known to have completed.
func (s *WSServer) finishParkedRun(requestID string, lease *runLease, reason content.TerminationReason) foregroundOutcome {
	_, outcome := s.finishParkedRunDetailed(requestID, lease, reason)
	return outcome
}

func (s *WSServer) finishParkedRunDetailed(requestID string, lease *runLease, reason content.TerminationReason) (*assistant.RunLeaseError, foregroundOutcome) {
	// WHERE THE RUN IS NOW, IN ONE STEP. The live park leaves the registry in
	// the same critical section that records the ending a still-unanswered
	// model owes, so an answer racing this ending sees the park or sees the
	// ending — never neither.
	//
	// A BOUND THAT FIRED ENDS A WAIT THE MODEL STILL OWES AN ANSWER TO. The
	// broker has forgotten the request, so without the ending the model's next
	// session.wait on the id it was given is answered "nothing is waiting
	// here" — and that reads as "the command ended", which may be false: the
	// wait ended, nothing told the command to. A turn cancellation keeps
	// nothing: it already ended the model's run, so there is nobody left to
	// answer. Neither does a bound that fires after its turn has closed, which
	// the registry itself decides.
	s.parkedRuns.end(requestID, lease, reason, lease.boundFired())
	lease.setParkedEnd(nil)
	// The broker pinned this ID when it authorized the attempt binding.
	// Capture the verdict before handing the error to the broker waiter.
	leaseErr, outcome := lease.stopError(reason, context.Canceled)
	s.broker.withdrawParked(requestID, leaseErr)
	s.broker.unregisterRunLease(lease)
	lease.disarm()
	return leaseErr, outcome
}

// endParkedRun ends a parked run for an explicit Stop: the park has already
// been taken by the answer that asked for the stop.
func (s *WSServer) endParkedRun(ctx context.Context, p *parkedRun, reason content.TerminationReason) *assistant.RunLeaseError {
	// THE ONE ENDING THAT NAMES A STOP OF ITS OWN. Every other caller of
	// finishParkedRunDetailed reports that waiting is over; this one answers
	// a model that asked for its own command to be stopped, so it is the one
	// that acts (nocx-koa81). It acts BEFORE the park is withdrawn and the
	// lease disarmed, because the interrupt is addressed to an attempt the
	// lease still holds; the verdict then replaces the evidence-only one.
	if _, endedElsewhere := p.lease.claimParkedStop(); endedElsewhere {
		// A bound (wall clock, inactivity, connection loss, turn cancellation)
		// already ended this run: this Stop writes nothing. Withdrawal is
		// somebody else's only once the bound actually TOOK the parked path;
		// a bound that fired while that path was still being installed took
		// nothing, and the cleanup of the published park is ours. Either way
		// the broker bridge does not outlive the park.
		if p.lease.parkedEndPending() {
			leaseErr, _ := s.finishParkedRunDetailed(p.requestID, p.lease, reason)
			return leaseErr
		}
		leaseErr, _ := p.lease.stopError(reason, context.Canceled)
		return leaseErr
	}
	attempt := p.lease.boundAttempt()
	s.revokeSudo(attempt, sudoask.ReasonStopped)
	outcome := s.interruptAddressedAttempt(ctx, p.sid, attempt, p.lease.cfg.SignalGrace)
	leaseErr, _ := s.finishParkedRunDetailed(p.requestID, p.lease, reason)
	leaseErr.StopOutcome = string(outcome)
	leaseErr.StopUnconfirmed = outcome == foregroundUnreconciled
	leaseErr.StopAlreadyEnded = outcome == foregroundNothingRunning
	return leaseErr
}

// resumeParkedRun is the "keep waiting" half of session.wait: the lease's
// quiet interval re-opens under the bound this continuation asked for, the
// parked termination path is handed back to the ordinary caller-waiting one,
// and the SAME broker request is waited on again.
//
// The wall clock is deliberately absent from every line of this function.
func (s *WSServer) resumeParkedRun(p *parkedRun, asked time.Duration) (RunLeaseConfig, bool, chan struct{}) {
	// The person's CURRENT quiet bound, read again: a continuation is a new
	// run of the wait, and the next wait is bound by whatever the setting
	// says now. The ceiling is not re-read — it is already ticking, and
	// re-reading it is the one thing that would let a renewal outlive it.
	cfg, clamped := s.effectiveRunLease().withAskedQuiet(asked)
	if cfg.needsShellIntegration() && !s.runLeaseIntegrationAvailable(p.sid) {
		// The integration that authenticates the output the quiet bound
		// watches is gone. There is no quiet bound to re-open, so this
		// continuation simply waits to the ceiling — which is still armed.
		cfg.Inactivity = 0
	}
	parkC := make(chan struct{})
	// The parked termination path is NOT cleared here. superviseResume
	// clears it in the same critical section that installs the new caller's
	// cancellation (runLease.takeBack), so a bound firing between the two
	// can never find neither.
	p.lease.resumeQuiet(cfg.Inactivity, parkC)
	return cfg, clamped, parkC
}
