package transport

// THE STOP A MODEL ASKED FOR IS ONLY AN END IF THE COMMAND REALLY ENDED
// (ALX-2833, ALX-2836).
//
// The reported case: an assistant ran `sudo du …` over ssh, the quiet bound
// asked it, it answered stop, and the block kept saying Running — the next
// command was then typed into the same terminal. Three facts made that
// possible, and all three are pinned here:
//
//  1. the parked ending tore the request→attempt bridge down BEFORE the stop
//     ladder asked which execution it was stopping, so the ladder had no
//     addressee and the protected-group path answered `nothing-running`
//     without writing a byte;
//  2. `session.wait` reported the decision as an outcome — "the command was
//     ended" — whatever the signal had actually done; and
//  3. the lease's pinned attempt was remembered but not ENFORCED: the core
//     branch signalled whatever the kernel named in front, and a ladder the
//     kernel accepted was taken as proof the whole group died.
//
// The tests drive the parked ending itself, the way run_lease_park_test.go
// drives the supervisor: the broker is real (its request→attempt bridge is
// the subject), the session and the lifecycle projection are the fakes
// ws_signal_test.go already provides, and what is proven is the identity the
// ladder is handed and the one rule that reads its outcome.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
)

// parkedStopStand is a real broker with one parked run request, its lease
// registered and its lifecycle attempt bound exactly as RequestRun binds it.
type parkedStopStand struct {
	broker  *Broker
	ws      *WSServer
	request string
	lease   *runLease
	// addressee is the production expression ws_run.go installs as the
	// lease's exactAttempt: the lease answers, not the broker (ALX-2836).
	addressee func() (lifecycle.AttemptID, bool)
}

func newParkedStopStand(t *testing.T, sess runLeaseSession, attempt string, protected protectedForeground) *parkedStopStand {
	t.Helper()
	conn := &runAttemptTestConn{name: "renderer"}
	broker := NewBroker(
		func() []Conn { return []Conn{conn} },
		func(Conn, string, json.RawMessage) error { return nil },
	)
	kind := RequestKind{
		NotifyMethod:  "test.runRequest",
		ResolveMethod: "test.runResolved",
		NoClientErr:   errors.New("no renderer"),
		Resolve:       func(json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`{}`), nil },
	}
	park := make(chan struct{})
	close(park)
	var body json.RawMessage
	requestID, err := broker.RequestParkable(context.Background(), kind,
		map[string]string{"sessionId": "sid-unit", "command": "sudo du -xh --max-depth=1 /"}, &body, park)
	if !errors.Is(err, ErrRequestParked) {
		t.Fatalf("the quiet bound's park under test: RequestParkable = %v, want ErrRequestParked", err)
	}
	lease := &runLease{
		log:                 log.NewSlogAdapter(nil),
		sid:                 session.ID("sid-unit"),
		sess:                sess,
		protected:           protected,
		cfg:                 RunLeaseConfig{SignalGrace: 20 * time.Millisecond},
		submissionDelivered: true,
	}
	broker.registerRunLease(requestID, lease)
	if attempt != "" && !broker.bindRunAttempt(requestID, attempt, conn) {
		t.Fatal("the run request refused its own attempt binding")
	}
	ws := &WSServer{broker: broker}
	ws.parkRun(lease.sid, requestID, kind, lease)
	return &parkedStopStand{
		broker:  broker,
		ws:      ws,
		request: requestID,
		lease:   lease,
		addressee: func() (lifecycle.AttemptID, bool) {
			return lease.boundAttempt(broker)
		},
	}
}

// THE ADDRESSEE SURVIVES THE WITHDRAWAL. The parked ending unregisters the
// request→attempt bridge (it must: the bridge is what a LIVE run owns), so
// the stop ladder has to be handed the attempt BEFORE that happens. Without
// the pin this answers "no attempt", which is the `nothing-running` lie the
// incident was reported as.
func TestParkedStop_KeepsTheAttemptItIsStoppingAfterTheBridgeIsGone(t *testing.T) {
	stand := newParkedStopStand(t, nil, "att-original", nil)

	if attempt, ok := stand.addressee(); !ok || attempt != "att-original" {
		t.Fatalf("before the ending the run names %q (ok=%v), want att-original", attempt, ok)
	}
	leaseErr, _, ok := stand.ws.endParkedRun(stand.request, content.TermAgentDeclined)
	if !ok {
		t.Fatal("endParkedRun did not find the parked run")
	}
	if attempt, ok := stand.addressee(); !ok || attempt != "att-original" {
		t.Fatalf("after the ending the run names %q (ok=%v), want the SAME attempt — the ladder "+
			"was handed a question it could no longer answer, which is how a stop over ssh "+
			"reported nothing-running over a running command", attempt, ok)
	}
	if leaseErr.EntryID != "att-original" {
		t.Fatalf("the lease error names entry %q, want att-original", leaseErr.EntryID)
	}
	if !leaseErr.StopTargetKnown {
		t.Fatal("the ending did not record that it named the execution it was stopping")
	}
	// The bridge itself is gone — that is correct, and it is why the pin is
	// needed rather than an unregistration that forgot to happen.
	if _, ok := stand.broker.runAttemptForLease(stand.lease); ok {
		t.Fatal("the request→attempt bridge outlived the parked run")
	}
}

// THE ONE RULE. A signal that was never addressed, or never shown to land,
// is not an end — whatever word the ladder was forced to answer.
func TestStopConfirmed_OnlyAnAddressedAndDeliveredStopCounts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome foregroundOutcome
		target  bool
		ended   bool
		want    bool
	}{
		{"delivered to the execution's group", foregroundDelivered, true, false, true},
		{"already ended before the ladder", foregroundNothingRunning, true, true, true},
		{"nothing-running over an execution still open", foregroundNothingRunning, true, false, false},
		{"nothing-running with no addressee", foregroundNothingRunning, false, true, false},
		{"delivered with no addressee", foregroundDelivered, false, false, false},
		{"the session has no group to signal", foregroundUnsupported, true, true, false},
		{"the interrupt was written and not confirmed", foregroundUnreconciled, true, true, false},
		{"the interrupt is held for an attempt", foregroundHeld, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stopConfirmed(tc.outcome, tc.target, tc.ended); got != tc.want {
				t.Fatalf("stopConfirmed(%s, targetKnown=%v, alreadyEnded=%v) = %v, want %v",
					tc.outcome, tc.target, tc.ended, got, tc.want)
			}
		})
	}
}

// A CONTINUATION THAT ASKED FOR STOP IS TOLD WHAT THE SIGNAL DID. With no
// local process group there is nothing to signal, and the run may not claim
// the command was ended: the model reads a sentence that says so instead of
// "TERMINATED".
func TestRequestRunWait_StopItCouldNotDeliverIsReportedAsUnconfirmed(t *testing.T) {
	stand := newParkedStopStand(t, nil, "att-original", nil)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError", err)
	}
	if !leaseErr.StopUnconfirmed {
		t.Fatal("an unavailable signal was reported as a confirmed stop — the model then starts the next command into a busy terminal")
	}
	if leaseErr.StopOutcome != string(foregroundUnsupported) {
		t.Fatalf("stop outcome = %q, want %q", leaseErr.StopOutcome, foregroundUnsupported)
	}
	sentence := assistant.RunLeaseOutcomeSentence(leaseErr)
	if !strings.Contains(sentence, "may still be running") {
		t.Fatalf("the sentence does not say the command may still be running: %q", sentence)
	}
	if strings.Contains(sentence, "ended") {
		t.Fatalf("the sentence still claims the command was ended: %q", sentence)
	}
}

// THE OTHER SIDE OF THE SAME RULE: when the ladder reaches a real process
// group and it goes, the stop is a stop — the established outcome, the
// established sentence, and no unconfirmed flag. This is the Helper shape
// (an independent group), with the lease's attempt pinned as RequestRun pins
// it and the attempt's own end confirming what the group's death began
// (review finding 2 of 66de4d10a).
func TestRequestRunWait_StopThatReachedTheGroupIsAStop(t *testing.T) {
	sess := &fakeLeaseSession{dieOn: syscall.SIGINT}
	protected := &fakeProtected{attempt: "att-original", pinned: true, accept: true, endsAfterGroupSignal: true}
	stand := newParkedStopStand(t, sess, "att-original", protected)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError naming the stop", err)
	}
	if leaseErr.StopUnconfirmed {
		t.Fatalf("a stop the ladder delivered is reported unconfirmed (outcome %q)", leaseErr.StopOutcome)
	}
	if leaseErr.StopAlreadyEnded {
		t.Fatal("a stop answered at the execution's own group was reported as having found the command already ended")
	}
	if leaseErr.Reason != content.TermAgentDeclined {
		t.Fatalf("stop reason = %q, want %q", leaseErr.Reason, content.TermAgentDeclined)
	}
	if len(sess.got()) == 0 {
		t.Fatal("no signal reached the execution's process group")
	}
	// The group's death was PROVEN here, so nothing further had to be asked:
	// a proven-dead group is its own confirmation, and waiting on the
	// attempt's lifecycle would only add a grace to every ordinary stop.
	if protected.waitedFor != "" {
		t.Fatalf("the stop asked for %q's end although the group was proven gone", protected.waitedFor)
	}
}

// A GROUP THAT TOOK THE LADDER IS NOT THE COMMAND'S END (review finding 2 of
// 66de4d10a). This is the `sudo du | sort | head` shape: the kernel accepts a
// signal to the group — it reached the person's own `sort` — while the root
// `du` lives on, so nothing proves the group gone and the attempt never leaves
// `open`. The model must read "not stopped", not "terminated".
func TestRequestRunWait_ALadderTheProbeCouldNotProveIsNotAStop(t *testing.T) {
	sess := &fakeLeaseSession{} // every rung accepted, the probe always finds the group alive
	protected := &fakeProtected{attempt: "att-original", pinned: true, accept: true}
	stand := newParkedStopStand(t, sess, "att-original", protected)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError", err)
	}
	if !leaseErr.StopUnconfirmed {
		t.Fatal("a delivered signal over a still-open attempt was reported as a confirmed stop")
	}
	if leaseErr.StopOutcome != string(foregroundUnreconciled) {
		t.Fatalf("stop outcome = %q, want %q", leaseErr.StopOutcome, foregroundUnreconciled)
	}
}

// THE EPERM SHAPE OF THE OWNER'S INCIDENT (review finding 2 of 66de4d10a).
// `sudo du … | sort | head` puts a root process in the execution's group: INT
// reaches the person's own `sort` and is ACCEPTED, a probe cannot ask whether
// the group is gone, and TERM and KILL come back EPERM because root's `du`
// outlives them. The ladder's own word here is `delivered`, and only the
// attempt's end may turn that into a stop — it does not end, so the model is
// told the command may still be running.
func TestRequestRunWait_EPERMAfterTheInterruptIsNotAStop(t *testing.T) {
	sess := &deniedGroupSession{pgid: 5150, allow: map[syscall.Signal]bool{syscall.SIGINT: true}}
	protected := &fakeProtected{attempt: "att-original", pinned: true, accept: true}
	stand := newParkedStopStand(t, sess, "att-original", protected)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError", err)
	}
	if !leaseErr.StopUnconfirmed {
		t.Fatal("a stop whose TERM and KILL were refused was reported as confirmed because INT was accepted")
	}
	if leaseErr.StopOutcome != string(foregroundUnreconciled) {
		t.Fatalf("stop outcome = %q, want %q", leaseErr.StopOutcome, foregroundUnreconciled)
	}
	if protected.waitedFor != "att-original" {
		t.Fatalf("the confirmation asked about %q, want the run's own attempt", protected.waitedFor)
	}
}

// A STOP WHOSE SIGNALS THE SESSION REFUSES IS NOT A STOP. Nothing was proven
// dead and the command may still own the terminal; the run says so.
func TestRequestRunWait_ALadderTheGroupRefusesIsNotAStop(t *testing.T) {
	sess := &deniedGroupSession{pgid: 5150}
	protected := &fakeProtected{attempt: "att-original", pinned: true, accept: true, endsAfterGroupSignal: true}
	stand := newParkedStopStand(t, sess, "att-original", protected)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError", err)
	}
	if !leaseErr.StopUnconfirmed {
		t.Fatal("every rung was refused, and the stop was reported as confirmed")
	}
	if leaseErr.StopOutcome != string(foregroundUnreconciled) {
		t.Fatalf("stop outcome = %q, want %q", leaseErr.StopOutcome, foregroundUnreconciled)
	}
	if len(sess.got()) == 0 {
		t.Fatal("the test did not reach the ladder: no signal was attempted")
	}
}

// A STOP NEVER WALKS ONTO THE COMMAND THAT CAME AFTER (review finding 1 of
// 66de4d10a). The parked run's own command ended by itself — its response
// still buffered, the run still waiting — and a person's `top` now holds the
// terminal. The pinned attempt is what says "this run's execution is gone";
// the kernel's foreground group is somebody else's, and signalling it would
// stop a command the model never started.
func TestRequestRunWait_AStopNeverSignalsTheCommandThatCameAfter(t *testing.T) {
	const personGroup = 4200
	sess := newHandoffSession(personGroup)
	protected := &fakeProtected{attempt: "att-original", pinned: true, endedAlready: true, accept: true}
	stand := newParkedStopStand(t, sess, "att-original", protected)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError", err)
	}
	if got := sess.signalsTo(personGroup); len(got) != 0 {
		t.Fatalf("a command the person started after the run's own ended was signalled: %v", got)
	}
	if len(sess.got) != 0 {
		t.Fatalf("signals went to a group the run does not own: %v", sess.got)
	}
	// The run's command really had ended, so the stop is a CONFIRMED end — but
	// it is the command's own end, not nocx terminating it.
	if leaseErr.StopUnconfirmed {
		t.Fatal("the run's command had already ended, and the stop was reported as unconfirmed")
	}
	if !leaseErr.StopAlreadyEnded {
		t.Fatal("a stop that found its command already finished was reported as nocx ending it")
	}
	if sentence := assistant.RunLeaseOutcomeSentence(leaseErr); !strings.Contains(sentence, "already finished") {
		t.Fatalf("the sentence does not say the command had already finished: %q", sentence)
	}
}

// THE COMMAND THE SHELL HAS NOT BEGUN IS NOT AN END EITHER. The attempt is
// open and unstarted — its bytes may still be on their way — so "nothing is
// running in front" says nothing about the execution, and the model must not
// be told the stop ended a command that has not begun.
func TestRequestRunWait_AnUnstartedCommandIsNotAStop(t *testing.T) {
	const personGroup = 4300
	sess := newHandoffSession(personGroup)
	protected := &fakeProtected{attempt: "att-on-its-way", pinned: true, pending: true, accept: true}
	stand := newParkedStopStand(t, sess, "att-on-its-way", protected)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError", err)
	}
	if len(sess.got) != 0 {
		t.Fatalf("a group the run does not own was signalled: %v", sess.got)
	}
	if !leaseErr.StopUnconfirmed {
		t.Fatal("a stop that found its command not yet started was reported as a confirmed end")
	}
	if leaseErr.StopAlreadyEnded {
		t.Fatal("a command still on its way to the pty was reported as already ended")
	}
}

// A SCRIPT SSH STOP REACHES THE PINNED ATTEMPT AND IS CONFIRMED BY ITS END
// (review finding 4 of 66de4d10a). The protected branch had no test that
// executed it at all: the stand built a lease without a projection, so
// `exactAttempt → Interrupt → Ended` never ran. Here the kernel cannot see a
// local group, the lifecycle names the run's attempt, and the interrupt's
// write and the attempt's end are what decide the answer.
func TestRequestRunWait_ScriptSSHStopReachesThePinnedAttempt(t *testing.T) {
	sess := &fakeForegroundSession{err: pty.ErrProtectedForeground}
	protected := &fakeProtected{attempt: "att-original", pinned: true, accept: true, ends: true}
	stand := newParkedStopStand(t, sess, "att-original", protected)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError", err)
	}
	if protected.writes != 1 {
		t.Fatalf("terminal interrupts written = %d, want exactly 1 — the stop never reached the pinned attempt", protected.writes)
	}
	if protected.waitedFor != "att-original" {
		t.Fatalf("the end was awaited for %q, want the run's own attempt att-original", protected.waitedFor)
	}
	if leaseErr.StopUnconfirmed {
		t.Fatalf("the interrupt ended the pinned attempt, and the stop was reported unconfirmed (%q)", leaseErr.StopOutcome)
	}
}

// THE SAME PATH, WITH A SIGNAL THAT IS IGNORED. The interrupt was written and
// the attempt stayed open, so the command may still be running and the model
// must not be told it was stopped.
func TestRequestRunWait_ScriptSSHStopThatIsIgnoredIsNotAStop(t *testing.T) {
	sess := &fakeForegroundSession{err: pty.ErrProtectedForeground}
	protected := &fakeProtected{attempt: "att-original", pinned: true, accept: true}
	stand := newParkedStopStand(t, sess, "att-original", protected)

	_, err := stand.ws.RequestRunWait(context.Background(), stand.request, assistant.RunStop)
	var leaseErr *assistant.RunLeaseError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("RequestRunWait(stop) = %v, want a RunLeaseError", err)
	}
	if !leaseErr.StopUnconfirmed {
		t.Fatal("an ignored interrupt over a still-open attempt was reported as a confirmed stop")
	}
	if leaseErr.StopOutcome != string(foregroundUnreconciled) {
		t.Fatalf("stop outcome = %q, want %q", leaseErr.StopOutcome, foregroundUnreconciled)
	}
}

// deniedGroupSession is a session whose foreground group exists and whose
// every signal is refused — the shape `sudo du` inside an execution gives the
// ladder. Signal 0 is refused too: a probe that cannot answer must never be
// read as "the group is gone" (nocx-01um8).
type deniedGroupSession struct {
	pgid int
	// allow names the signals this session ACCEPTS; every other one comes back
	// EPERM, and so does the existence probe — the group is alive and beyond
	// nocx's reach, which is what `sudo` inside an execution produces.
	allow map[syscall.Signal]bool
	mu    sync.Mutex
	sent  []syscall.Signal
}

func (d *deniedGroupSession) ForegroundJob() (int, error) { return d.pgid, nil }

func (d *deniedGroupSession) SignalForeground(sig syscall.Signal) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, sig)
	if sig == 0 {
		return syscall.EPERM
	}
	if d.allow[sig] {
		return nil
	}
	return syscall.EPERM
}

func (d *deniedGroupSession) SignalProcessGroup(_ int, sig syscall.Signal) error {
	return d.SignalForeground(sig)
}

func (d *deniedGroupSession) got() []syscall.Signal {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]syscall.Signal(nil), d.sent...)
}
