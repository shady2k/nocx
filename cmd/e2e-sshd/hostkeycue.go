package main

// The far host's host key, replaced ON CUE while the fixture keeps serving.
//
// # The scenario this exists for
//
// Q8 and C3 (design §5.3, §9): a host whose key changed under a client that
// still trusts its own record. The client must stop, say so, and send no
// signature over the new key — the acceptance criterion is a COUNT at the
// server (zero), so the server has to be the one who changes.
//
// `-changed-host-key` stages the same fact from the first connection onward, and
// that is the right fixture for a FIRST contact. What it cannot stage is the
// moment the criterion is about: a pane that was working, a transport that
// died, and a host that comes back wearing a different key. A spec cannot
// reach that by starting a second fixture, because its profile — and the fault
// proxy in front of it — name one endpoint, and a server that moves ports is a
// different host.
//
// So the key is a state of the running server, switched by the same kind of cue
// `-helper-kill-dir` uses: a file whose CONTENT is the request. The gate is
// seeded before READY, so a cue file that predates this run is not a request
// this run received, and every answer names the cue it answers — a reader waits
// for the answer to ITS OWN request rather than for a count to move.
//
// # Why the key is read per connection
//
// A host key is chosen while the handshake is built, one connection at a time.
// Reading the ring inside `buildConfig` — which the accept loop calls once per
// accepted connection — is what makes a rotation apply to the NEXT dial and
// leave every established flow exactly as it was. A signer captured at startup
// would rotate nothing until the process restarted, which is not a fault this
// harness can produce.

import (
	"fmt"
	"strconv"
	"sync"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

// hostKeyPollInterval is how often the gate looks at its file. It is the
// fixture's own clock, never a spec's: a spec waits for HOSTKEYROTATED, not for
// this to tick.
const hostKeyPollInterval = 50 * time.Millisecond

// hostKeyRing is the host key the fixture presents, switchable while it serves.
type hostKeyRing struct {
	mu      sync.RWMutex
	current gossh.Signer
	// rotations counts the keys this fixture has presented after the first, so
	// a reader can tell which answer it is looking at.
	rotations int
}

// newHostKeyRing starts the ring on the key the fixture was told to present
// first, which is the one its KNOWNHOSTS= line names unless the caller asked
// for a changed key.
func newHostKeyRing(initial gossh.Signer) *hostKeyRing {
	return &hostKeyRing{current: initial}
}

// signer answers the key the next handshake should present.
func (r *hostKeyRing) signer() gossh.Signer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.current
}

// rotate installs next and answers how many rotations the fixture has made.
func (r *hostKeyRing) rotate(next gossh.Signer) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.current = next
	r.rotations++
	return r.rotations
}

// hostKeyGate watches a cue file and rotates the ring when its content changes.
// print and mint are the outside world, injected so the rules are testable
// without a server or a clock.
type hostKeyGate struct {
	path  string
	ring  *hostKeyRing
	print func(string)
	mint  func() (gossh.Signer, error)
	// seen is the gate content last acted on, and armed says whether there is
	// one. A file that was not there at the last look is not armed, so
	// re-creating it with the same content is a new cue.
	seen  string
	armed bool
}

// newHostKeyGate is the gate as run() uses it: the ring the accept loop reads,
// a freshly minted key per rotation, and the fixture's own stdout.
func newHostKeyGate(path string, ring *hostKeyRing, mint func() (gossh.Signer, error)) *hostKeyGate {
	return &hostKeyGate{path: path, ring: ring, print: printLine, mint: mint}
}

// seed records a gate that was already there when the fixture started, without
// rotating anything: a file that predates this run is not a cue this run
// received.
func (g *hostKeyGate) seed() {
	cue, ok := readCueFile(g.path)
	if !ok {
		return
	}
	g.seen, g.armed = cue, true
}

// watch polls until the process ends.
func (g *hostKeyGate) watch() {
	ticker := time.NewTicker(hostKeyPollInterval)
	defer ticker.Stop()
	for range ticker.C {
		g.observe()
	}
}

// observe acts on one look at the gate: nothing for a file that is absent,
// blank or unchanged; one rotation for each new cue.
func (g *hostKeyGate) observe() {
	cue, ok := readCueFile(g.path)
	if !ok {
		g.seen, g.armed = "", false
		return
	}
	if g.armed && cue == g.seen {
		return
	}
	g.seen, g.armed = cue, true

	next, err := g.mint()
	if err != nil {
		g.print(hostKeyAnswer("HOSTKEYROTATEFAILED", fmt.Sprint(err), cue))
		return
	}
	g.print(hostKeyAnswer("HOSTKEYROTATED", strconv.Itoa(g.ring.rotate(next)), cue))
}

// hostKeyAnswer frames one answer as `<name>=<value> cue=<cue>`, so every line
// names the request it answers and the cue stays inside one line.
func hostKeyAnswer(name, value, cue string) string {
	return name + "=" + oneLine(value) + " cue=" + oneLine(cue)
}
