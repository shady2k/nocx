// Package plainssh is the system-ssh carrier: an ssh PROCESS nocx starts
// itself, and then only observes (design §5.1.2, §5.6, §5.7).
//
// It is the second real implementation of hostconn.Carrier. The resolver
// answered `plain` because our own transport cannot serve this destination —
// a ProxyCommand, a security key, a certificate — and the person still has to
// get a shell. So nocx runs the ssh they would have typed, in a PTY, and
// reports what the process does.
//
// # What this carrier can and cannot say
//
// Nothing about stages, liveness or multiplexing: the process offers none of
// them, and Capabilities says so rather than letting a surface guess from the
// name. What the process does offer is its end. Its exit status is the only
// fact about the connection this carrier ever learns, and code 255 is
// OpenSSH's OWN error — it covers a refused sign-in and a configuration
// mistake as readily as a lost link, so it reads as "ssh ended with an error"
// and never as a drop nocx did not observe (§5.6).
//
// # Why its PTY comes through an interface declared here
//
// internal/pty is the machine's terminal factory, and the design's import
// table (§5.1.1) puts this package outside the SSH client's and the
// transport's graph: `hostconn`, `log`, and a PTY interface it declares
// itself. Declaring it here is what keeps that true — the composition root
// adapts internal/pty to it, one type assertion away, and this package stays
// buildable in a test with no terminal at all.
package plainssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"

	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/log"
)

// CarrierName is the name this carrier answers to, and the value a plan
// carries so a connection's history says which transport it was.
const CarrierName = "plain"

// ErrSSHNotFound is returned when there is no ssh program to run: the path the
// plan named is not there, or PATH holds no ssh. A retry cannot fix it, and the
// error says which of the two it was.
var ErrSSHNotFound = errors.New("plainssh: no ssh program to run")

// ErrSSHExit is the reason a system ssh that ended with a non-zero status gives
// its link. It is a sentinel so a caller can ask the question the design says
// matters — "did ssh itself end with an error" — with errors.Is, and take the
// status off the ExitError when it needs the number.
var ErrSSHExit = errors.New("plainssh: ssh ended with an error")

// ExitError is a system ssh that ended with a status of its own.
//
// IT IS NOT A DIAGNOSIS. OpenSSH answers 255 for a refused sign-in, a bad
// option and a lost connection alike, so nothing here claims the link was
// dropped — only that the process ended and this is what it said. A zero exit
// is a clean end and is never this error.
type ExitError struct {
	Status int
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("ssh ended with status %d", e.Status)
}

// ExitCode is the status returned by the observed process.
func (e *ExitError) ExitCode() int { return e.Status }

// Unwrap makes errors.Is(err, ErrSSHExit) the question callers ask.
func (e *ExitError) Unwrap() error { return ErrSSHExit }

// Command is the request this carrier reads out of a plan: the ssh program, the
// arguments the person's line became, and the size of the terminal it starts
// in.
type Command struct {
	// Path is the ssh program. Empty means "the first ssh on PATH".
	Path string
	// Args are the arguments after the program name, in order. They are the
	// plan's own — this carrier does not build a command line, because who
	// composes a plain ssh invocation is the party that decided it was plain.
	Args []string
	// Env is the environment the process starts with, nil for the process's
	// own.
	Env []string
	// Cols and Rows are the terminal's size at start.
	Cols, Rows uint16
}

// Terminal is the PTY a system ssh runs in, as this package needs it: bytes in
// both directions, its size, and how the process ended.
//
// It is declared here and not in internal/pty so that this package carries no
// dependency on the terminal factory — see the package comment.
type Terminal interface {
	io.ReadWriteCloser
	Resize(cols, rows uint16) error
	// Wait blocks until the process has ended and answers how: nil for a
	// clean end, else the process's own error.
	Wait() error
}

// Spawner starts a program in a terminal. internal/pty satisfies it through an
// adapter at the composition root.
type Spawner interface {
	Start(ctx context.Context, command Command) (Terminal, error)
}

// Carrier is the system-ssh transport.
type Carrier struct {
	spawn Spawner
	log   log.Logger
}

// New returns the carrier over the given terminal factory. A nil spawner is
// refused at Dial rather than panicking later: a carrier with no way to start a
// process has nothing to offer, and the answer says so.
func New(logger log.Logger, spawn Spawner) *Carrier {
	return &Carrier{spawn: spawn, log: logger}
}

// Name is this carrier's name in the neutral vocabulary.
func (c *Carrier) Name() string { return CarrierName }

// Capabilities states what a process can say about itself: nothing the
// supervisor measures. There are no stages to report (the handshake happens
// inside a program we do not instrument), no probe to answer, and no second
// channel over one connection. A surface that draws "nocx sees only the
// process" reads Liveness: false and never the name (§5.1.2).
func (c *Carrier) Capabilities() hostconn.Capabilities {
	return hostconn.Capabilities{Stages: false, Liveness: false, Multiplex: false}
}

// Dial starts one ssh and answers the link that observes it. It returns as soon
// as the process is running: there is no stage to wait for, and nothing in this
// transport could prove the host usable before the person sees its prompt.
func (c *Carrier) Dial(ctx context.Context, plan hostconn.Plan, _ hostconn.EventSink) (hostconn.Link, error) {
	command, ok := plan.Material.(Command)
	if !ok {
		return nil, fmt.Errorf("plainssh: a plan for %s carries %T, not a command", plan.Key, plan.Material)
	}
	if c.spawn == nil {
		return nil, errors.New("plainssh: the carrier has no terminal to start ssh in")
	}

	program, err := resolveProgram(command.Path)
	if err != nil {
		return nil, err
	}
	command.Path = program

	terminal, err := c.spawn.Start(ctx, command)
	if err != nil {
		return nil, fmt.Errorf("plainssh: start %s: %w", program, err)
	}
	c.log.Debug("plain ssh started", "carrier", c.Name(), "capabilities", c.Capabilities(),
		"program", program, "args", len(command.Args))

	link := &Link{terminal: terminal, done: make(chan struct{})}
	go link.wait()
	return link, nil
}

// resolveProgram answers the ssh program to run: the plan's own path when it
// named one, and PATH's ssh otherwise.
func resolveProgram(path string) (string, error) {
	if path != "" {
		if _, err := exec.LookPath(path); err != nil {
			return "", fmt.Errorf("%w: %s: %v", ErrSSHNotFound, path, err)
		}
		return path, nil
	}
	found, err := exec.LookPath("ssh")
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrSSHNotFound, err)
	}
	return found, nil
}

// Link is one system ssh, from its start to its exit.
//
// hostconn.Link is the whole contract: Done closes when the process ends, Err
// says how, Close ends it. The byte stream is this carrier's own addition —
// hostconn has no shell seam yet (design §5.1.2) — so a caller that starts a
// plain ssh gets the process's terminal here and reads it directly.
type Link struct {
	terminal Terminal

	done chan struct{}

	closeOnce sync.Once
	closeErr  error
	closing   bool

	mu  sync.Mutex
	err error
}

// Done closes when the ssh process has ended, whoever ended it.
func (l *Link) Done() <-chan struct{} { return l.done }

// Err is how the process ended, and is meaningful only after Done is closed. A
// close nocx itself asked for is not an error: the connection ended because the
// person stopped it, and reporting a status for that would put a diagnostic on
// a deliberate act.
func (l *Link) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing {
		return nil
	}
	return l.err
}

// Close ends the process and its terminal. It is idempotent, and its answer is
// the terminal's own — a process that was already gone is not an error.
func (l *Link) Close() error {
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closing = true
		l.mu.Unlock()
		l.closeErr = l.terminal.Close()
	})
	return l.closeErr
}

// Read reads the process's output.
func (l *Link) Read(p []byte) (int, error) { return l.terminal.Read(p) }

// Write writes the person's input to the process.
func (l *Link) Write(p []byte) (int, error) { return l.terminal.Write(p) }

// Resize sets the terminal's size.
func (l *Link) Resize(cols, rows uint16) error { return l.terminal.Resize(cols, rows) }

// wait observes the process's end exactly once.
func (l *Link) wait() {
	err := l.terminal.Wait()
	l.mu.Lock()
	l.err = exitCause(err)
	l.mu.Unlock()
	close(l.done)
}

// exitCause turns how a process ended into the answer Done's reader gets.
func exitCause(err error) error {
	if err == nil {
		return nil
	}
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		if status := coded.ExitCode(); status != 0 {
			return &ExitError{Status: status}
		}
		return nil
	}
	return err
}
