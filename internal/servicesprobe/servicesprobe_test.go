package servicesprobe_test

// THE PASS ANSWERS WITH WHAT THE COMMAND SAID, not with a shape of its own
// (ALX-3108). The child parses; this side only runs the two fixed commands and
// reports their exit status and their text, which is the whole reason the
// helper op can stay a question rather than a parser.

import (
	"context"
	"errors"
	"strings"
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

func TestListAnswersTheCommandsTextAndExit(t *testing.T) {
	t.Parallel()
	raw := `[{"unit":"sshd.service","active":"active"}]`
	runner := &fakeRunner{res: &portsprobe.Result{Stdout: []byte(raw), ExitStatus: 0}}
	got := servicesprobe.List(context.Background(), runner, "json")

	if got.State != proto.ServicesStateAvailable {
		t.Fatalf("state = %q (%s), want %q", got.State, got.Detail, proto.ServicesStateAvailable)
	}
	// The text is passed through UNCHANGED: a parser here would be a second
	// owner of systemd's format.
	if got.Stdout != raw {
		t.Fatalf("stdout = %q, want the command's own text", got.Stdout)
	}
	if got.Exit != 0 {
		t.Fatalf("exit = %d, want 0", got.Exit)
	}
	want := []string{"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--output=json"}
	if strings.Join(runner.got, " ") != strings.Join(want, " ") {
		t.Fatalf("argv = %v, want %v", runner.got, want)
	}
}

func TestThePlainFormatIsTheOtherFixedCommand(t *testing.T) {
	t.Parallel()
	runner := &fakeRunner{res: &portsprobe.Result{Stdout: []byte("sshd.service loaded active running\n")}}
	got := servicesprobe.List(context.Background(), runner, "plain")
	if got.State != proto.ServicesStateAvailable {
		t.Fatalf("state = %q", got.State)
	}
	if !strings.Contains(strings.Join(runner.got, " "), "--plain --no-legend") {
		t.Fatalf("argv = %v, want the plain listing", runner.got)
	}
}

func TestANonZeroExitIsStillAnAnswer(t *testing.T) {
	t.Parallel()
	// 127 is how a host says "no systemctl here". The child decides what that
	// means; this side reports it rather than inventing a state for it.
	got := servicesprobe.List(context.Background(), &fakeRunner{
		res: &portsprobe.Result{Stdout: []byte(""), Stderr: []byte("not found"), ExitStatus: 127},
	}, "json")
	if got.State != proto.ServicesStateAvailable || got.Exit != 127 {
		t.Fatalf("state/exit = %q/%d, want available/127", got.State, got.Exit)
	}
}

// A HOST WITHOUT systemctl IS AN ANSWER, NOT AN OUTAGE (docs/panel.md,
// ADR-5pfm5ste §5): `ok`, exit 127, empty output — the same shape `systemctl`
// itself would give. `unavailable` is reserved for a pass this connection could
// not make at all.
func TestAHostWithoutTheToolAnswers127(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), &fakeRunner{
		err: errors.Join(portsprobe.ErrCommandAbsent, errors.New("systemctl")),
	}, "json")
	if got.State != proto.ServicesStateAvailable {
		t.Fatalf("state = %q, want %q", got.State, proto.ServicesStateAvailable)
	}
	if got.Exit != 127 || got.Stdout != "" {
		t.Fatalf("a missing tool answered exit %d with %q, want 127 and no text", got.Exit, got.Stdout)
	}
}

// A command killed by a signal reports -1 on Unix, and the contract's `exit` is
// minimum 0: a status outside that range is a pass that produced no answer.
func TestAStatusOutsideTheExitRangeIsTransient(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), &fakeRunner{
		res: &portsprobe.Result{ExitStatus: -1},
	}, "json")
	if got.State != proto.ServicesStateFailedTransiently {
		t.Fatalf("state = %q, want a transient failure", got.State)
	}
	if got.Exit != 0 {
		t.Fatalf("a refused pass carried exit %d", got.Exit)
	}
}

func TestATruncatedPassIsTransient(t *testing.T) {
	t.Parallel()
	got := servicesprobe.List(context.Background(), &fakeRunner{
		res: &portsprobe.Result{Stdout: []byte(`[{"unit":"sshd.service"`), Truncated: true},
	}, "json")
	if got.State != proto.ServicesStateFailedTransiently {
		t.Fatalf("state = %q, want %q", got.State, proto.ServicesStateFailedTransiently)
	}
}

func TestAnUnknownFormatIsRefused(t *testing.T) {
	t.Parallel()
	runner := &fakeRunner{res: &portsprobe.Result{}}
	got := servicesprobe.List(context.Background(), runner, "yaml")
	if got.State != proto.ServicesStateFailedTransiently {
		t.Fatalf("state = %q, want a refusal", got.State)
	}
	if runner.got != nil {
		t.Fatalf("an unknown format ran a command: %v", runner.got)
	}
}
