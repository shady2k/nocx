package harness

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/proc"
)

type SessionManager struct {
	mu       sync.Mutex
	base     Base
	protocol Protocol
	sessions map[string]*session
	closed   bool
}

func NewSessionManager(base Base, protocol Protocol) *SessionManager {
	return &SessionManager{base: base, protocol: protocol, sessions: make(map[string]*session)}
}

func (m *SessionManager) Run(ctx context.Context, spec TurnSpec) (Turn, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("harness: manager closed")
	}
	s := m.sessions[spec.ConversationID]
	if s == nil {
		s = newSession(m.base, m.protocol)
		m.sessions[spec.ConversationID] = s
		go s.loop()
	}
	m.mu.Unlock()
	t := &actorTurn{ctx: ctx, spec: spec, session: s, events: make(chan Event, 65), done: make(chan struct{})}
	select {
	case s.in <- request{turn: t}:
		return t, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, errors.New("harness: session closed")
	}
}

func (m *SessionManager) CloseConversation(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil {
		return nil
	}
	// Keep the incarnation registered until its bearer and process settle.
	// A reconnect must not start another actor with the same generation.
	if err := s.close(ctx); err != nil {
		return err
	}
	delete(m.sessions, id)
	return nil
}

func (m *SessionManager) Close(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	ss := m.sessions
	m.sessions = make(map[string]*session)
	m.mu.Unlock()
	var err error
	for _, s := range ss {
		err = errors.Join(err, s.close(ctx))
	}
	return err
}

type request struct {
	turn   *actorTurn
	cancel bool
	reply  chan error
	close  bool
	// steer is a person's message for the running turn, and steering says a
	// request carries one. Its acceptance, or the refusal, is answered on
	// reply.
	steer    string
	steering bool
}
type actorTurn struct {
	ctx           context.Context
	spec          TurnSpec
	session       *session
	events        chan Event
	done          chan struct{}
	terminal      Event
	number        uint64
	selectedModel string
	// dropped is what the agent had queued for steering and the cancel threw
	// away. The actor writes it before publishing the terminal, so it is safe
	// to read once Done is closed.
	dropped []string
}

// DroppedSteers reports the person's messages the cancelled turn dropped out of
// the agent's own queue. They were never used, so they become the
// conversation's next questions (ADR-4khgzeyp decision 3).
func (t *actorTurn) DroppedSteers() []string {
	select {
	case <-t.done:
		return append([]string(nil), t.dropped...)
	default:
		return nil
	}
}

func (t *actorTurn) Events() <-chan Event { return t.events }

// Steer delivers a person's message into the turn while it runs
// (ADR-anntnxdj decision 4). It returns once the agent has accepted the
// message, and ErrTurnNotRunning when there is no turn left to land in.
func (t *actorTurn) Steer(ctx context.Context, text string) error {
	reply := make(chan error, 1)
	select {
	case <-t.done:
		return ErrTurnNotRunning
	case t.session.in <- request{turn: t, steer: text, steering: true, reply: reply}:
	case <-ctx.Done():
		return ctx.Err()
	case <-t.session.done:
		return ErrTurnNotRunning
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *actorTurn) Cancel(ctx context.Context) error {
	reply := make(chan error, 1)
	select {
	case <-t.done:
		return nil
	case t.session.in <- request{turn: t, cancel: true, reply: reply}:
	case <-ctx.Done():
		return ctx.Err()
	case <-t.session.done:
		return nil
	}
	select {
	case err := <-reply:
		return err
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *actorTurn) Wait(ctx context.Context) (Outcome, error) {
	select {
	case <-t.done:
		var out Outcome
		if t.terminal.Outcome != nil {
			out = *t.terminal.Outcome
		}
		if t.terminal.Kind == EventEnd {
			return out, nil
		}
		if t.terminal.Failure.Reason == "cancelled" {
			return out, ErrCancelled
		}
		return out, &TurnError{Reason: t.terminal.Failure.Reason}
	case <-ctx.Done():
		return Outcome{}, ctx.Err()
	}
}

func publish(t *actorTurn, ev Event) {
	// One slot is reserved for the terminal. Cancellation may abandon queued deltas.
	t.terminal = ev
	select {
	case t.events <- ev:
	default:
		panic("harness: terminal reserve exhausted")
	}
	close(t.events)
	close(t.done)
}

func failure(reason string) Event {
	return Event{Kind: EventFailure, Failure: &Failure{Reason: reason}}
}

type lineResult struct {
	line []byte
	err  error
}
type child struct {
	cmd           *exec.Cmd
	stdin, stdout *os.File
	fd            int
	lines         chan lineResult
	observed      chan error
	reap          chan struct{}
	gone          chan error
	stop          chan struct{}
	readDone      chan struct{}
	stderr        *diagnostics
}

func spawn(ctx context.Context, b Base, l Launch) (_ *child, spawnErr error) {
	defer func() {
		if spawnErr != nil && l.Cleanup != nil {
			spawnErr = errors.Join(spawnErr, l.Cleanup())
		}
	}()
	if len(l.Argv) == 0 {
		return nil, errors.New("harness: empty command")
	}
	environment := b.Environment
	if environment == nil {
		environment = loginEnvironment
	}
	env, err := environment(ctx)
	if err != nil {
		return nil, err
	}
	env = mergeEnvironment(env, l.Env)
	path, err := resolveExecutable(l.Argv[0], env, l.Dir)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, l.Argv[1:]...) //nolint:gosec // connector supplies direct argv
	cmd.Env = env
	cmd.Dir = l.Dir
	cmd.WaitDelay = time.Second
	proc.InOwnGroup(cmd)
	ir, iw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	or, ow, err := os.Pipe()
	if err != nil {
		_ = ir.Close()
		_ = iw.Close()
		return nil, err
	}
	maxErr := b.MaxStderrBytes
	if maxErr <= 0 {
		maxErr = 64 << 10
	}
	c := &child{cmd: cmd, stdin: iw, stdout: or, fd: int(iw.Fd()), lines: make(chan lineResult, 1), observed: make(chan error, 1), reap: make(chan struct{}), gone: make(chan error, 1), stop: make(chan struct{}), readDone: make(chan struct{}), stderr: &diagnostics{max: maxErr}}
	cmd.Stdin = ir
	cmd.Stdout = ow
	cmd.Stderr = c.stderr
	err = cmd.Start()
	_ = ir.Close()
	_ = ow.Close()
	if err != nil {
		_ = iw.Close()
		_ = or.Close()
		return nil, err
	}
	if err = syscall.SetNonblock(c.fd, true); err != nil {
		_ = proc.KillGroupImmediately(cmd)
		_ = cmd.Wait()
		_ = iw.Close()
		_ = or.Close()
		return nil, err
	}
	maxLine := b.MaxLineBytes
	if maxLine <= 0 {
		maxLine = DefaultMaxLineBytes
	}
	go func() {
		defer close(c.readDone)
		reader := bufio.NewReaderSize(or, 64<<10)
		for {
			line, err := readBoundedLine(reader, maxLine)
			select {
			case c.lines <- lineResult{line, err}:
			case <-c.stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		c.observed <- observeExit(cmd.Process.Pid)
		<-c.reap
		err := errors.Join(cmd.Wait(), awaitGroupGone(cmd.Process.Pid))
		if l.Cleanup != nil {
			err = errors.Join(err, l.Cleanup())
		}
		c.gone <- err
	}()
	return c, nil
}
func (c *child) kill() { _ = proc.KillGroupImmediately(c.cmd) }
func (c *child) finish() {
	_ = c.stdin.Close()
	_ = c.stdout.Close()
	close(c.stop)
	<-c.readDone
	close(c.reap)
}

type session struct {
	base     Base
	protocol Protocol
	in       chan request
	done     chan struct{}
}

func newSession(b Base, p Protocol) *session {
	return &session{base: b, protocol: p, in: make(chan request), done: make(chan struct{})}
}

func (s *session) close(ctx context.Context) error {
	select {
	case s.in <- request{close: true}:
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Transition is an observation of an actor action, not a source of state.
// Observe callbacks must not block. Data contains bytes actually written to stdin.
type Transition struct {
	Kind             string
	Generation, Turn uint64
	Data             []byte
}

type pendingStep struct {
	id               string
	generation, turn uint64
	step             Step
	// steerAck answers a person's message when the agent accepts it. Nil for
	// every other command: only a steer's response means somebody is waiting.
	steerAck chan error
}

// queuedSteer is a person's message the turn has taken but the agent has not:
// one command is outstanding at a time, so a message typed while the agent is
// starting, or while its answer is being read, waits here until its turn comes.
// deadline is the turn's own bound (Base.ShutdownTimeout) — the same ten
// seconds a cancel gets — after which the message is handed back to be asked as
// the next question.
type queuedSteer struct {
	text     string
	ack      chan error
	deadline time.Time
}

// resolveDroppedSteers reconciles the agent's queue answer with what this turn
// was holding, and answers exactly one channel per message (nocx-a62cl.6.3):
//
//   - a message the agent ACKNOWLEDGED and the answer names was never used: its
//     sender was already told the turn had taken it, so it is RETURNED for the
//     run to report (the `droppedSteers` presentation), never answered twice;
//   - a message the actor WROTE but was never acknowledged is still waiting on
//     its own reply: the answer names it, so it never landed, and the caller is
//     told so directly — and NOT returned, or the same words would be asked
//     twice;
//   - anything else the answer names (a message from another window, an
//     extension's) is the person's all the same, and is returned.
func resolveDroppedSteers(texts []string, acknowledged map[string]int, written **queuedSteer, pending *pendingStep) []string {
	var returned []string
	for _, text := range texts {
		if acknowledged[text] > 0 {
			acknowledged[text]--
			returned = append(returned, text)
			continue
		}
		if current := *written; current != nil && current.text == text {
			current.ack <- ErrSteerNotTaken
			*written = nil
			if pending != nil {
				pending.steerAck = nil
			}
			continue
		}
		returned = append(returned, text)
	}
	// A written message the answer does NOT name was DELIVERED: the agent had
	// it before the turn stopped, and asking the same words again would run them
	// twice. This is the one place that decides, and the cancel's answer and the
	// turn's own end both come through here.
	if current := *written; current != nil {
		current.ack <- nil
		*written = nil
		if pending != nil {
			pending.steerAck = nil
		}
	}
	return returned
}

type (
	settlement struct {
		generation, turn uint64
		err              error
	}
	cleanupResult struct {
		generation uint64
		err        error
		toolErr    error
		killed     bool
	}
	incarnationStart struct {
		generation uint64
		child      *child
		tools      ToolSession
		bridge     ToolBridge
		launch     Launch
		err        error
	}
)

func disposeChild(c *child) error {
	if c == nil {
		return nil
	}
	c.kill()
	c.finish()
	return <-c.gone
}

func (s *session) loop() {
	defer close(s.done)
	bound := s.base.ShutdownTimeout
	if bound <= 0 {
		bound = 10 * time.Second
	}
	idle := s.base.IdleTimeout
	if idle <= 0 {
		idle = time.Hour
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	var process *child
	var codec Codec
	var tools ToolSession
	var bridge ToolBridge
	var barrierPassed bool
	var pinnedModel string
	var retryFromExplicitModel bool
	var current *actorTurn
	var queue []*actorTurn
	var generation, turnNumber, serial uint64
	var starting, retiring, closing, cancelling, promptWritten, settling, settlementDone bool
	var deathPending, retired bool
	// exitBy is the bound by which an exited agent's stdout must reach EOF. The
	// agent's exit is not its turn's terminal: what it wrote before leaving is
	// still in the pipe, and a survivor of its group can hold that pipe open.
	var exitBy time.Time
	var retirementErr error
	var terminal *Event
	var outcome Outcome
	var plan []Step
	var cancelCommands []Command
	var cancelPrepared bool
	var pendingTools map[string]struct{}
	var pending *pendingStep
	// ONE DISPOSITION PER MESSAGE (nocx-a62cl.6.3). A message the actor has not
	// written is its own to hand back at any point. A message it HAS written
	// belongs to the agent until the agent answers it: acknowledged, it is the
	// agent's (delivered, or named later by the cancel's queue answer); and a
	// written message the queue answer does not name was delivered. So the
	// actor keeps three things: the messages waiting to be written, the written
	// one, and the messages the agent has acknowledged — the last so a queue
	// answer can say which of them the cancel threw away.
	var steers []queuedSteer
	var writtenSteer *queuedSteer
	var acknowledged map[string]int
	// queueRecovered records that the agent answered the command that clears
	// its queue: from then on a missing message means delivered, not unknown.
	var queueRecovered bool
	// recovering holds a turn's terminal back while the agent is asked what
	// became of the messages it was given: a turn that ends with a message whose
	// delivery is unknown must not publish "asked next" over an agent that may
	// have used it. recoverDeadline bounds that wait by the turn's own bound.
	var recovering bool
	var recoverDeadline time.Time
	var frame []byte
	var frameWritten int
	var frameStep Step
	var controlReplies [][]byte
	var delivery []Event
	var deadline time.Time
	var stopStart context.CancelFunc
	var settleCancel context.CancelFunc
	idleAt := time.Now().Add(idle)
	// idleDeferred records that the current idle bound was already published as
	// deferred, so a pending approval is reported once rather than once per
	// tick while it stays open.
	idleDeferred := false
	starts := make(chan incarnationStart)
	settlements := make(chan settlement)
	cleanups := make(chan cleanupResult)
	observe := func(kind string, data []byte) {
		if s.base.Observe != nil {
			var turn uint64
			if current != nil {
				turn = current.number
			}
			s.base.Observe(Transition{Kind: kind, Generation: generation, Turn: turn, Data: append([]byte(nil), data...)})
		}
	}
	// Cleanup owns only blocking pipe/reaper waits. It never changes actor state.
	retire := func(graceful bool) {
		if retiring || retired {
			return
		}
		retiring = true
		retired = true
		if stopStart != nil {
			stopStart()
			stopStart = nil
		}
		starting = false
		child, sessionTools, gen := process, tools, generation
		cleanupDeadline := deadline
		if cleanupDeadline.IsZero() {
			cleanupDeadline = time.Now().Add(bound)
		}
		if child != nil {
			if graceful {
				_ = child.stdin.Close()
				observe("stdin-close", nil)
			} else {
				child.kill()
				observe("kill", nil)
			}
		}
		process = nil
		codec = nil
		tools = nil
		frame = nil
		pending = nil
		plan = nil
		cancelCommands = nil
		controlReplies = nil
		go func() {
			ctx, cancel := context.WithDeadline(context.Background(), cleanupDeadline)
			defer cancel()
			var toolErr, exitErr error
			var killed bool
			if sessionTools != nil {
				toolErr = sessionTools.Retire(ctx)
			}
			if child != nil {
				if graceful {
					select {
					case <-child.observed: //nolint:errcheck // the receive is the event; the channel's error is not this line's to inspect
					case <-ctx.Done():
						child.kill()
						killed = true
					}
				}
				child.finish()
				exitErr = <-child.gone
			}
			select {
			case cleanups <- cleanupResult{gen, exitErr, toolErr, killed}:
			case <-s.done:
			}
		}()
	}
	settle := func() {
		if current == nil || settling || settlementDone {
			return
		}
		settling = true
		gen, number, sessionTools := generation, current.number, tools
		ctx := context.Background()
		var cancel context.CancelFunc
		if !deadline.IsZero() {
			ctx, cancel = context.WithDeadline(ctx, deadline)
		} else {
			ctx, cancel = context.WithTimeout(ctx, bound)
		}
		settleCancel = cancel
		go func() {
			var err error
			if sessionTools != nil {
				err = sessionTools.EndTurn(ctx)
			}
			cancel()
			select {
			case settlements <- settlement{gen, number, err}:
			case <-s.done:
			}
		}()
	}
	choose := func(ev Event) {
		if current == nil || terminal != nil {
			return
		}
		// The turn is ending: settle every message it holds, ONCE each.
		//
		// A message the actor never WROTE was never the agent's to lose, so it
		// is handed back now. A message it WROTE is settled by the agent's own
		// queue answer wherever the agent can still give one — at a cancel that
		// is the cancel sequence's clear_queue, and at a turn that ends on its
		// own the actor ASKS for it before publishing anything. Only when no
		// answer is possible (the process is gone, the bound passed) is the
		// missing acknowledgement read as "not taken".
		for _, steer := range steers {
			steer.ack <- ErrSteerNotTaken
		}
		steers = nil
		if writtenSteer != nil || len(acknowledged) > 0 {
			_, canRecover := codec.(SteerRecovery)
			switch {
			case recovering:
				// Already asking; the answer (or the bound) settles it.
			case !cancelling && canRecover && process != nil && !retiring && !queueRecovered:
				// THE TURN ENDED WITH A MESSAGE WHOSE DELIVERY IS UNKNOWN. Ask
				// the agent what it still holds, and do not publish the terminal
				// until it answers or the turn's bound passes: a message the
				// agent used must not be asked again, and one it kept must not be
				// left in its queue for the next turn.
				recovering = true
				recoverDeadline = time.Now().Add(bound)
				observe("steer-recovering", nil)
			default:
				if writtenSteer != nil {
					writtenSteer.ack <- ErrSteerNotTaken
					writtenSteer = nil
					if pending != nil && pending.steerAck != nil {
						pending = nil
					}
				}
				acknowledged = nil
			}
		}
		if ev.Outcome == nil {
			snapshot := outcome
			ev.Outcome = &snapshot
		}
		if cancelling {
			ev.Kind = EventFailure
			ev.Failure = &Failure{Reason: "cancelled"}
		}
		terminal = &ev
		plan = nil
		// The recovery asks the agent's own queue, and THAT answer is the
		// authority for a message whose acceptance never came: the message's
		// caller is still held by writtenSteer, so the outstanding match for its
		// command is dropped here rather than waited for.
		pending = nil
		// A selected terminal prevents new work. A partially written work frame
		// cannot be reused by any later command.
		if len(frame) > 0 && frameWritten > 0 {
			retire(false)
		}
		frame = nil
		observe("terminal-taken", []byte(ev.Kind))
		settle()
	}
	fail := func(reason string) { choose(failure(reason)); retire(false) }
	cancelTurn := func() {
		if current == nil {
			return
		}
		if terminal != nil {
			delivery = nil
			return
		}
		if cancelling {
			return
		}
		cancelling = true
		cancelPrepared = false
		deadline = time.Now().Add(bound)
		observe("cancel", nil)
		delivery = nil
		plan = nil
		pending = nil
		// Never append abort to the suffix of an incomplete JSON frame.
		partial := len(frame) > 0 && frameWritten > 0
		frame = nil
		settle()
		if stopStart != nil {
			stopStart()
			stopStart = nil
		}
		if starting || process == nil || partial {
			choose(failure("cancelled"))
			retire(false)
			return
		}
		// The agent must receive tool cancellation results before abort can
		// abandon its MCP waiters. The existing deadline still bounds settlement.
	}
	begin := func(t *actorTurn) {
		if pinnedModel != "" {
			t.spec.Model = pinnedModel
		}
		current = t
		pendingTools = make(map[string]struct{})
		acknowledged = make(map[string]int)
		queueRecovered = false
		recovering = false
		cancelling = false
		promptWritten = false
		barrierPassed = false
		settling = false
		settlementDone = false
		terminal = nil
		outcome = Outcome{}
		delivery = nil
		frame = nil
		pending = nil
		deadline = time.Time{}
		observe("begin-turn", nil)
		if tools != nil {
			if err := tools.BeginTurn(t.spec.Authority); err != nil {
				fail(fmt.Sprint("tools: ", err))
				return
			}
		}
		if s.base.Tools != nil {
			t.spec.Tools = bridge
		}
		plan = codec.BeginTurn(t.spec)
		if len(plan) == 0 || !plan[0].Barrier {
			fail("agent turn plan has no admission barrier")
		}
	}
	// admitSteer takes a person's message for the running turn. It is QUEUED
	// and written after the prompt, one command at a time; the caller is
	// answered when the agent accepts it, and handed the message back if the
	// turn ends first (ADR-4khgzeyp decision 3). The command cannot be built
	// yet while the agent is still starting — its codec belongs to the process
	// incarnation — so the text waits and is encoded when its turn comes.
	admitSteer := func(r request) error {
		if r.turn != current || terminal != nil || cancelling || retiring || !exitBy.IsZero() {
			return ErrTurnNotRunning
		}
		if codec == nil && !starting {
			return ErrTurnNotRunning
		}
		if codec != nil {
			// The connector states whether its agent steers at all; a message
			// for one that does not is refused here, before anything is
			// queued (Facts().Steering is how the core learns the same fact
			// without asking).
			if _, ok := codec.SteerCommand(r.steer); !ok {
				return ErrNotSteerable
			}
		}
		steers = append(steers, queuedSteer{text: r.steer, ack: r.reply, deadline: time.Now().Add(bound)})
		observe("steer-queued", []byte(r.steer))
		return nil
	}
	for {
		// Endpoint settlement confirms response delivery, not that the agent has
		// consumed it. Wait for its tool-finished events before abandoning waiters.
		if cancelling && settlementDone && len(pendingTools) == 0 && !cancelPrepared && terminal == nil && codec != nil {
			cancelPrepared = true
			cancelCommands = codec.CancelSequence()
		}
		// Publication is the only point at which Wait and Events become terminal.
		if current != nil && terminal != nil && settlementDone && !retiring && len(delivery) == 0 && !recovering {
			retryFromExplicitModel = terminal.Kind == EventFailure && pinnedModel == "" && current.spec.Model != ""
			observe("terminal", nil)
			if terminal.Kind == EventFailure && !cancelling {
				if observer, ok := s.protocol.(turnFailureObserver); ok {
					observer.TurnFailed(current.ctx, terminal.Failure.Reason, !promptWritten)
				}
			}
			publish(current, *terminal)
			current = nil
			terminal = nil
			outcome = Outcome{}
			plan = nil
			pending = nil
			frame = nil
			recovering = false
			acknowledged = nil
			queueRecovered = false
			idleAt = time.Now().Add(idle)
			idleDeferred = false
		}
		if closing && current == nil && (process != nil || starting) && !retiring {
			retire(false)
		}
		if closing && current == nil && !starting && !retiring && process == nil {
			return
		}
		var lines <-chan lineResult
		var exited <-chan error
		if process != nil {
			exited = process.observed
			if len(delivery) == 0 {
				lines = process.lines
			}
		}
		var ctxDone <-chan struct{}
		if current != nil && terminal == nil && !cancelling {
			ctxDone = current.ctx.Done()
		}
		var output chan Event
		var next Event
		if current != nil && len(delivery) > 0 && len(current.events) < 64 {
			output = current.events
			next = delivery[0]
		}
		handleLine := func(result lineResult) {
			if process == nil || codec == nil {
				return
			}
			if result.err != nil {
				if errors.Is(result.err, io.EOF) {
					deathPending = true
					settle()
					retire(false)
					return
				}
				reason := fmt.Sprint("the agent stdout ended: ", result.err)
				if errors.Is(result.err, errLineTooLong) {
					reason = "the agent wrote a line longer than " + strconv.Itoa(s.base.MaxLineBytes) + " bytes"
				}
				fail(reason)
				return
			}
			line := bytes.TrimSpace(result.line)
			if len(line) == 0 {
				return
			}
			decoded, err := codec.Decode(line)
			if decoded.Outcome != nil {
				outcome = *decoded.Outcome
			}

			if err != nil {
				fail(fmt.Sprint("agent protocol: ", err))
				return
			}
			for _, reply := range decoded.Replies {
				controlReplies = append(controlReplies, bytes.Clone(reply))
			}
			if decoded.Response != nil && len(decoded.Events) > 0 {
				fail("agent response envelope also carried turn events")
				return
			}
			// A cancelling agent answers the command that clears its queue with
			// the messages it removed: those are exactly the ones this turn
			// never used, and they are handed back to the caller to be asked
			// next (ADR-4khgzeyp decision 3). The connector decodes them,
			// because its own queue is the authority on what was left.
			if response := decoded.Response; response != nil && cancelling {
				if recovery, ok := codec.(SteerRecovery); ok {
					if texts, ok := recovery.DroppedSteers(response.Payload); ok {
						queueRecovered = true
						recovered := resolveDroppedSteers(texts, acknowledged, &writtenSteer, pending)
						if len(recovered) > 0 {
							current.dropped = append(current.dropped, recovered...)
							observe("steer-dropped", []byte(strings.Join(recovered, "\n")))
						}
					}
				}
			}
			if response := decoded.Response; response != nil {
				if pending == nil || pending.id != response.ID || pending.generation != generation || current == nil || pending.turn != current.number {
					return
				}
				if pending != nil && pending.id == response.ID && pending.generation == generation && current != nil && pending.turn == current.number {
					step := pending.step
					steerAck := pending.steerAck
					pending = nil
					if response.Error != "" {
						fail(response.Error)
						return
					}
					if step.Check != nil {
						if err := step.Check(response.Payload); err != nil {
							fail(fmt.Sprint("agent response: ", err))
							return
						}
					}
					if step.Model != nil {
						if model := step.Model(); model != "" {
							if pinnedModel != "" && model != pinnedModel {
								fail("agent changed the conversation's pinned model")
								return
							}
							current.selectedModel = model
						}
					}
					if steerAck != nil {
						// The agent has taken the person's message: this is the
						// acceptance their call waits for, and the point after
						// which the agent owns it. It is remembered so a later
						// queue answer can say whether the cancel threw it away.
						steerAck <- nil
						if writtenSteer != nil {
							acknowledged[writtenSteer.text]++
						}
						writtenSteer = nil
					}
					// THE RECOVERY'S ANSWER, and the one place a written message's
					// fate is decided when the turn ends without one: named by the
					// agent's queue → never used (handed back once); missing →
					// delivered. The same function serves the cancel.
					if recovering {
						if recovery, ok := codec.(SteerRecovery); ok {
							if texts, dropped := recovery.DroppedSteers(response.Payload); dropped {
								queueRecovered = true
								returned := resolveDroppedSteers(texts, acknowledged, &writtenSteer, nil)
								if len(returned) > 0 {
									current.dropped = append(current.dropped, returned...)
									observe("steer-dropped", []byte(strings.Join(returned, "\n")))
								}
								recovering = false
								observe("steer-recovered", nil)
							}
						}
					}
					if step.Barrier {
						barrierPassed = true
						observe("barrier-passed", nil)
					}
					if len(plan) > 0 {
						plan = plan[1:]
					}
				}
			}
			for _, ev := range decoded.Events {
				if current == nil || !barrierPassed || !promptWritten {
					fail("agent output before a turn prompt was written")
					return
				}
				if terminal != nil {
					fail("agent output after the turn terminal")
					return
				}
				// An admission selects the turn's model. Its first answer makes
				// that choice durable before any answer text reaches the reader.
				answers := ev.Kind == EventEnd || (ev.Kind == EventAnswerDelta && ev.Text != "")
				if !cancelling && answers && pinnedModel == "" {
					selected := current.selectedModel
					if selected == "" && decoded.Outcome != nil {
						selected = decoded.Outcome.Model
					}
					if selected != "" {
						if record := current.spec.ModelSelected; record != nil {
							if err := record(context.WithoutCancel(current.ctx), selected); err != nil {
								fail(fmt.Sprint("record conversation model: ", err))
								return
							}
						}
						pinnedModel = selected
						current.selectedModel = selected
					}
				}
				if ev.Tool != nil {
					switch ev.Kind {
					case EventToolStarted:
						pendingTools[ev.Tool.ID] = struct{}{}
					case EventToolFinished:
						delete(pendingTools, ev.Tool.ID)
					}
				}
				if ev.Kind == EventEnd || ev.Kind == EventFailure {
					choose(ev)
					if cancelling {
						retire(true)
					}
				} else if !cancelling {
					delivery = append(delivery, ev)
				}
			}
		}
		select {
		case output <- next:
			delivery = delivery[1:]
		case r := <-s.in:
			if r.close {
				closing = true
				for _, t := range queue {
					publish(t, failure("cancelled"))
				}
				queue = nil
				if current != nil {
					cancelTurn()
				} else if process != nil || starting {
					retire(false)
				}
			}
			if r.turn != nil && !r.cancel && !r.steering {
				if closing {
					publish(r.turn, failure("cancelled"))
				} else {
					turnNumber++
					r.turn.number = turnNumber
					queue = append(queue, r.turn)
					if s.base.Observe != nil {
						s.base.Observe(Transition{Kind: "turn-queued", Generation: generation, Turn: r.turn.number})
					}
				}
			}
			if r.steering {
				if err := admitSteer(r); err != nil {
					r.reply <- err
				}
			}
			if r.cancel {
				if r.turn == current {
					cancelTurn()
				} else {
					for i, t := range queue {
						if t == r.turn {
							publish(t, failure("cancelled"))
							queue = append(queue[:i], queue[i+1:]...)
							break
						}
					}
				}
				r.reply <- nil
			}
		case <-ctxDone:
			cancelTurn()
		case result := <-starts:
			if result.generation != generation || !starting || retiring {
				go func() {
					_ = disposeChild(result.child)
					if result.tools != nil {
						ctx, cancel := context.WithTimeout(context.Background(), bound)
						defer cancel()
						_ = result.tools.Retire(ctx)
					}
				}()
				continue
			}
			starting = false
			if stopStart != nil {
				stopStart()
				stopStart = nil
			}
			process, tools = result.child, result.tools
			exitBy = time.Time{}
			bridge = result.bridge
			barrierPassed = false
			if result.err != nil {
				fail(fmt.Sprint(result.err))
				continue
			}
			codec = s.protocol.NewCodec(SessionInfo{ConversationID: current.spec.ConversationID, Generation: generation}, result.launch)
			spec := current.spec
			if len(result.bridge.Command) > 0 {
				spec.Tools = result.bridge
				current.spec = spec
			}
			if tools != nil {
				if err := tools.BeginTurn(spec.Authority); err != nil {
					fail(fmt.Sprint("tools: ", err))
					continue
				}
			}
			turnPlan := codec.BeginTurn(spec)
			if len(turnPlan) == 0 || !turnPlan[0].Barrier {
				fail("agent turn plan has no admission barrier")
				continue
			}
			plan = append(codec.Setup(), turnPlan...)
		case result := <-settlements:
			if current == nil || result.generation != generation || result.turn != current.number {
				continue
			}
			settling = false
			settlementDone = result.err == nil || (retired && !retiring)
			if settleCancel != nil {
				settleCancel()
				settleCancel = nil
			}
			if result.err == nil || (settlementDone && retirementErr == nil) {
				observe("settled", nil)
			}
			if result.err != nil {
				if !retired {
					retire(false)
				}
				if retirementErr != nil {
					ev := failure(fmt.Sprint("tool calls could not be confirmed stopped: ", retirementErr))
					snapshot := outcome
					ev.Outcome = &snapshot
					terminal = &ev
				}
			}
		case result := <-cleanups:
			if result.generation == generation {
				retiring = false
				retirementErr = result.toolErr
				if !settling && current != nil {
					settlementDone = true
					if result.toolErr == nil {
						observe("settled", nil)
					} else {
						observe("settlement-unconfirmed", nil)
					}
				}
				if result.killed {
					observe("kill", nil)
				}
				if result.err == nil {
					observe("cleanup", nil)
				} else {
					observe("cleanup", []byte(exitReason(result.err)))
				}
				if result.toolErr != nil && current != nil {
					ev := failure(fmt.Sprint("tool calls could not be confirmed stopped: ", result.toolErr))
					snapshot := outcome
					ev.Outcome = &snapshot
					terminal = &ev
				}
				if deathPending {
					deathPending = false
					reason := "the agent exited without an end event"
					if result.err != nil {
						reason = exitReason(result.err)
					}
					choose(failure(reason))
				}
			}
		case line := <-lines:
			handleLine(line)
		case <-exited: //nolint:errcheck // the receive is the event; the channel's error is not this line's to inspect
			// The agent is gone, but its last words are not yet read. Converge on
			// the EOF path below, which retires the incarnation once stdout has
			// ended; only the bound tears the pipes down first.
			deathPending = true
			settle()
			exitBy = time.Now().Add(bound)
		case now := <-tick.C:
			// A message the actor never WROTE within the turn's bound is handed
			// back to be asked next, and the turn goes on untouched
			// (nocx-a62cl.6.3). A message it DID write is not on a timer: the
			// agent may hold it, and asking the same words again would run them
			// twice. Its fate is settled by the agent (acknowledged) or by the
			// cancel's queue answer.
			for len(steers) > 0 && !now.Before(steers[0].deadline) {
				steers[0].ack <- ErrSteerNotTaken
				steers = steers[1:]
			}
			// RECOVERY: a turn that ended with a message the agent has not
			// settled asks the agent what it still holds, once, and the answer
			// decides. The wait is the turn's own bound; an agent that cannot or
			// will not answer hands the message back (it is the person's, and a
			// duplicate is the lesser harm — ADR-4khgzeyp decision 3).
			if recovering {
				if !now.Before(recoverDeadline) {
					if writtenSteer != nil {
						writtenSteer.ack <- ErrSteerNotTaken
						writtenSteer = nil
						if pending != nil && pending.steerAck != nil {
							pending = nil
						}
					}
					acknowledged = nil
					recovering = false
					observe("steer-recovery-expired", nil)
				} else if pending == nil && len(frame) == 0 && codec != nil && process != nil && !retiring && !queueRecovered {
					if recovery, ok := codec.(SteerRecovery); ok && current != nil {
						serial++
						id := strconv.FormatUint(generation, 10) + "/" + strconv.FormatUint(current.number, 10) + "/" + strconv.FormatUint(serial, 10)
						command := recovery.QueueClear()
						encoded, err := codec.Encode(id, command)
						if err != nil {
							fail(fmt.Sprint(err))
						} else {
							ask := Step{Command: command}
							frame = encoded
							frameWritten = 0
							frameStep = ask
							pending = &pendingStep{id: id, generation: generation, turn: current.number, step: ask}
							observe("steer-asked", nil)
						}
					}
				}
			}
			if current != nil && cancelling && !deadline.IsZero() && !now.Before(deadline) {
				choose(failure("cancelled"))
				retire(false)
			}
			if process != nil && !retiring && !exitBy.IsZero() && !now.Before(exitBy) {
				retire(false)
			}
			// THE OBSERVATION IS THE DECISION. A passed idle bound retires the
			// generation unless an approval is still open; deciding first and
			// publishing the decision is what makes the two outcomes tellable
			// apart. Published before the decision, they differ only by a
			// re-read of the endpoint's state after the fact, and a test that
			// settles the approval in that same instant cannot say which one
			// happened — which is how the harness suite failed once in CI with
			// "waiting for idle-expired occurrence 2" (nocx-a62cl.16).
			if current == nil && process != nil && !retiring && !now.Before(idleAt) {
				switch {
				case tools != nil && tools.Pending():
					if !idleDeferred {
						idleDeferred = true
						observe("idle-deferred", nil)
					}
				default:
					observe("idle-expired", nil)
					retire(false)
				}
			}
			// A dead incarnation cannot take a new prompt: its cleanup frees the
			// process, and only then may the queued turn start another.
			if current == nil && !retiring && !starting && len(queue) > 0 && !closing && (process == nil || exitBy.IsZero()) {
				t := queue[0]
				if process != nil && retryFromExplicitModel && t.spec.Model == "" {
					// A return to the default after an unanswered turn
					// must discard the explicit selection in the live process.
					retire(false)
					continue
				}
				queue = queue[1:]
				if process != nil {
					begin(t)
				} else {
					generation++
					retired = false
					retirementErr = nil
					if pinnedModel != "" {
						t.spec.Model = pinnedModel
					}
					current = t
					pendingTools = make(map[string]struct{})
					acknowledged = make(map[string]int)
					queueRecovered = false
					recovering = false
					cancelling = false
					promptWritten = false
					settling = false
					settlementDone = false
					terminal = nil
					outcome = Outcome{}
					deadline = time.Time{}
					starting = true
					observe("begin-turn", nil)
					ctx, cancel := context.WithCancel(t.ctx)
					stopStart = cancel
					info := SessionInfo{ConversationID: t.spec.ConversationID, Generation: generation}
					spec := t.spec
					go func() {
						var ts ToolSession
						var bridge ToolBridge
						var err error
						if s.base.Tools != nil {
							ts, bridge, err = s.base.Tools(ctx, info)
						}
						if len(bridge.Command) > 0 {
							spec.Tools = bridge
						}
						var launch Launch
						var child *child
						if err == nil {
							launch, err = s.protocol.Start(ctx, spec)
						}
						if err == nil {
							child, err = spawn(ctx, s.base, launch)
						}
						result := incarnationStart{generation: info.Generation, child: child, tools: ts, bridge: bridge, launch: launch, err: err}
						select {
						case starts <- result:
						case <-ctx.Done():
							_ = disposeChild(child)
							if ts != nil {
								retireCtx, cancel := context.WithTimeout(context.Background(), bound)
								defer cancel()
								_ = ts.Retire(retireCtx)
							}
						case <-s.done:
							_ = disposeChild(child)
							if ts != nil {
								retireCtx, cancel := context.WithTimeout(context.Background(), bound)
								defer cancel()
								_ = ts.Retire(retireCtx)
							}
						}
					}()
				}
			}
			// A dead agent's turn is already ending; its stdin is not a place to
			// learn that, and a broken pipe would replace the exit as its cause.
			// A turn in RECOVERY is past its terminal and still writing: the one
			// command it asks the agent is the queue answer above.
			if process == nil || current == nil || (terminal != nil && !recovering) || !exitBy.IsZero() {
				continue
			}
			if len(frame) == 0 && len(controlReplies) > 0 {
				frame = controlReplies[0]
				controlReplies = controlReplies[1:]
				frameWritten = 0
				frameStep = Step{}
			}
			if len(frame) == 0 {
				var step Step
				var steering *queuedSteer
				if cancelling {
					if len(cancelCommands) == 0 {
						continue
					}
					step = Step{Command: cancelCommands[0]}
					cancelCommands = cancelCommands[1:]
				} else {
					if pending != nil {
						continue
					}
					if len(plan) > 0 {
						step = plan[0]
					} else {
						// The turn's own plan is done — the prompt was answered
						// — so a person's message is what comes next, in the
						// order the person sent them.
						if len(steers) == 0 || !promptWritten {
							continue
						}
						command, ok := codec.SteerCommand(steers[0].text)
						if !ok {
							steers[0].ack <- ErrNotSteerable
							steers = steers[1:]
							continue
						}
						step = Step{Command: command}
						steering = &steers[0]
						steers = steers[1:]
					}
				}
				serial++
				id := strconv.FormatUint(generation, 10) + "/" + strconv.FormatUint(current.number, 10) + "/" + strconv.FormatUint(serial, 10)
				var err error
				frame, err = codec.Encode(id, step.Command)
				if err != nil {
					fail(fmt.Sprint(err))
					continue
				}
				frameWritten = 0
				frameStep = step
				if !cancelling {
					pending = &pendingStep{id: id, generation: generation, turn: current.number, step: step}
					if steering != nil {
						pending.steerAck = steering.ack
						writtenSteer = steering
					}
				}
			}
			if len(frame) > 0 {
				n, err := syscall.Write(process.fd, frame)
				if n > 0 {
					observe("write", frame[:n])
					frame = frame[n:]
					frameWritten += n
				}
				if err != nil && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
					fail(fmt.Sprint("agent stdin: ", err))
					continue
				}
				if len(frame) == 0 && frameStep.Prompt && !cancelling {
					promptWritten = true
					observe("prompt-written", nil)
				}
			}
		}
	}
}
