package main

// The host faults that live in the SESSION rather than on the wire: a host that
// will not grant more than MaxSessions channels, and an account whose `.bashrc`
// breaks the login shell (design §10, the "Shell:" row — hung `.bashrc`, noisy
// `.bashrc`, MaxSessions).
//
// Both are what Q7 and C2 are stated against: whatever integration does, a raw
// terminal takes input. The wire faults a test can stage from outside — a black
// hole, a one-way loss, a reset — belong to internal/sshtest's proxy and to
// e2e/fault-proxy.ts; the two here happen to a session the sshd itself accepted,
// which is why they are switches on this fixture.
//
// WHY THE ACCOUNT'S OWN .bashrc, rather than a flag that makes the fixture's
// shell writhe: the product starts a plain login shell with `exec bash -i`, and
// bash sources `$HOME/.bashrc` for it. Planting the file is the fault a real
// host has, and it reaches the product through the path the product actually
// uses. A fixture that intercepted the spawn would prove what the fixture can
// do, not what bash does.
//
// The installer's own rc (`bash --rcfile <(...)`) does NOT read `.bashrc`, so a
// broken `.bashrc` is precisely the asymmetry §5.2 describes: the integrated
// attempt can stand or fall on it while the plain fallback meets the same file.
// Which of the two a spec watches is the spec's business; that the file really
// is what bash reads is this file's.

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// The two accounts this fixture can plant, each a `.bashrc` a real host could
// arrive with.
const (
	// bashrcHang is the login shell that never finishes starting: the rc writes
	// a marker and then blocks. bash has not touched the tty yet, so it echoes
	// what it is given and executes none of it — the state Q7 is stated in.
	bashrcHang = "hang"
	// bashrcNoisy is the shell that announces itself and then behaves: the rc
	// chatters and returns, so the shell is usable while nothing it emitted is
	// an accepted domain (C15: blocks need an accepted domain, not a prompt).
	bashrcNoisy = "noisy"
)

// bashrcMarker is the file the planted rc writes as its own first act, under
// the account home. It is the positive signal a test waits on before it reads
// anything else: "bash really sourced this file" is a fact, where "no prompt
// appeared" is an absence.
const bashrcMarker = ".e2e-sshd-bashrc-started"

// plantBashrc writes <home>/.bashrc for mode and returns the path it wrote.
// Empty mode writes nothing and answers "", which is every run that does not
// ask for a broken account: a fixture that planted a `.bashrc` unconditionally
// would be changing the thing it is supposed to serve.
func plantBashrc(home, mode string) (string, error) {
	var body string
	switch mode {
	case "":
		return "", nil
	case bashrcHang:
		body = bashrcHeader(home) + `
# The command the person types is echoed by the tty and never executed: bash is
# still inside this file, and it stays there.
while :; do
	sleep 3600
done
`
	case bashrcNoisy:
		body = bashrcHeader(home) + `
# Chatter, and then a working shell. Nothing here is an accepted domain: there
# is no OSC 133 marker and no prompt-ready, so an integration that treats any
# output as one is caught by the block it paints over a shell that never agreed.
printf 'e2e-sshd bashrc: this account has something to say\n'
printf 'e2e-sshd bashrc: and it is not an accepted domain\n'
`
	default:
		return "", fmt.Errorf("unknown -bashrc mode %q: want %q or %q", mode, bashrcHang, bashrcNoisy)
	}
	path := filepath.Join(home, ".bashrc")
	//nolint:gosec // the disposable account home the run already gave this fixture.
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return "", fmt.Errorf("plant .bashrc in %s: %w", home, err)
	}
	return path, nil
}

// bashrcHeader is the part every planted account shares: the marker, written
// where a test can wait for it rather than guess how long bash needed, and no
// history file. The history line is not tidiness: an interactive bash appends
// `$HISTFILE` as it EXITS, and a test whose cleanup deletes an account home at
// that moment fails on "directory not empty" — a file arriving mid-removal,
// which is the test's own race and not the fixture's fault. A broken account
// keeps no history, so the file that would arrive does not exist.
func bashrcHeader(home string) string {
	return `# e2e-sshd: a login shell whose rc breaks the account (design §10).
HISTFILE=/dev/null
printf 'started\n' >> ` + shellQuote(filepath.Join(home, bashrcMarker)) + `
`
}

// shellQuote single-quotes a path for bash, the way a shell would itself.
func shellQuote(s string) string {
	quoted := make([]byte, 0, len(s)+2)
	quoted = append(quoted, '\'')
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			quoted = append(quoted, '\'', '\\', '\'', '\'')
			continue
		}
		quoted = append(quoted, s[i])
	}
	return string(append(quoted, '\''))
}

// sessionBudget is one connection's MaxSessions: how many session channels the
// client may have open on it at once, which is what sshd's MaxSessions counts.
//
// THE SLOT IS RELEASED WHEN THE CHANNEL CLOSES, and that is load-bearing rather
// than tidy. §5.2's MaxSessions step closes a candidate that could not become a
// login shell, confirms its release, and opens the plain shell in its place. A
// fixture whose budget never came back would refuse that plain channel and stage
// `failed(no-channel)` instead of the recovery the design describes — a fault
// that is stricter than the host it claims to be.
type sessionBudget struct {
	// limit is MaxSessions. Zero (or negative) is no limit.
	limit int
	mu    sync.Mutex
	open  int
}

func newSessionBudget(limit int) *sessionBudget {
	return &sessionBudget{limit: limit}
}

// admit takes a slot and returns the release that gives it back, or false when
// the connection is at its limit. The release is idempotent, so a caller may
// defer it and still close the channel on an error path.
func (b *sessionBudget) admit() (release func(), ok bool) {
	if b == nil || b.limit <= 0 {
		return func() {}, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open >= b.limit {
		return nil, false
	}
	b.open++
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			b.open--
			b.mu.Unlock()
		})
	}, true
}
