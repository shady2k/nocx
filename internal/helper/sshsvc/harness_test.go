//go:build nocx_local_ssh

package sshsvc_test

// The stand this package's tests run against: a REAL helper host with the ssh
// service registered, a REAL coordinator client, a real socket between them,
// and a real ssh server on the other side of the probe.
//
// Nothing here is a mock of the thing under test. The two things that ARE
// scripted are the two that are not this package's: the coordinator (which in
// production is internal/app's handlers over a vault and known_hosts) and the
// ssh SERVER (which is somebody else's machine). Everything between them — the
// framing, the handshake, the reverse requests, the auth, the host-key
// question — is the shipped code path.
//
// The connection is wrapped on BOTH sides by a recorder, because three
// assertions in this package are about bytes rather than about results: that a
// private key never crosses in either direction, and that every new op's params
// and result satisfy their frozen schema as they were actually sent.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/helper/sshconn"
	"github.com/shady2k/nocx/internal/helper/sshsvc"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/ssh"
	gossh "golang.org/x/crypto/ssh"
)

const testHash = "testhash"

// wantRef is the credential reference the scripted coordinator answers for. It
// is the coordinator's own opaque handle and the helper never interprets it —
// which is exactly what this value being arbitrary proves.
const wantRef = "cred-1"

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// recorder is one end of the wire, keeping every byte ITS side wrote. Reads
// pass through untouched: what a test asks about the wire is what each side
// sent, and a recording of what arrived would answer a different question.
type recorder struct {
	net.Conn
	mu   sync.Mutex
	sent bytes.Buffer
}

func (r *recorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.sent.Write(p)
	r.mu.Unlock()
	return r.Conn.Write(p)
}

func (r *recorder) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.sent.Bytes()...)
}

// testKey is one keypair the test owns BOTH halves of: the signer the
// coordinator signs with, and the PEM text of its private half — which is what
// the "no private key crosses" assertion searches the wire for.
type testKey struct {
	signer gossh.Signer
	pem    []byte
}

func newTestKey(t *testing.T) testKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	block, err := gossh.MarshalPrivateKey(priv, "nocx-test")
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	return testKey{signer: signer, pem: pem.EncodeToMemory(block)}
}

// newTestRSAKey is the same pair for an RSA key (nocx-1ebrs.17).
//
// RSA is the type whose public key TYPE is not the algorithm a modern server
// accepts: `ssh-rsa` is SHA-1 and OpenSSH 8.8+ excludes it, so a fixture that
// accepts only `rsa-sha2-*` is the server the defect was measured against, one
// layer down from the journal line.
func newTestRSAKey(t *testing.T) testKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	block, err := gossh.MarshalPrivateKey(priv, "nocx-test-rsa")
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	return testKey{signer: signer, pem: pem.EncodeToMemory(block)}
}

// ── the ssh server on the far side ─────────────────────────────────────

// fixture is an in-process ssh server that answers the way a host does while a
// credential is being tested: it authenticates, and that is all this probe ever
// gets to.
//
// A fixture of its own rather than a shared one, for the reason every other
// package in this repository gives: the fixtures that exist are `_test.go`
// symbols in other packages, and Go does not export those across packages
// (internal/tunnel/tunnel_real_test.go and internal/discovery/e2e_test.go say
// the same thing about the same server).
type fixture struct {
	addr       string
	hostSigner gossh.Signer
	// userSigner is the key this server ACCEPTS. A probe signing with anything
	// else is rejected by the server itself, which is how the "wrong key" case
	// is produced without asking the helper to lie about anything.
	userSigner gossh.Signer

	// rootDir is what an sftp subsystem serves: a real directory this test
	// seeds and reads back.
	rootDir string

	mu         sync.Mutex
	passwords  []string
	keys       []string
	subsystems []string
	// the keyboard-interactive rung: the answer this host accepts (empty = it
	// does not offer the method) and the answers it RECEIVED, in order. The
	// second is the far side's own view of what a person typed, which is what
	// makes "the coordinator's answer reached the server" a fact rather than a
	// hope.
	kbdPassword string
	kbdPrompts  []string
	// the forward plane (nocx-50w7p.8): the policy the server applies, the
	// listeners it bound, and the direct-tcpip targets it was asked to reach.
	allowForward bool
	permitListen func(host string, port int) bool
	forwards     map[string]net.Listener
	// forwardOwner names the connection each listener was granted on, so a
	// connection ending frees its own listeners and no others (what a real
	// sshd does).
	forwardOwner  map[string]*gossh.ServerConn
	forwardBinds  []forwardBind
	directTargets []string
	// the exec plane (nocx-50w7p.9 and nocx-50w7p.10): the commands this host
	// was asked to run, in order, and the three ways a fixture answers one —
	// three rather than one because two planes ask and each has its own
	// subject.
	execs    []string
	execPIDs []int
	// execHandler scripts an exec's streams and status as STRINGS: the probe
	// plane, whose subject is which named probe ran and what it answered. Nil
	// means this fixture runs no handler of that kind.
	execHandler func(cmd string) (stdout, stderr string, exit int, refuse bool)
	// execPeer hands the channel to a function that answers an exit status: the
	// lane's byte-level cases, where what matters is that the frame protocol
	// crosses unchanged.
	execPeer func(in io.Reader, out io.Writer) int
	// beforeExecReply runs once the exec request has arrived, before the
	// fixture answers it: a test that wants the caller's withdrawal to reach
	// the helper before the SSH server accepts the command gates the reply
	// here, with no sleep.
	beforeExecReply func()
	// execRun runs the command FOR REAL, with the channel as its stdio: the
	// lane's end-to-end case, which runs the shipped bridge binary instead of a
	// scripted far side. When execShell is also set, execRun invokes
	// execLoginShell (or /bin/sh when empty) with `-c`, so shell selectors built
	// for managed generation dirs run under the simulated account login shell.
	execRun        bool
	execShell      bool
	execLoginShell string
	execEnv        []string
	// noExit drops the exit-status request, which is what an sshd does for a
	// channel that dies rather than one that exits.
	noExit         bool
	refuseSessions bool
	// refuseNext is how many of the NEXT session channel opens this host turns
	// away before serving them again: the release race, produced on demand and
	// with no timing in it (see refuseNextSessionOpens).
	refuseNext int
	// events is what this host OBSERVED, in the order it observed it: one
	// entry per session request that reached a channel ("exec", "subsystem:…")
	// and per global request ("global:<type>"). It is one log rather than
	// three lists because the question a caller asks of it — nocx-xn63t.4.10 —
	// is an ORDER: whether the request that makes the far side release its
	// previous session arrived between one session and the next.
	events []string
	// dials counts how many connections this host accepted. The probes run on a
	// POOLED connection, so the number is what says whether a lease kept one or
	// whether every probe paid for its own handshake.
	dials int
	// peerPorts is the source port each accepted connection arrived from, in
	// order. A fresh dial gets a fresh one, which is what makes "the next pane
	// dialled again" visible as the thing the owner saw missing: the same
	// local port in every failed attempt (nocx-oalo1.4.6).
	peerPorts []int
	// keepaliveProbes and keepaliveNudges count the keepalive requests this host
	// saw, split by whether a reply was wanted: a probe wants one and a nudge
	// does not (design §5.3). The pair is how a test says "one probe in
	// flight" and "one nudge after the look" from the far end's own record.
	keepaliveProbes int
	keepaliveNudges int
	// closeOnForward closes the connection instead of answering a
	// `tcpip-forward` request: a host that dies exactly when it is asked for a
	// listener. It is the transport-error counterpart of allowForward's
	// `false`, and the two are the pair this package's lost-versus-refused
	// assertions are built on.
	closeOnForward bool
}

// observed is every event this host saw, in order.
func (f *fixture) observed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

// note records one event for observed.
func (f *fixture) note(event string) {
	f.mu.Lock()
	f.noteLocked(event)
	f.mu.Unlock()
}

// noteLocked is note for a caller that already holds f.mu. It exists because an
// event and the list it belongs beside must be appended under ONE acquisition:
// a record that unlocks between the two lets a global request land in the gap,
// and the order this fixture's log exists to witness is then not the order it
// reports.
func (f *fixture) noteLocked(event string) {
	f.events = append(f.events, event)
}

// keepalivesSeen reports the keepalive requests this host answered, split into
// probes (a reply wanted) and nudges (none).
func (f *fixture) keepalivesSeen() (probes, nudges int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keepaliveProbes, f.keepaliveNudges
}

// connectionPorts is the source port of each accepted connection, in order.
func (f *fixture) connectionPorts() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.peerPorts...)
}

// connections is how many times this host was dialed.
func (f *fixture) connections() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dials
}

// ran is the list of commands this host's shell was asked to run, in order —
// the assertion that a NAMED PROBE ran and not a command the coordinator
// composed (nocx-50w7p.9), and that a lane runs the bridge this repository
// installs and nothing else (nocx-50w7p.10).
func (f *fixture) ran() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.execs...)
}

func (f *fixture) recordExecPID(pid int) {
	if pid <= 0 {
		return
	}
	f.mu.Lock()
	f.execPIDs = append(f.execPIDs, pid)
	f.mu.Unlock()
}

func (f *fixture) ranPIDs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.execPIDs...)
}

// setExecHandler scripts what an exec request answers.
func (f *fixture) setExecHandler(h func(cmd string) (stdout, stderr string, exit int, refuse bool)) {
	f.mu.Lock()
	f.execHandler = h
	f.mu.Unlock()
}

// setSessionRefusal makes this host serve no session channel, which is how
// OpenSSH answers at MaxSessions 1 with the user's own shell holding it. It
// refuses with `resource shortage`, the spelling internal/helper/sshsvc's own
// classifier maps to the session-refused refusal.
func (f *fixture) setSessionRefusal(refuse bool) {
	f.mu.Lock()
	f.refuseSessions = refuse
	f.mu.Unlock()
}

// refuseNextSessionOpens makes this host refuse the next n session channel
// opens and then serve them again, with the spelling OpenSSH was MEASURED to
// use when it is still holding a session the client has just closed:
// `connect failed (open failed)` — reason ConnectionFailed, which is also what
// it sends for a session somebody else genuinely holds (nocx-xn63t.4.10, the
// probe recorded in that bead). It is the release race, produced on demand and
// with no timing in it.
func (f *fixture) refuseNextSessionOpens(n int) {
	f.mu.Lock()
	f.refuseNext = n
	f.mu.Unlock()
}

func newFixture(t *testing.T, password string, acceptedKey gossh.Signer) *fixture {
	t.Helper()
	return newFixtureAccepting(t, password, acceptedKey, nil)
}

// newFixtureAccepting is newFixture with the host's own list of signature
// algorithms it will accept for a public key — `PubkeyAcceptedAlgorithms` one
// layer down (nocx-1ebrs.17).
//
// The x/crypto SERVER both advertises this list in its `server-sig-algs`
// extension and enforces it on the signature it receives, which is exactly
// what OpenSSH does with `PubkeyAcceptedAlgorithms`. A nil list keeps the
// fixture's own default, so every caller that predates this argument asks the
// same question it always did.
func newFixtureAccepting(t *testing.T, password string, acceptedKey gossh.Signer, algorithms []string) *fixture {
	t.Helper()
	f := &fixture{
		hostSigner:   newSigner(t),
		userSigner:   acceptedKey,
		rootDir:      t.TempDir(),
		allowForward: true,
		forwards:     map[string]net.Listener{},
	}
	config := &gossh.ServerConfig{
		// Keyboard-interactive is OFFERED only when the fixture is armed with an
		// answer, which is a real distinction: a host configured for passwords
		// or keys alone answers this method with a refusal, and a test that
		// wants the rung exercised has to say so.
		KeyboardInteractiveCallback: func(_ gossh.ConnMetadata, ch gossh.KeyboardInteractiveChallenge) (*gossh.Permissions, error) {
			f.mu.Lock()
			want := f.kbdPassword
			f.mu.Unlock()
			if want == "" {
				return nil, errors.New("keyboard-interactive refused")
			}
			answers, err := ch("", "", []string{"Password: "}, []bool{false})
			f.mu.Lock()
			f.kbdPrompts = append(f.kbdPrompts, answers...)
			f.mu.Unlock()
			if err != nil {
				return nil, err
			}
			if len(answers) != 1 || answers[0] != want {
				return nil, errors.New("keyboard-interactive answer refused")
			}
			return nil, nil
		},
		PasswordCallback: func(_ gossh.ConnMetadata, pw []byte) (*gossh.Permissions, error) {
			f.mu.Lock()
			f.passwords = append(f.passwords, string(pw))
			f.mu.Unlock()
			if string(pw) == password {
				return nil, nil
			}
			return nil, errors.New("password refused")
		},
		PublicKeyCallback: func(_ gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
			f.mu.Lock()
			f.keys = append(f.keys, gossh.FingerprintSHA256(key))
			f.mu.Unlock()
			if bytes.Equal(key.Marshal(), f.userSigner.PublicKey().Marshal()) {
				return nil, nil
			}
			return nil, errors.New("key refused")
		},
	}
	if algorithms != nil {
		config.PublicKeyAuthAlgorithms = algorithms
	}
	config.AddHostKey(f.hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f.addr = ln.Addr().String()
	t.Cleanup(func() {
		_ = ln.Close()
		f.mu.Lock()
		for _, fl := range f.forwards {
			_ = fl.Close()
		}
		f.mu.Unlock()
	})

	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go f.serve(conn, config)
		}
	}()
	return f
}

// serve runs one connection to the end. A probe never opens a channel — it
// authenticates and closes — so the session loop exists to keep a client that
// asks for one from hanging; a CHANNEL request, since nocx-50w7p.3, is served,
// and since nocx-50w7p.8 so are the two shapes a FORWARD needs: a direct-tcpip
// channel (which is a channel, but one that names a target rather than a
// subsystem) and the tcpip-forward global request (which is not a channel at
// all and is answered out of band).
func (f *fixture) serve(conn net.Conn, config *gossh.ServerConfig) {
	f.mu.Lock()
	f.dials++
	if tcp, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		f.peerPorts = append(f.peerPorts, tcp.Port)
	}
	f.mu.Unlock()
	defer func() { _ = conn.Close() }()
	sconn, chans, reqs, err := gossh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	defer func() {
		// A connection ending frees the remote listeners it created: a real
		// sshd does, and a pane that released its transport (socket-first
		// teardown) must not be reported as having left one behind.
		f.mu.Lock()
		for key, owner := range f.forwardOwner {
			if owner == sconn {
				if ln := f.forwards[key]; ln != nil {
					_ = ln.Close()
				}
				delete(f.forwards, key)
				delete(f.forwardOwner, key)
			}
		}
		f.mu.Unlock()
		_ = sconn.Close()
	}()
	go f.serveGlobalRequests(sconn, reqs)
	for newChan := range chans {
		f.mu.Lock()
		refuse, releaseRace := f.refuseSessions, false
		if !refuse && f.refuseNext > 0 {
			f.refuseNext--
			refuse, releaseRace = true, true
		}
		f.mu.Unlock()
		if refuse {
			f.note("session-refused")
			// Two spellings, both measured on a real sshd: the release race,
			// which OpenSSH answers `connect failed (open failed)` (reason
			// ConnectionFailed), and the policy case of a session the host
			// will not grant — `resource shortage`, the spelling
			// probeops.go's classifier already maps to its own refusal. A
			// client sees a refused session either way, which is what makes
			// the re-ask the right answer for both.
			if releaseRace {
				_ = newChan.Reject(gossh.ConnectionFailed, "open failed")
				continue
			}
			_ = newChan.Reject(gossh.ResourceShortage, "too many sessions")
			continue
		}
		if newChan.ChannelType() == "direct-tcpip" {
			// CONCURRENTLY, as sshd serves a channel: this handler relays for
			// the channel's whole life, and a serve loop that waited for it
			// would never read the next channel on the same connection.
			go f.serveDirectTCPIP(newChan, newChan.ExtraData())
			continue
		}
		ch, chReqs, aerr := newChan.Accept()
		if aerr != nil {
			continue
		}
		go f.serveChannel(ch, chReqs)
	}
}

// serveGlobalRequests answers the forwarding requests a remote listener needs.
// tcpip-forward binds a real loopback listener and replies with the allocated
// port (for a port-0 request); cancel-tcpip-forward drops it. Everything else
// is refused, so a test that asks for something this fixture does not implement
// fails where it asked instead of hanging on a reply that never comes.
//
// The forwarding payloads are decoded by hand: the protocol writes them as
// string/uint32 sequences (RFC 4254 §7) with lowercase field names, and
// gossh's Unmarshal cannot set an external struct's unexported fields.
func (f *fixture) serveGlobalRequests(sconn *gossh.ServerConn, reqs <-chan *gossh.Request) {
	for req := range reqs {
		f.note("global:" + req.Type)
		if req.Type == "keepalive@openssh.com" {
			f.mu.Lock()
			if req.WantReply {
				f.keepaliveProbes++
			} else {
				f.keepaliveNudges++
			}
			f.mu.Unlock()
		}
		f.mu.Lock()
		closeOnForward := f.closeOnForward
		f.mu.Unlock()
		if closeOnForward && (req.Type == "tcpip-forward" || req.Type == "streamlocal-forward@openssh.com") {
			// No reply at all: the connection is gone, which is what a client
			// sees when the far side dies mid-request (and what the owner met
			// as a stored read error afterwards).
			_ = sconn.Close()
			return
		}
		switch req.Type {
		case "tcpip-forward":
			f.handleForward(sconn, req)
		case "cancel-tcpip-forward":
			f.cancelForward(req)
		default:
			_ = req.Reply(false, nil)
		}
	}
}

// forwardBind is one successful tcpip-forward bind: what was requested and what
// the server actually bound (a requested port 0 is resolved here, so the reply
// has to carry this number).
type forwardBind struct {
	requestedHost string
	requestedPort int
	allocatedPort int
}

// lastForwardBind is the most recent successful bind.
func (f *fixture) lastForwardBind() (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.forwardBinds) == 0 {
		return "", 0
	}
	b := f.forwardBinds[len(f.forwardBinds)-1]
	return b.requestedHost, b.allocatedPort
}

func (f *fixture) handleForward(sconn *gossh.ServerConn, req *gossh.Request) {
	p := newForwardPayloadReader(req.Payload)
	addr, ok := p.str()
	rport, okPort := p.u32()
	if !ok || !okPort {
		_ = req.Reply(false, nil)
		return
	}
	f.mu.Lock()
	allow := f.allowForward && (f.permitListen == nil || f.permitListen(addr, int(rport)))
	f.mu.Unlock()
	if !allow {
		_ = req.Reply(false, nil)
		return
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(int(rport))))
	if err != nil {
		_ = req.Reply(false, nil)
		return
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		_ = req.Reply(false, nil)
		return
	}
	f.mu.Lock()
	if f.forwards == nil {
		f.forwards = map[string]net.Listener{}
	}
	bound := net.JoinHostPort(addr, strconv.Itoa(tcpAddr.Port))
	f.forwards[bound] = ln
	if f.forwardOwner == nil {
		f.forwardOwner = map[string]*gossh.ServerConn{}
	}
	f.forwardOwner[bound] = sconn
	f.forwardBinds = append(f.forwardBinds, forwardBind{requestedHost: addr, requestedPort: int(rport), allocatedPort: tcpAddr.Port})
	f.mu.Unlock()

	if rport == 0 {
		_ = req.Reply(true, gossh.Marshal(struct{ Port uint32 }{uint32(tcpAddr.Port)})) //nolint:gosec // SSH protocol values fit uint32
	} else {
		_ = req.Reply(true, nil)
	}
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			f.relayForwarded(sconn, addr, tcpAddr.Port, c)
		}
	}()
}

// cancelForward ends the listener the cancel names. The payload is the same
// bind address the request carried.
func (f *fixture) cancelForward(req *gossh.Request) {
	p := newForwardPayloadReader(req.Payload)
	addr, ok := p.str()
	rport, okPort := p.u32()
	if !ok || !okPort {
		_ = req.Reply(false, nil)
		return
	}
	f.mu.Lock()
	for key, ln := range f.forwards {
		if strings.HasPrefix(key, net.JoinHostPort(addr, strconv.Itoa(int(rport)))+":") ||
			key == net.JoinHostPort(addr, strconv.Itoa(int(rport))) {
			_ = ln.Close()
			delete(f.forwards, key)
		}
	}
	f.mu.Unlock()
	_ = req.Reply(true, nil)
}

// relayForwarded delivers one accepted connection to the client as a
// forwarded-tcpip channel — the exact -R data path OpenSSH provides.
func (f *fixture) relayForwarded(sconn *gossh.ServerConn, requestedHost string, allocatedPort int, c net.Conn) {
	defer func() { _ = c.Close() }()
	originHost, originPortStr, err := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		return
	}
	originPort, err := strconv.Atoi(originPortStr)
	if err != nil {
		return
	}
	payload := gossh.Marshal(struct {
		Addr       string
		Port       uint32
		OriginAddr string
		OriginPort uint32
	}{
		Addr:       requestedHost,
		Port:       uint32(allocatedPort), //nolint:gosec // SSH protocol values fit uint32
		OriginAddr: originHost,
		OriginPort: uint32(originPort), //nolint:gosec // SSH protocol values fit uint32
	})
	ch, chReqs, err := sconn.OpenChannel("forwarded-tcpip", payload)
	if err != nil {
		return
	}
	defer func() { _ = ch.Close() }()
	go gossh.DiscardRequests(chReqs)
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(c, ch); done <- struct{}{} }()
	go func() { _, _ = io.Copy(ch, c); done <- struct{}{} }()
	<-done
}

// serveDirectTCPIP connects to the target the channel names and proxies it. The
// dial happens BEFORE the channel is accepted, so a refused target rejects the
// open itself — which is the refusal the coordinator's dial sees.
func (f *fixture) serveDirectTCPIP(newChan gossh.NewChannel, extraData []byte) {
	p := newForwardPayloadReader(extraData)
	raddr, ok := p.str()
	rport, okPort := p.u32()
	if _, okOrigin := p.str(); !ok || !okPort || !okOrigin {
		_ = newChan.Reject(gossh.ConnectionFailed, "connect failed: malformed direct-tcpip payload")
		return
	}
	f.mu.Lock()
	f.directTargets = append(f.directTargets, net.JoinHostPort(raddr, strconv.Itoa(int(rport))))
	f.mu.Unlock()
	targetConn, err := net.DialTimeout("tcp", net.JoinHostPort(raddr, strconv.Itoa(int(rport))), 5*time.Second)
	if err != nil {
		_ = newChan.Reject(gossh.ConnectionFailed, "connect failed: "+err.Error())
		return
	}
	defer func() { _ = targetConn.Close() }()
	ch, chReqs, err := newChan.Accept()
	if err != nil {
		return
	}
	defer func() { _ = ch.Close() }()
	go gossh.DiscardRequests(chReqs)
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(targetConn, ch); done <- struct{}{} }()
	go func() { _, _ = io.Copy(ch, targetConn); done <- struct{}{} }()
	<-done
}

// directTargetsSeen reports the direct-tcpip targets this fixture was asked to
// connect to, in order.
func (f *fixture) directTargetsSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.directTargets...)
}

// forwardPayloadReader decodes the forwarding payloads the protocol puts on the
// wire as string/uint32 sequences (RFC 4254 §7): gossh's Marshal writes
// lowercase field names, and its Unmarshal cannot set an external package's
// unexported fields.
type forwardPayloadReader struct{ r *bytes.Reader }

func newForwardPayloadReader(b []byte) *forwardPayloadReader {
	return &forwardPayloadReader{r: bytes.NewReader(b)}
}

func (p *forwardPayloadReader) str() (string, bool) {
	var l uint32
	if err := binary.Read(p.r, binary.BigEndian, &l); err != nil {
		return "", false
	}
	b := make([]byte, l)
	if _, err := io.ReadFull(p.r, b); err != nil {
		return "", false
	}
	return string(b), true
}

func (p *forwardPayloadReader) u32() (uint32, bool) {
	var v uint32
	if err := binary.Read(p.r, binary.BigEndian, &v); err != nil {
		return 0, false
	}
	return v, true
}

// serveChannel answers a session channel's requests. The `sftp` subsystem is
// served by pkg/sftp's own SERVER over the channel, which is what makes a
// channel test here a real sftp session and not an echo: the coordinator side
// of the test speaks the real protocol to a real server through the helper's
// proxied bytes.
//
// Anything else is refused rather than dropped, so a test that asks for the
// wrong subsystem fails where it asked instead of hanging.
func (f *fixture) serveChannel(ch gossh.Channel, reqs <-chan *gossh.Request) {
	for req := range reqs {
		// A PANE'S TERMINAL. A real host answers a pty request and then starts
		// the shell or the command; this fixture answers in the same order and
		// has no process behind the shell, so the channel stays open and echoes
		// — which is all a test of the CONNECTION's policy needs of a shell,
		// and the only way to hold a plain-shell reference through the shipped
		// service path (design §5.3, nocx-oalo1.4.3).
		switch req.Type {
		case "pty-req", "env", "signal", "window-change":
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			continue
		case "shell":
			f.note("shell")
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			go func() {
				_, _ = io.Copy(ch, ch)
				_ = ch.Close()
			}()
			continue
		}
		// The lane's request comes NEXT, before the subsystem guard below: an
		// exec is not a subsystem, so a fixture that reached that guard first
		// would refuse every lane with "not a subsystem" — which is how this
		// branch was written the first time.
		if req.Type == "exec" {
			f.note("exec")
			f.serveExec(ch, req)
			return
		}
		if req.Type != "subsystem" {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}
		var payload struct {
			Name string
		}
		if err := gossh.Unmarshal(req.Payload, &payload); err != nil || payload.Name != "sftp" {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}
		// The record goes BEFORE the reply, and the order is load-bearing
		// rather than cosmetic. The reply is what an assertion synchronizes
		// on: the helper returns from RequestSubsystem on it and answers the
		// open after that, so a record written once the reply is on the wire
		// is a record an assertion can outrun — which is what it did, in 15
		// of 300 repetitions under load, with the open already answered and an
		// empty list beside it. Written first, the reply carries the record
		// with it: whoever saw the answer saw the append.
		//
		// Both records go under ONE acquisition of the mutex, because the
		// event log is what witnesses the ORDER of what this host observed
		// (session_release_test.go) and a global request landing between the
		// two appends would be recorded in a gap that does not exist.
		f.mu.Lock()
		f.subsystems = append(f.subsystems, payload.Name)
		f.noteLocked("subsystem:" + payload.Name)
		f.mu.Unlock()
		if req.WantReply {
			_ = req.Reply(true, nil)
		}
		server, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(f.rootDir))
		if err != nil {
			_ = ch.Close()
			return
		}
		_ = server.Serve()
		_ = server.Close()
		_ = ch.Close()
		return
	}
	_ = ch.Close()
}

// serveExec answers one exec request the way a host's shell would: run it,
// report its status, close.
//
// THREE ways to answer, because two planes in this package ask for an exec and
// need different things from one. `execHandler` scripts the streams and the
// status as STRINGS (the probe plane, nocx-50w7p.9: which named probe ran, and
// what it answered). `execPeer` hands the channel to a function that answers an
// exit status, and `execRun` runs the command FOR REAL with the channel as its
// stdio (the lane plane, nocx-50w7p.10: that the bridge invocation crosses, and
// that it reaches a helper). A fixture with none of the three set serves no
// exec at all and refuses the request, which is what a restricted shell or a
// ForceCommand policy does — and the honest default: a test that asks for a
// program this fixture cannot run fails where it asked instead of reading an
// empty success.
//
// The command is recorded BEFORE the reply, for the reason the subsystem record
// is: the reply is what a caller synchronizes on, so a record written after it
// is a record an assertion can outrun.
func (f *fixture) serveExec(ch gossh.Channel, req *gossh.Request) {
	var m struct{ Command string }
	if err := gossh.Unmarshal(req.Payload, &m); err != nil {
		if req.WantReply {
			_ = req.Reply(false, nil)
		}
		_ = ch.Close()
		return
	}
	f.mu.Lock()
	handler, peer, run, shell, loginShell := f.execHandler, f.execPeer, f.execRun, f.execShell, f.execLoginShell
	beforeReply := f.beforeExecReply
	env, noExit := append([]string(nil), f.execEnv...), f.noExit
	f.execs = append(f.execs, m.Command)
	f.mu.Unlock()

	reply := func(ok bool) {
		if req.WantReply {
			_ = req.Reply(ok, nil)
		}
	}
	status := func(code int) {
		if noExit {
			return
		}
		_, _ = ch.SendRequest("exit-status", false,
			gossh.Marshal(struct{ Status uint32 }{Status: uint32(code)})) // #nosec G115 -- an exit status is 0-255
	}

	switch {
	case handler != nil:
		stdout, stderr, exit, refuse := handler(m.Command)
		if refuse {
			reply(false)
			return
		}
		reply(true)
		_, _ = ch.Write([]byte(stdout))
		_, _ = ch.Stderr().Write([]byte(stderr))
		status(exit)
	case run, peer != nil:
		if beforeReply != nil {
			beforeReply()
		}
		reply(true)
		code := 0
		if run {
			code = runExecCommand(ch, m.Command, env, shell, loginShell, f.recordExecPID)
		} else {
			code = peer(ch, ch)
		}
		status(code)
	default:
		reply(false)
		return
	}
	_ = ch.Close()
}

// runExecCommand runs one command line as sshd would, with the channel as its
// terminal-less stdin and stdout, and reports the exit status.
//
// The line is split on spaces rather than handed to a shell, and that is a
// deliberate simplification with a named reason: the command this op builds is
// three space-separated words with no quoting and no expansion (the install
// directory, the bridge subcommand and the generation), so a shell would add
// nothing a test could not see — while making the fixture depend on a POSIX
// shell being present, which a NixOS box does not promise and which would make
// the case skip exactly where it is needed. The command STRING is asserted
// separately, byte for byte.
func runExecCommand(ch gossh.Channel, command string, env []string, shell bool, loginShell string, onStart func(int)) int {
	var cmd *exec.Cmd
	if shell || loginShell != "" {
		sh := loginShell
		if sh == "" {
			sh = "/bin/sh"
		}
		cmd = exec.Command(sh, "-c", command) // #nosec G204 — this test's own build output and its own lane selector
	} else {
		fields := strings.Fields(command)
		if len(fields) == 0 {
			return 127
		}
		cmd = exec.Command(fields[0], fields[1:]...) // #nosec G204 — this test's own build output and its own argv
	}
	cmd.Env = append(os.Environ(), env...)
	// The child's stdin is OUR pipe, pumped from the channel by a goroutine,
	// and not the channel itself. Handing the channel to exec would make
	// Wait() block on exec's own stdin copier, which parks on a channel the
	// caller has not written to yet: the fixture then never reports an exit
	// status, and a lane whose bridge failed in milliseconds is reported as a
	// sentinel timeout ten seconds later (measured — this is how the first
	// version of the refusal case below read).
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 127
	}
	cmd.Stdout = ch
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return 127
	}
	if onStart != nil && cmd.Process != nil {
		onStart(cmd.Process.Pid)
	}
	go func() {
		_, _ = io.Copy(stdin, ch)
		_ = stdin.Close()
	}()
	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		return 127
	}
	return 0
}

// subsystemsSeen reports the subsystem names this fixture was asked for, in
// order: the assertion that the helper opened the channel the caller asked for
// and not a shell.
func (f *fixture) subsystemsSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.subsystems...)
}

func (f *fixture) hostPort(t *testing.T) (string, int) {
	t.Helper()
	addr, portStr, err := net.SplitHostPort(f.addr)
	if err != nil {
		t.Fatalf("split %q: %v", f.addr, err)
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil {
		t.Fatalf("port %q: %v", portStr, err)
	}
	return addr, port
}

// kbdAnswersSeen reports the answers this host received for its
// keyboard-interactive challenge, in order.
func (f *fixture) kbdAnswersSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.kbdPrompts...)
}

func (f *fixture) authAttempts() (passwords, keyFingerprints []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.passwords...), append([]string(nil), f.keys...)
}

func (f *fixture) hostKeyFingerprint() string {
	return gossh.FingerprintSHA256(f.hostSigner.PublicKey())
}

// ── the coordinator on this side ───────────────────────────────────────

// coordinator is this side of the reverse channel: the four ops a helper may
// ask a coordinator, scripted.
//
// It stands in for internal/app's handlers, and it stands in for them exactly
// in shape: same service, same ops, same result types, same refusal codes. What
// it does NOT reproduce is where a coordinator gets its answers (a vault, a
// known_hosts file) — that is internal/app's own test, and scripting it here
// keeps this package's tests about the helper.
type coordinator struct {
	password string
	// signer is the key this coordinator signs with. When it is not the key the
	// server accepts, the probe comes back rejected — a wrong credential,
	// produced on the far side rather than pretended here.
	signer gossh.Signer
	// signRefusal describes a key the coordinator cannot unlock for signing.
	signRefusal *proto.Refusal
	// keyring answers a `sign` with the key the named reference holds, which is
	// what a multi-key identity needs: the helper declares a QUEUE, so the
	// coordinator has to be able to sign for whichever entry the far side
	// challenged. Nil for the single-key fixtures, which use signer.
	keyring map[string]gossh.Signer

	verdict     proto.HostKeyVerdict
	fingerprint string
	expected    string
	// sealed makes the material read fail the way a sealed vault does: a named
	// refusal with its own code, and not an internal error.
	sealed bool

	// promptAnswers is what this coordinator's person says when the helper
	// relays a server's keyboard-interactive questions. Nil means nobody is
	// there to answer, which is what the refused pair scripts; promptRefusal,
	// when set, is answered instead — the cancelled prompt and the coordinator
	// with no renderer attached.
	promptAnswers []string
	promptRefusal *proto.Refusal

	mu              sync.Mutex
	ops             []string
	trust           []proto.TrustHostKeyParams
	prompts         []proto.PromptParams
	passwordPrompts []proto.PasswordPromptParams
	// signParams is every signature this coordinator was asked for, in order:
	// the ALGORITHM field is what the helper negotiated with the server, and
	// asserting on it is how "the helper asked for rsa-sha2-512" becomes a
	// fact rather than an inference from the outcome (nocx-1ebrs.17).
	signParams []proto.SignParams
}

// signForAlgorithm is the real handler's rule, in one place: sign with the
// algorithm the request named, and refuse when the key cannot produce it.
// A signer that implements AlgorithmSigner is asked by name; one that does not
// is refused rather than answered with its own default, because the default is
// the type (`ssh-rsa` for RSA, SHA-1) that the peer has just said it will not
// take.
func signForAlgorithm(signer gossh.Signer, challenge []byte, algorithm string) (*gossh.Signature, error) {
	if algorithm == "" {
		return signer.Sign(rand.Reader, challenge)
	}
	as, ok := signer.(gossh.AlgorithmSigner)
	if !ok {
		return nil, errors.New("this key cannot be asked for a signature algorithm")
	}
	return as.SignWithAlgorithm(rand.Reader, challenge, algorithm)
}

func (c *coordinator) registry() *client.ReverseRegistry {
	r := client.NewReverseRegistry()
	r.Register(proto.ServiceSSH, proto.OpSecret, func(_ context.Context, _ json.RawMessage) (any, error) {
		c.record(proto.OpSecret)
		if c.sealed {
			return nil, &proto.Refusal{Code: proto.ErrCodeVaultSealed, Message: "the vault is sealed"}
		}
		return proto.SecretResult{Secret: []byte(c.password)}, nil
	})
	r.Register(proto.ServiceSSH, proto.OpSign, func(_ context.Context, raw json.RawMessage) (any, error) {
		c.record(proto.OpSign)
		var p proto.SignParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		signer, known := c.keyring[p.Credential.Ref]
		if !known {
			if p.Credential.Ref != wantRef {
				return nil, &proto.Refusal{Code: proto.ErrCodeBadParams, Message: "unknown credential"}
			}
			signer = c.signer
		}
		// THE ALGORITHM THE REQUEST NAMED, which is what the real handler does
		// (internal/app's helperReverse.sign, nocx-1ebrs.17). A double that
		// signed with the key's own type would answer ssh-rsa for an RSA key
		// and make every negotiation assertion below test the double instead
		// of the helper.
		c.mu.Lock()
		c.signParams = append(c.signParams, p)
		c.mu.Unlock()
		if c.signRefusal != nil {
			return nil, c.signRefusal
		}
		sig, err := signForAlgorithm(signer, p.Challenge, p.Algorithm)
		if err != nil {
			return nil, &proto.Refusal{Code: proto.ErrCodeBadParams, Message: err.Error()}
		}
		return proto.SignResult{Signature: gossh.Marshal(sig)}, nil
	})
	r.Register(proto.ServiceSSH, proto.OpPrompt, func(_ context.Context, raw json.RawMessage) (any, error) {
		c.record(proto.OpPrompt)
		var p proto.PromptParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.prompts = append(c.prompts, p)
		refusal, answers := c.promptRefusal, c.promptAnswers
		c.mu.Unlock()
		if refusal != nil {
			return nil, refusal
		}
		if len(answers) != len(p.Prompts) {
			return nil, &proto.Refusal{Code: proto.ErrCodeInternal, Message: "this coordinator was asked something nobody scripted"}
		}
		return proto.PromptResult{Answers: answers}, nil
	})
	r.Register(proto.ServiceSSH, proto.OpPasswordPrompt, func(_ context.Context, raw json.RawMessage) (any, error) {
		c.record(proto.OpPasswordPrompt)
		var p proto.PasswordPromptParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.passwordPrompts = append(c.passwordPrompts, p)
		refusal := c.promptRefusal
		c.mu.Unlock()
		// The same scripted refusal OpPrompt honours: a coordinator with
		// nobody to ask, or a person who dismissed the question, answers
		// this ask exactly as it answers a keyboard-interactive one — a
		// gossh client that failed one password-shaped method tries the
		// other next (client_auth.go treats a method's error as an
		// ordinary failure, not a fatal one), so a test scripting a refusal
		// must see it on whichever method the server actually challenges.
		if refusal != nil {
			return nil, refusal
		}
		return proto.PasswordPromptResult{Password: c.password}, nil
	})
	r.Register(proto.ServiceSSH, proto.OpVerifyHostKey, func(_ context.Context, _ json.RawMessage) (any, error) {
		c.record(proto.OpVerifyHostKey)
		return proto.VerifyHostKeyResult{
			Verdict:     c.verdict,
			Fingerprint: c.fingerprint,
			Expected:    c.expected,
		}, nil
	})
	r.Register(proto.ServiceSSH, proto.OpTrustHostKey, func(_ context.Context, raw json.RawMessage) (any, error) {
		c.record(proto.OpTrustHostKey)
		var p proto.TrustHostKeyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		key, err := gossh.ParsePublicKey(p.Key)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.trust = append(c.trust, p)
		c.mu.Unlock()
		return proto.TrustHostKeyResult{Fingerprint: gossh.FingerprintSHA256(key)}, nil
	})
	return r
}

func (c *coordinator) record(op string) {
	c.mu.Lock()
	c.ops = append(c.ops, op)
	c.mu.Unlock()
}

func (c *coordinator) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.ops...)
}

// promptsAsked reports the questions the helper relayed, in order: the evidence
// that the SERVER's own text crossed rather than a question nocx invented.
func (c *coordinator) promptsAsked() []proto.PromptParams {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]proto.PromptParams(nil), c.prompts...)
}

// signedWith reports the signature algorithms this coordinator was asked to
// sign with, in order: the helper's own negotiation, one entry per signature.
func (c *coordinator) signedWith() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.signParams))
	for _, p := range c.signParams {
		out = append(out, p.Algorithm)
	}
	return out
}

func (c *coordinator) trusted() []proto.TrustHostKeyParams {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]proto.TrustHostKeyParams(nil), c.trust...)
}

// ── the stand ─────────────────────────────────────────────────────────

// stand is one helper connection: a host with the ssh service on it, a client
// with a scripted coordinator behind it, and the bytes each side sent.
type stand struct {
	client  *client.Client
	helper  *host.Host
	service *sshsvc.Service
	// carrier is the one transport this stand's service dials through, which
	// is also what a test asks for a connection's state: production has one
	// carrier per helper (cmd/nocx-helper), and a test that built a second one
	// beside the service would be measuring a supervisor nobody uses.
	carrier *sshconn.Carrier
	// wake is the stand's wake source: the machine's suspend is the test's to
	// report (design §10, nocx-oalo1.4.5), because no CI machine can sleep.
	wake *hostconntest.WakeSource
	// connEvents is what the helper told this coordinator about a connection,
	// in the order it said it (design §5.6). It is buffered and the producer
	// never blocks: a test reads the observations it is about, and the ones it
	// is not about are dropped rather than stalling a dial.
	connEvents chan proto.ConnectionStateEvent
	// peerInstance is the helper instance this client handshook with; every
	// observation it delivers is stamped with that value.
	peerInstance string
	toHelper     *recorder
	toCoord      *recorder
	cancel       context.CancelFunc
	served       chan struct{}
	closeOnce    sync.Once
}

func newStand(t *testing.T, c *coordinator) *stand {
	t.Helper()
	return newStandLogging(t, c, discardLogger())
}

// newStandLogging is newStand with a logger this test can READ, which is what
// an assertion about a log LINE needs (logtest.Slog, and RecordsSlog beside
// it). The service's logger is the one that matters: the identity and
// algorithm lines nocx-1ebrs.18 asks for are written there.
func newStandLogging(t *testing.T, c *coordinator, logger *slog.Logger) *stand {
	t.Helper()
	return newStandOnClock(t, c, logger, nil)
}

// newStandOnClock is newStandLogging on an injected clock: the closing policy's
// "within 30 s" and "after ten minutes" are asserted by advancing time, not by
// waiting for it (design §10, nocx-oalo1.4.3). A nil clock is the process's.
func newStandOnClock(t *testing.T, c *coordinator, logger *slog.Logger, clock hostconn.Clock) *stand {
	t.Helper()
	return newDaemon(t, logger, clock).connect(t, c)
}

// daemon is the helper PROCESS's half of the stand: the ssh client, the
// supervisor table above it and the one service that answers every coordinator.
// A stand owns one, and a test that needs TWO coordinators on one helper — the
// shape D12 describes and the one a restart produces — connects each of them to
// the same daemon.
type daemon struct {
	carrier *sshconn.Carrier
	service *sshsvc.Service
	wake    *hostconntest.WakeSource
}

// newDaemon builds the helper's half on an injected clock.
func newDaemon(t *testing.T, logger *slog.Logger, clock hostconn.Clock) *daemon {
	t.Helper()
	// The dialer is the REAL one: DialAuth is the seam the daemon's client
	// offers, and a probe tested against a fake dialer would be a probe tested
	// against nothing.
	realClient, err := ssh.NewReal(log.NewSlogAdapter(nil))
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	t.Cleanup(func() { _ = realClient.Close() })

	if clock == nil {
		clock = hostconn.RealClock{}
	}
	d := &daemon{wake: hostconntest.NewWakeSource(clock)}
	d.carrier = sshconn.NewWithOptions(realClient, log.NewSlogAdapter(logger), sshconn.Options{
		Clock: clock,
		Wake:  d.wake,
	})
	d.service = sshsvc.New(d.carrier, logger)
	return d
}

// connect serves one more coordinator connection on this daemon.
func (d *daemon) connect(t *testing.T, c *coordinator) *stand {
	t.Helper()

	helperEnd, coordEnd := net.Pipe()
	s := &stand{
		connEvents: make(chan proto.ConnectionStateEvent, 256),
		toHelper:   &recorder{Conn: helperEnd},
		toCoord:    &recorder{Conn: coordEnd},
		served:     make(chan struct{}),
		carrier:    d.carrier,
		service:    d.service,
		wake:       d.wake,
	}
	s.helper = host.New(s.toHelper, s.toHelper, testHash, "instance-1", discardLogger())
	s.helper.Register(s.service)

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() {
		defer close(s.served)
		_ = s.helper.Serve(ctx)
	}()

	c2, err := client.Dial(ctx, client.Config{
		Exec:        client.NewSocketConn(s.toCoord),
		ExpectHash:  testHash,
		SentinelTTL: 5 * time.Second,
		Reverse:     c.registry(),
		Log:         discardLogger(),
		// Every connection observation the helper sends lands here, including
		// the ones that arrive while a dial is still running: the frame and
		// its routing are the shipped path, which is the point of this stand.
		OnConnectionEvent: func(_ string, ev proto.ConnectionStateEvent) {
			select {
			case s.connEvents <- ev:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("client.Dial: %v", err)
	}
	s.client = c2
	s.peerInstance = c2.InstanceID()
	t.Cleanup(s.stop)
	return s
}

func (s *stand) stop() {
	s.closeOnce.Do(func() {
		_ = s.client.Close()
		s.cancel()
		select {
		case <-s.served:
		case <-time.After(5 * time.Second):
		}
	})
}

// probe runs one probe over the wire and answers what came back.
func (s *stand) probe(t *testing.T, p proto.ProbeParams) (proto.ProbeResult, error) {
	t.Helper()
	var out proto.ProbeResult
	err := s.client.Call(context.Background(), proto.ServiceSSH, proto.OpProbe, p, &out)
	return out, err
}

// ── small helpers ─────────────────────────────────────────────────────

func newSigner(t *testing.T) gossh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	return signer
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

// passwordProbeParams builds the params a coordinator sends for a password
// credential.
func passwordProbeParams(t *testing.T, f *fixture) proto.ProbeParams {
	t.Helper()
	host, port := f.hostPort(t)
	return proto.ProbeParams{
		Destination: proto.SSHDestination{
			Host: host, Port: port, User: "test",
			Identity: proto.SSHIdentity{
				Credential: &proto.SSHCredential{Ref: wantRef},
				Auth:       proto.SSHAuthPassword,
			},
		},
	}
}

// keyProbeParams builds the params for a key credential: the references and
// the PUBLIC halves, which is what the helper needs to declare the keys it
// offers before it is asked to sign with one of them.
func keyProbeParams(t *testing.T, f *fixture, offer gossh.Signer) proto.ProbeParams {
	t.Helper()
	p := passwordProbeParams(t, f)
	p.Destination.Identity = proto.SSHIdentity{Auth: proto.SSHAuthKey, Keys: keyOffers(wantRef, offer)}
	return p
}

// keyOffers renders signers into the wire's key queue: one entry per key, each
// naming the reference the coordinator signs through and carrying its public
// half — the pair a DECLARATION needs, with the private half staying where it
// lives.
func keyOffers(ref string, signers ...gossh.Signer) []proto.SSHKeyOffer {
	offers := make([]proto.SSHKeyOffer, 0, len(signers))
	for _, s := range signers {
		offers = append(offers, proto.SSHKeyOffer{
			Credential: proto.SSHCredential{Ref: ref},
			PublicKey:  s.PublicKey().Marshal(),
		})
	}
	return offers
}

// interactiveProbeParams builds the params for a keyboard-interactive rung: no
// credential reference and no public key, because the person IS the credential
// and there is nothing stored to name.
func interactiveProbeParams(t *testing.T, f *fixture) proto.ProbeParams {
	t.Helper()
	p := passwordProbeParams(t, f)
	p.Destination.Identity = proto.SSHIdentity{Auth: proto.SSHAuthInteractive}
	return p
}

// refusalCode answers the wire code of a Call failure, or "" when the call did
// not fail.
func refusalCode(err error) string {
	var refusal *client.RefusalError
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}
