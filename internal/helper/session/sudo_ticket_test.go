package session

import (
	"bytes"
	"context"
	"io"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/sudoask"
)

type sudoTestCarrier struct {
	Sink
	ask func(context.Context, string, any) error
}

func (c *sudoTestCarrier) Ask(ctx context.Context, _ string, op string, _ any, result any) error {
	return c.ask(ctx, op, result)
}

func TestSudoTicketWriterBindingIncludesTheExactAttachment(t *testing.T) {
	first := &sudoTestCarrier{}
	second := &sudoTestCarrier{}
	writer := proto.SubscriberID("writer")
	pane := &hostSession{
		writer: &writer, writerAtt: "first",
		attachments: map[proto.AttachmentID]*attachment{
			"first": {sink: first, subscriber: writer},
		},
	}
	if !pane.ownsSudoWriterLocked(first, "first") {
		t.Fatal("the current input owner cannot prepare a protected command")
	}
	if pane.ownsSudoWriterLocked(second, "first") || pane.ownsSudoWriterLocked(first, "unknown") {
		t.Fatal("a different input owner could use the same protected command")
	}
	pane.writerAtt = "second"
	pane.attachments["second"] = &attachment{sink: first, subscriber: writer}
	if pane.ownsSudoWriterLocked(first, "first") || !pane.ownsSudoWriterLocked(first, "second") {
		t.Fatal("the old grant outlived replacement on the same carrier")
	}
}

type sudoTestProcess struct {
	Process
	group int
	err   error
}

func (p sudoTestProcess) ForegroundProcessGroup() (int, error) { return p.group, p.err }

func TestSudoTicketRequiresForegroundProcess(t *testing.T) {
	t.Run("kernel refused", func(t *testing.T) {
		pane := &hostSession{proc: sudoTestProcess{err: syscall.ENOTTY}}
		if pane.sudoForeground(1) {
			t.Fatal("a missing foreground job was accepted")
		}
	})
	t.Run("invalid peer", func(t *testing.T) {
		pane := &hostSession{proc: sudoTestProcess{group: 1}}
		if pane.sudoForeground(0) {
			t.Fatal("a missing peer identity was accepted")
		}
	})
}

func TestSudoTicketDetachCancelsTheLiveReversePrompt(t *testing.T) {
	ctx := t.Context()
	peers := coordinator.SystemPeerCredentials{}
	presented := make(chan struct{})
	withdrawn := make(chan struct{})
	carrier := &sudoTestCarrier{ask: func(ctx context.Context, op string, result any) error {
		if start, ok := result.(*proto.SudoStartResult); ok && op == proto.OpCheckSudoStart {
			start.Started = true
			return nil
		}
		close(presented)
		<-ctx.Done()
		close(withdrawn)
		return ctx.Err()
	}}
	pane, broker := newSudoTestPane(t, carrier)
	reply, err := pane.openSudoTicket(ctx, broker, carrier, proto.SudoTicketRef{Attempt: "att-0000000000000001"})
	if err != nil {
		t.Fatal(err)
	}
	askDone := make(chan error, 1)
	var received bytes.Buffer
	go func() {
		askDone <- sudoask.RunAskpass(ctx, reply.AskpassPath, &received, peers, coordinator.SelfUID(), nil)
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-presented:
	case err = <-askDone:
		t.Fatalf("askpass ended before a prompt appeared: %v", err)
	case <-timer.C:
		t.Fatal("askpass did not reach the writer's carrier")
	}
	if released, detached := pane.detach(carrier, "first"); !released || !detached {
		t.Fatal("detach did not release the writer")
	}
	select {
	case <-withdrawn:
	case <-timer.C:
		t.Fatal("old carrier's prompt was left waiting")
	}
	select {
	case err = <-askDone:
		if err == nil || received.Len() != 0 {
			t.Fatal("detached askpass received material")
		}
	case <-timer.C:
		t.Fatal("local askpass stayed blocked")
	}
	if err = sudoask.RunAskpass(ctx, reply.AskpassPath, io.Discard, peers, coordinator.SelfUID(), nil); err == nil {
		t.Fatal("the detached ticket was reopened")
	}
}

func TestSudoTicketAnswersOnlyAfterTheStartProof(t *testing.T) {
	peers := coordinator.SystemPeerCredentials{}
	var started, challenged atomic.Bool
	carrier := &sudoTestCarrier{ask: func(_ context.Context, op string, result any) error {
		switch output := result.(type) {
		case *proto.SudoStartResult:
			if op != proto.OpCheckSudoStart {
				return errSudoTicketUnavailable
			}
			output.Started = started.Load()
		case *proto.SudoPasswordAnswer:
			if op != proto.OpAskSudoPassword {
				return errSudoTicketUnavailable
			}
			challenged.Store(true)
			output.Password = []byte("test-pam-value")
		}
		return nil
	}}
	pane, broker := newSudoTestPane(t, carrier)
	reply, err := pane.openSudoTicket(t.Context(), broker, carrier, proto.SudoTicketRef{Attempt: "att-0000000000000001"})
	if err != nil {
		t.Fatal(err)
	}
	if err = sudoask.RunAskpass(t.Context(), reply.AskpassPath, io.Discard, peers, coordinator.SelfUID(), nil); err == nil || challenged.Load() {
		t.Fatal("the helper asked for a password before the command started")
	}
	started.Store(true)
	var answer bytes.Buffer
	if err = sudoask.RunAskpass(t.Context(), reply.AskpassPath, &answer, peers, coordinator.SelfUID(), nil); err != nil {
		t.Fatal(err)
	}
	if !challenged.Load() || answer.String() != "test-pam-value\n" {
		t.Fatal("the approved password did not reach the waiting askpass pipe")
	}
}

func newSudoTestPane(t *testing.T, carrier sudoCarrier) (*hostSession, *sudoask.Broker) {
	t.Helper()
	dir, err := os.MkdirTemp("", "hs-sudo-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	broker, err := sudoask.New(sudoask.Config{Dir: dir, UID: coordinator.SelfUID(), Exe: exe, Peers: coordinator.SystemPeerCredentials{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broker.Close)
	group, err := syscall.Getpgid(0)
	if err != nil {
		t.Fatal(err)
	}
	writer := proto.SubscriberID("writer")
	return &hostSession{
		proc: sudoTestProcess{group: group}, now: time.Now,
		writer: &writer, writerAtt: "first",
		attachments: map[proto.AttachmentID]*attachment{"first": {sink: carrier, subscriber: writer}},
	}, broker
}
