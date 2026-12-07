package servicesprobe_test

// THE PASS IS CLASSIFIED BY WHAT THE HOST DID, and every outcome here is one a
// person will meet: a host with systemd, a host without it, a listing cut by
// the capture bound, a tool that exits non-zero, and a host that answers with
// nothing at all. The panel turns each of them into a different sentence, so an
// answer that collapsed two of them into a list would be a lie the panel cannot
// correct.

import (
	"context"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/portsprobe"
	"github.com/shady2k/nocx/internal/servicesprobe"
)

type fakeRunner struct {
	res *portsprobe.Result
	err error
	got []string
}

func (f *fakeRunner) Run(_ context.Context, c portsprobe.Command) (*portsprobe.Result, error) {
	f.got = c.Argv
	return f.res, f.err
}

func TestListAnswersTheHostsUnits(t *testing.T) {
	t.Parallel()
	stdout := []byte(`[{"unit":"sshd.service","load":"loaded","active":"active","description":"OpenSSH server"},
	                  {"unit":"cron.service","load":"loaded","active":"inactive","description":"Regular background program processing daemon","extra":"ignored"}]`)
	runner := &fakeRunner{res: &portsprobe.Result{Stdout: stdout}}
	got := servicesprobe.List(context.Background(), runner, "")

	if got.State != proto.ServicesStateAvailable {
		t.Fatalf("state = %q, want %q (%s)", got.State, proto.ServicesStateAvailable, got.Detail)
	}
	if len(got.Units) != 2 {
		t.Fatalf("units = %d, want 2", len(got.Units))
	}
	if got.Units[0].Unit != "sshd.service" || got.Units[0].Active != "active" {
		t.Fatalf("first unit = %+v", got.Units[0])
	}
	// The argv is this package's, never a caller's: no params reach it.
	want := []string{"systemctl", "list-units", "--type=service", "--all", "--output=json", "--no-pager"}
	if len(runner.got) != len(want) {
		t.Fatalf("argv = %v, want %v", runner.got, want)
	}
	for i := range want {
		if runner.got[i] != want[i] {
			t.Fatalf("argv = %v, want %v", runner.got, want)
		}
	}
}

func TestAHostWithoutTheToolIsUnavailable(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), &fakeRunner{
		err: errors.Join(portsprobe.ErrCommandAbsent, errors.New("systemctl")),
	}, "")
	// Not a broken helper: this host has no service manager this product can
	// read, and the panel says exactly that.
	if got.State != proto.ServicesStateUnavailable {
		t.Fatalf("state = %q, want %q", got.State, proto.ServicesStateUnavailable)
	}
}

func TestATruncatedPassIsTransient(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), &fakeRunner{
		res: &portsprobe.Result{Stdout: []byte(`[{"unit":"sshd.service"`), Truncated: true},
	}, "")
	// A prefix of a table is not a table: reading it as a short list would
	// report "no services" to somebody whose host has many.
	if got.State != proto.ServicesStateFailedTransiently {
		t.Fatalf("state = %q, want %q", got.State, proto.ServicesStateFailedTransiently)
	}
}

func TestANonZeroExitIsTransient(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), &fakeRunner{
		res: &portsprobe.Result{Stdout: []byte(``), Stderr: []byte("not booted with systemd"), ExitStatus: 1},
	}, "")
	if got.State != proto.ServicesStateFailedTransiently {
		t.Fatalf("state = %q, want %q", got.State, proto.ServicesStateFailedTransiently)
	}
	if got.Detail == "" {
		t.Fatal("a failed pass carries no detail for the person reading it")
	}
}

func TestASilentHostIsNotAnEmptyList(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), &fakeRunner{res: &portsprobe.Result{Stdout: []byte("  \n")}}, "")
	if got.State == proto.ServicesStateAvailable {
		t.Fatalf("an empty answer was read as a list of zero services: %+v", got)
	}
}

func TestANonJSONAnswerIsTransient(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), &fakeRunner{res: &portsprobe.Result{Stdout: []byte("UNIT LOAD ACTIVE\n")}}, "")
	if got.State != proto.ServicesStateFailedTransiently {
		t.Fatalf("state = %q, want %q", got.State, proto.ServicesStateFailedTransiently)
	}
}

func TestNoRunnerIsATransientFailure(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), nil, "")
	if got.State != proto.ServicesStateFailedTransiently {
		t.Fatalf("state = %q, want a transient failure", got.State)
	}
}
