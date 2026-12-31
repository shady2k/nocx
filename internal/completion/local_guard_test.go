package completion

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/proc"
)

// A full local slot pool must make a waiting request leave when its context
// is withdrawn, without starting a shell process. This is the local mirror of
// the SSH slot guard.
func TestLocalCompleter_FullSlotsCancelWithoutStartingJob(t *testing.T) {
	c := NewLocal()
	c.slots <- struct{}{}
	c.slots <- struct{}{}

	entered := make(chan struct{})
	release := make(chan struct{})
	c.lookupShell = func(name string) (string, error) {
		if name == "bash" {
			close(entered)
			<-release
		}
		return "/bin/" + name, nil
	}
	ran := false
	c.runJob = func(context.Context, proc.Job) (proc.Output, error) {
		ran = true
		return proc.Output{}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	type answer struct {
		resp *Response
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		resp, err := c.Complete(ctx, Request{
			Cwd:   t.TempDir(),
			Line:  "cat x",
			Pos:   5,
			Limit: 10,
			Shell: "bash",
		})
		done <- answer{resp, err}
	}()

	<-entered
	cancel()
	close(release)

	got := <-done
	if got.err != nil {
		t.Fatalf("Complete error: %v", got.err)
	}
	if ran {
		t.Fatal("runJob called while all local slots were occupied")
	}
	if got.resp == nil || got.resp.Reason != "cancelled" {
		t.Fatalf("response = %+v, want reason cancelled", got.resp)
	}
	if len(got.resp.Candidates) != 0 {
		t.Fatalf("a cancelled local probe published candidates: %+v", got.resp.Candidates)
	}
	if len(c.slots) != maxConcurrentLocalProbes {
		t.Fatalf("occupied slots changed on a cancelled wait: len=%d", len(c.slots))
	}
}

// A completed native request must return its slot so the next keystroke can
// run; the bound is a concurrency limit, not a leak.
func TestLocalCompleter_ReleasesSlotAfterCompletion(t *testing.T) {
	c := NewLocal()
	c.lookupShell = func(name string) (string, error) { return "/bin/" + name, nil }
	c.generateRand = func() (string, error) { return "slotnonce", nil }
	calls := 0
	c.runJob = func(context.Context, proc.Job) (proc.Output, error) {
		calls++
		return proc.Output{Stdout: []byte("NONCE:slotnonce:START\nNONCE:slotnonce:END\n")}, nil
	}
	for i := 0; i < 2; i++ {
		resp, err := c.Complete(context.Background(), Request{
			Cwd:   t.TempDir(),
			Line:  "cat x",
			Pos:   5,
			Limit: 10,
			Shell: "bash",
		})
		if err != nil {
			t.Fatalf("Complete %d: %v", i, err)
		}
		if resp == nil {
			t.Fatalf("Complete %d returned nil response", i)
		}
		if len(c.slots) != 0 {
			t.Fatalf("slot leaked after completion %d: len=%d", i, len(c.slots))
		}
	}
	if calls != 2 {
		t.Fatalf("runJob calls = %d, want 2", calls)
	}
}
