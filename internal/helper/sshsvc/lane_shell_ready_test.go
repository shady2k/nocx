//go:build nocx_local_ssh

package sshsvc_test

// C9's shell-or-exec fact on a connection that has no interactive shell channel.
//
// A readopted remote-helper session reaches its old helper through an `ssh.lane`
// exec channel on this machine's helper connection; no `OpenShell` ever ran on
// that link. The far-helper registry still needs the link's confirmed channel
// before it may install a new build (C9), so an accepted exec lane must publish
// `shellReady` exactly as an accepted shell channel does — and keep it clear
// when the exec request is refused or the caller withdrew before the answer
// reached it.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/waittest"
)

// collectConnEvents drains the stand's connection observations for the test
// and stops its goroutine at cleanup, so no collector outlives the test.
func collectConnEvents(t *testing.T, stand *stand) *connLog {
	t.Helper()
	events := &connLog{}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			select {
			case ev := <-stand.connEvents:
				events.add(ev)
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	return events
}

func TestALanePublishesShellReadyForItsExecChannel(t *testing.T) {
	t.Run("accepted exec", func(t *testing.T) {
		const password = "correct horse battery staple"
		f := newFixture(t, password, newSigner(t))
		f.execPeer = func(in io.Reader, _ io.Writer) int {
			buf := make([]byte, 256)
			for {
				if _, err := in.Read(buf); err != nil {
					return 0
				}
			}
		}
		stand := newStand(t, &coordinator{
			password: password, verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint(),
		})
		events := collectConnEvents(t, stand)
		params := laneParams(t, f)
		if _, err := stand.client.ConnectionID(context.Background(), params.Destination); err != nil {
			t.Fatalf("subscribe to the lane's connection: %v", err)
		}

		lane, err := stand.client.OpenLane(context.Background(), params)
		if err != nil {
			t.Fatalf("open lane: %v", err)
		}
		var ready proto.ConnectionStateEvent
		waittest.WaitForDetail(t, "the lane's accepted exec channel to publish shellReady", func() string {
			return fmt.Sprintf("connection events = %+v", events.all())
		}, func() bool {
			for _, ev := range events.all() {
				if ev.State == proto.ConnectionConnected && ev.ShellReady {
					ready = ev
					return true
				}
			}
			return false
		})
		if ready.PlainShells != 0 {
			t.Fatalf("accepted exec lane reported plainShells=%d, want 0: it is not a plain shell", ready.PlainShells)
		}

		if err := lane.Close(); err != nil {
			t.Fatalf("close lane: %v", err)
		}
		waittest.WaitForDetail(t, "the lane's close to clear shellReady on the same link", func() string {
			return fmt.Sprintf("connection events = %+v", events.all())
		}, func() bool {
			for _, ev := range events.all() {
				if ev.State == proto.ConnectionConnected && ev.Seq > ready.Seq && !ev.ShellReady {
					return true
				}
			}
			return false
		})
	})

	t.Run("refused exec", func(t *testing.T) {
		const password = "correct horse battery staple"
		// No execPeer, handler or runner: the fixture refuses the exec request.
		f := newFixture(t, password, newSigner(t))
		stand := newStand(t, &coordinator{
			password: password, verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint(),
		})
		events := collectConnEvents(t, stand)

		params := laneParams(t, f)
		connectionID, err := stand.client.ConnectionID(context.Background(), params.Destination)
		if err != nil {
			t.Fatalf("subscribe to the lane's connection: %v", err)
		}
		if _, err := stand.client.OpenLane(context.Background(), params); err == nil {
			t.Fatal("a lane whose exec request was refused opened without an error")
		}
		// The refused exec releases the connection's only reference, so the
		// supervisor reports the link ENDED after the refusal. Waiting for
		// that event — on the same connection and ordered after the refusal —
		// ensures any temporary regression that published ShellReady=true is
		// observed before the whole interval is checked.
		waittest.WaitForDetail(t, "the refused exec's connection to report its end", func() string {
			return fmt.Sprintf("connection events = %+v", events.all())
		}, func() bool {
			for _, ev := range events.all() {
				if ev.ConnectionID == connectionID && ev.State == proto.ConnectionEnded {
					return true
				}
			}
			return false
		})
		for _, ev := range events.all() {
			if ev.ConnectionID == connectionID && ev.ShellReady {
				t.Fatalf("a refused exec channel published shellReady: %+v", ev)
			}
		}
	})

	t.Run("withdrawn caller", func(t *testing.T) {
		const password = "correct horse battery staple"
		f := newFixture(t, password, newSigner(t))
		execRequested := make(chan struct{})
		releaseReply := make(chan struct{})
		var requestedOnce sync.Once
		f.beforeExecReply = func() {
			requestedOnce.Do(func() { close(execRequested) })
			<-releaseReply
		}
		laneClosed := make(chan struct{})
		var closedOnce sync.Once
		f.execPeer = func(in io.Reader, _ io.Writer) int {
			buf := make([]byte, 256)
			for {
				if _, err := in.Read(buf); err != nil {
					closedOnce.Do(func() { close(laneClosed) })
					return 0
				}
			}
		}
		stand := newStand(t, &coordinator{
			password: password, verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint(),
		})
		events := collectConnEvents(t, stand)
		params := laneParams(t, f)
		connectionID, err := stand.client.ConnectionID(context.Background(), params.Destination)
		if err != nil {
			t.Fatalf("subscribe to the lane's connection: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		opened := make(chan error, 1)
		go func() {
			_, openErr := stand.client.OpenLane(ctx, params)
			opened <- openErr
		}()
		select {
		case <-execRequested:
		case <-t.Context().Done():
			t.Fatal("the SSH server did not receive the exec request")
		}
		cancel()
		select {
		case openErr := <-opened:
			if !errors.Is(openErr, context.Canceled) {
				t.Fatalf("withdrawn lane open = %v, want context canceled", openErr)
			}
		case <-t.Context().Done():
			t.Fatal("the withdrawn lane open did not return")
		}
		// The barrier request is answered only after the read loop has read
		// the cancel frame that preceded it, so the helper's delivery decision
		// is settled before the server accepts the exec request below.
		if _, err := stand.client.ConnectionID(context.Background(), params.Destination); err != nil {
			t.Fatalf("barrier after canceling the lane: %v", err)
		}
		close(releaseReply)

		waittest.WaitForDetail(t, "the withdrawn lane to close its exec channel", func() string {
			return fmt.Sprintf("connection events = %+v", events.all())
		}, func() bool {
			select {
			case <-laneClosed:
				return true
			default:
				return false
			}
		})
		waittest.WaitForDetail(t, "the withdrawn lane's connection to report its end", func() string {
			return fmt.Sprintf("connection events = %+v", events.all())
		}, func() bool {
			for _, ev := range events.all() {
				if ev.ConnectionID == connectionID && ev.State == proto.ConnectionEnded {
					return true
				}
			}
			return false
		})
		for _, ev := range events.all() {
			if ev.ConnectionID == connectionID && ev.ShellReady {
				t.Fatalf("a withdrawn lane published shellReady: %+v", ev)
			}
		}
	})
}
