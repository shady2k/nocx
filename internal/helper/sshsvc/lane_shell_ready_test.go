//go:build nocx_local_ssh

package sshsvc_test

// C9's shell-or-exec fact on a connection that has no interactive shell channel.
//
// A readopted remote-helper session reaches its old helper through an `ssh.lane`
// exec channel on this machine's helper connection; no `OpenShell` ever ran on
// that link. The far-helper registry still needs the link's confirmed channel
// before it may install a new build (C9), so an accepted exec lane must publish
// `shellReady` exactly as an accepted shell channel does — and keep it clear
// when the exec request is refused.

import (
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/waittest"
)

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
		events := &connLog{}
		go func() {
			for ev := range stand.connEvents {
				events.add(ev)
			}
		}()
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
		events := &connLog{}
		go func() {
			for ev := range stand.connEvents {
				events.add(ev)
			}
		}()

		params := laneParams(t, f)
		if _, err := stand.client.ConnectionID(context.Background(), params.Destination); err != nil {
			t.Fatalf("subscribe to the lane's connection: %v", err)
		}
		if _, err := stand.client.OpenLane(context.Background(), params); err == nil {
			t.Fatal("a lane whose exec request was refused opened without an error")
		}
		waittest.WaitForDetail(t, "the connection to report its refused exec as connected without shellReady", func() string {
			return fmt.Sprintf("connection events = %+v", events.all())
		}, func() bool {
			for _, ev := range events.all() {
				if ev.State == proto.ConnectionConnected || ev.State == proto.ConnectionEnded {
					return true
				}
			}
			return false
		})
		for _, ev := range events.all() {
			if ev.ShellReady {
				t.Fatalf("a refused exec channel published shellReady: %+v", ev)
			}
		}
	})
}
