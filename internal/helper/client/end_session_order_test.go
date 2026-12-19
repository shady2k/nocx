package client_test

// nocx-xn63t.6.4: nocx-xn63t.6.3 fixed internal/app's hostHelper closing its
// shared client the instant a git-binding-free session's git.open touched
// it. That fix let helperRegistry.SessionEnded close the SAME shared client
// the instant a session ends — and AttachedSession.EndSession (this
// package) used to mark the attachment finished BEFORE it had even sent the
// far helper the close-session request that removes the session on ITS
// side: a.finish() ran first, close(a.done) unblocked SessionEnded's own
// watcher, and only THEN did the very next line call CloseSession. A
// coordinator that reacted to that Done() by closing the connection first —
// which SessionEnded now legitimately does when no git binding holds it
// open — could close the transport before the close-session request ever
// reached the wire. The far helper then never heard it, and kept listing
// the session until its own unclaimed-session TTL swept it — minutes past
// e2e/remote-coordinator-reclaim.spec.ts's 60s bound.
//
// This file proves the ordering directly and deterministically: the far
// helper's close-session handler is held open until this test releases it,
// and the assertion is that AttachedSession.Done() has NOT fired while that
// handler is still holding the request — i.e. the round trip this
// coordinator owes the far helper completes BEFORE anything downstream can
// see this session as over. The second half proves the actual product
// requirement the bead names: queried on the FAR SIDE, over a FRESH
// connection, the session is gone once EndSession returns.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/log/logtest"
)

// delayedSessionOperation holds one operation on a real helper service.
// Embedding keeps the wrapped service's data planes and response observer.
type delayedSessionOperation struct {
	*session.Service
	op      string
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func (d *delayedSessionOperation) Call(ctx context.Context, op string, params json.RawMessage) (any, error) {
	if op != d.op {
		return d.Service.Call(ctx, op, params)
	}
	// Let the helper publish exit or detach before withholding its answer.
	result, err := d.Service.Call(ctx, op, params)
	d.hold()
	return result, err
}

func (d *delayedSessionOperation) hold() {
	d.once.Do(func() { close(d.reached) })
	<-d.release
}

// hostedSessionWithDelayedOperation builds a helper peer, shared across every
// connection dialed against it (cmd/nocx-helper's own shape: one session
// service, many connections).
func hostedSessionWithDelayedOperation(t *testing.T, wrap *delayedSessionOperation) func(in io.Reader, out io.Writer) int {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return func(in io.Reader, out io.Writer) int {
		h := hostFor(in, out, log)
		h.Register(wrap)
		release := wrap.Service.Bind(h)
		defer release()
		if err := h.Serve(context.Background()); err != nil {
			return 1
		}
		return 0
	}
}

// dialFreshInventoryClient opens a SEPARATE connection to the same shared
// daemon, independent of whatever connection this test's own attachment
// rode — the far-side observation the bead demands, never inferred from the
// primary client's own state.
func dialFreshInventoryClient(t *testing.T, peer func(in io.Reader, out io.Writer) int) *client.Client {
	t.Helper()
	conn := newFakeConn(peer)
	c, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dialing a fresh inventory connection: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestEndSessionReportsLostConnectionBeforeResponse(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := session.New(session.Options{
		Generation: "testhash", Spawner: session.NewLocalSpawner(log, session.Shell{Path: "/bin/sh"}, ""),
		Inspector: session.NewInspector(), Log: log, Limits: session.DefaultLimits(),
	})
	t.Cleanup(svc.Close)
	wrap := &delayedSessionOperation{Service: svc, op: proto.OpCloseSession, reached: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(wrap.release) })
	defer release()
	conn := newFakeConn(hostedSessionWithDelayedOperation(t, wrap))
	c, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	var spawned proto.SpawnResult
	if spawnErr := c.Call(context.Background(), proto.ServiceSession, proto.OpSpawn, proto.SpawnParams{Cols: 80, Rows: 24}, &spawned); spawnErr != nil {
		t.Fatal(spawnErr)
	}
	a, err := c.Attach(context.Background(), proto.AttachParams{Subscriber: proto.SubscriberID("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"), Session: spawned.Entry.Session, Fresh: true, RequestWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- a.EndSession(context.Background()) }()
	select {
	case <-wrap.reached:
	case <-time.After(5 * time.Second):
		t.Fatal("close not received")
	}
	conn.lose(errors.New("connection lost"))
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("lost response reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("close did not return")
	}
	release()
	select {
	case <-a.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("attachment did not finish")
	}
}

func TestEndSessionTellsTheFarHelperBeforeTheAttachmentReportsDone(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := session.New(session.Options{
		Generation: "testhash",
		Spawner:    session.NewLocalSpawner(log, session.Shell{Path: "/bin/sh"}, ""),
		Inspector:  session.NewInspector(),
		Log:        log,
		Limits:     session.DefaultLimits(),
	})
	t.Cleanup(svc.Close)
	wrap := &delayedSessionOperation{Service: svc, op: proto.OpCloseSession, reached: make(chan struct{}), release: make(chan struct{})}
	peer := hostedSessionWithDelayedOperation(t, wrap)

	c, err := client.Dial(context.Background(), client.Config{
		Exec: newFakeConn(peer), Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	var spawned proto.SpawnResult
	if spawnErr := c.Call(context.Background(), proto.ServiceSession, proto.OpSpawn, proto.SpawnParams{Cols: 80, Rows: 24}, &spawned); spawnErr != nil {
		t.Fatalf("spawn: %v", spawnErr)
	}
	attached, err := c.Attach(context.Background(), proto.AttachParams{
		Subscriber: proto.SubscriberID("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"),
		Session:    spawned.Entry.Session, Fresh: true, RequestWrite: true,
	})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	t.Cleanup(func() { _ = attached.Close() })

	endSessionDone := make(chan error, 1)
	go func() { endSessionDone <- attached.EndSession(context.Background()) }()

	select {
	case <-wrap.reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the far helper never received the close-session request")
	}

	// THE ASSERTION: the far helper is holding the close-session request
	// right now (wrap.release has not been closed), and the attachment must
	// not yet report itself done — a watcher reacting to Done() here, the
	// way helperRegistry.SessionEnded does, must not be able to close the
	// connection before this round trip has even been answered.
	select {
	case <-attached.Done():
		t.Fatal("the attachment reported Done() while the close-session request was still in flight to the far helper — a watcher on Done() could close the connection before the far helper ever heard it")
	default:
	}

	close(wrap.release)

	select {
	case endErr := <-endSessionDone:
		if endErr != nil {
			t.Fatalf("EndSession: %v", endErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("EndSession did not return after the far helper's close-session handler was released")
	}

	select {
	case <-attached.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the attachment never reported Done() after EndSession returned")
	}

	// THE PRODUCT REQUIREMENT ITSELF, checked on the far side over a FRESH
	// connection: the session this coordinator just ended is gone from the
	// far helper's own inventory, not merely absent from this client's.
	inv := dialFreshInventoryClient(t, peer)
	entries, err := inv.Sessions(context.Background())
	if err != nil {
		t.Fatalf("reading the far helper's inventory: %v", err)
	}
	for _, e := range entries {
		if e.HostSessionID.Session == spawned.Entry.Session.Session {
			t.Fatalf("the far helper still lists a session this coordinator already ended: %+v", e)
		}
	}
}

func TestDetachWaitsForReplyBeforeCarrierRelease(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost bool
	}{
		{name: "confirmed"},
		{name: "carrier lost before reply", lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testCtx, _ := logtest.New(t)
			ctx, cancel := context.WithTimeout(testCtx, 10*time.Second)
			defer cancel()
			log := logtest.Slog(t)
			svc := session.New(session.Options{
				Generation: "testhash",
				Spawner: session.NewLocalSpawner(log, session.Shell{
					Path: "/bin/sh",
					Args: []string{"-c", `
printf 'shell-ready\n'
read -r reply
printf 'original-shell: %s\n' "$reply"
read -r finish
`},
				}, ""),
				Inspector: session.NewInspector(),
				Log:       log,
				Limits:    session.DefaultLimits(),
			})
			t.Cleanup(svc.Close)
			wrap := &delayedSessionOperation{
				Service: svc, op: proto.OpDetach, reached: make(chan struct{}), release: make(chan struct{}),
			}
			release := sync.OnceFunc(func() { close(wrap.release) })
			defer release()
			peer := hostedSessionWithDelayedOperation(t, wrap)
			lane := newFakeConn(peer)
			c, err := client.Dial(ctx, client.Config{
				Exec: lane, Command: "/opt/nocx-helper", ExpectHash: "testhash", Log: log,
			})
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			t.Cleanup(func() { _ = c.Close() })

			var spawned proto.SpawnResult
			if spawnErr := c.Call(ctx, proto.ServiceSession, proto.OpSpawn, proto.SpawnParams{Cols: 80, Rows: 24}, &spawned); spawnErr != nil {
				t.Fatalf("spawn: %v", spawnErr)
			}
			attached, err := c.Attach(ctx, proto.AttachParams{
				Subscriber: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				Session:    spawned.Entry.Session, Fresh: true, RequestWrite: true,
			})
			if err != nil {
				t.Fatalf("attach: %v", err)
			}
			waitForDetachShellLine(t, ctx, attached, "shell-ready")

			// Like monitorExit's transport-loss cleanup, the attachment's Done
			// authorizes this watcher to close the carrier it was using.
			released := make(chan error, 1)
			go func() {
				select {
				case <-attached.Done():
					released <- c.Close()
				case <-ctx.Done():
				}
			}()
			detached := make(chan error, 1)
			go func() { detached <- attached.Close() }()

			select {
			case <-wrap.reached:
			case detachErr := <-detached:
				t.Fatalf("detach returned before the helper reached its reply: %v", detachErr)
			case <-ctx.Done():
				t.Fatal("the helper did not reach the detach reply")
			}
			select {
			case <-attached.Done():
				t.Fatal("attachment published Done while the helper's detach reply was still held")
			default:
			}

			if tc.lost {
				lane.lose(io.ErrUnexpectedEOF)
			} else {
				release()
			}
			select {
			case detachErr := <-detached:
				switch {
				case tc.lost && !errors.Is(detachErr, client.ErrLost):
					t.Fatalf("detach without a reply = %v, want ErrLost", detachErr)
				case !tc.lost && detachErr != nil:
					t.Fatalf("confirmed detach: %v", detachErr)
				}
			case <-ctx.Done():
				t.Fatal("detach did not settle")
			}
			select {
			case releaseErr := <-released:
				if releaseErr != nil {
					t.Fatalf("releasing the carrier: %v", releaseErr)
				}
			case <-ctx.Done():
				t.Fatal("Done did not release the carrier after detach settled")
			}
			release()

			reconnect := dialFreshInventoryClient(t, peer)
			reattached, err := reconnect.Attach(ctx, proto.AttachParams{
				Subscriber: "cccccccccccccccccccccccccccccccc",
				Session:    spawned.Entry.Session, Offset: spawned.Entry.Window.Base, RequestWrite: true,
			})
			if err != nil {
				t.Fatalf("reattach to the original shell: %v", err)
			}
			if _, err := reattached.Write([]byte("reconnected\n")); err != nil {
				t.Fatalf("write to the reattached shell: %v", err)
			}
			waitForDetachShellLine(t, ctx, reattached, "original-shell: reconnected")
		})
	}
}

func waitForDetachShellLine(t *testing.T, ctx context.Context, attached *client.AttachedSession, want string) {
	t.Helper()
	matched := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(attached)
		for scanner.Scan() {
			if scanner.Text() == want {
				matched <- true
				return
			}
		}
		matched <- false
	}()
	select {
	case found := <-matched:
		if !found {
			t.Fatalf("shell stream ended before %q", want)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for shell output %q: %v", want, ctx.Err())
	}
}
