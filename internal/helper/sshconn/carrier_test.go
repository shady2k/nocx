//go:build nocx_local_ssh

package sshconn

// The carrier's translation layer, asserted where it can be asserted without a
// server: which of the library's errors means "a person must decide", which
// means "no retry can help", and which means "the transport is gone and the
// next attempt may work".
//
// This is the table nocx-oalo1.4.2's DONE WHEN names — a refused sign-in and a
// changed host key read failed with no retry, a transport error reads
// reconnecting — and the reason it is a table rather than four assertions at
// four call sites: the supervisor never sees an x/crypto type, so this is the
// only place the mapping exists.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/ssh"
	gossh "golang.org/x/crypto/ssh"
)

func TestDialFailureMapsTheLibrarysErrors(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		event hostconn.Event
	}{
		{
			name:  "an unknown host key is a question for a person",
			err:   &ssh.ErrUnknownHostKey{Addr: "host:22", Fingerprint: "SHA256:x"},
			event: hostconn.Event{Kind: hostconn.NeedsPerson, Wait: hostconn.WaitHostKey},
		},
		{
			name:  "a changed host key is a failure no retry may touch",
			err:   &ssh.ErrHostKeyMismatch{Addr: "host:22", Fingerprint: "SHA256:x"},
			event: hostconn.Event{Kind: hostconn.Refused, Cause: hostconn.CauseHostKeyChanged},
		},
		{
			name:  "a refused sign-in is a failure no retry may touch",
			err:   &ssh.ErrAuthFailed{User: "dev", Host: "host", Err: errors.New("unable to authenticate")},
			event: hostconn.Event{Kind: hostconn.Refused, Cause: hostconn.CauseAuthRejected},
		},
		{
			name:  "a lost SSH banner is retryable even inside the auth wrapper",
			err:   &ssh.ErrAuthFailed{Err: fmt.Errorf("ssh: handshake failed: %w", io.EOF)},
			event: hostconn.Event{Kind: hostconn.Lost, Cause: hostconn.CauseLostLink},
		},
		{
			name:  "a socket error during the handshake remains retryable",
			err:   &ssh.ErrAuthFailed{Err: &net.OpError{Op: "read", Net: "tcp", Err: net.ErrClosed}},
			event: hostconn.Event{Kind: hostconn.Lost, Cause: hostconn.CauseLostLink},
		},
		{
			name: "a sealed vault still needs action when the handshake wraps the refusal",
			err: &ssh.ErrAuthFailed{User: "dev", Host: "host", Err: &proto.Refusal{
				Code: proto.ErrCodeVaultSealed, Message: "the vault is sealed",
			}},
			event: hostconn.Event{Kind: hostconn.NeedsPerson, Wait: hostconn.WaitVaultUnlock},
		},
		{
			name:  "nothing to offer is this side's configuration, not the host's answer",
			err:   &ssh.ErrNoAuthMethod{User: "dev", Host: "host", Mode: "publicKey"},
			event: hostconn.Event{Kind: hostconn.Refused, Cause: hostconn.CauseNoAuthMethod},
		},
		{
			// THIS SIDE'S STORE, NOT THE FAR SIDE'S ANSWER, and still a
			// refusal: re-dialing would read the same file again. It must
			// never be NeedsPerson — first contact is a question a person
			// can answer, and a file nobody can read is not.
			name: "a known_hosts store that does not parse is a refusal carrying path and line",
			err:  fmt.Errorf("ssh: handshake failed: %w", &ssh.ErrKnownHostsParse{Path: "/home/dev/.ssh/known_hosts", Line: 2}),
			event: hostconn.Event{
				Kind:       hostconn.Refused,
				Cause:      hostconn.CauseKnownHostsInvalid,
				KnownHosts: hostconn.KnownHostsIssue{Path: "/home/dev/.ssh/known_hosts", Line: 2},
			},
		},
		{
			name: "an unreadable known_hosts store carries path with zero line",
			err:  &ssh.ErrKnownHostsParse{Path: "/home/dev/.ssh/known_hosts"},
			event: hostconn.Event{
				Kind:       hostconn.Refused,
				Cause:      hostconn.CauseKnownHostsInvalid,
				KnownHosts: hostconn.KnownHostsIssue{Path: "/home/dev/.ssh/known_hosts", Line: 0},
			},
		},
		{
			name:  "a transport that did not come up may be retried",
			err:   fmt.Errorf("dial 10.0.0.1:22: %w", errors.New("connection refused")),
			event: hostconn.Event{Kind: hostconn.Lost, Cause: hostconn.CauseLostLink},
		},
	}
	for _, c := range cases {
		if got := dialFailure(c.err); got != c.event {
			t.Errorf("%s: reads %v, want %v", c.name, got, c.event)
		}
	}
}

// TestAFailedDialIsNotRefusedWithoutEvidence is the boundary the owner's report
// was about: a failure nobody classified must never become "the far side
// refused", because that is a sentence that sends a person to look at a host.
func TestAFailedDialIsNotRefusedWithoutEvidence(t *testing.T) {
	got := dialFailure(errors.New("read tcp 127.0.0.1:5000->10.0.0.1:22: read: operation timed out"))
	if got.Kind == hostconn.Refused {
		t.Fatalf("an unclassified transport failure reads as a refusal: %v", got)
	}
}

// TestThePlanKeyIsThePoolsOwnDerivation is nocx-oalo1.4.4's "one function
// derives the connection key": the value the supervisor keys its state by IS
// the value the pool keys its table by, for the destination and for every hop.
func TestThePlanKeyIsThePoolsOwnDerivation(t *testing.T) {
	spec := ssh.PooledSpec{
		Host: "target.example", Port: 2222, User: "dev", Identity: "cred-7",
		Route: []ssh.PooledHop{
			{Host: "bastion.example", Port: 22, User: "jump", Identity: "jump-key"},
			{Host: "inner.example", Port: 22, User: "hop", Identity: "hop-key"},
		},
	}
	plan := PlanFor(spec)
	if plan.Key != spec.Key() {
		t.Fatalf("the supervisor keys by %+v and the pool by %+v: two derivations of one connection", plan.Key, spec.Key())
	}
	want := ssh.RouteKeys(spec.Route)
	if len(plan.Route) != len(want) {
		t.Fatalf("the plan carries %d hop keys, want %d", len(plan.Route), len(want))
	}
	for i := range want {
		if plan.Route[i] != want[i] {
			t.Fatalf("hop %d: the supervisor keys by %+v and the pool by %+v", i, plan.Route[i], want[i])
		}
	}

	// And the components are the ones that decide "same connection": the same
	// endpoint and account, a different principal, is a different key.
	other := spec
	other.Identity = "cred-8"
	if other.Key() == spec.Key() {
		t.Fatal("two principals on one endpoint derive one key: a connection would be shared across credentials")
	}
	// A different route is a different key too.
	routed := spec
	routed.Route = spec.Route[:1]
	if routed.Key() == spec.Key() {
		t.Fatal("two routes to one endpoint derive one key: a connection would be shared across bastions")
	}
}

func TestPreparationFailureReportsItsConnectionState(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want hostconn.Event
	}{
		{"network", errors.New("route unavailable"), hostconn.Event{Kind: hostconn.Lost, Cause: hostconn.CauseLostLink}},
		{"authentication", &ssh.ErrAuthFailed{User: "dev", Host: "target", Err: errors.New("rejected")}, hostconn.Event{Kind: hostconn.Refused, Cause: hostconn.CauseAuthRejected}},
		{"host key question", &ssh.ErrUnknownHostKey{Addr: "target:22", Fingerprint: "SHA256:x"}, hostconn.Event{Kind: hostconn.NeedsPerson, Wait: hostconn.WaitHostKey}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := ssh.PooledSpec{Host: "target", Port: 22, User: "dev", Prepare: func(context.Context) (*gossh.ClientConfig, []ssh.PooledHop, error) { return nil, nil, tc.err }}
			var events []hostconn.Event
			_, err := new(Carrier).Dial(context.Background(), PlanFor(spec), func(ev hostconn.Event) { events = append(events, ev) })
			if !errors.Is(err, tc.err) {
				t.Fatalf("Dial error=%v, want %v", err, tc.err)
			}
			if len(events) != 1 || events[0] != tc.want {
				t.Fatalf("Prepare failure events=%v, want [%v]", events, tc.want)
			}
			carrier := NewWithOptions(nil, log.NewSlogAdapter(nil), Options{Clock: hostconntest.New()})
			release := carrier.RetainConnection(spec.Key(), "auto")
			defer release()
			_, err = carrier.Acquire(context.Background(), spec)
			if !errors.Is(err, tc.err) {
				t.Fatalf("Acquire error=%v, want %v", err, tc.err)
			}
			got := carrier.conns.Supervisor(spec.Key()).Current()
			switch tc.want.Kind {
			case hostconn.Lost:
				if got.Kind != hostconn.Reconnecting {
					t.Fatalf("network preparation failure left %v, want reconnecting", got)
				}
			case hostconn.Refused:
				if got.Kind != hostconn.Failed {
					t.Fatalf("terminal preparation failure left %v, want failed", got)
				}
			case hostconn.NeedsPerson:
				if got.Kind != hostconn.WaitingPerson {
					t.Fatalf("question preparation failure left %v, want waiting_person", got)
				}
			}
		})
	}
}
