package sudoask_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/sudoask"
)

func TestAttachmentRevocationIsLimitedToTheDisplacedWindowAndSession(t *testing.T) {
	f := newFixture(t, nil)
	open := func(session, responder string) *sudoask.Ticket {
		t.Helper()
		ticket, err := f.b.Open(sudoask.Plan{
			Attempt: session + responder, Session: session, Responder: responder,
		})
		if err != nil {
			t.Fatal(err)
		}
		return ticket
	}
	displaced := open("session-a", "window-a")
	anotherSession := open("session-b", "window-a")
	anotherWindow := open("session-a", "window-b")

	f.b.RevokeAttachment("session-a", "window-a")
	if got := displaced.Outcome().Reason; got != sudoask.ReasonDisconnected {
		t.Fatalf("displaced ticket reason = %q", got)
	}
	for _, ticket := range []*sudoask.Ticket{anotherSession, anotherWindow} {
		select {
		case <-ticket.Done():
			t.Fatal("revoking one attachment ended an unrelated ticket")
		default:
		}
	}
}

// sentinel is a synthetic password. It is the only secret these tests use, and
// every leak assertion greps for it.
const sentinel = "S3ntinel-not-a-real-password"

// TestMain makes the test binary double as the askpass entry point, so a real
// sudo can exec it through a ticket's symlink (see real_sudo_test.go): the
// ticket is read out of argv[0], exactly as the helper's main will.
func TestMain(m *testing.M) {
	if _, ok := sudoask.TicketFromArgv0(os.Args[0]); ok {
		err := sudoask.RunAskpass(context.Background(), os.Args[0], os.Stdout,
			coordinator.SystemPeerCredentials{}, coordinator.SelfUID(), nil)
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// recorder is a Presenter that remembers everything it was told, in order.
type recorder struct {
	mu      sync.Mutex
	events  []string
	prompts chan sudoask.Prompt
	closed  chan closeEvent
}

type closeEvent struct {
	id     string
	reason sudoask.Reason
}

func newRecorder() *recorder {
	return &recorder{prompts: make(chan sudoask.Prompt, 16), closed: make(chan closeEvent, 16)}
}

func (r *recorder) Present(p sudoask.Prompt) error {
	r.mu.Lock()
	r.events = append(r.events, "present:"+p.RequestID)
	r.mu.Unlock()
	r.prompts <- p
	return nil
}

func (r *recorder) Close(id, _ string, why sudoask.Reason) {
	r.mu.Lock()
	r.events = append(r.events, "close:"+id+":"+string(why))
	r.mu.Unlock()
	r.closed <- closeEvent{id, why}
}

func (r *recorder) log() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.events, "\n")
}

func (r *recorder) nextPrompt(t *testing.T) sudoask.Prompt {
	t.Helper()
	select {
	case p := <-r.prompts:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("no prompt was presented")
		return sudoask.Prompt{}
	}
}

func (r *recorder) nextClose(t *testing.T) closeEvent {
	t.Helper()
	select {
	case c := <-r.closed:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("the card was never closed")
		return closeEvent{}
	}
}

func (r *recorder) noPrompt(t *testing.T) {
	t.Helper()
	select {
	case p := <-r.prompts:
		t.Fatalf("a prompt was presented that must have been refused: %+v", p)
	case <-time.After(300 * time.Millisecond):
	}
}

type fixture struct {
	dir string
	rec *recorder
	b   *sudoask.Broker
}

// newFixture builds a broker on a real private directory and real unix
// sockets. The directory is short on purpose: a unix socket path is limited
// to ~104 bytes and t.TempDir spells the test name into it.
func newFixture(t *testing.T, peers sudoask.PeerCredentials) *fixture {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return newFixtureWithExecutable(t, peers, exe)
}

func newFixtureWithExecutable(t *testing.T, peers sudoask.PeerCredentials, exe string) *fixture {
	t.Helper()
	dir, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err = os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a directory, and the mode under test
		t.Fatal(err)
	}
	if peers == nil {
		peers = coordinator.SystemPeerCredentials{}
	}
	rec := newRecorder()
	b, err := sudoask.New(sudoask.Config{
		Dir: dir, UID: coordinator.SelfUID(), Exe: exe,
		Peers: peers, Presenter: rec,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return &fixture{dir: dir, rec: rec, b: b}
}

func (f *fixture) open(t *testing.T) *sudoask.Ticket {
	t.Helper()
	tk, err := f.b.Open(sudoask.Plan{
		Attempt: "attempt-1", Responder: "conn-A",
		Host: "local", Account: "alice", Command: "sudo apt update",
	})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

type askResult struct {
	out string
	err error
}

// ask is what sudo does: run the ticket's entry point and read its stdout.
func ask(tk *sudoask.Ticket) <-chan askResult {
	ch := make(chan askResult, 1)
	go func() {
		var out bytes.Buffer
		err := sudoask.RunAskpass(context.Background(), tk.AskpassPath, &out,
			coordinator.SystemPeerCredentials{}, coordinator.SelfUID(), nil)
		ch <- askResult{out.String(), err}
	}()
	return ch
}

func wait(t *testing.T, ch <-chan askResult) askResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("askpass did not finish")
		return askResult{}
	}
}

func TestSubmitDeliversThePasswordToTheAskerOnly(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	res := ask(tk)
	p := f.rec.nextPrompt(t)
	if p.Plan.Host != "local" || p.Plan.Account != "alice" || p.Plan.Command != "sudo apt update" || p.Number != 1 {
		t.Fatalf("the card must carry the server's facts: %+v", p)
	}
	if err := f.b.Resolve(p.RequestID, "conn-A", true, []byte(sentinel)); err != nil {
		t.Fatal(err)
	}
	r := wait(t, res)
	if r.err != nil || r.out != sentinel+"\n" {
		t.Fatalf("askpass got %q, %v", r.out, r.err)
	}
	if c := f.rec.nextClose(t); c.id != p.RequestID || c.reason != sudoask.ReasonDelivered {
		t.Fatalf("closing event: %+v", c)
	}
	if got := tk.Close(); got.Delivered != 1 || got.Prompts != 1 || got.Reason != sudoask.ReasonDone {
		t.Fatalf("outcome %+v", got)
	}
	if strings.Contains(f.rec.log(), sentinel) {
		t.Fatal("the secret reached the presenter")
	}
	assertDirEmpty(t, f.dir)
}

func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		ents, _ := os.ReadDir(dir)
		if len(ents) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a closed ticket left files behind: %v", ents)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCancelRefusesWithoutBytesAndRevokesTheTicket(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	res := ask(tk)
	p := f.rec.nextPrompt(t)
	if err := f.b.Resolve(p.RequestID, "conn-A", false, nil); err != nil {
		t.Fatal(err)
	}
	r := wait(t, res)
	if !errors.Is(r.err, sudoask.ErrRefused) || r.out != "" {
		t.Fatalf("a cancel must give askpass nothing: %q, %v", r.out, r.err)
	}
	if c := f.rec.nextClose(t); c.reason != sudoask.ReasonCancelled {
		t.Fatalf("closing event: %+v", c)
	}
	if got := tk.Outcome(); got.Reason != sudoask.ReasonCancelled || got.Delivered != 0 {
		t.Fatalf("outcome %+v", got)
	}
	// sudo asking again, after the person said no, finds nothing to ask.
	if r := wait(t, ask(tk)); !errors.Is(r.err, sudoask.ErrRefused) {
		t.Fatalf("a cancelled ticket must refuse a new prompt: %v", r.err)
	}
	f.rec.noPrompt(t)
	assertDirEmpty(t, f.dir)
}

func TestRevokeWhilePendingTakesTheAnswerAway(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	res := ask(tk)
	p := f.rec.nextPrompt(t)

	got := f.b.Revoke("attempt-1", sudoask.ReasonStopped)
	if len(got) != 1 || got[0].SecretReleased || got[0].Outcome.Reason != sudoask.ReasonStopped {
		t.Fatalf("revoke: %+v", got)
	}
	// The late answer — the person typed while Stop was landing — reaches nobody.
	err := f.b.Resolve(p.RequestID, "conn-A", true, []byte(sentinel))
	if !errors.Is(err, sudoask.ErrUnknownRequest) && !errors.Is(err, sudoask.ErrNotPending) {
		t.Fatalf("a late answer must be refused, got %v", err)
	}
	r := wait(t, res)
	if !errors.Is(r.err, sudoask.ErrRefused) || r.out != "" {
		t.Fatalf("askpass got %q, %v", r.out, r.err)
	}
	if c := f.rec.nextClose(t); c.reason != sudoask.ReasonStopped {
		t.Fatalf("closing event: %+v", c)
	}
	<-tk.Done()
}

func TestOnlyTheConnectionThatReceivedTheRunMayAnswer(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	res := ask(tk)
	p := f.rec.nextPrompt(t)
	if err := f.b.Resolve(p.RequestID, "conn-B", true, []byte(sentinel)); !errors.Is(err, sudoask.ErrWrongResponder) {
		t.Fatalf("a second tab's answer: %v", err)
	}
	// The refusal consumed nothing: the right connection can still answer.
	if err := f.b.Resolve(p.RequestID, "conn-A", true, []byte(sentinel)); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, res); r.out != sentinel+"\n" {
		t.Fatalf("askpass got %q, %v", r.out, r.err)
	}
	_ = tk
}

func TestASecretTheChannelWillNotCarryLeavesTheCardOpen(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	res := ask(tk)
	p := f.rec.nextPrompt(t)
	for _, bad := range []string{"", "a\nb", "a\rb", "a\x00b", strings.Repeat("x", sudoask.MaxSecretBytes+1)} {
		if err := f.b.Resolve(p.RequestID, "conn-A", true, []byte(bad)); !errors.Is(err, sudoask.ErrInvalidSecret) {
			t.Fatalf("%q must be refused, got %v", bad, err)
		}
	}
	// The longest allowed password goes through whole — never truncated.
	long := strings.Repeat("y", sudoask.MaxSecretBytes)
	if err := f.b.Resolve(p.RequestID, "conn-A", true, []byte(long)); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, res); r.out != long+"\n" {
		t.Fatalf("askpass got %d bytes, %v", len(r.out), r.err)
	}
	_ = tk
}

func TestAnotherUIDIsRefusedBeforeAnyPrompt(t *testing.T) {
	f := newFixture(t, otherUID{})
	tk := f.open(t)
	// The client's own check sees the same lie; talk to the socket directly,
	// as a process of another uid would.
	c, err := net.Dial("unix", filepath.Join(f.dir, tk.ID+".sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = c.Write([]byte(`{"v":1,"plan":"` + tk.ID + `"}` + "\n"))
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if n, _ := c.Read(make([]byte, 8)); n != 0 {
		t.Fatalf("a foreign uid received %d bytes", n)
	}
	f.rec.noPrompt(t)
}

type otherUID struct{}

func (otherUID) PeerUID(*net.UnixConn) (uint32, error) { return coordinator.SelfUID() + 1, nil }

func TestAHelloForAnotherTicketIsRefused(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	for _, hello := range []string{
		`{"v":2,"plan":"` + tk.ID + `"}`,
		`{"v":1,"plan":"aaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		`not json`,
	} {
		c, err := net.Dial("unix", filepath.Join(f.dir, tk.ID+".sock"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte(hello + "\n"))
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if n, _ := c.Read(make([]byte, 8)); n != 0 {
			t.Fatalf("%q was answered", hello)
		}
		_ = c.Close()
	}
	f.rec.noPrompt(t)
}

func TestOnePromptAtATimeAndARepeatIsANewRequest(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	first := ask(tk)
	p1 := f.rec.nextPrompt(t)

	// A second askpass while the card is up is refused, not queued.
	if r := wait(t, ask(tk)); !errors.Is(r.err, sudoask.ErrRefused) {
		t.Fatalf("second concurrent prompt: %v", r.err)
	}
	f.rec.noPrompt(t)

	if err := f.b.Resolve(p1.RequestID, "conn-A", true, []byte("wrong")); err != nil {
		t.Fatal(err)
	}
	wait(t, first)
	f.rec.nextClose(t)

	// sudo's retry after a wrong password is a NEW request with a new id and
	// the old answer cannot be used on it.
	second := ask(tk)
	p2 := f.rec.nextPrompt(t)
	if p2.RequestID == p1.RequestID || p2.Number != 2 {
		t.Fatalf("a repeat must be a new request: %+v then %+v", p1, p2)
	}
	if err := f.b.Resolve(p1.RequestID, "conn-A", true, []byte(sentinel)); err == nil {
		t.Fatal("an answered request must not be answerable again")
	}
	if err := f.b.Resolve(p2.RequestID, "conn-A", true, []byte(sentinel)); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, second); r.out != sentinel+"\n" {
		t.Fatalf("got %q", r.out)
	}
}

func TestPromptsPerTicketAreBounded(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	for i := 1; i <= sudoask.MaxPromptsPerTicket; i++ {
		res := ask(tk)
		p := f.rec.nextPrompt(t)
		if err := f.b.Resolve(p.RequestID, "conn-A", true, []byte("nope")); err != nil {
			t.Fatal(err)
		}
		wait(t, res)
		f.rec.nextClose(t)
	}
	if r := wait(t, ask(tk)); !errors.Is(r.err, sudoask.ErrRefused) {
		t.Fatalf("prompt over the cap: %v", r.err)
	}
	f.rec.noPrompt(t)
}

func TestAnAskpassThatHangsUpClosesItsCardAndTheTicketLives(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	c, err := net.Dial("unix", filepath.Join(f.dir, tk.ID+".sock"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte(`{"v":1,"plan":"` + tk.ID + `"}` + "\n"))
	p := f.rec.nextPrompt(t)
	_ = c.Close() // sudo was killed
	if got := f.rec.nextClose(t); got.id != p.RequestID || got.reason != sudoask.ReasonAskpassGone {
		t.Fatalf("closing event: %+v", got)
	}
	if err := f.b.Resolve(p.RequestID, "conn-A", true, []byte(sentinel)); err == nil {
		t.Fatal("a card whose asker is gone must not accept an answer")
	}
	res := ask(tk)
	p2 := f.rec.nextPrompt(t)
	_ = f.b.Resolve(p2.RequestID, "conn-A", true, []byte(sentinel))
	if r := wait(t, res); r.out != sentinel+"\n" {
		t.Fatalf("next prompt: %q, %v", r.out, r.err)
	}
}

func TestRevokeAfterDeliveryReportsTheSecretLeft(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	res := ask(tk)
	p := f.rec.nextPrompt(t)
	if err := f.b.Resolve(p.RequestID, "conn-A", true, []byte(sentinel)); err != nil {
		t.Fatal(err)
	}
	wait(t, res)
	f.rec.nextClose(t)
	got := f.b.Revoke("attempt-1", sudoask.ReasonStopped)
	if len(got) != 1 || !got[0].SecretReleased {
		t.Fatalf("Stop after a delivery must say the secret left: %+v", got)
	}
	_ = tk
}

func TestLosingTheRendererRevokesItsTicketsOnly(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.open(t)
	other, err := f.b.Open(sudoask.Plan{Attempt: "attempt-2", Responder: "conn-B", Host: "h", Account: "a", Command: "c"})
	if err != nil {
		t.Fatal(err)
	}
	got := f.b.RevokeResponder("conn-A", sudoask.ReasonDisconnected)
	if len(got) != 1 || got[0].Ticket != mine.ID {
		t.Fatalf("revoked %+v", got)
	}
	select {
	case <-other.Done():
		t.Fatal("another connection's ticket was revoked")
	default:
	}
}

// TestRevokeRacesResolveWithoutSplitting is the invariant stated as an
// interval (AGENTS.md testing rule 3): from the Revoke call that reports
// SecretReleased=false until the end of time, no password reaches sudo; and
// when it reports true, exactly one did.
func TestRevokeRacesResolveWithoutSplitting(t *testing.T) {
	for i := 0; i < 60; i++ {
		f := newFixture(t, nil)
		tk := f.open(t)
		res := ask(tk)
		p := f.rec.nextPrompt(t)
		resolved := make(chan error, 1)
		go func() { resolved <- f.b.Resolve(p.RequestID, "conn-A", true, []byte(sentinel)) }()
		got := f.b.Revoke("attempt-1", sudoask.ReasonStopped)
		rerr := <-resolved
		r := wait(t, res)
		delivered := r.out == sentinel+"\n"
		switch {
		case delivered && !got[0].SecretReleased:
			t.Fatalf("iteration %d: the password reached sudo after a revoke that said it had not", i)
		case !delivered && got[0].SecretReleased:
			t.Fatalf("iteration %d: revoke claimed a release that never happened", i)
		case !delivered && rerr == nil && errors.Is(r.err, sudoask.ErrRefused):
			// The answer was accepted and then revoked before the write:
			// that is a commit the broker must not have made.
			t.Fatalf("iteration %d: an accepted answer vanished", i)
		}
	}
}

func TestTicketFromArgv0(t *testing.T) {
	id := strings.Repeat("a", 26)
	for argv0, want := range map[string]bool{
		"/run/x/askpass-" + id:                      true,
		"askpass-" + id:                             true,
		"/run/x/askpass-short":                      false,
		"/run/x/askpass-" + id + "/x":               false,
		"/run/x/" + id:                              false,
		"/run/x/askpass-" + strings.Repeat("A", 26): false,
		"/run/x/askpass-../../etc/passwdxxxxxxxx":   false,
	} {
		if _, got := sudoask.TicketFromArgv0(argv0); got != want {
			t.Errorf("%q: got %v want %v", argv0, got, want)
		}
	}
}

func TestADirectoryOthersCanEnterIsRefused(t *testing.T) {
	dir, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err = os.Chmod(dir, 0o755); err != nil { //nolint:gosec // a directory, and the mode under test
		t.Fatal(err)
	}
	_, err = sudoask.New(sudoask.Config{
		Dir: dir, UID: coordinator.SelfUID(), Exe: "/bin/true",
		Peers: coordinator.SystemPeerCredentials{}, Presenter: newRecorder(),
	})
	if !errors.Is(err, sudoask.ErrUnsafeDir) {
		t.Fatalf("a 0755 directory must be refused: %v", err)
	}
	// And the client refuses to dial into one, whatever the broker thought.
	id := strings.Repeat("b", 26)
	err = sudoask.RunAskpass(context.Background(), filepath.Join(dir, "askpass-"+id), new(bytes.Buffer),
		coordinator.SystemPeerCredentials{}, coordinator.SelfUID(), nil)
	if !errors.Is(err, sudoask.ErrUnsafeDir) {
		t.Fatalf("the askpass side must refuse an open directory: %v", err)
	}
}

func TestAClientRefusesASocketAnotherUIDOwns(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	err := sudoask.RunAskpass(context.Background(), tk.AskpassPath, new(bytes.Buffer),
		coordinator.SystemPeerCredentials{}, coordinator.SelfUID(), func(string) (uint32, error) {
			return coordinator.SelfUID() + 1, nil
		})
	if err == nil {
		t.Fatal("a socket owned by someone else must be refused")
	}
	f.rec.noPrompt(t)
}

func TestClosingTheBrokerRevokesEveryTicket(t *testing.T) {
	f := newFixture(t, nil)
	tk := f.open(t)
	f.b.Close()
	<-tk.Done()
	if tk.Outcome().Reason != sudoask.ReasonShutdown {
		t.Fatalf("outcome %+v", tk.Outcome())
	}
	if _, err := f.b.Open(sudoask.Plan{Attempt: "a", Responder: "c"}); !errors.Is(err, sudoask.ErrBrokerClosed) {
		t.Fatalf("open after close: %v", err)
	}
}

func TestCancelAndSubmitCannotBothWin(t *testing.T) {
	f := newFixture(t, nil)
	for range 128 {
		ticket := f.open(t)
		asked := ask(ticket)
		prompt := f.rec.nextPrompt(t)
		start := make(chan struct{})
		results := make(chan error, 2)
		go func() {
			<-start
			results <- f.b.Resolve(prompt.RequestID, "conn-A", false, nil)
		}()
		go func() {
			<-start
			results <- f.b.Resolve(prompt.RequestID, "conn-A", true, []byte(sentinel))
		}()
		close(start)
		first, second := <-results, <-results
		if (first == nil) == (second == nil) {
			t.Fatalf("exactly one answer must win: cancel and submit returned %v, %v", first, second)
		}
		_ = f.rec.nextClose(t)
		_ = wait(t, asked)
		ticket.Close()
	}
}
