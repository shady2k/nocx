package plainssh

// The system-ssh carrier's own half of the contract (design §5.1.2, §5.6): it
// starts the ssh the plan names, carries the terminal's bytes, and reports the
// process's end — with OpenSSH's 255 read as "ssh ended with an error" and
// never as a drop nobody observed.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
)

// exitStatus is what a process's Wait answers with when it ended by itself: the
// status, in the shape os/exec's ExitError exposes.
type exitStatus int

func (e exitStatus) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

// fakeTerminal is one PTY the carrier can write to and read from, whose process
// exits when the test says so.
type fakeTerminal struct {
	in  bytes.Buffer
	out bytes.Buffer

	mu     sync.Mutex
	cols   uint16
	rows   uint16
	closed bool

	// exit is closed by the test (or by Close) to end the process.
	exit    chan struct{}
	waitErr error
}

func newFakeTerminal(output string) *fakeTerminal {
	term := &fakeTerminal{exit: make(chan struct{})}
	term.out.WriteString(output)
	return term
}

func (f *fakeTerminal) Read(p []byte) (int, error)  { return f.out.Read(p) }
func (f *fakeTerminal) Write(p []byte) (int, error) { return f.in.Write(p) }

func (f *fakeTerminal) Resize(cols, rows uint16) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cols, f.rows = cols, rows
	return nil
}

func (f *fakeTerminal) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.finish(nil)
	return nil
}

// finish ends the process with the given error, exactly once.
func (f *fakeTerminal) finish(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case <-f.exit:
		return
	default:
	}
	f.waitErr = err
	close(f.exit)
}

func (f *fakeTerminal) Wait() error {
	<-f.exit
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waitErr
}

func (f *fakeTerminal) wasClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// fakeSpawner remembers the command it was asked to start.
type fakeSpawner struct {
	command  Command
	terminal *fakeTerminal
	err      error
	started  bool
}

func (s *fakeSpawner) Start(_ context.Context, command Command) (Terminal, error) {
	if s.err != nil {
		return nil, s.err
	}
	s.started = true
	s.command = command
	return s.terminal, nil
}

// loggerFor is the logger these tests run with: private to the test and printed
// only when it fails.
func loggerFor(t *testing.T) log.Logger {
	t.Helper()
	_, logger := logtest.New(t)
	return logger
}

// sshProgram writes an executable file standing in for the system's ssh, so
// that a plan naming a path is resolved exactly as it is in the product.
func sshProgram(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // The fake SSH program needs owner execute permission.
		t.Fatalf("write fake ssh: %v", err)
	}
	return path
}

func planWith(command Command) hostconn.Plan {
	return hostconn.Plan{Carrier: CarrierName, Material: command}
}

func TestTheCarrierStatesWhatAProcessCanSay(t *testing.T) {
	c := New(loggerFor(t), &fakeSpawner{})
	if c.Name() != "plain" {
		t.Errorf("Name() = %q, want plain", c.Name())
	}
	if got, want := c.Capabilities(), (hostconn.Capabilities{Stages: false, Liveness: false, Multiplex: false}); got != want {
		t.Errorf("Capabilities() = %+v, want %+v", got, want)
	}
}

func TestDialStartsTheSSHThePlanNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		program := sshProgram(t)
		terminal := newFakeTerminal("")
		spawner := &fakeSpawner{terminal: terminal}
		c := New(loggerFor(t), spawner)

		link, err := c.Dial(context.Background(), planWith(Command{
			Path: program,
			Args: []string{"-p", "2222", "deploy@prod"},
			Cols: 120, Rows: 40,
		}), nil)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		if !spawner.started {
			t.Fatal("the spawner was never asked to start anything")
		}
		if got, want := spawner.command.Args, []string{"-p", "2222", "deploy@prod"}; !reflect.DeepEqual(got, want) {
			t.Errorf("args = %v, want %v", got, want)
		}
		if spawner.command.Cols != 120 || spawner.command.Rows != 40 {
			t.Errorf("size = %dx%d, want 120x40", spawner.command.Cols, spawner.command.Rows)
		}
		if link == nil {
			t.Fatal("Dial = nil link for a started process")
		}
		terminal.finish(nil)
	})
}

func TestTheLinkCarriesTheTerminalsBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		terminal := newFakeTerminal("Last login: today\r\n$ ")
		c := New(loggerFor(t), &fakeSpawner{terminal: terminal})

		dialed, err := c.Dial(context.Background(), planWith(Command{Path: sshProgram(t)}), nil)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		link, ok := dialed.(*Link)
		if !ok {
			t.Fatalf("Dial answered %T, want the carrier's own link", dialed)
		}

		if _, err := link.Write([]byte("ls -la\r")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if got, want := terminal.in.String(), "ls -la\r"; got != want {
			t.Errorf("the process received %q, want %q", got, want)
		}

		buf := make([]byte, len("Last login: today\r\n"))
		if _, err := link.Read(buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got := string(buf); !strings.HasPrefix(got, "Last login: today") {
			t.Errorf("read %q, want the process's output", got)
		}

		if err := link.Resize(80, 24); err != nil {
			t.Fatalf("Resize: %v", err)
		}
		if terminal.cols != 80 || terminal.rows != 24 {
			t.Errorf("terminal size = %dx%d, want 80x24", terminal.cols, terminal.rows)
		}
		terminal.finish(nil)
	})
}

func TestExit255IsAnSSHErrorAndNotADrop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		terminal := newFakeTerminal("")
		c := New(loggerFor(t), &fakeSpawner{terminal: terminal})
		link, err := c.Dial(context.Background(), planWith(Command{Path: sshProgram(t)}), nil)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}

		terminal.finish(exitStatus(255))
		<-link.Done()

		err = link.Err()
		if !errors.Is(err, ErrSSHExit) {
			t.Fatalf("Err = %v, want ErrSSHExit", err)
		}
		var exit *ExitError
		if !errors.As(err, &exit) || exit.Status != 255 {
			t.Fatalf("Err = %v, want an ExitError carrying 255", err)
		}
		// The wording is the design's: OpenSSH's 255 covers a refused sign-in
		// and a configuration mistake as readily as a lost link, so nothing may
		// claim a drop. §5.6.
		if strings.Contains(err.Error(), "drop") || strings.Contains(err.Error(), "lost") {
			t.Errorf("Err = %q, want no claim about the network", err)
		}
	})
}

func TestACleanExitIsNotAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		terminal := newFakeTerminal("")
		c := New(loggerFor(t), &fakeSpawner{terminal: terminal})
		link, err := c.Dial(context.Background(), planWith(Command{Path: sshProgram(t)}), nil)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}

		terminal.finish(nil)
		<-link.Done()
		if err := link.Err(); err != nil {
			t.Errorf("Err = %v, want nil for a clean exit", err)
		}
	})
}

func TestCloseEndsTheProcessAndIsIdempotent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		terminal := newFakeTerminal("")
		c := New(loggerFor(t), &fakeSpawner{terminal: terminal})
		link, err := c.Dial(context.Background(), planWith(Command{Path: sshProgram(t)}), nil)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}

		if err := link.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		<-link.Done()
		if !terminal.wasClosed() {
			t.Error("the terminal was not closed")
		}
		// A connection the person ended is not a failure: no diagnostic on a
		// deliberate act.
		if err := link.Err(); err != nil {
			t.Errorf("Err after Close = %v, want nil", err)
		}
		if err := link.Close(); err != nil {
			t.Errorf("second Close = %v, want nil", err)
		}
	})
}

func TestNoSSHProgramIsATypedRefusal(t *testing.T) {
	c := New(loggerFor(t), &fakeSpawner{terminal: newFakeTerminal("")})
	_, err := c.Dial(context.Background(), planWith(Command{Path: filepath.Join(t.TempDir(), "absent-ssh")}), nil)
	if !errors.Is(err, ErrSSHNotFound) {
		t.Fatalf("err = %v, want ErrSSHNotFound", err)
	}
}

func TestAPlanForAnotherCarrierIsRefused(t *testing.T) {
	c := New(loggerFor(t), &fakeSpawner{terminal: newFakeTerminal("")})
	if _, err := c.Dial(context.Background(), hostconn.Plan{Material: "not a command"}, nil); err == nil {
		t.Fatal("Dial accepted a plan carrying another carrier's material")
	}
	if _, err := New(loggerFor(t), nil).Dial(context.Background(), planWith(Command{Path: sshProgram(t)}), nil); err == nil {
		t.Fatal("Dial accepted a carrier with no terminal factory")
	}
}

func TestASpawnFailureIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spawner := &fakeSpawner{err: errors.New("no pty available")}
		c := New(loggerFor(t), spawner)
		if _, err := c.Dial(context.Background(), planWith(Command{Path: sshProgram(t)}), nil); err == nil {
			t.Fatal("Dial = no error, want the spawn failure")
		}
	})
}
