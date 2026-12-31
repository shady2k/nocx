// Command e2e-sshd runs an in-process SSH server for the nocx e2e suite
// (e2e/shell-mode.spec.ts, e2e/nocxify-journey.spec.ts,
// e2e/api-import-url.spec.ts) that executes REAL commands on a REAL PTY with
// the REAL shell — or, for a pty-less exec channel, on pipes, as sshd serves
// `ssh host cmd` and as the remote helper protocol requires. The nocx
// integration path needs the far side to actually run
// `exec bash --rcfile <(...) -i` (or a plain `bash -i` shell) and emit OSC 133
// markers — an echo server cannot. Hermetic and deterministic: keys are minted
// at startup, the address is ephemeral, and everything the spec needs is
// printed machine-readable.
//
// It also carries TCP, in both directions: `tcpip-forward` with the
// `forwarded-tcpip` channels that answer it (the remote lifecycle channel,
// ADR-0024), and `direct-tcpip` (an API request routed through a connection,
// design §7.1). Everything else is refused by name.
//
// Dev-only; never shipped. Usage:
//
//	go run ./cmd/e2e-sshd [-banner <text>] [-password <pass>]
//
// Flags:
//
//	-banner <text>     send an sshd banner before authentication (the
//	                   journey's frozen local block must contain it)
//	-password <pass>   require password auth: the fixture's own key is
//	                   REFUSED, and the callback accepts only <pass>. This is
//	                   what makes a hand-typed `ssh` prompt for a password;
//	                   without it the server is public-key-only. A wrong
//	                   password (or a mismatched <pass> on a second fixture)
//	                   is the journey's authentication-failure host.
//
// Output:
//
//	ADDR=127.0.0.1:<port>
//	USERKEY=<path to the user private key, in the OpenSSH encoding>
//	KNOWNHOSTS=<one known_hosts line for the host key>
//	CONN=<client address>   printed once per client, when its first userauth
//	                        attempt of a real method (publickey or password —
//	                        never the "none" probe) reaches the server. Key
//	                        exchange is done and the client is one response from
//	                        rendering the password prompt. The journey waits for
//	                        this line before typing the password, so the run is
//	                        deterministic, not timed.
//	TCPIP=<host:port>       printed once per direct-tcpip channel, after the
//	                        server has connected to the address the channel
//	                        named and accepted the channel. A spec routing an
//	                        HTTP request through this server waits for it to
//	                        know the bytes went over the connection rather
//	                        than out of this machine's own interface.
//	KEY_OFFER=<sha256>      the fingerprint of each public key considered by
//	                        the server, including refused candidates.
//	AUTH=<n>                the running count of connections that have
//	                        COMPLETED authentication, printed as each one
//	                        does. It is a counter, not an event log: a reader
//	                        takes the LAST value and asserts on it, so
//	                        "exactly one connection authenticated" is one
//	                        number rather than a count of lines. A connection
//	                        whose authentication was refused is never
//	                        counted — the criterion it answers is about
//	                        authenticated connections, and a refused handshake
//	                        is a different failure. Read by
//	                        e2e/ssh-helper-happy-path.spec.ts, whose first
//	                        criterion is that a pane and Files on one host
//	                        share ONE connection (nocx-50w7p.6).
//	HELPERKILL=<path>       printed ONLY under -helper-kill-dir: the gate this
//	                        run watches for a kill cue, a new content there
//	                        kills the far helper daemon (below)
//	HOSTKEYCUE=<path>       printed ONLY under -host-key-cue: the gate this run
//	                        watches for a key-rotation cue. Each new content
//	                        makes the NEXT connection present a different host
//	                        key, answering HOSTKEYROTATED=<n> cue=<cue>; the
//	                        flows already open are untouched. KNOWNHOSTS= keeps
//	                        naming the original key, so a client that trusts it
//	                        is refused at the handshake — with no auth attempt,
//	                        which is the count Q8/C3 is stated in
//	                        (hostkeycue.go)
//	PORTSTOOLS=<dir>        printed ONLY under -ports-tools: the directory of
//	                        port-probe fixtures this run put in front of the
//	                        session's PATH. `calls` inside it records every
//	                        invocation, which is how a spec says "the ladder
//	                        never ran here" (portstools.go)
//	READY
//
// Fault switches, for the tests that need the far side to be the broken thing:
//
//	-drop-after-accept <n>  reset the next <n> accepted connections before a
//	                        single SSH byte is sent, then serve normally: the
//	                        shape a real sshd produces at MaxStartups, where
//	                        the dial succeeds and the handshake never starts.
//	                        The client's connection is reset, not refused.
//	-changed-host-key       present a host key other than the one the
//	                        KNOWNHOSTS= line names, so a client that trusts
//	                        its own record of the host meets a host whose key
//	                        changed.
//	-sign-in-delay <d>      hold every real userauth answer by <d> (a Go
//	                        duration, such as 2s): a host that lets a person in
//	                        late but does let them in, which is not the same
//	                        condition as one that refuses them.
//	-helper-kill-dir <dir>  watch <dir>/cue for a kill cue, announcing
//	                        HELPERKILL=<dir>/cue. The directory is the
//	                        caller's, and it is the caller's to remove; no run
//	                        without this flag watches anything.
//	-ports-tools <mode>     make the host's port tool a chosen fact, by putting
//	                        a fixture directory FIRST on the session's PATH
//	                        (portstools.go). `fake` prints one fixed listener;
//	                        `absent` makes ss, netstat, lsof and sockstat exit
//	                        127 with "not found" — design §5.10 scenario 8.
//	-max-sessions <n>       refuse the session channel beyond <n> open at once
//	                        on ONE connection, the way sshd's MaxSessions does,
//	                        and free the slot again when a channel closes. The
//	                        client sees `administratively prohibited`, which is
//	                        what a channel that cannot become a login shell is
//	                        (§5.2). 0 is no limit (sessionfaults.go).
//	-bashrc <hang|noisy>    plant <home>/.bashrc for an account whose login shell
//	                        is broken: `hang` never finishes starting, `noisy`
//	                        chatters and then works. Announced as BASHRC=<path>,
//	                        and both write <home>/.e2e-sshd-bashrc-started as
//	                        the positive signal that bash sourced it
//	                        (sessionfaults.go).
//	-install-fault <mode>   make the account's own install impossible while its
//	                        shell still works, the way an unwell host does
//	                        (installfaults.go). `disk-full` answers every SFTP
//	                        write as ENOSPC, so the background helper install
//	                        fails; `noexec` refuses to execute a program under
//	                        <home>/.nocx/helper, answering bash's "Permission denied"
//	                        and exit 126, and announces each refusal as
//	                        INSTALLFAULTEXEC=<path>. Announced as INSTALLFAULT=<mode>.
//
// The far helper's death, on cue, is what -helper-kill-dir turns on. Each
// distinct content written to the announced gate is one cue that SIGKILLs the
// helper daemon installed under this account's home — the process whose command
// is `<home>/.nocx/helper/<generation>/nocx-helper serve`, and nothing else.
// The SSH transport is untouched, which is the whole point: the daemon's death
// and the connection's life are different facts (design §5.10, lifecycle
// scenario 4).
//
// The writer publishes a cue by renaming a complete file onto the gate, and a
// blank gate is not a cue. Every answer names the request it answers: each
// covered pid as HELPERKILLED=<pid> cue=<cue>, then HELPERKILLDONE=<n> cue=<cue>
// — and HELPERKILLFAILED=<msg> cue=<cue> for a process table that could not be
// read, counted as zero.
package main

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/pkg/sftp"
	"github.com/shady2k/nocx/internal/sshtest"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e-sshd:", err)
		os.Exit(1)
	}
}

// fixtureLoginShell is the account's login shell: what a remote launcher is
// told the host has, and what a bare `shell` request runs — RFC 4254 §6.5 says
// that request runs the account's login shell, and a real sshd takes it from
// passwd. It is NOT the explicit interpreter that executes an `exec` command's
// string, which is always bash here.
var fixtureLoginShell string

// inputLogDir is where -input-log records THE BYTES THE REMOTE PROGRAM RECEIVED
// on its stdin, one file per shell channel, named shell-<n>.bytes and announced
// as INPUTLOG=<path> when the channel starts.
//
// It is the far side's own account of what arrived, not a reading of the
// fixture's chatter: a spec that asserts "the bytes the shell received equal the
// bytes the person typed" needs the bytes the pty was actually given, and
// nothing on this side of the channel can answer that. The file holds the stream
// as it arrived (raw, no framing of the fixture's own), so a caller compares it
// against what it typed byte for byte.
//
// Empty disables it, which is every caller that does not set the flag.
var inputLogDir string

// inputLogSeq names each shell channel's file. Taken under inputLogMu so two
// channels never share a name, and never reused so a spec that opens a second
// shell reads a second file.
var (
	inputLogMu  sync.Mutex
	inputLogSeq int
)

// openInputLog makes this shell channel's record and returns it with the path
// to announce. A nil file with an empty path is "not asked for"; an error here
// is reported rather than swallowed, because a spec that then read an empty
// file would be asserting on silence it had asked the fixture to produce.
func openInputLog() (*os.File, string, error) {
	if inputLogDir == "" {
		return nil, "", nil
	}
	inputLogMu.Lock()
	inputLogSeq++
	seq := inputLogSeq
	inputLogMu.Unlock()
	path := filepath.Join(inputLogDir, "shell-"+strconv.Itoa(seq)+".bytes")
	//nolint:gosec // a fixture file under a directory the spec created for it.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("input log %s: %w", path, err)
	}
	return f, path, nil
}

// recordingWriter writes to the pty master and appends what the write ACCEPTED
// to the log. The order is the point: a byte is recorded once it has landed, so
// the file never claims more than the program could have read.
type recordingWriter struct {
	master *os.File
	log    *os.File
}

func (w recordingWriter) Write(p []byte) (int, error) {
	n, err := w.master.Write(p)
	if n > 0 && w.log != nil {
		if _, logErr := w.log.Write(p[:n]); logErr != nil {
			return n, logErr
		}
	}
	return n, err
}

func run() error {
	flag.StringVar(&fixtureLoginShell, "shell", "", "the account's login shell: announced to remote launchers as SHELL and run by a bare `shell` request, the way sshd runs the entry from passwd (empty keeps `exec bash -i`)")
	banner := flag.String("banner", "", "sshd banner sent before authentication")
	password := flag.String("password", "", "require password auth; accepts exactly this password and refuses every key")
	rsaKey := flag.Bool("rsa-key", false, "mint an RSA user key, accept it beside the ed25519 one, and print RSAKEY=<path>: the credential shape whose key TYPE is not the algorithm a modern sshd negotiates (nocx-1ebrs.17)")
	algorithms := flag.String("pubkey-algorithms", modernPubkeyAlgorithms,
		"the signature algorithms this host accepts for a public key, comma separated: its PubkeyAcceptedAlgorithms. The default is a modern sshd's, which EXCLUDES ssh-rsa (SHA-1)")
	repo := flag.String("repo", "", "seed a git repository at this path for the git acceptance spec: an initial commit, an untracked file whose name has a space, a quote, a leading dash and a newline, and a pre-commit hook that writes a marker outside the repository and prints more than one packet of output; the fixture chdirs into it, so a shell this process serves directly starts inside the repository — a helper-hosted shell does not: the far nocx-helper spawns it and starts it in the login user's home, like any real sshd's login shell")
	legacyIntegration := flag.Bool("legacy-integration", false, "plant an installer-era loader with retired accept semantics and production rc gates")
	flag.StringVar(&sftpSlowUntil, "sftp-slow-until", "", "while this path does not exist, SFTP uploads are read at -sftp-upload-bps: a link slow enough for a spec to watch a helper install for as long as it needs, ended by creating the file")
	flag.StringVar(&inputLogDir, "input-log", "", "record the bytes each shell channel receives into <dir>/shell-<n>.bytes, announced as INPUTLOG=<path>: the far program's own account of what arrived")
	flag.IntVar(&sftpUploadBps, "sftp-upload-bps", 0, "bytes per second SFTP uploads are read at while -sftp-slow-until is absent; 0 disables pacing")
	dropAfterAccept := flag.Int("drop-after-accept", 0, "reset this many newly accepted connections before any SSH byte is sent, then serve normally: a real sshd at MaxStartups (0 disables)")
	changedHostKey := flag.Bool("changed-host-key", false, "present a host key other than the one KNOWNHOSTS= names: a host whose key changed under a client that trusts its own record")
	signInDelay := flag.Duration("sign-in-delay", 0, "hold every real userauth answer this long (a Go duration such as 2s): a host that lets a person in late")
	helperKillDir := flag.String("helper-kill-dir", "", "watch <dir>/cue for the far helper's kill cue, announcing HELPERKILL=<dir>/cue: each new content SIGKILLs the helper daemon installed under this account's home and answers on stdout; empty disables the switch, and the directory is the caller's to remove")
	portsTools := flag.String("ports-tools", "", "put port-probe fixtures in front of the session's PATH: `fake` is an ss that prints one fixed listener, `absent` is ss/netstat/lsof/sockstat exiting 127 with \"not found\" — a host with no port tool at all. Announced as PORTSTOOLS=<dir>, whose `calls` file records every invocation (portstools.go)")
	portsToolsRoot := flag.String("ports-tools-root", "", "parent directory for the -ports-tools fixture directory; empty uses os.TempDir()")
	hostKeyCue := flag.String("host-key-cue", "", "watch <dir>/cue for a rotation cue, announcing HOSTKEYCUE=<path>: each new content makes the NEXT connection present a different host key, the shape of a host whose key was replaced under a client that still trusts the old one; KNOWNHOSTS= keeps naming the original key. Answers HOSTKEYROTATED=<n> cue=<cue>, or HOSTKEYROTATEFAILED=<msg> cue=<cue>. Empty disables the switch, and the directory is the caller's to remove")
	refusePTY := flag.Bool("refuse-pty", false, "reject PTY requests while allowing authentication and ordinary exec channels")
	maxSessions := flag.Int("max-sessions", 0, "refuse the session channel beyond this many open at once on one connection, the way sshd's MaxSessions does, and free the slot when a channel closes: the client sees a channel refused as administratively prohibited (0 disables)")
	bashrc := flag.String("bashrc", "", "plant <home>/.bashrc for an account whose login shell is broken: `hang` never finishes starting, `noisy` chatters and then works. Announced as BASHRC=<path>, and both write <home>/.e2e-sshd-bashrc-started as the positive signal that bash sourced it (sessionfaults.go)")
	installFaultFlag := flag.String("install-fault", "", "make the account's own install impossible while its shell still works: `disk-full` answers every SFTP write as ENOSPC, `noexec` refuses to execute a program under <home>/.nocx/helper (installfaults.go). Announced as INSTALLFAULT=<mode>")
	flag.Parse()
	if fixtureLoginShell != "" {
		resolved, err := exec.LookPath(fixtureLoginShell)
		if err != nil {
			return fmt.Errorf("fixture account shell: %w", err)
		}
		fixtureLoginShell = resolved
	}

	if *legacyIntegration {
		if err := plantLegacyIntegration(accountHome()); err != nil {
			return err
		}
	}

	// THE ACCOUNT'S OWN .bashrc, when a spec asked for a broken login shell. It
	// is planted before READY and announced, so a spec never waits for a file it
	// has to guess the name of — and it is removed on the orderly exit, which no
	// spec performs, so the caller's teardown owns it too (sessionfaults.go).
	if *bashrc != "" {
		path, err := plantBashrc(accountHome(), *bashrc)
		if err != nil {
			return err
		}
		printLine("BASHRC=" + path)
		defer func() { _ = os.Remove(path) }()
	}

	if *repo != "" {
		// Normalized to an absolute path before chdir and print: the REPO=
		// value the spec reads is the path it asserts over SSH and the path
		// the shells (and the git panel's cwd) actually stand in.
		abs, err := filepath.Abs(*repo)
		if err != nil {
			return fmt.Errorf("repo path: %w", err)
		}
		*repo = abs
	}

	installFaultValue, err := parseInstallFault(*installFaultFlag)
	if err != nil {
		return err
	}
	if installFaultValue != installFaultNone {
		printLine("INSTALLFAULT=" + string(installFaultValue))
	}

	f := serverFaults{
		dropAfterAccept: *dropAfterAccept,
		changedHostKey:  *changedHostKey,
		signInDelay:     *signInDelay,
		maxSessions:     *maxSessions,
		refusePTY:       *refusePTY,
		installFault:    installFaultValue,
	}

	advertisedHostSigner, _, _, err := signer()
	if err != nil {
		return err
	}
	// The key the KNOWNHOSTS= line names and the key the server presents are
	// normally the same one. -changed-host-key is what separates them: the
	// client keeps a record of a host it used to know, and this host no
	// longer holds the private half of it.
	hostSigner, err := presentedHostKey(f.changedHostKey, advertisedHostSigner)
	if err != nil {
		return err
	}
	userSigner, userKey, _, err := signer()
	if err != nil {
		return err
	}

	// THE RING the accept loop reads: -host-key-cue switches what the NEXT
	// handshake presents and leaves every established flow as it was.
	ring := newHostKeyRing(hostSigner)

	userKeyPath, err := writeUserKey(userKey)
	if err != nil {
		return err
	}
	// THE RSA USER KEY, when asked for, and it is a SECOND accepted key rather
	// than a replacement: a spec that stores both shapes in the vault and opens
	// one pane with each is proving the transport with the key that always
	// worked beside the one whose signature algorithm is the defect
	// (nocx-1ebrs.17).
	var rsaUserSigner gossh.Signer
	rsaKeyPath := ""
	if *rsaKey {
		rsaPriv, genErr := rsa.GenerateKey(rand.Reader, 2048)
		if genErr != nil {
			return fmt.Errorf("generate RSA user key: %w", genErr)
		}
		rsaUserSigner, genErr = gossh.NewSignerFromKey(rsaPriv)
		if genErr != nil {
			return fmt.Errorf("RSA user signer: %w", genErr)
		}
		rsaKeyPath, genErr = writePrivateKey(rsaPriv)
		if genErr != nil {
			return genErr
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer func() { _ = ln.Close() }()

	// The sftp server's root must be the account home, resolved BEFORE the
	// -repo seeding chdirs: a real sshd's sftp-server starts in the user's
	// home, and the helper install lease discovers that home via SFTP
	// RealPath(".") — a server rooted at the repository would install the
	// helper INTO the repository (found by the acceptance test).
	accountHome()

	printLine("ADDR=" + ln.Addr().String())
	printLine("USERKEY=" + userKeyPath)
	if rsaKeyPath != "" {
		printLine("RSAKEY=" + rsaKeyPath)
	}
	printLine("KNOWNHOSTS=" + knownhosts.Line([]string{ln.Addr().String()}, advertisedHostSigner.PublicKey()))

	if *repo != "" {
		marker, hostile, err := seedRepo(*repo)
		if err != nil {
			return err
		}
		// The hostile name rides base64: it contains a newline, and the
		// fixture's handshake is line-oriented.
		printLine("REPO=" + *repo)
		printLine("MARKER=" + marker)
		printLine("HOSTILE_B64=" + base64.StdEncoding.EncodeToString([]byte(hostile)))
	}
	// The far helper's kill switch, for the fixture a spec starts to watch the
	// helper DIE. It is off unless -helper-kill-dir names the directory, because
	// a gate is a poller that opens a file twenty times a second and runs `ps`
	// on every cue: a fixture that kills nothing should pay none of that. The
	// file lives in the directory the CALLER named — its own temporary
	// directory, which it removes — never in a global TMPDIR this fixture would
	// leak on every start. Announced before READY so a spec never has to guess
	// it, and armed only once READY has been said.
	// The port-probe fixtures, if this run asked for a host whose port tool is
	// a chosen fact. Installed before READY so a spec never has to guess the
	// directory. The removal below is the ORDERLY exit's and no spec performs
	// one — a fixture ended with a signal runs no defer — so the caller's
	// teardown removes it too (portstools.go, e2e/sshd-fixture.ts stopSshd).
	if *portsTools != "" {
		dir, err := installPortsTools(*portsTools, *portsToolsRoot)
		if err != nil {
			return err
		}
		portsToolsDir = dir
		defer func() { _ = os.RemoveAll(dir) }()
		printLine("PORTSTOOLS=" + dir)
	}

	// THE TWO CUE GATES. Both are announced before READY and armed after it, so
	// a cue written the moment the fixture is up is never mistaken for a file
	// that predates this run. Each is started only when its switch names a
	// directory, because a gate is a poller and a fixture that rotates nothing
	// should pay none of that.
	var startGates []func()
	if *helperKillDir != "" {
		dir, err := filepath.Abs(*helperKillDir)
		if err != nil {
			return fmt.Errorf("helper kill dir: %w", err)
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("helper kill dir %s: %w", dir, err)
		}
		helperKillPath := filepath.Join(dir, "cue")
		printLine("HELPERKILL=" + helperKillPath)
		helperKill := newHelperKillGate(helperKillPath, accountHome())
		helperKill.seed()
		startGates = append(startGates, helperKill.watch)
	}
	if *hostKeyCue != "" {
		dir, err := filepath.Abs(*hostKeyCue)
		if err != nil {
			return fmt.Errorf("host key cue dir: %w", err)
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("host key cue dir %s: %w", dir, err)
		}
		cuePath := filepath.Join(dir, "cue")
		printLine("HOSTKEYCUE=" + cuePath)
		gate := newHostKeyGate(cuePath, ring, func() (gossh.Signer, error) {
			next, _, _, mintErr := signer()
			return next, mintErr
		})
		gate.seed()
		startGates = append(startGates, gate.watch)
	}
	printLine("READY")
	for _, start := range startGates {
		go start()
	}

	// A FIXTURE ASKED TO STOP STOPS ITS SHELLS TOO (nocx-y5jx1.1, ALX-3525).
	//
	// The shells and execs below run in sessions of their own, so the signal
	// that ends this process does not reach them: left alone they outlive it,
	// and an interactive one writes `~/.bash_history` as the closed pty hangs
	// it up — into the account home a spec removes the moment this process's
	// exit event fires. shutdown.go states the whole defect.
	//
	// THE LISTENER SHUTS BEFORE THE SWEEP (ALX-3532 review). Ending the
	// sessions while the listener is still open lets the product, which is
	// still connected in the rows that use no fault proxy, open a fresh shell
	// during the wait — invisible to the sweep's snapshot and outliving it. So
	// a stop closes the door first (stopServing also refuses sessions already
	// on their way in), the acceptor returns, and the sweep runs after it. The
	// handler is installed BEFORE READY for the same reason: a signal delivered
	// in that window would otherwise kill this process with no teardown at all.
	//
	// SIGINT as well as SIGTERM: a run interrupted by hand is the same race,
	// one keystroke closer to the person watching it.
	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-stopping
		signal.Stop(stopping)
		liveSessions.stopServing(ln)
	}()

	acceptor(ln, f, perConnection(ring, func(conn net.Conn) connConfig {
		// CONN= is per connection: printed when the client's first userauth
		// attempt reaches the server — key exchange done, one response before
		// the client renders the password prompt. The journey waits for it
		// before typing the password; without it the run is timed, not
		// deterministic.
		var once sync.Once
		return connConfig{
			userSigner:    userSigner,
			rsaUserSigner: rsaUserSigner,
			banner:        *banner,
			password:      *password,
			algorithms:    *algorithms,
			faults:        f,
			onAuthAttempt: func() {
				once.Do(func() { printLine("CONN=" + conn.RemoteAddr().String()) })
			},
		}
	}))
	// The sweep runs after the acceptor has returned, and only then does this
	// process answer with an exit: the caller's next act is removing the
	// account home, and this line is the promise that nothing is left writing
	// into it (ALX-3532 review).
	ended := liveSessions.endSessions()
	printLine("SESSIONSENDED=" + strconv.Itoa(len(ended)))
	return nil // the listener was closed
}

// perConnection answers the configuration for each accepted connection, which
// is the ONE place a connection is given the current host key: the ring is read
// here rather than at startup, so a rotation applies to the NEXT dial and leaves
// every established flow as it was. run() and the fixture tests build their
// server through this, so neither can disagree about when a key is chosen.
func perConnection(ring *hostKeyRing, configFor func(net.Conn) connConfig) func(net.Conn) *gossh.ServerConfig {
	return func(conn net.Conn) *gossh.ServerConfig {
		c := configFor(conn)
		c.hostSigner = ring.signer()
		return buildConfig(c)
	}
}

// serverFaults are the conditions only the server can produce, because they
// happen to a connection the sshd process itself has accepted. The wire faults
// a test can stage from outside the server — a black hole, a one-way loss, a
// reset mid-flow — belong to internal/sshtest's proxy instead.
type serverFaults struct {
	// dropAfterAccept resets this many newly accepted connections before any
	// SSH byte is sent. A real sshd does it at MaxStartups: the TCP
	// connection is accepted and then closed, so a client sees the dial
	// succeed and the handshake die.
	dropAfterAccept int
	// changedHostKey makes the fixture present a host key other than the one
	// its KNOWNHOSTS= line names: a host whose key changed under a client
	// that trusts its own record of it.
	changedHostKey bool
	// signInDelay holds every real userauth answer by this much: the host is
	// slow to let a person in, and still lets them in.
	signInDelay time.Duration
	// maxSessions is how many session channels one connection may hold open at
	// once, as sshd's MaxSessions counts them: the channel beyond it is refused
	// with `administratively prohibited`, and the slot a channel held is free
	// again once that channel closes (sessionfaults.go). Zero is no limit.
	maxSessions int
	refusePTY   bool
	// installFault makes the account's own install impossible while the
	// sessions it grants keep working: a full disk, or a home that cannot be
	// executed from (installfaults.go). Empty stages nothing.
	installFault installFault
	// printLine overrides stdout announcements in unit tests; nil writes to stdout.
	printLine func(string)
}

// acceptor runs the fixture's accept loop: it drops what the faults say to
// drop and serves the rest, building one ServerConfig per connection. It
// returns when the listener is closed.
func acceptor(ln net.Listener, f serverFaults, newConfig func(conn net.Conn) *gossh.ServerConfig) {
	dropped := 0
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		if dropped < f.dropAfterAccept {
			dropped++
			dropNewConnection(conn)
			continue
		}
		printLine("ACCEPT=" + conn.RemoteAddr().String())
		go serveConn(conn, newConfig(conn), f)
	}
}

// dropNewConnection ends a connection the fixture has just accepted without
// saying anything on it. The reset rather than an orderly close is deliberate:
// a client that only saw an end of file could not tell this from a server that
// answered and hung up mid-protocol, and the condition being staged is one
// where the dial itself was fine.
func dropNewConnection(conn net.Conn) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}
	_ = conn.Close()
}

// presentedHostKey is the host key the fixture actually presents. With
// changedKey it mints a fresh one, so the KNOWNHOSTS= line stays the record of
// a host this process no longer holds the private half of.
func presentedHostKey(changedKey bool, advertised gossh.Signer) (gossh.Signer, error) {
	if !changedKey {
		return advertised, nil
	}
	other, _, _, err := signer()
	if err != nil {
		return nil, fmt.Errorf("changed host key: %w", err)
	}
	return other, nil
}

// connConfig is everything one connection's ServerConfig is built from. A
// struct rather than positional parameters because the fault switches keep
// arriving, and a call site that swaps two strings still compiles.
type connConfig struct {
	userSigner    gossh.Signer
	rsaUserSigner gossh.Signer
	hostSigner    gossh.Signer
	banner        string
	password      string
	algorithms    string
	// faults are the server-side faults staged on this connection.
	faults serverFaults
	// onAuthAttempt fires on the client's first userauth attempt by any
	// method, after key exchange and before the password prompt.
	onAuthAttempt func()
}

// modernPubkeyAlgorithms is what an OpenSSH 8.8 and later sshd accepts for a
// public key, and the ABSENCE of `ssh-rsa` is the whole point: since 8.8 it is
// excluded from `PubkeyAcceptedAlgorithms` by default because it is SHA-1.
// A fixture that accepted it would answer "does this key authenticate" with a
// yes that no current server gives (nocx-1ebrs.17's journal line:
// `signature algorithm ssh-rsa not in PubkeyAcceptedAlgorithms`).
const modernPubkeyAlgorithms = "ssh-ed25519,rsa-sha2-256,rsa-sha2-512,ecdsa-sha2-nistp256"

// buildConfig assembles the ServerConfig for one connection.
func buildConfig(c connConfig) *gossh.ServerConfig {
	config := &gossh.ServerConfig{}
	if c.algorithms != "" {
		// ADVERTISED (the `server-sig-algs` extension) and ENFORCED (on the
		// signature that arrives), which is both halves of a real host's
		// `PubkeyAcceptedAlgorithms`.
		config.PublicKeyAuthAlgorithms = strings.Split(c.algorithms, ",")
	}
	if c.password != "" {
		// Password-auth fixture (the journey's hand-typed `ssh` must be
		// prompted): the fixture's own key is REFUSED so the client has no
		// publickey path, and the callback accepts exactly the one password.
		// A wrong password is an auth failure with the client's own exit
		// status — the journey's fail-open assertion.
		config.PasswordCallback = func(_ gossh.ConnMetadata, pass []byte) (*gossh.Permissions, error) {
			holdSignIn(c.faults.signInDelay)
			if string(pass) == c.password {
				return nil, nil
			}
			return nil, fmt.Errorf("e2e-sshd: wrong password")
		}
		config.PublicKeyCallback = func(_ gossh.ConnMetadata, _ gossh.PublicKey) (*gossh.Permissions, error) {
			return nil, fmt.Errorf("e2e-sshd: public key auth disabled")
		}
	} else {
		config.PublicKeyCallback = func(_ gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
			printLine("KEY_OFFER=" + sshtest.KeyFingerprint(key))
			holdSignIn(c.faults.signInDelay)
			// Compare the wire blob (algorithm + key), not the raw key: the
			// client sends key.Marshal(), which for ed25519 carries the
			// algorithm string ahead of the 32-byte key.
			if string(key.Marshal()) == string(c.userSigner.PublicKey().Marshal()) {
				return nil, nil
			}
			// A SECOND accepted key, when the fixture minted one: two shapes in
			// one host, which is what a spec storing both in the vault needs.
			if c.rsaUserSigner != nil && string(key.Marshal()) == string(c.rsaUserSigner.PublicKey().Marshal()) {
				return nil, nil
			}
			return nil, fmt.Errorf("e2e-sshd: unknown public key")
		}
	}
	// The CONN= signal, from ONE place and for every authentication method.
	//
	// It used to hang off PublicKeyCallback, which made it a statement about
	// how the client chose to authenticate rather than about whether it
	// arrived. A client that offers no key — because its key would not load,
	// because it has none, because it was told not to — connected, authenticated
	// by password and completed the whole session while the fixture stayed
	// silent, and the waiting spec reported "saw 0/1 CONN= lines in 30000ms":
	// a timeout naming the signal instead of the cause (nocx-z9s9.12).
	//
	// "none" is excluded deliberately, and that exclusion is the timing
	// contract. Every OpenSSH client opens with a `none` probe purely to learn
	// which methods exist; firing on it would signal roughly a whole round trip
	// before the client has rendered anything, and the journey types its
	// password the moment this line arrives. Measured: firing on `none` got the
	// journey past its old timeout and then failed it at the SECOND connection
	// with two entered blocks instead of three — a password typed into a prompt
	// that was not up yet.
	//
	// The first attempt of a real method is what the old publickey callback
	// happened to catch, and it is what the waiter actually needs: key exchange
	// done, the server's method list delivered, the client one response away
	// from a prompt.
	config.AuthLogCallback = func(_ gossh.ConnMetadata, method string, _ error) {
		if method == "none" {
			return
		}
		c.onAuthAttempt()
	}
	if c.banner != "" {
		b := c.banner
		config.BannerCallback = func(_ gossh.ConnMetadata) string { return b }
	}
	config.AddHostKey(c.hostSigner)
	return config
}

// holdSignIn is -sign-in-delay. It runs inside the auth callbacks, so the
// delay lands on the one exchange a person waits through — the answer to their
// method — and not on the key exchange or the version line before it. Zero
// holds nothing.
func holdSignIn(d time.Duration) {
	if d > 0 {
		time.Sleep(d)
	}
}

func signer() (gossh.Signer, ed25519.PrivateKey, ed25519.PublicKey, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("generate key: %w", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("signer: %w", err)
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, nil, nil, fmt.Errorf("signer: unexpected public key type")
	}
	return signer, priv, pub, nil
}

func writeUserKey(priv ed25519.PrivateKey) (string, error) {
	return writePrivateKey(priv)
}

// writePrivateKey writes one minted private key where a reader can path to it:
// the OpenSSH encoding, because the reader is the OpenSSH CLIENT and (for the
// RSA key) this run's own vault.
func writePrivateKey(priv crypto.PrivateKey) (string, error) {
	dir, err := os.MkdirTemp("", "nocx-e2e-sshd-*")
	if err != nil {
		return "", fmt.Errorf("temp dir: %w", err)
	}
	path := dir + "/id_e2e"
	if _, ok := priv.(ed25519.PrivateKey); !ok {
		path = dir + "/id_e2e_rsa"
	}
	// The OpenSSH encoding, because the reader is the OpenSSH CLIENT.
	//
	// This used to write PKCS#8, which OpenSSH cannot load for ed25519 at all:
	// `ssh -i` reports `Load key "…": invalid format`, offers no key, and then
	// authenticates by password as though nothing were wrong. Go's own
	// ssh.ParsePrivateKey reads both encodings, so every Go-side check of this
	// file passed throughout (nocx-z9s9.12).
	block, err := gossh.MarshalPrivateKey(priv, "")
	if err != nil {
		return "", fmt.Errorf("marshal key: %w", err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return "", fmt.Errorf("write key: %w", err)
	}
	return path, nil
}

// serveConn serves one authenticated connection. faults is what the session
// channels of this connection are held to — MaxSessions is counted per
// connection, which is the unit sshd counts it in.
func serveConn(conn net.Conn, config *gossh.ServerConfig, faults serverFaults) {
	defer func() { _ = conn.Close() }()
	sshConn, chans, reqs, err := gossh.NewServerConn(conn, config)
	if err != nil {
		printLine("HANDSHAKE_FAILED=" + conn.RemoteAddr().String())
		return
	}
	// AUTHENTICATED, and that is exactly where the count moves.
	//
	// Incrementing and printing under stdoutMu guarantees monotonic AUTH=<n>
	// order even when two connections finish concurrently, and emits
	// AUTH_USER=<user> in the same atomic section so callers can verify per-user
	// sign-in deltas without racing.
	printAuthenticated(sshConn.User())
	defer func() { _ = sshConn.Close() }()
	fwd := &forwards{conn: sshConn, listeners: map[string]net.Listener{}}
	defer fwd.closeAll()
	go fwd.serveGlobalRequests(reqs)

	sessions := newSessionBudget(faults.maxSessions)
	for newChan := range chans {
		switch newChan.ChannelType() {
		case "session":
			release, ok := sessions.admit()
			if !ok {
				// A real sshd's words for MaxSessions, and the same reason code:
				// the channel is refused by policy, not by a broken connection.
				_ = newChan.Reject(gossh.Prohibited, "open failed")
				continue
			}
			ch, reqs, err := newChan.Accept()
			if err != nil {
				release()
				return
			}
			go func() {
				defer release()
				handleSession(ch, reqs, faults)
			}()
		case "direct-tcpip":
			go serveDirectTCPIP(newChan)
		default:
			// Everything else is still refused BY NAME. The fixture serves
			// what nocx asks of a far side and nothing more: a channel type
			// it does not implement must fail as a real sshd fails it, not
			// be accepted and quietly dropped.
			_ = newChan.Reject(gossh.UnknownChannelType, "unknown channel type")
		}
	}
}

// directTCPIPDialTimeout bounds the fixture's own dial to the address a
// channel names. A refusal is a legitimate answer and arrives on its own —
// a closed port answers RST at once — but a filtered or blackholed address
// answers nothing at all, and a fixture that waits forever on it turns a
// wrong address in a spec into a timeout somewhere else entirely. Bounded
// here, so the far side always says something.
const directTCPIPDialTimeout = 10 * time.Second

// serveDirectTCPIP answers the channel a `-L`-shaped dial opens: the client
// names an address, the SERVER connects to it, and the two are spliced.
//
// This is the traffic an API request routed through a connection is made of.
// `apisend`'s route leases the pooled SSH connection and dials through it
// (apisend/routes.go → apisend/ssh_dialer.go → ssh.tunnelConn.Dial →
// gossh.Client.Dial), which is exactly one direct-tcpip channel per HTTP
// connection. While this fixture rejected the type, the only SSH server the
// e2e suite can start forwarded no TCP at all, so the connection half of the
// import — the half the feature exists for — could not be watched end to end
// by anything: a routed fetch failed here for a reason that has nothing to
// do with the product (nocx-n4rep).
//
// Same principle as the denied `tcpip-forward` above: a fixture may be
// small, it may not be dishonest about the protocol.
//
// THE DIAL HAPPENS BEFORE THE ACCEPT, deliberately. RFC 4254 §7.2 says the
// server opens the connection and answers the open with success or failure,
// and gossh's client turns a rejection into an error from Dial. Accepting
// first and closing the channel afterwards would report a connection that
// briefly existed instead of one that was refused — and the caller above it
// (`apisend`) distinguishes exactly those two.
//
// It reaches only what the channel names, and every spec that starts this
// fixture names a loopback address it bound itself. Nothing here consults
// the developer's ssh agent, ~/.ssh or any host outside the run.
func serveDirectTCPIP(newChan gossh.NewChannel) {
	// RFC 4254 §7.2: the address the SERVER should connect to, then the
	// originator's. gossh's channelOpenDirectMsg marshals them in that order.
	var p struct {
		DestAddr   string
		DestPort   uint32
		OriginAddr string
		OriginPort uint32
	}
	if err := gossh.Unmarshal(newChan.ExtraData(), &p); err != nil {
		_ = newChan.Reject(gossh.ConnectionFailed, "direct-tcpip: unreadable payload")
		return
	}
	dest := net.JoinHostPort(p.DestAddr, strconv.FormatUint(uint64(p.DestPort), 10))
	c, err := net.DialTimeout("tcp", dest, directTCPIPDialTimeout)
	if err != nil {
		_ = newChan.Reject(gossh.ConnectionFailed, fmt.Sprintf("direct-tcpip: dial %s: %v", dest, err))
		return
	}
	defer func() { _ = c.Close() }()

	ch, reqs, err := newChan.Accept()
	if err != nil {
		return
	}
	defer func() { _ = ch.Close() }()
	go gossh.DiscardRequests(reqs)

	// TCPIP= is the fixture's account of having carried the traffic, and it
	// is printed only once the channel is open and the far end connected —
	// so a spec waiting for it is waiting on a state and not on a duration.
	// Without it, a routed fetch and a direct one look identical from the
	// outside when both endpoints are on this machine's loopback, and the
	// spec would be asserting that the import worked rather than that it
	// went where the person sent it.
	printLine(fmt.Sprintf("TCPIP=%s", dest))

	pipe(ch, c)
}

// stdoutMu serialises the machine-readable lines. Until direct-tcpip there
// was one writer per connection and one at startup; a forwarded channel is
// opened per HTTP connection and several can be in flight at once, so the
// reader — which splits on newlines — needs the writes not to interleave.
var stdoutMu sync.Mutex

// printLine writes one machine-readable line to stdout and flushes it. It is
// the ONE place any of them is printed: a second spelling would be a second
// answer to "what does this server say when it does something", and the
// flush is what makes a spec waiting on a line see it rather than wait out a
// buffer.
func printLine(s string) {
	stdoutMu.Lock()
	defer stdoutMu.Unlock()
	fmt.Println(s)
	_ = os.Stdout.Sync()
}

// authenticated is the count of connections that have completed
// authentication, and it is a STATE rather than a log: a reader asks it the
// same way it asks everything else this fixture decides. serveConn prints it
// as AUTH=<n> on every connection that gets in, which is what makes "exactly
// one authenticated connection" a number a spec compares rather than a count
// of lines it has to trust.
//
// It is ONE counter for the PROCESS, which is exactly right for the fixture —
// one binary, one accept loop, one number for the far host. A Go test that
// starts several servers in one process therefore shares it, and must assert
// DELTAS from a baseline it takes itself rather than absolute values;
// TestAuthCount_CountsAuthenticatedConnectionsOnly is written that way.
//
// Guarded by its own mutex rather than stdoutMu's: the two protect different
// things (a count that is read on its own, and the interleaving of writes), and
// sharing one lock would make the counter's test depend on the printer's.
var authenticated struct {
	mu sync.Mutex
	n  int
}

// noteAuthenticated records one authenticated connection and answers with the
// running count — the value the AUTH= line carries.
//
// There is deliberately NO read-only accessor beside it: a function only a test
// calls is dead code by this repository's deadcode ratchet, and the test that
// needs the number reads `authenticated.n` under its own lock the way the
// printer does.
func noteAuthenticated() int {
	authenticated.mu.Lock()
	defer authenticated.mu.Unlock()
	authenticated.n++
	return authenticated.n
}

// printAuthenticated increments the authenticated counter and writes both
// AUTH=<n> and AUTH_USER=<user> under stdoutMu so concurrent logins cannot
// reorder AUTH=<n> lines on stdout.
func printAuthenticated(user string) {
	stdoutMu.Lock()
	defer stdoutMu.Unlock()
	n := noteAuthenticated()
	fmt.Println("AUTH=" + strconv.Itoa(n))
	fmt.Println("AUTH_USER=" + oneLine(user))
	_ = os.Stdout.Sync()
}

// pipe splices an SSH channel and a TCP connection, returning when either
// direction ends. The caller closes both, which unblocks the copy that is
// still running.
//
// One owner for "join these two", used by the direct-tcpip channel above and
// by the forwarded-tcpip one below: the two differ only in which side opened
// the channel, and a second copy of the loop would be a second answer to one
// question.
func pipe(ch gossh.Channel, c net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(ch, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, ch); done <- struct{}{} }()
	<-done
}

// forwards implements remote port forwarding — the `tcpip-forward` global
// request and the `forwarded-tcpip` channels that answer it.
//
// This fixture used to hand every global request to gossh.DiscardRequests,
// which replies "denied" to anything wanting an answer. The product's remote
// lifecycle channel is built on remote forwarding (ADR-0024), so every SSH
// session this fixture served came up conventional — "lifecycle channel
// refused; session stays conventional" — and the specs that watch a remote
// shell produce blocks could never have passed. They were failing on main for
// this, not for anything in the product (nocx-cbtc).
//
// A fixture may be small; it may not be dishonest about the protocol. Denying
// a request the real server grants makes every test above it prove the wrong
// thing.
type forwards struct {
	conn      gossh.Conn
	mu        sync.Mutex
	listeners map[string]net.Listener
}

// serveGlobalRequests answers tcpip-forward and cancel-tcpip-forward, and
// refuses the rest the way DiscardRequests did.
func (f *forwards) serveGlobalRequests(reqs <-chan *gossh.Request) {
	for req := range reqs {
		switch req.Type {
		case "tcpip-forward":
			addr, port, err := f.listen(req.Payload)
			if err != nil {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			if req.WantReply {
				// RFC 4254 §7.1: when the client asked for port 0 the reply
				// carries the port actually bound, and the client addresses
				// the forward by it.
				_ = req.Reply(true, gossh.Marshal(struct{ Port uint32 }{port}))
			}
			_ = addr
		case "cancel-tcpip-forward":
			var p struct {
				Addr string
				Port uint32
			}
			if err := gossh.Unmarshal(req.Payload, &p); err == nil {
				f.cancel(fmt.Sprintf("%s:%d", p.Addr, p.Port))
			}
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

// listen binds the requested address and serves it until cancelled.
func (f *forwards) listen(payload []byte) (string, uint32, error) {
	var p struct {
		Addr string
		Port uint32
	}
	if err := gossh.Unmarshal(payload, &p); err != nil {
		return "", 0, fmt.Errorf("tcpip-forward payload: %w", err)
	}
	// The bind address is honoured as asked, and 127.0.0.1 is what the
	// product requests (ADR-0024 pins the literal, never "localhost").
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", p.Addr, p.Port))
	if err != nil {
		return "", 0, fmt.Errorf("tcpip-forward listen: %w", err)
	}
	bound, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return "", 0, fmt.Errorf("tcpip-forward: not a tcp listener")
	}
	key := fmt.Sprintf("%s:%d", p.Addr, p.Port)
	f.mu.Lock()
	f.listeners[key] = ln
	f.mu.Unlock()

	go f.accept(ln, p.Addr, uint32(bound.Port)) // #nosec G115 -- a bound TCP port is 0..65535
	return p.Addr, uint32(bound.Port), nil      // #nosec G115 -- same
}

// accept opens one forwarded-tcpip channel per inbound connection and splices
// it to the client, which is the whole point of the forward.
func (f *forwards) accept(ln net.Listener, bindAddr string, bindPort uint32) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go f.splice(c, bindAddr, bindPort)
	}
}

func (f *forwards) splice(c net.Conn, bindAddr string, bindPort uint32) {
	defer func() { _ = c.Close() }()
	origin, _ := c.RemoteAddr().(*net.TCPAddr)
	var originAddr string
	var originPort uint32
	if origin != nil {
		originAddr = origin.IP.String()
		originPort = uint32(origin.Port) // #nosec G115 -- a TCP port is 0..65535
	}
	payload := gossh.Marshal(struct {
		Addr       string
		Port       uint32
		OriginAddr string
		OriginPort uint32
	}{bindAddr, bindPort, originAddr, originPort})

	ch, reqs, err := f.conn.OpenChannel("forwarded-tcpip", payload)
	if err != nil {
		return
	}
	defer func() { _ = ch.Close() }()
	go gossh.DiscardRequests(reqs)

	pipe(ch, c)
}

func (f *forwards) cancel(key string) {
	f.mu.Lock()
	ln, ok := f.listeners[key]
	delete(f.listeners, key)
	f.mu.Unlock()
	if ok {
		_ = ln.Close()
	}
}

func (f *forwards) closeAll() {
	f.mu.Lock()
	lns := make([]net.Listener, 0, len(f.listeners))
	for k, ln := range f.listeners {
		lns = append(lns, ln)
		delete(f.listeners, k)
	}
	f.mu.Unlock()
	for _, ln := range lns {
		_ = ln.Close()
	}
}

type sessionState struct {
	mu      sync.Mutex
	cols    uint16
	rows    uint16
	master  *os.File
	process *os.Process
	started bool
	// ptyReq records whether a pty-req preceded the command request. sshd
	// treats the pty as an option on the session: a client that wants a
	// terminal asks for one first, and a client that does not (`ssh host
	// cmd`) gets pipes. The fixture must make the same choice — the remote
	// helper protocol (Task 6 of the remote-helper plan) is built on a
	// pty-less exec, and a pty would translate \n to \r\n and echo input
	// back, corrupting binary frames (plan D19).
	ptyReq bool
	// faults are the connection's server-side faults, so the session's own
	// decisions (which command it refuses to execute, what its SFTP writes
	// answer) are made where the request arrives.
	faults serverFaults
}

// sawPtyReq reports whether this session's client requested a pty before the
// command request. Callers use it to pick the pipe path over the pty path.
func (s *sessionState) sawPtyReq() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ptyReq
}

// clampU16 bounds a window-size field before the narrowing conversion
// (gosec G115 wants the check, not a raw cast).
func clampU16(v uint32) uint16 {
	if v > 65535 {
		return 65535
	}
	return uint16(v)
}

func handleSession(ch gossh.Channel, reqs <-chan *gossh.Request, faults serverFaults) {
	st := &sessionState{cols: 80, rows: 24, faults: faults}
	done := make(chan struct{})

	go func() {
		defer close(done)
		for req := range reqs {
			switch req.Type {
			case "pty-req":
				if st.faults.refusePTY {
					printLine("PTYREFUSED=1")
					_ = req.Reply(false, nil)
					continue
				}
				// RFC 4254 §6.2: term, cols, rows, width, height, modes.
				var p struct {
					Term  string
					Cols  uint32
					Rows  uint32
					W     uint32
					H     uint32
					Modes string
				}
				if gossh.Unmarshal(req.Payload, &p) == nil {
					st.mu.Lock()
					st.cols = clampU16(p.Cols)
					st.rows = clampU16(p.Rows)
					st.ptyReq = true
					st.mu.Unlock()
				}
				_ = req.Reply(true, nil)
			case "window-change":
				var w struct {
					Cols uint32
					Rows uint32
					W    uint32
					H    uint32
				}
				if gossh.Unmarshal(req.Payload, &w) == nil {
					st.mu.Lock()
					st.cols = clampU16(w.Cols)
					st.rows = clampU16(w.Rows)
					// THE MASTER, NOT THE SLAVE (nocx-evj4b.1.9). The parent
					// closes its slave copy the moment the child owns the pty,
					// so the child's exit is an EOF on the master; an ioctl on
					// that closed fd answers "use of closed file" and a real
					// sshd's window-change would silently do nothing. A
					// running shell would then keep the pty-req's size while
					// the client's screen had the new one.
					if st.master != nil {
						_ = pty.Setsize(st.master, &pty.Winsize{Rows: st.rows, Cols: st.cols})
					}
					st.mu.Unlock()
				}
				_ = req.Reply(true, nil)
			case "shell":
				_ = req.Reply(true, nil)
				startCommand(ch, st, shellRequestCommand(), "shell")
			case "exec":
				var e struct{ Command string }
				if gossh.Unmarshal(req.Payload, &e) != nil {
					_ = req.Reply(false, nil)
					continue
				}
				_ = req.Reply(true, nil)
				if st.sawPtyReq() {
					startCommand(ch, st, e.Command, "exec")
				} else {
					// A pty-less exec is the helper's own lane: internal/helper's
					// client frames its protocol over stdin/stdout of a channel
					// that never asked for a terminal, so the fixture has to serve
					// it over pipes rather than a pty.
					startPipeCommand(ch, st, e.Command)
				}
			case "subsystem":
				// RFC 4254 §6.5: one string, the subsystem name. OpenSSH ships
				// `internal-sftp` and is configured with it by default, so a far
				// side that refuses this request is not a smaller sshd — it is a
				// different one. Two consumers depend on it: nocx publishes its
				// integration bundle over SFTP and nothing else (ADR-0049), and
				// the helper install lease (internal/ssh.HelperInstallConn)
				// writes the versioned binary through the same subsystem. While
				// this fell through to `default`, every connection to the fixture
				// came up "Not integrated", which is the same class of dishonesty
				// as the denied tcpip-forward above, and every helper install
				// would have answered deployFailed.
				var sub struct{ Name string }
				if gossh.Unmarshal(req.Payload, &sub) != nil || sub.Name != "sftp" {
					_ = req.Reply(false, nil)
					continue
				}
				_ = req.Reply(true, nil)
				startSFTP(ch, st)
			default:
				_ = req.Reply(false, nil)
			}
		}
	}()
	<-done
	// The request stream ends on full channel close, not on stdin EOF.
	// Hang up the shell before closing the PTY: a blocked master read can
	// hold the fd open, and not every kernel hangs up the shell on close.
	st.mu.Lock()
	if st.process != nil {
		_ = st.process.Signal(syscall.SIGHUP)
		_ = st.master.Close()
		st.master = nil
	}
	st.mu.Unlock()
	_ = ch.Close()
}

// startCommand runs the given command on a fresh PTY with the real bash and
// wires it to the channel. The command is wrapped in `bash -c` so launcher
// strings (`exec bash --rcfile <(...) -i`) execute as shell constructs. The
// parent's copy of the slave is closed after Start, mirroring pty.Start: the
// child alone holds the slave, so its exit propagates EOF to the master and
// the channel closes. stderr of the child is echoed to the fixture's stderr
// so a spawn failure is observable instead of a silent dead session.
// sessionEnv is the environment a session gets, and SHELL is why it exists.
//
// A real sshd sets SHELL from the account's passwd entry, and nocx's installed
// launcher carrier reads exactly that to choose its script:
//
//	case "${SHELL:-/bin/sh}" in */bash) … */zsh) … *) … posix
//
// This used to pass os.Environ() straight through, so SHELL was whatever had
// leaked in from whoever started the fixture — and in the e2e container nothing
// sets it. Every connection over the installed launcher therefore took the POSIX
// fallback and reported `tier=minimal`, while the first connection's argv-borne
// launcher — which the backend picks, not the remote — reported `tier=enhanced`.
// One host, two answers to "which shell is this", depending only on which path
// asked (nocx-z9s9.13).
//
// Set explicitly rather than inherited: this fixture already decides the login
// shell by exec'ing bash, and a decision it makes is a decision it should
// publish.
func sessionEnv(shell string) []string {
	if fixtureLoginShell != "" {
		shell = fixtureLoginShell
	}
	// -ports-tools puts its fixture directory FIRST on the session's PATH
	// (portstools.go): the far helper is started from a command this fixture
	// runs, so the ladder resolves its rungs against the environment below.
	// The switch is off in every run that does not ask for it, and then PATH
	// passes through untouched — a fixture that rewrote it unconditionally
	// would be changing the thing it is supposed to serve.
	prefix := portsToolsPathPrefix()
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "SHELL=") || strings.HasPrefix(kv, "TERM=") {
			continue
		}
		if prefix != "" && strings.HasPrefix(kv, "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "SHELL="+shell, "TERM=xterm-256color")
	if prefix != "" {
		env = append(env, "PATH="+withPortsToolsString(os.Getenv("PATH")))
	}
	return env
}

// claim reports whether this channel is still free to start something. A
// session channel runs exactly one thing â a shell, an exec or a subsystem
// â and the second request to arrive is refused rather than raced.
func (st *sessionState) claim() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.started {
		return false
	}
	st.started = true
	return true
}

// startSFTP serves the SFTP subsystem on the channel, which is what OpenSSH's
// `internal-sftp` does and what the nocx publisher speaks to.
//
// pkg/sftp's server advertises posix-rename@openssh.com, and that matters
// rather than being incidental: sftpFS.Rename refuses to replace an existing
// destination on a server without it (there is deliberately no
// remove-then-rename fallback), so a fixture lacking the extension would take
// a first publish and refuse every manifest upgrade after it â a far side
// that half-works is worse than one that refuses, because the spec above it
// would prove the wrong thing.
//
// The bundle is written under the session's own $HOME, which the e2e home
// boundary has already moved into the run's disposable directory: this serves
// the real filesystem, exactly as a real sftp-server does, and the isolation
// stays where it already is.
func startSFTP(ch gossh.Channel, st *sessionState) {
	if !st.claim() {
		return
	}
	var link io.ReadWriteCloser = &pacedSFTP{Channel: ch}
	switch st.faults.installFault {
	case installFaultDiskFull:
		// The fault sits above the pacing and below the server: the bytes still
		// arrive at the paced rate, and the server never sees a write.
		link = newDiskFullSFTP(link)
	case installFaultRefuseRetire:
		// The refusal sits in the same place but judges the request: the
		// retirement's write and rename of an installer-era target are answered
		// as a read-only mount, and everything else — the bundle publish, the
		// launch carrier, reads and stats — is served untouched
		// (installfaults.go's retireRefusingSFTP).
		link = newRetireRefusingSFTP(link, accountHome())
	}
	srv, err := sftp.NewServer(link, sftp.WithServerWorkingDirectory(accountHome()))
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e-sshd: sftp server:", err)
		_ = ch.Close()
		return
	}
	go func() {
		// Serve returns io.EOF when the client closes the session, which is
		// the ordinary end of a publish and not a failure.
		serveErr := srv.Serve()
		_ = srv.Close()
		status := uint32(0)
		if serveErr != nil && !errors.Is(serveErr, io.EOF) {
			fmt.Fprintln(os.Stderr, "e2e-sshd: sftp serve:", serveErr)
			status = 1
		}
		// The same contract as startCommand: an explicit exit-status and then
		// EOF, because a real ssh client waits for both.
		_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Status uint32 }{Status: status}))
		_ = ch.Close()
	}()
}

// sftpSlowUntil and sftpUploadBps are the fixture's slow link. While the
// first names a path that does not exist, bytes ARRIVING over SFTP — the
// client's writes, which is what a helper upload is — are read at the
// second's rate, and go to full speed the moment the file is created. That is
// a state a spec controls rather than a duration it waits out, and it is the
// same shape a WAN has: the bytes take as long as they take, and nothing
// tells either end when the link will come up.
//
// THE READ SIDE IS THE UPLOAD. An SFTP server reads the client's packets; its
// own writes carry responses and, on the verification pass, the whole binary
// back. Pacing writes would slow the READ that proves the install instead of
// the transfer a person is watching — measured, the first version of this did
// exactly that and left the upload full speed (nocx-3an1s.2.10).
var (
	sftpSlowUntil string
	sftpUploadBps int
)

// pacedSFTP is the channel the SFTP server reads through. It is the fixture's
// own link shaping and nothing about the product.
type pacedSFTP struct {
	gossh.Channel
	mu      sync.Mutex
	read    int64
	started time.Time
}

func (p *pacedSFTP) Read(b []byte) (int, error) {
	n, err := p.Channel.Read(b)
	if n > 0 {
		p.pace(int64(n))
	}
	return n, err
}

func (p *pacedSFTP) pace(n int64) {
	rate := sftpUploadRate()
	if rate <= 0 {
		return
	}
	p.mu.Lock()
	if p.started.IsZero() {
		p.started = time.Now()
	}
	p.read += n
	due := p.started.Add(time.Duration(float64(p.read) / float64(rate) * float64(time.Second)))
	p.mu.Unlock()
	if wait := time.Until(due); wait > 0 {
		time.Sleep(wait)
	}
}

// sftpUploadRate answers the pacing for the next read: the flag's rate while
// the gate file is absent, and zero — a normal link — once it exists.
func sftpUploadRate() int {
	if sftpUploadBps <= 0 || sftpSlowUntil == "" {
		return 0
	}
	if _, err := os.Stat(sftpSlowUntil); err == nil {
		return 0
	}
	return sftpUploadBps
}

// shellRequestCommand is what a bare `shell` request runs: the account's login
// shell when the fixture was told one, and a plain interactive bash otherwise.
//
// IT USED TO BE `exec bash -i` UNCONDITIONALLY, whatever `-shell` said, and
// that made the stand lie about the far program (nocx-oalo1.8.8). bash's
// readline announces bracketed paste — DECSET 2004, `\x1b[?2004h` — as it
// starts, so a spec that configured an account shell of /bin/sh (which never
// announces the mode) was in fact driving a program that had asked for
// bracketed paste. nocx frames a composer submit by the program's OWN mode on
// a pane with no shell integration (frontend/src/terminal-content.ts's
// submitPasteFraming answers 'auto'; internal/sessionruntime encodes through
// emulator.Paste, ADR-0004), so the submit such a spec expected to read as
// bare text with CR line endings arrived as `\x1b[200~…\x1b[201~` with the
// LF line endings a bracketed paste keeps. The product was right about the
// program it was talking to; the fixture ran a different one.
//
// Under a pty a shell with no command is interactive, so no `-i` is added,
// and none is invented for an account shell the caller named.
func shellRequestCommand() string {
	if fixtureLoginShell != "" {
		return "exec " + shellQuote(fixtureLoginShell)
	}
	return "exec bash -i"
}

func startCommand(ch gossh.Channel, st *sessionState, command, kind string) {
	if !st.claim() {
		return
	}
	var noExec *noExecObserver
	if st.faults.installFault == installFaultNoExec {
		stripNoExecPermissions(accountHome())
		noExec = newNoExecObserver(accountHome(), st.faults.printLine)
	}

	master, slave, err := pty.Open()
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e-sshd: pty open:", err)
		return
	}
	st.mu.Lock()
	cols, rows := st.cols, st.rows
	st.mu.Unlock()
	_ = pty.Setsize(slave, &pty.Winsize{Rows: rows, Cols: cols})

	bash, err := exec.LookPath("bash")
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e-sshd: bash not found:", err)
		_ = slave.Close()
		_ = master.Close()
		return
	}
	// The far program's input record, announced before the channel that fills it
	// exists so a caller can open the file and wait on its LENGTH rather than on
	// a guess about when the fixture got to it.
	inputLog, inputLogPath, logErr := openInputLog()
	if logErr != nil {
		fmt.Fprintln(os.Stderr, "e2e-sshd:", logErr)
	}
	if inputLogPath != "" {
		printLine("INPUTLOG=" + inputLogPath + " KIND=" + kind)
	}
	//nolint:gosec // dev-only fixture: the command string is this binary's own contract.
	cmd := exec.Command(bash, "-c", command)
	cmd.Env = sessionEnv(bash)
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = ptySetctty()
	session, err := liveSessions.start(cmd, master)
	if err != nil {
		if !errors.Is(err, errStopBegan) {
			fmt.Fprintln(os.Stderr, "e2e-sshd: spawn:", err)
		}
		_ = slave.Close()
		_ = master.Close()
		if inputLog != nil {
			_ = inputLog.Close()
		}
		_ = ch.Close()
		return
	}
	// The child holds the slave through its stdio fds; the parent's copy is
	// closed so the child's exit produces EOF on the master.
	_ = slave.Close()
	st.mu.Lock()
	st.master, st.process = master, cmd.Process
	st.mu.Unlock()

	// THE WAIT IS NOT BEHIND THE OUTPUT COPY (ALX-3532 review). It used to run
	// after `io.Copy(ch, master)`, so a client that stopped reading — or a
	// foreground job that kept the slave open — held the reap for ever, and the
	// sweep waited on a process that had already exited. `exited` closes the
	// moment the child is reaped; the status is still sent after the copy, which
	// is what keeps the output ahead of the status on the wire.
	copied := make(chan struct{})
	go func() {
		var src io.Reader = master
		if noExec != nil {
			src = io.TeeReader(master, noExec)
		}
		_, _ = io.Copy(ch, src)
		close(copied)
	}()
	go func() {
		_ = cmd.Wait()
		session.exited()
		printLine("PTY_EXIT")
		<-copied
		// A real ssh client terminates only on an explicit exit-status
		// followed by channel EOF (the journey's `exit` must end the remote
		// session cleanly and hand the real code to the local shell). The
		// shell's own `exit N` is the child's exit status; without this the
		// server waits for the client to close the channel while the client
		// waits for the server — a deadlock that looks like a hung ssh.
		code := 0
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		// A negative code means the process was signalled; the wire field is
		// unsigned, and the fixture only has to be faithful about ordinary
		// exits, so a signal reports as 255 the way a shell would.
		if code < 0 {
			code = 255
		}
		if noExec != nil {
			noExec.announceIfRefused(code)
		}
		_, _ = ch.SendRequest(
			"exit-status",
			false,
			gossh.Marshal(struct{ Status uint32 }{Status: uint32(code)}), // #nosec G115 — clamped non-negative just above.
		)
		st.mu.Lock()
		if st.master != nil {
			_ = st.master.Close()
			st.master = nil
		}
		st.process = nil
		st.mu.Unlock()
		_ = ch.Close()
	}()
	go func() {
		if inputLog != nil {
			defer func() { _ = inputLog.Close() }()
		}
		_, _ = io.Copy(recordingWriter{master: master, log: inputLog}, ch)
		// THE CLIENT HALF-CLOSING ITS STDIN IS NOT THE END OF THE COMMAND,
		// and closing the master here said it was.
		//
		// gossh sends channel EOF the moment a session with no Stdin starts,
		// which is every `sess.Output(...)` — so `exec` ran, the master was
		// closed under it, the child took SIGHUP from its own controlling
		// terminal and every exec on this fixture answered "Process exited
		// with status 255" with no output at all. Nothing noticed while the
		// integration bundle travelled in the ssh command line: the one
		// caller is GetRemoteHome, whose failure was fail-open and cost the
		// old path nothing. ADR-0049 moved the bundle onto SFTP, which needs
		// that home, so a fixture that cannot run `echo $HOME` now reports
		// itself to the user as "nocx could not copy its shell integration to
		// this host".
		//
		// So NOTHING HAPPENS HERE, which is also what a real sshd does: this
		// session has a PTY, a PTY cannot be half-closed, and OpenSSH answers
		// a client stdin EOF on a pty session by simply ceasing to write.
		// A full channel close instead ends the request loop in handleSession.
		//
		// The cost is stated rather than hidden: a command that READS stdin
		// would now wait for input that can never arrive. Every caller of
		// exec here — GetRemoteHome's `echo $HOME`, the command-name probe
		// and scan — reads none, and injecting an EOT to cover the case that
		// does not exist is not faithfulness but invention: it also reaches
		// the interactive shell on this fixture, where ^D means "exit".
	}()
}

// startPipeCommand runs the given command with the channel itself as its
// stdio — no pty, no line discipline. This is how sshd serves an exec
// channel when the client never asked for a terminal: the command's stdin
// and stdout are pipes, so 0x0A stays 0x0A, nothing is echoed, and binary
// data survives byte-identical. The remote helper protocol is built on
// exactly this lane (plan Task 6): frames are binary, and the pty path
// would corrupt them (plan D19).
//
// The command is wrapped in `bash -c` and given sessionEnv for the same
// reasons the pty path states on startCommand: launcher strings execute as
// shell constructs, and SHELL is published rather than inherited.
// cmd.Wait() returns only after the exec/stdout and exec/stderr copy
// goroutines have flushed everything into the channel (os/exec pipes the
// non-*os.File stdio), so when the status is sent below, every byte the
// command wrote has already reached the client — the same ordering the pty
// path documents above: exit-status first, then channel close.
func startPipeCommand(ch gossh.Channel, st *sessionState, command string) {
	st.mu.Lock()
	if st.started {
		st.mu.Unlock()
		return
	}
	st.started = true
	st.mu.Unlock()
	var noExec *noExecObserver
	if st.faults.installFault == installFaultNoExec {
		stripNoExecPermissions(accountHome())
		noExec = newNoExecObserver(accountHome(), st.faults.printLine)
	}

	bash, err := exec.LookPath("bash")
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e-sshd: bash not found:", err)
		return
	}
	//nolint:gosec // dev-only fixture: the command string is this binary's own contract.
	cmd := exec.Command(bash, "-c", command)
	cmd.Env = sessionEnv(bash)
	// STDIN THROUGH AN os.Pipe, NOT THE CHANNEL ITSELF, and the indirection is
	// the whole point. os/exec only hands a descriptor straight to the child
	// when Stdin is an *os.File; for anything else it copies on a goroutine
	// and — its own words — "Wait will not return until the goroutine copying
	// to the process's stdin has completed". That goroutine reads the ssh
	// channel, so Wait waited for the CLIENT to close its stdin rather than
	// for the command to exit, and exit-status and the channel close waited
	// with it.
	//
	// Which deadlocked every client that keeps stdin open, and nocx's mux
	// client is exactly that: internal/ssh/mux hands the master a socketpair
	// it holds for the life of the session. `echo $HOME` finished in
	// microseconds while its caller read stdout for an EOF that could not
	// arrive until the connection died 48 s later — and by then the mux
	// master was gone, so the SFTP publish that follows found no control
	// socket and the far side never integrated (nocx-eoijp).
	//
	// A real sshd reaps the child and reports the status then. So does this,
	// now: the child gets a real descriptor, Wait waits for the child alone,
	// and the copier below is nobody's dependency — it ends when ch.Close()
	// below makes its read return.
	inR, inW, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e-sshd: stdin pipe:", err)
		return
	}
	cmd.Stdin = inR
	cmd.Stdout = ch
	if noExec != nil {
		cmd.Stderr = io.MultiWriter(ch.Stderr(), noExec)
	} else {
		cmd.Stderr = ch.Stderr()
	}
	// ITS OWN PROCESS GROUP (ALX-3532 review). A pty session is a session
	// leader (ptySetctty), so `kill(-pid)` is exactly its tree; a pipe session
	// used to stay in THIS process's group, where the sweep could not signal
	// the command's children without signalling the fixture itself — and a
	// child that outlived `bash -c` also kept os/exec's stdout pipe open, so
	// `Wait` never returned and the sweep waited out both graces.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	session, err := liveSessions.start(cmd, nil)
	if err != nil {
		if !errors.Is(err, errStopBegan) {
			fmt.Fprintln(os.Stderr, "e2e-sshd: spawn:", err)
		}
		_ = inR.Close()
		_ = inW.Close()
		_ = ch.Close()
		return
	}
	// The child holds its own copy; ours would keep the read end open and
	// hide a closed writer from it.
	_ = inR.Close()
	go func() {
		_, _ = io.Copy(inW, ch)
		_ = inW.Close()
	}()

	go func() {
		_ = cmd.Wait()
		session.exited()
		code := 0
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		// A negative code means the process was signalled; the wire field is
		// unsigned, and the fixture only has to be faithful about ordinary
		// exits, so a signal reports as 255 the way a shell would.
		if code < 0 {
			code = 255
		}
		if noExec != nil {
			noExec.announceIfRefused(code)
		}
		_, _ = ch.SendRequest(
			"exit-status",
			false,
			gossh.Marshal(struct{ Status uint32 }{Status: uint32(code)}), // #nosec G115 — clamped non-negative just above.
		)
		_ = ch.Close()
	}()
}

// The sftp server's root: the fixture account's home, resolved before the
// -repo seeding chdirs. A real sshd's sftp-server starts in the user's home,
// and the helper install lease (internal/ssh.HelperInstallConn.Home) discovers
// that home via SFTP RealPath(".") — so the server must root RELATIVE paths at
// the account home, never at the fixture's process cwd, which the -repo seeding
// chdirs into the repository. A server rooted there would answer the repository
// path as the home and install the helper INTO the repository — the acceptance
// test caught exactly that.
//
// HOME IS READ EVERY TIME, and only the HOME-less fallback is resolved once.
// The account is a property of the environment, which does not change while the
// fixture runs; the cwd does, which is why the fallback cannot be recomputed
// (run() takes it before the seeding chdir). Caching the HOME branch as well
// made the answer a process-lifetime fact, so a test that set its own HOME for
// one account served every later test out of the first one's home.
var (
	sftpRootOnce sync.Once
	sftpRoot     string
)

func accountHome() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	// HOME-less environment: fall back to the cwd at first use. run() calls
	// this BEFORE the seeding chdir, so the fallback is the pre-repository cwd
	// even then.
	sftpRootOnce.Do(func() {
		if wd, err := os.Getwd(); err == nil {
			sftpRoot = wd
		}
	})
	return sftpRoot
}

// seedRepo creates the acceptance repository at dir and chdirs the fixture
// into it, so a shell this process serves DIRECTLY starts inside the
// repository. That covers the fixture's own PTY and exec paths; it does not
// cover a helper-hosted session, where the far nocx-helper spawns the shell
// through internal/pty (NewLocal), whose resolveCwd falls back to the
// login user's home when no cwd is given — the same place a real sshd
// starts a login shell. The repository carries its own git identity — a
// commit's success never depends on the environment the fixture inherits.
//
// The contents are the acceptance test's three load-bearing pieces:
//
//   - an initial commit with a base file, so the repository has a HEAD and
//     the hostile file is the ONLY change the panel sees;
//   - an untracked file whose name has a space, a quote, a leading dash and
//     a newline (the D8 hostile filename) — the one path the panel stages;
//   - a pre-commit hook that writes a marker OUTSIDE the repository (a
//     marker inside would show up in the post-commit status, which the
//     acceptance asserts is clean) and prints more than one packet of
//     output to each of stdout and stderr — under the commit capture bound
//     (git.MaxCommitOutputBytes, 64 KiB per stream), so the commit still
//     succeeds, and larger than one SSH data packet, so the output would
//     expose a reader that stops at a packet boundary.
//
// The hook is installed after the initial commit: the seed's own commit
// must not run it.
func seedRepo(dir string) (string, string, error) {
	marker, hostile := "", ""
	gitBin, lookErr := exec.LookPath("git")
	if lookErr != nil {
		return "", "", fmt.Errorf("seed repo: git not found: %w", lookErr)
	}
	run := func(args ...string) error {
		cmd := exec.Command(gitBin, args...) // #nosec G204 — gitBin is LookPath-resolved; args are fixed literals at every call site
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("seed repo: git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", "", fmt.Errorf("seed repo: mkdir: %w", err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "e2e@nocx.local"},
		{"config", "user.name", "nocx e2e"},
		{"config", "commit.gpgsign", "false"},
	} {
		if err := run(args...); err != nil {
			return "", "", err
		}
	}
	// #nosec G306 — a repository working-tree file, not a secret
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o644); err != nil {
		return "", "", fmt.Errorf("seed repo: base file: %w", err)
	}
	if err := run("add", "base.txt"); err != nil {
		return "", "", err
	}
	if err := run("commit", "-q", "-m", "initial"); err != nil {
		return "", "", err
	}

	hostile = "-staged 'file\nname.txt"
	// #nosec G306 — a repository working-tree file, not a secret
	if err := os.WriteFile(filepath.Join(dir, hostile), []byte("hostile\n"), 0o644); err != nil {
		return "", "", fmt.Errorf("seed repo: hostile file: %w", err)
	}

	markerDir, err := os.MkdirTemp("", "nocx-e2e-remote-marker-*")
	if err != nil {
		return "", "", fmt.Errorf("seed repo: marker dir: %w", err)
	}
	marker = filepath.Join(markerDir, "pre-commit-ran")

	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	// THE PAUSE IS THE INTERVAL, MADE OBSERVABLE — not a wait, and not a
	// tuning constant. Git moves the branch only once a pre-commit hook has
	// EXITED, so between this marker appearing and HEAD moving there is a
	// whole hook's worth of work during which the repository still says
	// `initial`. The acceptance used to latch on the marker and read HEAD
	// immediately after, which is a read inside that interval: it passed
	// whenever the hook happened to finish first and went red when it did
	// not, one CI run in several, in whichever browser lost the toss
	// (nocx-02fyv).
	//
	// Widening the interval here makes the wrong latch fail EVERY time
	// instead of occasionally, which is the difference between a test that
	// catches that mistake and one that merely might. It is a duration in
	// the fixture rather than in a test — a faster machine only makes the
	// window it opens more generous, never smaller — so nothing here
	// depends on timing in the sense AGENTS.md forbids.
	script := "#!/bin/sh\n" +
		"# nocx acceptance fixture: write the marker, hold the interval open,\n" +
		"# and be chatty.\n" +
		"touch '" + marker + "'\n" +
		"sleep 2\n" +
		"i=0\n" +
		"while [ $i -lt 500 ]; do printf 'pre-commit packet %04d %064d\\n' \"$i\" \"$i\"; i=$((i+1)); done\n" +
		"i=0\n" +
		"while [ $i -lt 500 ]; do printf 'pre-commit stderr %04d %064d\\n' \"$i\" \"$i\" >&2; i=$((i+1)); done\n" +
		"exit 0\n"
	// A hook must be executable; write it private first and chmod after, so
	// gosec's G306 (writes must be 0600) has nothing to flag and the file
	// never exists world-writable mid-write.
	if err := os.WriteFile(hook, []byte(script), 0o600); err != nil {
		return "", "", fmt.Errorf("seed repo: hook: %w", err)
	}
	// #nosec G302 — git requires the pre-commit hook to be executable.
	if err := os.Chmod(hook, 0o755); err != nil {
		return "", "", fmt.Errorf("seed repo: hook chmod: %w", err)
	}

	if err := os.Chdir(dir); err != nil {
		return "", "", fmt.Errorf("seed repo: chdir: %w", err)
	}
	return marker, hostile, nil
}
