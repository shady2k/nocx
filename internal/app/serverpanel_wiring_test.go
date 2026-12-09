package app

// The panel's binary is FOUND, not assumed: nocx installs nothing, so "there is
// no davish" is an ordinary state of a machine and one the panel has to be able
// to say (`davish not installed`) instead of framing nothing.
//
// An explicit NOCX_DAVISH_BIN that names no file is the same emptiness and not a
// path to pass on: a build pointed at a checkout that moved would otherwise
// start a child per tab, each of them failing at exec time with nothing a person
// can read.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/serverpanel"
)

func TestDavishBinary_AnExplicitPathThatIsNotThereIsNoBinary(t *testing.T) {
	got, reason := (serverpanel.Locator{Env: "/nonexistent/davish"}).Executable()
	if got != "" || reason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("Executable() = %q, %q; want empty path and davish not installed", got, reason)
	}
}

// The paired half: on a machine where the binary IS there, the same call has to
// find it. A test that only ever proved the missing case would go on passing if
// the lookup silently answered "" for everything — which is exactly the state
// the panel draws as "not installed" on every host.
//
// The stand-in is this test binary itself: an executable file that exists on
// every machine that can run the test, so nothing is written and no permission
// is invented (a written stand-in would need mode 0755, which the lint forbids).
func TestDavishBinary_AnExplicitPathThatIsThereIsFound(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("locate this test binary: %v", err)
	}
	// Compared by name, not by path: on macOS a temporary directory is reached
	// through a symlink and git answers the RESOLVED spelling (nocx-xn63t.1).
	got, reason := (serverpanel.Locator{Env: binary}).Executable()
	if got == "" || filepath.Base(got) != filepath.Base(binary) || reason != "" {
		t.Fatalf("Executable() = %q, %q; want the executable at %s", got, reason, binary)
	}
}

func TestPanelKeepsItsBootstrapHelper(t *testing.T) {
	for _, target := range []string{discovery.LocalTargetID, "ssh-connection"} {
		t.Run(target, func(t *testing.T) {
			for _, test := range []struct {
				name                  string
				listBeforeReplacement bool
			}{
				{name: "before first listing"},
				{name: "after first listing", listBeforeReplacement: true},
			} {
				t.Run(test.name, func(t *testing.T) {
					ctx := t.Context()
					a := &panelTestHelper{done: make(chan struct{}), name: "A"}
					b := &panelTestHelper{done: make(chan struct{}), name: "B"}
					serving, retire := context.WithCancel(ctx)
					defer retire()
					current := a
					factory := panelBridgeFactory{
						local: func(context.Context) (panelHelperClient, error) { return current, nil },
						far: func(_ context.Context, id string) (panelBridge, error) {
							if id != target {
								t.Fatalf("bound to %q, want %q", id, target)
							}
							return panelBridge{client: current, lifetime: serving}, nil
						},
					}
					old := factory.For(ctx, target)
					if old == nil {
						t.Fatal("could not bootstrap with helper A")
					}
					if test.listBeforeReplacement {
						if answer := old.ListUnits(ctx, serverpanel.FormatJSON); answer.Stdout != "A" || answer.Failure != "" {
							t.Fatalf("first listing = %+v, want A", answer)
						}
					}

					if target == discovery.LocalTargetID {
						close(a.done)
					} else {
						retire()
						serving = ctx
					}
					current = b
					if answer := old.ListUnits(ctx, serverpanel.FormatJSON); answer.Failure != serverpanel.FailureDisconnected {
						t.Fatalf("old frame answered %+v after replacement", answer)
					}
					if b.calls != 0 {
						t.Fatal("the old frame called the replacement helper")
					}
					fresh := factory.For(ctx, target)
					if fresh == nil {
						t.Fatal("could not bootstrap with helper B")
					}
					if answer := fresh.ListUnits(ctx, serverpanel.FormatJSON); answer.Stdout != "B" || answer.Failure != "" {
						t.Fatalf("new frame answered %+v, want B", answer)
					}
				})
			}
		})
	}
}

type panelTestHelper struct {
	done  chan struct{}
	name  string
	calls int
}

func (h *panelTestHelper) Done() <-chan struct{} { return h.done }

func (h *panelTestHelper) Call(_ context.Context, _, _ string, _, out any) error {
	result, ok := out.(*proto.ProbeExecResult)
	if !ok {
		return fmt.Errorf("unexpected panel result type %T", out)
	}
	h.calls++
	result.Stdout = []byte(h.name)
	return nil
}
