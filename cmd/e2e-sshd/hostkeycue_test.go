package main

// The host-key rotation switch: the harness for Q8/C3 at a RECONNECT (design
// §5.3, §9).
//
// # What these tests are, and are not
//
// They are the switch's own rules. The scenario that uses it — a working pane,
// a dead transport, and a host that comes back wearing a different key — belongs
// to e2e/ssh-foundation.spec.ts. What is asserted here is what that scenario
// stands on: a rotation applies to the NEXT handshake and not to the flows
// already open, and it happens once per cue, announced by the line the spec
// waits for.

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	gossh "golang.org/x/crypto/ssh"
)

// printedLines is a gate's stdout, as a spec reads it: every line in order.
type printedLines struct {
	mu    sync.Mutex
	lines []string
}

func (p *printedLines) print(line string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines = append(p.lines, line)
}

func (p *printedLines) all() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.lines...)
}

// cueFile writes the gate file the way a spec does. An empty body removes it,
// which is how "not armed any more" is staged.
func cueFile(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "cue")
	if body == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("remove cue: %v", err)
		}
		return path
	}
	if err := os.WriteFile(path, []byte(body+"\n"), 0o600); err != nil {
		t.Fatalf("write cue: %v", err)
	}
	return path
}

func testSigner(t *testing.T) gossh.Signer {
	t.Helper()
	s, _, _, err := signer()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	return s
}

// TestTheHostKeyGateRotatesOncePerNewCue pins the rule the spec depends on: one
// rotation per new content, nothing for the same content twice, and a removed
// file forgets the last one so the same cue can be written again.
func TestTheHostKeyGateRotatesOncePerNewCue(t *testing.T) {
	dir := t.TempDir()
	first, second, third := testSigner(t), testSigner(t), testSigner(t)
	ring := newHostKeyRing(first)
	out := &printedLines{}
	gate := newHostKeyGate(cueFile(t, dir, ""), ring, func() (gossh.Signer, error) { return second, nil })
	gate.print = out.print

	// No file: nothing to do, and the gate is not armed.
	gate.observe()
	if ring.signer() != first {
		t.Fatal("a missing cue rotated the key; a file that is not there is not a request")
	}

	cueFile(t, dir, "one")
	gate.observe()
	if ring.signer() != second {
		t.Fatal("the first cue did not rotate the key")
	}

	// The same content again is the same request, already answered.
	gate.mint = func() (gossh.Signer, error) { return third, nil }
	gate.observe()
	if ring.signer() != second {
		t.Fatal("unchanged cue content rotated the key a second time")
	}

	cueFile(t, dir, "two")
	gate.observe()
	if ring.signer() != third {
		t.Fatal("a new cue did not rotate the key")
	}

	// A removed gate forgets the last cue, so re-writing it is a new request.
	cueFile(t, dir, "")
	gate.observe()
	gate.mint = func() (gossh.Signer, error) { return first, nil }
	cueFile(t, dir, "two")
	gate.observe()
	if ring.signer() != first {
		t.Fatal("re-armed cue after removal did not rotate the key")
	}

	want := []string{
		"HOSTKEYROTATED=1 cue=one",
		"HOSTKEYROTATED=2 cue=two",
		"HOSTKEYROTATED=3 cue=two",
	}
	if got := out.all(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("answers = %q, want %q", got, want)
	}
}

// TestTheHostKeyGateKeepsTheKeyWhenMintingFails: a key it could not mint is not
// a rotation, and the far side says so rather than serving the old key as
// though nothing happened.
func TestTheHostKeyGateKeepsTheKeyWhenMintingFails(t *testing.T) {
	dir := t.TempDir()
	first := testSigner(t)
	ring := newHostKeyRing(first)
	out := &printedLines{}
	gate := newHostKeyGate(cueFile(t, dir, "one"), ring, func() (gossh.Signer, error) {
		return nil, errors.New("no key")
	})
	gate.print = out.print

	gate.observe()

	if ring.signer() != first {
		t.Fatal("a failed mint replaced the key")
	}
	if got := out.all(); len(got) != 1 || got[0] != "HOSTKEYROTATEFAILED=no key cue=one" {
		t.Errorf("answers = %q, want one HOSTKEYROTATEFAILED=no key cue=one", got)
	}
}

// TestASeededCueIsNotARequestThisRunReceived: a cue file that was already there
// when the fixture started belongs to whoever owned the directory before it.
func TestASeededCueIsNotARequestThisRunReceived(t *testing.T) {
	dir := t.TempDir()
	first, second := testSigner(t), testSigner(t)
	ring := newHostKeyRing(first)
	out := &printedLines{}
	path := cueFile(t, dir, "before-this-run")
	gate := newHostKeyGate(path, ring, func() (gossh.Signer, error) { return second, nil })
	gate.print = out.print
	gate.seed()

	gate.observe()
	if ring.signer() != first {
		t.Fatal("a cue that predates the run rotated the key")
	}
	if got := out.all(); len(got) != 0 {
		t.Errorf("answers = %q, want none", got)
	}

	cueFile(t, dir, "after-this-run")
	gate.observe()
	if ring.signer() != second {
		t.Fatal("a cue written after the run started did not rotate the key")
	}
}

// TestARotatedHostKeyIsPresentedToTheNextHandshakeOnly is the whole point, on
// the wire: a client that trusts the advertised key gets in before the rotation,
// an established flow keeps working through it, and the NEXT client is refused
// at the handshake because the host now presents another key.
//
// The refusal must be the handshake's, not a timeout and not an auth failure:
// no session is opened, so nothing about this client reached userauth — which is
// the server-side half of "zero signatures after a key change".
func TestARotatedHostKeyIsPresentedToTheNextHandshakeOnly(t *testing.T) {
	advertised, rotated := testSigner(t), testSigner(t)
	userSigner := testSigner(t)
	ring := newHostKeyRing(advertised)
	addr := serveRing(t, ring, userSigner)

	before := dial(t, addr, advertised.PublicKey(), userSigner)
	beforeSession, err := before.NewSession()
	if err != nil {
		t.Fatalf("session before the rotation: %v", err)
	}
	defer func() { _ = beforeSession.Close() }()

	ring.rotate(rotated)

	// The flow that was already established is untouched: actually execute a
	// command over the existing connection so the far server must answer after
	// the rotation (StdoutPipe alone only allocates locally).
	out, cmdErr := beforeSession.CombinedOutput("echo still-alive")
	if cmdErr != nil || !strings.Contains(string(out), "still-alive") {
		t.Fatalf("session established before the rotation stopped answering: out=%q err=%v", out, cmdErr)
	}

	// The next handshake presents the new key, so a client that trusts the old
	// record is refused — and the refusal names the key, not a timeout.
	client, err := tryDial(addr, advertised.PublicKey(), userSigner)
	if err == nil {
		_ = client.Close()
		t.Fatal("a client trusting the advertised key got in after the rotation")
	}
	if !strings.Contains(err.Error(), "host key mismatch") {
		t.Fatalf("connection after the rotation = %v, want a host key mismatch", err)
	}

	// And a client that trusts the NEW key is served, which says the refusal
	// above is about the key and not the fixture having stopped answering.
	next, err := tryDial(addr, rotated.PublicKey(), userSigner)
	if err != nil {
		t.Fatalf("a client trusting the rotated key: %v", err)
	}
	_ = next.Close()
}

// serveRing serves through the same per-connection configuration run() builds,
// so this test exercises the wiring a spec meets and not a rehearsal of it.
func serveRing(t *testing.T, ring *hostKeyRing, userSigner gossh.Signer) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go acceptor(ln, serverFaults{}, perConnection(ring, func(net.Conn) connConfig {
		return connConfig{
			userSigner:    userSigner,
			algorithms:    modernPubkeyAlgorithms,
			onAuthAttempt: func() {},
		}
	}))
	return ln.Addr().String()
}

// tryDial is dial() answering the failure instead of ending the test: the
// rotation test asserts on the REFUSAL, which is an answer, not a setup error.
func tryDial(addr string, hostKey gossh.PublicKey, userSigner gossh.Signer) (*gossh.Client, error) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	config := &gossh.ClientConfig{
		User: "e2e",
		Auth: []gossh.AuthMethod{gossh.PublicKeys(userSigner)},
		HostKeyCallback: func(_ string, _ net.Addr, key gossh.PublicKey) error {
			if string(key.Marshal()) != string(hostKey.Marshal()) {
				return errors.New("host key mismatch")
			}
			return nil
		},
	}
	sshConn, chans, reqs, err := gossh.NewClientConn(conn, addr, config)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return gossh.NewClient(sshConn, chans, reqs), nil
}
