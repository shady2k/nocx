package shellintegration

// The nested-environment acceptance test (nocx-u7uh.11): a real integrated
// bash parent on a pty, the user typing `sudo -i`, the parent requesting a
// child domain over the authenticated channel, receiving the grant (built
// by the same code path the composition root uses — LocalBashRcfile plus
// the preserved-fd close), suspending, and launching the child through a
// REAL passwordless sudo with --preserve-fds. The child bash reads its
// rcfile from the preserved descriptor (/dev/fd/4), establishes its own
// domain over the SAME inherited socketpair, and the parent re-activates
// only after the child closes. The kernel is a two-domain fake that
// enforces the §9 ordering: the child's hello is answered only after the
// parent suspended, and the parent's activation is recorded only after the
// child closed.

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclecodec"
	"github.com/shady2k/nocx/internal/waittest"
)

const (
	nestedChildDom   = "dom-child-test"
	nestedChildEpoch = 7
	nestedChildCap   = "abcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcd"
)

// nestedKernel plays the kernel's transport side for ONE lane with TWO
// domains (parent + child) over ONE socketpair, enforcing the §9 ordering:
// the child hello is accepted only after the parent suspended, and the
// grant answers the parent's request with the child's identity and the
// opaque bootstrap the parent executes.
type nestedKernel struct {
	errMu           sync.Mutex
	errors          []error
	conn            net.Conn
	mu              sync.Mutex
	seq             map[string]uint64
	accepted        []kernelEvent
	order           []string
	parentSuspended bool
	childClosed     bool
	childHeard      bool // the child ever established (a hello was accepted)
	parentActivated bool
	// refuseChild answers the parent's domain_request with an EMPTY
	// bootstrap — the §9 refusal. The parent then runs its command
	// conventionally and still activates at its next prompt (the stillborn
	// interval). A refused child never sends hello.
	refuseChild bool
	// shellFile is the test's copy of the SHELL end of the socketpair
	// (the child's fd 3 is a dup of the same file description). Writing a
	// frame here delivers it to the kernel's read loop on the other end —
	// which is how the stillborn tests inject a late child frame.
	shellFile *os.File
	// refuseEnrolment answers agent_enrol with the fail-closed shape: an
	// answer carrying no `enrolled` field at all. The wrapper must read that
	// as "not orchestrated", say so in the pane, and still run the agent.
	refuseEnrolment bool
	// launchCommand and its data stand in for a local record resolved by the
	// backend. The shell still consumes it only through the authenticated
	// launch-resolution event.
	launchCommand   string
	launchArgs      []string
	launchEnv       []string
	launchLiteral   bool
	launchMalformed bool
	// launchToolSurface carries the second classification a real answer
	// makes (lifecycle.AgentLaunchResolved.ToolSurface): this launch runs
	// where nocx's own MCP tool surface exists. A server-classified worker
	// pane is a LOCAL pane, so the backend says yes while keeping the
	// command literal (nocx-xn63t.6.49); the two are independent and the
	// shell must read both. False is a launch with no surface of ours — a
	// published generation on somebody else's host — and the wrapper then
	// passes no per-agent argument at all.
	launchToolSurface bool
	// launchNonLaunch is the local record's list of first argument words that
	// are NOT a launch (agentrecord.Document.NonLaunchSubcommands), which the
	// real answer carries as one space-joined field. `claude update` is the
	// invocation the owner typed and Claude refused, so the shell must pass it
	// through with no tool surface (nocx-3an1s.1.3).
	launchNonLaunch []string
	// agentMalformed sends a malformed lifecycle frame, so the wrapper must
	// treat an answer it cannot parse as a refusal.
	agentMalformed bool
	// agentTimeout accepts the enrolment request but never answers it.
	agentTimeout bool
	// enrolReason is the sentence a refusal carries, which is what the pane
	// prints. Empty means the kernel refuses without one.
	enrolReason string
	// pendingEnrolment answers the FIRST agent_enrol with the verdict that
	// waits on a person (nocx-cyhfw), and holds that question open until the
	// test calls closeQuestion. Every later enrolment is answered as usual —
	// enrolled, or refused with enrolReason when refuseAfterQuestion is set —
	// which is what the stored answer makes of the start after a question.
	pendingEnrolment    bool
	refuseAfterQuestion bool
	// holdEnrolAnswer keeps the answer to the first enrolment back until the
	// test calls sendHeldEnrolAnswer, so a test can put the person's Ctrl+C in
	// the round trip between the shell sending its enrolment and reading the
	// answer — an interval a person can hit and a test that only waits for the
	// enrolment hits only sometimes (nocx-xn63t.6.29).
	holdEnrolAnswer bool
	held            *frame
	question        *frame
	// holdLaunchAnswer keeps the answer to the first launch resolution back
	// until the test calls sendHeldLaunchAnswer, so a test can put the person's
	// Ctrl+C inside the round trip between the shell asking what to launch and
	// reading the answer — the window nocx-xn63t.6.30 is about, one step before
	// the enrolment the two fields above open (nocx-xn63t.6.29).
	holdLaunchAnswer bool
	heldLaunch       *frame
	// rejected counts frames the kernel rejects: a wrong addressing tuple,
	// a stale (non-increasing) sequence, or a frame addressed to the child
	// domain after the parent restored (the child's interval ended — it
	// established and closed, or never established at all). The stillborn
	// tests inject a late child frame and assert this count grows.
	rejected int
}

func newNestedKernel(t *testing.T) *nestedKernel {
	t.Helper()
	return &nestedKernel{seq: map[string]uint64{}}
}

func (k *nestedKernel) reportError(err error) {
	if err == nil {
		return
	}
	k.errMu.Lock()
	k.errors = append(k.errors, err)
	k.errMu.Unlock()
}

func (k *nestedKernel) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	k.mu.Lock()
	k.conn = conn
	k.mu.Unlock()
	r := bufio.NewReader(conn)
	var hdr [4]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(hdr[:])
		if n == 0 || n > 65536 {
			return
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		var f frame
		if err := json.Unmarshal(body, &f); err != nil {
			continue
		}
		k.accept(f, body)
	}
}

// accept validates the frame against the right domain and enforces the
// §9 ordering. Runs under k.mu.
func (k *nestedKernel) accept(f frame, body []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case f.Dom == testDom && f.Epoch == testEpoch && f.Cap == testCap:
	case f.Dom == nestedChildDom && f.Epoch == nestedChildEpoch && f.Cap == nestedChildCap:
		// The child's interval ends when the parent restores — whether the
		// child established and closed, or never established at all (the
		// stillborn interval). A frame addressed to the child after that is
		// a late frame: the real kernel has no such domain on the stack
		// (a Pending child is not on the stack, §9) and rejects it. Counted
		// so the stillborn tests assert the rejection instead of inheriting
		// it as prose.
		if k.parentActivated {
			k.rejected++
			return
		}
	default:
		k.rejected++
		return // wrong tuple: not one of the two domains
	}
	if f.Seq <= k.seq[f.Dom] {
		k.rejected++
		return
	}
	k.seq[f.Dom] = f.Seq
	ev := kernelEvent{Seq: f.Seq, Evt: f.Evt}
	_ = json.Unmarshal(body, &ev.Body)
	k.accepted = append(k.accepted, ev)
	k.order = append(k.order, f.Dom+" "+f.Evt)
	switch f.Evt {
	case "hello":
		if f.Dom == nestedChildDom {
			// The §9 interval, this end: a child hello before the parent
			// suspended, or after the child closed, is an ordering
			// violation. A child that never establishes (refused bootstrap)
			// sends no hello at all — the stillborn interval is not an
			// ordering violation, it is the expected path.
			k.childHeard = true
			if !k.parentSuspended {
				k.reportError(fmt.Errorf("child hello before the parent suspended — §9 ordering violated"))
			}
			if k.childClosed {
				k.reportError(fmt.Errorf("child hello after the child closed — a late frame slipped through"))
			}
		}
		k.sendAcceptLocked(f.Dom, f.Epoch)
	case "domain_request":
		k.grantLocked(f.Request)
	case "agent_launch_resolve":
		if k.holdLaunchAnswer && k.heldLaunch == nil {
			held := f
			k.heldLaunch = &held
			return
		}
		k.answerLaunchResolveLocked(f)

	case "agent_launch_cancel":
		// Cancellation is best effort and has no response.
	case "agent_enrol":
		if k.agentTimeout {
			return
		}
		if k.agentMalformed {
			k.sendMalformedAgentAnswerLocked()
			return
		}
		if k.holdEnrolAnswer && k.held == nil {
			held := f
			k.held = &held
			if k.pendingEnrolment {
				k.question = &held
			}
			return
		}
		if k.pendingEnrolment && k.question == nil {
			raised := f
			k.question = &raised
			k.sendQuestionLocked()
			return
		}
		k.sendAgentAnswerLocked(f, lifecycle.KindAgentEnrolled)
	case "agent_withdraw":
		k.sendAgentAnswerLocked(f, lifecycle.KindAgentWithdrawn)
	case "domain_suspended":
		k.parentSuspended = true
	case "domain_closed":
		if f.Dom == nestedChildDom {
			k.childClosed = true
		}
	case "domain_activated":
		// The parent may activate only once the child closed — or once it
		// became clear the child never established (a refused bootstrap:
		// the real kernel accepts an activation of a parent whose Pending
		// child never reached the stack, §9).
		if k.childHeard && !k.childClosed {
			k.reportError(fmt.Errorf("parent activated while the child was still live; order=%v", k.order))
		}
		k.parentActivated = true
	}
}

// grantLocked answers the parent's request: the child's identity plus an
// opaque bootstrap built EXACTLY as the composition root builds it
// (buildLocalChildBootstrap's shape: LocalBashRcfile with the child's
// addressing and the preserved-fd close).
func (k *nestedKernel) grantLocked(request string) {
	bootstrap := ""
	if !k.refuseChild {
		rc, err := LocalBashRcfile(LaunchOptions{
			SessionID:   "chansess",
			Enhanced:    true,
			Capability:  nestedChildCap,
			Lane:        testLane,
			Domain:      nestedChildDom,
			Epoch:       nestedChildEpoch,
			LifecycleFD: 3,
		})
		if err != nil {
			k.reportError(fmt.Errorf("child rcfile: %v", err))
		}
		// The child reads the rcfile from the preserved bootstrap descriptor
		// chosen by the PARENT at launch (bash's free 4-9 scan, zsh's {var}
		// allocation >= 10 — never a fixed 4), so the close names the fd it
		// was READ FROM the way the composition root's closing line does:
		// BASH_SOURCE[0] is /dev/fd/N inside the rcfile, so ##*/ yields N
		// for either tier's descriptor number.
		rc += "\neval \"exec ${BASH_SOURCE[0]##*/}<&-\" 2>/dev/null\n"
		bootstrap = rc
	}
	env := lifecycle.Envelope{
		Version: lifecycle.ProtocolVersion,
		Lane:    lifecycle.LaneID(testLane),
		Domain:  lifecycle.DomainID(testDom),
		Epoch:   testEpoch,
		Event: lifecycle.Event{Kind: lifecycle.KindDomainGrant, DomainGrant: &lifecycle.DomainGrant{
			RequestID: lifecycle.RequestID(request),
			Env:       lifecycle.EnvSudo,
			Domain:    lifecycle.DomainID(nestedChildDom),
			Epoch:     nestedChildEpoch,
			Bootstrap: bootstrap,
		}},
	}
	if _, err := lifecyclecodec.Encode(k.conn, env); err != nil {
		k.reportError(fmt.Errorf("encode grant: %v", err))
	}
}

// sendAcceptLocked answers a hello with the accept for THAT domain (the
// parent's accept carries the parent's addressing, the child's the child's).
// It carries no capability, because the real kernel sends none on this
// direction — the descriptor is inherited by every descendant of the shell
// (nocx-aqz7o).
func (k *nestedKernel) sendAcceptLocked(dom string, epoch uint64) {
	env := lifecycle.Envelope{
		Version: lifecycle.ProtocolVersion,
		Lane:    lifecycle.LaneID(testLane),
		Domain:  lifecycle.DomainID(dom),
		Epoch:   epoch,
		Event:   lifecycle.Event{Kind: lifecycle.KindAccept, Accept: &lifecycle.Accept{}},
	}
	if _, err := lifecyclecodec.Encode(k.conn, env); err != nil {
		k.reportError(fmt.Errorf("encode accept: %v", err))
	}
}

// sendAgentAnswerLocked answers the enrolment pair (protocol §15). The answer
// is composed through the real codec, so a wrapper that reads it is reading the
// bytes the real backend sends and not a shape the test invented.
func (k *nestedKernel) sendAgentAnswerLocked(f frame, kind lifecycle.EventKind) {
	var evt lifecycle.Event
	switch kind {
	case lifecycle.KindAgentEnrolled:
		refuse := k.refuseEnrolment || (k.question != nil && k.refuseAfterQuestion)
		ans := &lifecycle.AgentEnrolled{
			RequestID: lifecycle.RequestID(f.Request),
			Agent:     f.Agent,
			Enrolled:  !refuse,
		}
		if refuse {
			ans.Reason = k.enrolReason
		}
		evt = lifecycle.Event{Kind: kind, AgentEnrolled: ans}
	default:
		evt = lifecycle.Event{Kind: kind, AgentWithdrawn: &lifecycle.AgentWithdrawn{
			RequestID: lifecycle.RequestID(f.Request),
		}}
	}
	k.encodeAgentAnswerLocked(f, evt)
}

// sendQuestionLocked answers the first enrolment with the verdict that waits
// on a person: nocx is asking.
func (k *nestedKernel) sendQuestionLocked() {
	f := *k.question
	k.encodeAgentAnswerLocked(f, lifecycle.Event{
		Kind: lifecycle.KindAgentEnrolled,
		AgentEnrolled: &lifecycle.AgentEnrolled{
			RequestID: lifecycle.RequestID(f.Request),
			Agent:     f.Agent,
			Pending:   true,
			Reason:    "nocx is asking whether " + f.Agent + " may use its tools",
		},
	})
}

// sendHeldEnrolAnswer delivers the answer holdEnrolAnswer kept back: the
// question when one is being raised, the ordinary verdict otherwise.
func (k *nestedKernel) sendHeldEnrolAnswer() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.held == nil {
		k.reportError(errors.New("sendHeldEnrolAnswer before any enrolment was held"))
		return
	}
	if k.question != nil {
		k.sendQuestionLocked()
		return
	}
	k.sendAgentAnswerLocked(*k.held, lifecycle.KindAgentEnrolled)
}

// answerLaunchResolveLocked answers one launch resolution: the record the
// fixture resolved, the literal classification a worker's pane asks for, or the
// malformed shape. Split out of accept so the held path answers with EXACTLY the
// bytes the ordinary one sends — a held answer a test hand-built would prove
// nothing about what a shell reads.
func (k *nestedKernel) answerLaunchResolveLocked(f frame) {
	if k.launchLiteral {
		k.encodeAgentAnswerLocked(f, lifecycle.Event{
			Kind: lifecycle.KindAgentLaunchResolved,
			AgentLaunchResolved: &lifecycle.AgentLaunchResolved{
				RequestID:   lifecycle.RequestID(f.Request),
				Agent:       f.Agent,
				Local:       false,
				ToolSurface: k.launchToolSurface,
			},
		})
		return
	}
	if k.launchMalformed {
		k.sendMalformedAgentLaunchAnswerLocked()
		return
	}
	argv := append([]string{k.launchCommand}, k.launchArgs...)
	payload, err := EncodeAgentLaunchPayload(argv, k.launchEnv)
	if err != nil {
		k.reportError(fmt.Errorf("encode fake launch payload: %v", err))
	}
	k.encodeAgentAnswerLocked(f, lifecycle.Event{
		Kind: lifecycle.KindAgentLaunchResolved,
		AgentLaunchResolved: &lifecycle.AgentLaunchResolved{
			RequestID:            lifecycle.RequestID(f.Request),
			Agent:                f.Agent,
			Local:                true,
			ToolSurface:          true,
			NonLaunchSubcommands: strings.Join(k.launchNonLaunch, " "),
			Ticket:               strings.Repeat("a", 43),
			Payload:              payload,
		},
	})
}

// sendHeldLaunchAnswer delivers the launch resolution holdLaunchAnswer kept
// back, so the shell's wait can end — whether it is still waiting because the
// interrupt did not abort it, or because nothing has aborted it at all.
func (k *nestedKernel) sendHeldLaunchAnswer() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.heldLaunch == nil {
		k.reportError(errors.New("sendHeldLaunchAnswer before any launch resolution was held"))
		return
	}
	k.answerLaunchResolveLocked(*k.heldLaunch)
}

// closeQuestion is the person answering, or nocx failing to put the question:
// the frame that closes the question raised on the first enrolment, on that
// enrolment's request id. It carries no verdict — reason is empty for an
// answer and a sentence for a question nobody could be shown.
func (k *nestedKernel) closeQuestion(reason string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.question == nil {
		k.reportError(errors.New("closeQuestion before any question was raised"))
		return
	}
	f := *k.question
	k.encodeAgentAnswerLocked(f, lifecycle.Event{
		Kind: lifecycle.KindAgentEnrolled,
		AgentEnrolled: &lifecycle.AgentEnrolled{
			RequestID: lifecycle.RequestID(f.Request),
			Agent:     f.Agent,
			Reason:    reason,
		},
	})
}

func (k *nestedKernel) encodeAgentAnswerLocked(f frame, evt lifecycle.Event) {
	kind := evt.Kind
	env := lifecycle.Envelope{
		Version: lifecycle.ProtocolVersion,
		Lane:    lifecycle.LaneID(testLane),
		Domain:  lifecycle.DomainID(f.Dom),
		Epoch:   f.Epoch,
		Event:   evt,
	}
	if _, err := lifecyclecodec.Encode(k.conn, env); err != nil {
		k.reportError(fmt.Errorf("encode %s: %v", kind, err))
	}
}

func (k *nestedKernel) sendMalformedAgentLaunchAnswerLocked() {
	body := []byte(`{"evt":`)
	var hdr [4]byte
	if uint64(len(body)) > uint64(^uint32(0)) {
		k.reportError(errors.New("malformed frame body exceeds the 32-bit length bound"))
	}
	binary.BigEndian.PutUint32(hdr[:], uint32(len(body))) // #nosec G115 -- body length is checked above
	if _, err := k.conn.Write(append(hdr[:], body...)); err != nil {
		k.reportError(fmt.Errorf("write malformed launch answer: %v", err))
	}
}

func (k *nestedKernel) sendMalformedAgentAnswerLocked() {
	body := []byte(`{"evt":`)
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], 7)
	if _, err := k.conn.Write(append(hdr[:], body...)); err != nil {
		k.reportError(fmt.Errorf("write malformed agent answer: %v", err))
	}
}

// sendRefresh pushes a refresh_request envelope at the parent's connection,
// exactly what the adapter's Send would frame when the kernel
// desynchronizes the parent domain (protocol §10).
func (k *nestedKernel) sendRefresh(rid string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	env := lifecycle.Envelope{
		Version: lifecycle.ProtocolVersion,
		Lane:    lifecycle.LaneID(testLane),
		Domain:  lifecycle.DomainID(testDom),
		Event: lifecycle.Event{Kind: lifecycle.KindRefreshRequest, RefreshRequest: &lifecycle.RefreshRequest{
			RequestID: lifecycle.RequestID(rid),
		}},
	}
	if _, err := lifecyclecodec.Encode(k.conn, env); err != nil {
		k.reportError(fmt.Errorf("encode refresh: %v", err))
	}
}

// rejectedCount reports frames the kernel rejected: a wrong addressing
// tuple, a stale sequence, or a frame addressed to the child domain after
// the parent restored. The stillborn tests inject one late frame and
// assert this count grows; the happy-path tests assert it stays zero.
func (k *nestedKernel) rejectedCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.rejected
}

// count returns how many accepted events of one kind arrived across both
// domains.
func (k *nestedKernel) count(evt string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for _, e := range k.accepted {
		if e.Evt == evt {
			n++
		}
	}
	return n
}

// orderTrace returns the §9 ordering trace. Failure details read it through
// this rather than touching k.order directly: the detail runs on the waiting
// goroutine while the kernel's read loop is still appending.
func (k *nestedKernel) orderTrace() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.order...)
}

// events returns the accepted events.
func (k *nestedKernel) events() []kernelEvent {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]kernelEvent(nil), k.accepted...)
}

func (k *nestedKernel) startServe(t *testing.T, f *os.File) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.serveFile(f)
	}()
	t.Cleanup(func() {
		// Closing both endpoints unblocks any socket read before joining the
		// server. The test goroutine is the only place that touches testing.T.
		k.mu.Lock()
		conn := k.conn
		shellFile := k.shellFile
		k.mu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
		if shellFile != nil {
			_ = shellFile.Close()
		}
		<-done
		k.errMu.Lock()
		errs := append([]error(nil), k.errors...)
		k.errMu.Unlock()
		for _, err := range errs {
			t.Errorf("nested kernel: %v", err)
		}
	})
}

func (k *nestedKernel) serveFile(f *os.File) {
	c, err := net.FileConn(f)
	_ = f.Close()
	if err != nil {
		k.reportError(fmt.Errorf("open nested kernel connection: %w", err))
		return
	}
	k.serve(c)
}

func capBytes(t *testing.T, hexCap string) lifecycle.Capability {
	var c lifecycle.Capability
	if _, err := hex.Decode(c[:], []byte(hexCap)); err != nil {
		t.Fatalf("decode cap: %v", err)
	}
	return c
}

// TestBashNestedChildDomain is the NESTED acceptance criterion's local
// half, proven end to end on a real pty: the child gets its own
// authenticated domain, the parent suspends before the child hello, and
// closing the child restores the parent only through its authenticated
// activation. The launch uses a fake `sudo` on PATH that stands in for a
// preserve-fds-capable sudo (the real one on this host lacks
// --preserve-fds — the brief's named fallback case): it preserves every fd
// (plain exec does) and runs the child bash that reads its rcfile from the
// preserved descriptor. The shell-side flow — request, grant, suspend,
// preserved-fd launch, child establish, activate — is what this test
// proves; the platform's sudo flag support is the container's job.
func TestBashNestedChildDomain(t *testing.T) {
	k := newNestedKernel(t)
	// The fake sudo: the launch line is
	// `env -u BASHOPTS sudo --preserve-fds=3,4 -i env -u BASH_ENV
	// -u BASHOPTS bash --rcfile /dev/fd/4 -i`; a preserve-fds sudo keeps
	// fds 3 and 4 and runs that command. The fake strips sudo's own arguments
	// and executes the generated child.
	fakeSudo := preservingSudoFixture()
	s := startNestedBashParent(t, k, "sudo", fakeSudo)
	exportBashOptsWithExtdebug(t, s, k)
	driveNestedHappyInterval(t, s, k, "sudo -i", "")
	assertNoInheritedBashDebugger(t, s)
}

func preservingSudoFixture() string {
	return "#!/bin/sh\n" +
		"if [ \"$1\" = --help ]; then echo '  --preserve-fds=list'; exit 0; fi\n" +
		"shift\n" +
		"[ \"$1\" = -i ] && shift\n" +
		"exec \"$@\"\n"
}

// BASHOPTS is readonly but can retain the export attribute from user startup.
// nocx then adds extdebug, and an unguarded nested Bash tries to start bashdb
// before it can read the granted rcfile. Force that real parent state and wait
// for its boundary before launching the child.
func exportBashOptsWithExtdebug(t *testing.T, s *channelShell, k *nestedKernel) {
	t.Helper()
	before := k.count("complete")
	_, _ = s.ptmx.Write([]byte("export LC_ALL=C BASHOPTS\n"))
	waittest.WaitForTimeoutDetail(t, "BASHOPTS setup completion", 10*time.Second,
		func() string { return fmt.Sprintf("output=%q", s.output()) },
		func() bool {
			return k.count("complete") > before
		})
}

func assertNoInheritedBashDebugger(t *testing.T, s *channelShell) {
	t.Helper()
	if strings.Contains(s.output(), "debugging mode disabled") {
		t.Fatalf("nested child inherited debugger mode through BASHOPTS; output=%q", s.output())
	}
}

// TestBashNestedSudoClosesTheStagingDescriptor is the bash tier's half of the
// class of defect nocx-zsh-nested-sudo-loses-stderr-qylu6 belongs to. The zsh
// tier closes its copy of the staged rcfile descriptor right after the launch
// and says why in so many words ("the parent's permanent copy must not linger
// for the next nested launch"); the bash tier opened a literal fd out of the
// free 4-9 range and closed nothing, so every nested launch on one pane kept a
// descriptor for the rest of the session. Six launches is all there are: the
// seventh finds no free descriptor, stages nothing, and runs a conventional
// sudo with no integration in the child at all.
//
// The assertion is the interval's own end — after ONE nested launch has
// returned, nothing in the staging range is open in the parent — with the same
// probe taken before it, so a fixture that started dirty cannot pass for the
// defect or hide it.
func TestBashNestedSudoClosesTheStagingDescriptor(t *testing.T) {
	k := newNestedKernel(t)
	s := startNestedBashParent(t, k, "sudo", preservingSudoFixture())
	exportBashOptsWithExtdebug(t, s, k)

	if open := openStagingDescriptors(t, s, k, "before the launch"); len(open) != 0 {
		t.Fatalf("the fixture's parent already holds descriptors %v before any nested launch; output=%q",
			open, s.output())
	}

	driveNestedHappyInterval(t, s, k, "sudo -i", "")
	assertNoInheritedBashDebugger(t, s)

	if open := openStagingDescriptors(t, s, k, "after the launch"); len(open) != 0 {
		t.Fatalf("the parent still holds descriptors %v after the nested launch returned: each "+
			"launch burns one until the staging range is full and every later sudo runs "+
			"conventionally with no integration in the child; output=%q", open, s.output())
	}
}

// openStagingDescriptors asks the parent which descriptors of the staging
// range (4-9, the POSIX-sh guarantee the bash tier stages in) are open, by
// typing one line and reading back what the shell itself reports. The label
// prints an arithmetic value rather than the expression, so the echoed input
// line can never satisfy the assertion.
func openStagingDescriptors(t *testing.T, s *channelShell, k *nestedKernel, phase string) []string {
	t.Helper()
	start := len(s.output())
	// Every literal in the label is arithmetic, so the echoed input line —
	// which carries the expressions and not their values — cannot read as a
	// report of an open descriptor.
	probe := "for __f in 4 5 6 7 8 9; do if [[ -e /dev/fd/$__f ]]; then " +
		"printf 'STAGE%s-OPEN-%s\\n' $((1+2)) $((__f)); fi; done; " +
		"printf 'FDPROBE-DONE-%s\\n' $((1+1))" + "\n"
	if _, err := s.ptmx.Write([]byte(probe)); err != nil {
		t.Fatalf("%s: write the descriptor probe: %v", phase, err)
	}
	region := func() string {
		out := s.output()
		if start > len(out) {
			return out
		}
		return out[start:]
	}
	waittest.WaitForTimeoutDetail(t, "the staging-descriptor probe "+phase, 20*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), region()) },
		func() bool { return strings.Contains(region(), "FDPROBE-DONE-2") })

	var open []string
	for _, line := range strings.Split(region(), "\n") {
		i := strings.Index(line, "STAGE3-OPEN-")
		if i < 0 {
			continue
		}
		rest := line[i+len("STAGE3-OPEN-"):]
		if j := strings.IndexAny(rest, "\r\x1b"); j >= 0 {
			rest = rest[:j]
		}
		open = append(open, strings.TrimSpace(rest))
	}
	return open
}

// TestBashNestedSudoWithoutPreserveFDSRunsConventionally proves the honest
// compatibility fallback: capability detection happens before the parent
// requests or suspends a child domain, so an older sudo sees the user's exact
// `-i` argument once and never sees nocx's internal descriptor launcher.
func TestBashNestedSudoWithoutPreserveFDSRunsConventionally(t *testing.T) {
	k := newNestedKernel(t)
	s := startNestedBashParent(t, k, "sudo", fakeSudoWithoutPreserveFDS())
	assertUnsupportedSudoRunsConventionally(t, s, k)
}

func fakeSudoWithoutPreserveFDS() string {
	return "#!/bin/sh\n" +
		"if [ \"$1\" = --help ]; then echo 'usage: sudo -i'; exit 0; fi\n" +
		"printf 'CONVENTIONAL-SUDO:%s\\n' \"$*\"\n"
}

func assertUnsupportedSudoRunsConventionally(t *testing.T, s *channelShell, k *nestedKernel) {
	t.Helper()
	_, _ = s.ptmx.Write([]byte("sudo -i\n"))
	waittest.WaitForTimeout(t, "conventional sudo output", 10*time.Second, func() bool {
		return strings.Contains(s.output(), "CONVENTIONAL-SUDO:")
	})
	out := s.output()
	if !strings.Contains(out, "CONVENTIONAL-SUDO:-i") {
		t.Fatalf("the user's sudo command did not run conventionally; output=%q", out)
	}
	if strings.Contains(out, "CONVENTIONAL-SUDO:--preserve-fds") {
		t.Fatalf("unsupported sudo received nocx's internal launcher; output=%q", out)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.parentSuspended || k.childHeard {
		t.Fatalf("unsupported sudo opened a child interval; order=%v output=%q", k.order, out)
	}
	for _, step := range k.order {
		if step == testDom+" domain_request" {
			t.Fatalf("unsupported sudo requested a child domain; order=%v output=%q", k.order, out)
		}
	}
}

// startNestedBashParent boots a real interactive bash on a pty with the
// lifecycle socketpair on fd 3, the nested machinery sourced through a
// gate, and a fake nested-environment launcher on PATH — binName is `sudo`
// or `su`, fakeBody is the whole fixture script (the nestedKernel plays
// the kernel's transport side). Returns only after the parent handshake
// completed.
func startNestedBashParent(t *testing.T, k *nestedKernel, binName, fakeBody string) *channelShell {
	t.Helper()
	return startNestedBashParentTMPDIR(t, k, binName, fakeBody, t.TempDir())
}

// startNestedBashParentTMPDIR is startNestedBashParent with the shell's own
// TMPDIR named explicitly, so a test can point it at a directory mktemp
// cannot use (nocx-xn63t.6.1: a nonexistent one reproduces, on Linux, the
// same "nothing written to the drop" shape CI saw only on darwin) without
// disturbing every other caller of the ordinary starter.
func startNestedBashParentTMPDIR(t *testing.T, k *nestedKernel, binName, fakeBody, tmpdir string) *channelShell {
	t.Helper()
	return startNestedBashParentBinTMPDIR(t, requireShell(t, "bash"), k, binName, fakeBody, tmpdir)
}

// startNestedBashParentBinTMPDIR is startNestedBashParentTMPDIR with the bash
// BINARY named explicitly too, so a test can drive the real script through
// macOS's frozen 3.2 (requireBash32) rather than whatever "bash" resolves to
// on this machine — the CI Linux runner's own PATH puts a 5.x first, so
// requireShell("bash") alone can never reach the version the ci-mac job
// actually runs (nocx-xn63t.6.1).
func startNestedBashParentBinTMPDIR(t *testing.T, bash string, k *nestedKernel, binName, fakeBody, tmpdir string) *channelShell {
	t.Helper()

	kernelFile, shellFile := lifecycleSocketpair(t)
	k.shellFile = shellFile

	home := t.TempDir()
	script := writeScriptFile(t, "nocx.bash", bashScript)
	gate := filepath.Join(t.TempDir(), "gate")
	gateBody := "export -n __nocx_cap 2>/dev/null\n__nocx_cap='" + testCap + "'\nexport -n __nocx_cap 2>/dev/null\n. " + ShellQuote(script) + "\n"
	if werr := os.WriteFile(gate, []byte(gateBody), 0o600); werr != nil {
		t.Fatalf("write gate: %v", werr)
	}
	if werr := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(". "+ShellQuote(gate)+"\n"), 0o600); werr != nil {
		t.Fatalf("write .bashrc: %v", werr)
	}

	binDir := t.TempDir()
	// #nosec G306 — a stand-in for a privileged launcher must be executable
	// to be found and run through PATH; it lives in the test's own temp dir
	// and holds no secret. 0600 would make the fixture unable to do the one
	// thing it exists for.
	if werr := os.WriteFile(filepath.Join(binDir, binName), []byte(fakeBody), 0o755); werr != nil {
		t.Fatalf("write fake %s: %v", binName, werr)
	}
	k.launchCommand = filepath.Join(binDir, binName)

	// #nosec G204 — bash is requireShell- or requireBash32-resolved, never
	// input; an interactive shell with an inherited descriptor is the only
	// way to exercise the local transport shape.
	cmd := exec.Command(bash, "-i")
	cmd.ExtraFiles = []*os.File{shellFile} // becomes fd 3
	cmd.Env = append(
		cleanEnv("HOME="+home, "TMPDIR="+tmpdir, "TERM=xterm", "HISTFILE=/dev/null", "PATH="+binDir+":"+os.Getenv("PATH")),
		"NOCX_SHELL_INTEGRATION=1",
		"NOCX_PROMPT_MODE=marker-only",
		"NOCX_SESSION_ID=chansess",
		"NOCX_LIFECYCLE_LANE="+testLane,
		"NOCX_LIFECYCLE_DOMAIN="+testDom,
		fmt.Sprintf("NOCX_LIFECYCLE_EPOCH=%d", testEpoch),
		"NOCX_LIFECYCLE_FD=3",
		"NOCX_LIFECYCLE_TIMEOUT_MS=3000",
	)

	k.startServe(t, kernelFile)

	ptmx, err := pty.Start(cmd)
	if err != nil {
		t.Fatalf("pty start: %v", err)
	}
	s := &channelShell{t: t, cmd: cmd, ptmx: ptmx, kernel: k}
	go s.readPump()
	t.Cleanup(func() { _ = ptmx.Close(); _ = cmd.Process.Kill() })
	s.waitForHandshake()
	return s
}

// driveNestedHappyInterval drives and asserts the §9 happy interval end to
// end on a real pty: the parent enters ENTRY (sudo -i / su -l), requests a
// child domain and suspends, the child establishes its OWN domain over the
// SAME socketpair and reaches a prompt, completes a command whose
// completion is accepted on the child domain (the assertion is the
// accepted event, never the pty echo — readline mirrors echo into the
// pty), closes, and the parent re-activates only through its authenticated
// activation, its own complete and prompt_ready following — and no frame
// is rejected by the kernel.
//
// earlyChildCmd, when non-empty, is typed immediately after ENTRY (the zsh
// tier's race-handling: the child may read it the moment it reaches its
// prompt); the command is typed again once the child domain is at a prompt
// so the accepted-complete assertion never depends on the early copy.
func driveNestedHappyInterval(t *testing.T, s *channelShell, k *nestedKernel, entry, earlyChildCmd string) {
	t.Helper()
	// The user enters the nested line. The parent requests the child,
	// suspends, and launches the child through the fake launcher with the
	// preserved descriptor.
	_, _ = s.ptmx.Write([]byte(entry + "\n"))
	if earlyChildCmd != "" {
		_, _ = s.ptmx.Write([]byte(earlyChildCmd + "\n"))
	}

	// The child establishes its own domain and reaches a prompt.
	waittest.WaitForTimeoutDetail(t, "child lifecycle prompt", 20*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), s.output()) },
		func() bool {
			return k.count("hello") >= 2 && childPromptReady(t, k)
		})

	// The child is a working shell: run a command inside it. The assertion
	// is the child DOMAIN's accepted complete — not the echo text, which
	// readline also mirrors into the pty.
	_, _ = s.ptmx.Write([]byte("echo CHILD-SHELL-OK\n"))
	waittest.WaitForTimeoutDetail(t, "child command completion", 15*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), s.output()) },
		func() bool {
			for _, e := range k.events() {
				if e.Body["dom"] == nestedChildDom && e.Evt == "complete" {
					return true
				}
			}
			return false
		})

	// The child closes; the parent re-activates at its next prompt.
	_, _ = s.ptmx.Write([]byte("exit\n"))
	waittest.WaitForTimeoutDetail(t, "parent activation after child close", 20*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), s.output()) },
		func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			return k.parentActivated
		})

	// Wait for the parent's post-activation complete + prompt_ready — the
	// activation is the FIRST frame of the resumed boundary and the other
	// two follow as separate writes.
	resumed := false
	waittest.WaitForTimeoutDetail(t, "parent lifecycle after activation", 10*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), s.output()) },
		func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			var sawComplete, sawReady bool
			for _, e := range k.accepted {
				if e.Body["dom"] == testDom && e.Evt == "complete" {
					sawComplete = true
				}
				if e.Body["dom"] == testDom && e.Evt == "prompt_ready" {
					sawReady = true
				}
			}
			resumed = k.parentActivated && sawComplete && sawReady
			return resumed
		})

	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.parentActivated {
		t.Fatalf("parent never re-activated; order=%v output=%q", k.order, s.output())
	}
	// The §9 interval, both ends: the parent suspended before the child
	// hello, the child closed before the parent's activation, and the
	// parent's own lifecycle resumed (a complete and prompt_ready for the
	// parent domain follow the activation).
	if !k.parentSuspended {
		t.Fatalf("parent never suspended; order=%v", k.order)
	}
	if !resumed {
		t.Logf("final order=%v", k.order)
		t.Fatalf("parent lifecycle did not resume after activation; order=%v output=%q", k.order, s.output())
	}
	// Not asserted here: rejected == 0. The fixture's own gate in the
	// child's ~/.bashrc sources the integration once with the PARENT's
	// capability and the child's addressing — a wrong tuple the real
	// kernel rejects too (the child's rcfile then re-sources with its own
	// capability and establishes). The rejection count is asserted
	// relatively in the stillborn tests (before/after a late frame), never
	// absolutely.
}

// childPromptReady reports whether the child domain reached a prompt.
func childPromptReady(t *testing.T, k *nestedKernel) bool {
	for _, e := range k.events() {
		if e.Evt == "prompt_ready" && e.Body["dom"] == nestedChildDom {
			return true
		}
	}
	return false
}

// startNestedZshParent boots a real interactive zsh on a pty with the
// lifecycle socketpair on fd 3, the nested machinery sourced through a
// gate, and a fake nested-environment launcher on PATH — binName is `sudo`
// or `su`, fakeBody is the whole fixture script (the nestedKernel plays
// the kernel's transport side). The fake stands in for the real launcher:
// it preserves every fd (plain exec does) and runs the child shell that
// reads its rcfile from the preserved descriptor — or, for the stillborn
// bodies, just reports and exits. The shell-side flow — request, grant,
// suspend, preserved-fd launch, child establish, activate — is what the
// caller proves; the platform's launcher specifics are the container's
// job (same division as the bash twin). The happy-path body execs the
// child shell named in it (bash for the local tier: the app-side grant
// builder composes the child's BASH rcfile — LocalBashRcfile — so the
// launch line is the bash tier's, and the zsh parent is the thing under
// test).
func startNestedZshParent(t *testing.T, k *nestedKernel, binName, fakeBody string) *channelShell {
	t.Helper()
	zsh := requireShell(t, "zsh")

	kernelFile, shellFile := lifecycleSocketpair(t)
	k.shellFile = shellFile

	home := t.TempDir()
	script := writeScriptFile(t, "nocx.zsh", zshScript)
	gate := filepath.Join(t.TempDir(), "gate")
	gateBody := "typeset +x __nocx_cap 2>/dev/null\n__nocx_cap='" + testCap + "'\ntypeset +x __nocx_cap 2>/dev/null\n. " + ShellQuote(script) + "\n"
	if werr := os.WriteFile(gate, []byte(gateBody), 0o600); werr != nil {
		t.Fatalf("write gate: %v", werr)
	}
	if werr := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(". "+ShellQuote(gate)+"\n"), 0o600); werr != nil {
		t.Fatalf("write .zshrc: %v", werr)
	}
	binDir := t.TempDir()
	// #nosec G306 — a stand-in for a privileged launcher must be executable
	// to be found and run through PATH; it lives in the test's own temp dir
	// and holds no secret. 0600 would make the fixture unable to do the one
	// thing it exists for.
	if werr := os.WriteFile(filepath.Join(binDir, binName), []byte(fakeBody), 0o755); werr != nil {
		t.Fatalf("write fake %s: %v", binName, werr)
	}
	k.launchCommand = filepath.Join(binDir, binName)
	// #nosec G204 — zsh is the requireShell-resolved path, not input; an
	// interactive shell with an inherited descriptor is the only way to
	// exercise the local transport shape.
	cmd := exec.Command(zsh, "-i")
	cmd.ExtraFiles = []*os.File{shellFile} // becomes fd 3
	cmd.Env = append(
		cleanEnv("HOME="+home, "TMPDIR="+t.TempDir(), "TERM=xterm", "HISTFILE=/dev/null", "ZDOTDIR="+home, "PATH="+binDir+":"+os.Getenv("PATH")),
		"NOCX_SHELL_INTEGRATION=1",
		"NOCX_PROMPT_MODE=marker-only",
		"NOCX_SESSION_ID=chansess",
		"NOCX_LIFECYCLE_LANE="+testLane,
		"NOCX_LIFECYCLE_DOMAIN="+testDom,
		fmt.Sprintf("NOCX_LIFECYCLE_EPOCH=%d", testEpoch),
		"NOCX_LIFECYCLE_FD=3",
		"NOCX_LIFECYCLE_TIMEOUT_MS=3000",
	)

	k.startServe(t, kernelFile)

	ptmx, err := pty.Start(cmd)
	if err != nil {
		t.Fatalf("pty start: %v", err)
	}
	s := &channelShell{t: t, cmd: cmd, ptmx: ptmx, kernel: k}
	go s.readPump()
	t.Cleanup(func() { _ = ptmx.Close(); _ = cmd.Process.Kill() })
	s.waitForHandshake()
	return s
}

// TestZshNestedChildDomain is the zsh twin of TestBashNestedChildDomain —
// the NESTED acceptance criterion's zsh half, proven end to end on a real
// pty (nocx-u7uh.28): a zsh parent entering sudo -i requests a child
// domain over the authenticated channel, receives the grant, suspends, and
// launches the child through the fake sudo; the child bash (the app-side
// bootstrap is a bash rcfile) establishes its own domain over the SAME
// inherited socketpair, and the parent re-activates only after the child
// closes — through its authenticated activation, never by a close alone.
func TestZshNestedChildDomain(t *testing.T) {
	k := newNestedKernel(t)
	fakeSudo := "#!/bin/sh\n" +
		"# Advertise the capability the production launcher probes before\n" +
		"# consuming the user's sudo command.\n" +
		"if [ \"$1\" = --help ]; then echo '  --preserve-fds=list'; exit 0; fi\n" +
		"# Test stand-in for a preserve-fds-capable sudo: plain exec preserves\n" +
		"# every fd. Strip sudo's own prefix, then execute the REAL generated\n" +
		"# child command so its environment boundary is covered too.\n" +
		"shift\n" +
		"[ \"$1\" = -i ] && shift\n" +
		"exec \"$@\"\n"
	s := startNestedZshParent(t, k, "sudo", fakeSudo)
	// The user enters sudo -i. The accept-line widget intercepts it (zsh's
	// DEBUG trap cannot suppress a command), the parent requests the child,
	// suspends, and launches the child through the fake sudo with the
	// preserved descriptor. The early echo is the zsh tier's race-handling:
	// the child may read it the moment it reaches its prompt.
	driveNestedHappyInterval(t, s, k, "sudo -i", "echo CHILD-SHELL-OK")
}

// TestZshNestedSudoKeepsTheParentStderr is the regression for
// nocx-zsh-nested-sudo-loses-stderr-qylu6: the parent's cleanup of the
// staged rcfile descriptor ran as a COMMANDLESS `exec` whose `2>/dev/null`
// therefore applied to the shell itself, for the rest of the session — so
// after returning from an integrated sudo login every later command's
// diagnostics went to /dev/null while fd 0 and fd 1 stayed on the pty.
//
// The proof is taken from the parent's own next prompt, and from the
// kernel's view of the descriptors rather than from a shell variable: one
// accepted line asks an EXTERNAL `tty` where each of the three standard
// descriptors points, then writes to stderr. A `tty` per descriptor is what
// makes the answer about the descriptor ('not a tty' for /dev/null, the pty
// path otherwise) and not about a variable the shell happens to hold; the
// sentinels carry their own arithmetic so the echoed input line, which
// contains the expressions and not their values, can never satisfy them.
func TestZshNestedSudoKeepsTheParentStderr(t *testing.T) {
	k := newNestedKernel(t)
	s := startNestedZshParent(t, k, "sudo", preservingSudoFixture())

	// The interval's FIRST end, before any nested launch: at a fresh parent
	// prompt all three descriptors are the pane's terminal. Without it a
	// fixture that never had a terminal for fd 1 would report the same
	// failure as the defect and hide which of the two it is.
	before, _ := probeParentDescriptors(t, s, k, "before the launch")
	for fd, target := range before {
		if !strings.HasPrefix(target, "/") {
			t.Fatalf("fd %d is %q at a fresh parent prompt: the fixture itself has no "+
				"terminal on this descriptor; output=%q", fd, target, s.output())
		}
		if target != before[0] {
			t.Fatalf("fd %d is %q while fd 0 is %q at a fresh parent prompt; output=%q",
				fd, target, before[0], s.output())
		}
	}

	driveNestedHappyInterval(t, s, k, "sudo -i", "")

	// The SECOND end: the parent owns the prompt again
	// (driveNestedHappyInterval waited for its activation, completion and
	// prompt_ready), and its next command must still write its diagnostics
	// to the pane.
	after, output := probeParentDescriptors(t, s, k, "after the launch")
	if after[2] != after[1] {
		t.Fatalf("fd 2 points at %q while fd 1 points at %q: the parent shell's stderr "+
			"stays redirected after the nested launch (nocx-zsh-nested-sudo-loses-stderr-qylu6); "+
			"fd 0 is %q; output=%q", after[2], after[1], after[0], s.output())
	}
	if !strings.HasPrefix(after[2], "/") {
		t.Fatalf("fd 2 (%q) and fd 1 (%q) are not the pane's terminal after the nested "+
			"launch; output=%q", after[2], after[1], s.output())
	}
	if after[0] != after[1] {
		t.Errorf("fd 0 is %q while fd 1 is %q: the launch closes ONE staging descriptor "+
			"and leaves the other ends of the same pty alone; output=%q",
			after[0], after[1], s.output())
	}
	// And the visible half: the stderr write of the same probe line reached
	// the pane (its marker is arithmetic in the input, so the echoed line
	// cannot satisfy it).
	if !strings.Contains(output, "PBERR-42") {
		t.Fatalf("a stderr write after the nested launch never reached the pane; output=%q", s.output())
	}
}

// probeParentDescriptors types ONE line into the parent's prompt and reads
// back where each of the three standard descriptors points, as the KERNEL
// sees it: `tty` is an external program and answers about the descriptor it
// was handed, not about a variable the shell holds. The labels and the
// stderr marker carry arithmetic so the echoed input line — which contains
// the expressions and not their values — can never satisfy an assertion.
func probeParentDescriptors(t *testing.T, s *channelShell, k *nestedKernel, phase string) (map[int]string, string) {
	t.Helper()
	start := len(s.output())
	probe := "for __f in 0 1 2; do printf 'PB%s:<' $((__f+1)); tty <&$__f; printf '>'; done; " +
		"printf 'PBERR-%s\\n' $((7*6)) >&2; printf 'PBDONE-%s\\n' $((9-2))" + "\n"
	if _, err := s.ptmx.Write([]byte(probe)); err != nil {
		t.Fatalf("%s: write the descriptor probe: %v", phase, err)
	}
	region := func() string {
		out := s.output()
		if start > len(out) {
			return out
		}
		return out[start:]
	}
	waittest.WaitForTimeoutDetail(t, "the descriptor probe "+phase, 20*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), region()) },
		func() bool {
			return strings.Contains(region(), "PBDONE-7")
		})

	targets := map[int]string{}
	for fd := 0; fd < 3; fd++ {
		targets[fd] = descriptorTarget(region(), fmt.Sprintf("PB%d", fd+1))
		if targets[fd] == "" {
			t.Fatalf("%s: the probe reported nothing for fd %d; output=%q", phase, fd, region())
		}
	}
	return targets, region()
}

// descriptorTarget reads the explicitly delimited value even when the pane
// joins adjacent output lines.
func descriptorTarget(region, label string) string {
	prefix := label + ":<"
	i := strings.Index(region, prefix)
	if i < 0 {
		return ""
	}
	rest := region[i+len(prefix):]
	j := strings.IndexByte(rest, '>')
	if j < 0 || strings.Contains(rest[:j], "<") {
		return ""
	}
	return strings.TrimSpace(rest[:j])
}

func TestDescriptorTargetWithJoinedPaneLines(t *testing.T) {
	output := "PB1:</dev/pts/2>PB2:</dev/pts/2>PB3:</dev/null>PBERR-42"
	for label, want := range map[string]string{"PB1": "/dev/pts/2", "PB2": "/dev/pts/2", "PB3": "/dev/null", "PB4": ""} {
		if got := descriptorTarget(output, label); got != want {
			t.Errorf("%s: got %q, want %q", label, got, want)
		}
	}
	if got := descriptorTarget("PB1:</dev/pts/2", "PB1"); got != "" {
		t.Errorf("unterminated value: got %q, want empty", got)
	}
	if got := descriptorTarget("PB1:</dev/pts/2PB2:</dev/pts/2>", "PB1"); got != "" {
		t.Errorf("unterminated value before next field: got %q, want empty", got)
	}
}

// TestZshNestedSudoWithoutPreserveFDSRunsConventionally is the zsh half of
// the same compatibility contract. Returning "not nested" before preexec lets
// the original accept-line chain execute the untouched command exactly once.
func TestZshNestedSudoWithoutPreserveFDSRunsConventionally(t *testing.T) {
	k := newNestedKernel(t)
	s := startNestedZshParent(t, k, "sudo", fakeSudoWithoutPreserveFDS())
	assertUnsupportedSudoRunsConventionally(t, s, k)
}

// TestZshNestedChildStillborn covers the §9 refusal interval on the zsh
// tier: the kernel REFUSES the request (an empty bootstrap — forwarding
// refused, sudo policy), and the documented contract for that echo is the
// honest fallback: the parent runs the user's line conventionally,
// suspends nothing and claims no domain (nocx-tyyo; nocx-40rlu pinned the
// wire shape — a refused grant OMITS the bootstrap field, which this
// kernel's real-codec grant already sends). The child never establishes —
// no child hello — and the parent reaches its own next prompt, never a
// hang and never left suspended.
func TestZshNestedChildStillborn(t *testing.T) {
	k := newNestedKernel(t)
	k.refuseChild = true
	// The refused child never launches a shell: the fake sudo just reports
	// and exits, so the parent's conventional run of `sudo -i` terminates
	// immediately instead of opening a nested shell.
	fakeSudo := "#!/bin/sh\n" +
		"if [ \"$1\" = --help ]; then echo '  --preserve-fds=list'; exit 0; fi\n" +
		"echo STILLBORN-SUDO-RAN\nexit 0\n"
	s := startNestedZshParent(t, k, "sudo", fakeSudo)

	// The user enters sudo -i. The parent requests the child, receives the
	// REFUSAL (no bootstrap field on the wire), and runs the command
	// conventionally — the fake sudo reports and exits.
	_, _ = s.ptmx.Write([]byte("sudo -i\n"))

	// The sentinel is written to the PTY; the kernel's events are observed
	// on the CHANNEL. One transport cannot speak for the other, so wait for
	// the sentinel itself (channelShell.run carries the long note) — and do
	// it before taking the kernel mutex, so nothing waits while holding it.
	waittest.WaitForTimeoutDetail(t, "the STILLBORN-SUDO-RAN sentinel", 15*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), s.output()) },
		func() bool {
			return strings.Contains(s.output(), "STILLBORN-SUDO-RAN")
		})

	// The parent's own lifecycle resumes — a complete and prompt_ready for
	// the parent domain — which is the never-a-hang half of the contract:
	// no suspend was owed, so no activation is owed either.
	waittest.WaitForTimeoutDetail(t, "the parent's next prompt after the refused launch", 15*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), s.output()) },
		func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			for _, e := range k.accepted {
				if e.Body["dom"] == testDom && e.Evt == "complete" {
					return true
				}
			}
			return false
		})

	k.mu.Lock()
	defer k.mu.Unlock()
	if k.parentSuspended {
		t.Fatalf("parent suspended for a refused child; no child exists and no domain may be claimed (nocx-tyyo); order=%v output=%q", k.order, s.output())
	}
	if k.childHeard {
		t.Fatalf("a refused child still established (hello accepted); order=%v", k.order)
	}
	if k.parentActivated {
		t.Fatalf("parent claimed an activation for a launch that never happened; order=%v output=%q", k.order, s.output())
	}
}

// fakeSuBody is the happy-path stand-in for a real su. A real su
// authenticates, then runs the target shell with `-c <cmd>`; every
// implementation that matters ends that exec in a plain execv/execve with
// no fd sweep — util-linux su-common.c run_shell, shadow su execve_shell,
// BSD/macOS su (FreeBSD lineage) — so every non-CLOEXEC fd survives
// (measured for the shadow su on this host: the exact launcher line
// preserved fd 7 through `su -l -c`). The stand-in skips the auth and
// models the rest: it execs the -c command through a shell, preserving
// every fd by plain exec. What it does NOT model: PAM authentication and
// the target login shell's profile sourcing (-l); the stillborn twin
// models auth failure by exiting non-zero.
func fakeSuBody() string {
	return "#!/bin/sh\n" +
		"# Test stand-in for a real su: auth (skipped), then exec the target\n" +
		"# shell with -c <cmd>; plain exec preserves every fd, exactly like\n" +
		"# real su (util-linux/shadow/BSD: plain exec, no fd sweep).\n" +
		"m=0\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$m\" = 1 ]; then c=\"$a\"; m=0; continue; fi\n" +
		"  [ \"$a\" = -c ] && m=1\n" +
		"done\n" +
		"exec /bin/sh -c \"$c\"\n"
}

// injectLateChildFrame writes a hello addressed to the (never-established
// or long-closed) child domain into the kernel's READ stream — into the
// shell end of the socketpair, whose peer the kernel's serve loop reads.
// A late frame from a child whose interval ended: the real kernel has no
// such domain on the stack (a Pending child is not on the stack, §9) and
// rejects it; the fake kernel counts it, and the stillborn tests assert
// the count grows.
func injectLateChildFrame(t *testing.T, k *nestedKernel) {
	t.Helper()
	c, err := net.FileConn(k.shellFile)
	if err != nil {
		t.Fatalf("inject late child frame: %v", err)
	}
	defer func() { _ = c.Close() }()
	env := lifecycle.Envelope{
		Version:    lifecycle.ProtocolVersion,
		Lane:       lifecycle.LaneID(testLane),
		Domain:     lifecycle.DomainID(nestedChildDom),
		Epoch:      nestedChildEpoch,
		Capability: capBytes(t, nestedChildCap),
		Event:      lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}},
	}
	if _, err := lifecyclecodec.Encode(c, env); err != nil {
		t.Fatalf("encode late child frame: %v", err)
	}
}

// TestBashNestedChildDomainSu is the su twin of TestBashNestedChildDomain:
// the same §9 interval proven through a fake `su` on PATH. The launcher
// line for su is `env -u BASHOPTS su -l -c 'env -u BASH_ENV -u BASHOPTS
// bash --rcfile /dev/fd/N -i'` — su has no --preserve-fds flag, so the proof
// rests on the descriptor surviving su's own exec. fakeSuBody documents what
// is true of the real implementations and what the stand-in does not model.
func TestBashNestedChildDomainSu(t *testing.T) {
	k := newNestedKernel(t)
	s := startNestedBashParent(t, k, "su", fakeSuBody())
	exportBashOptsWithExtdebug(t, s, k)
	driveNestedHappyInterval(t, s, k, "su -l", "")
	assertNoInheritedBashDebugger(t, s)
}

// TestZshNestedChildDomainSu is the zsh twin: a zsh parent entering su -l
// through the fake su — the child establishes its own domain over the same
// socketpair, completes a command accepted on the child domain, and the
// parent re-activates only through its authenticated activation.
func TestZshNestedChildDomainSu(t *testing.T) {
	k := newNestedKernel(t)
	s := startNestedZshParent(t, k, "su", fakeSuBody())
	// The early echo is the zsh tier's race-handling (see the sudo twin).
	driveNestedHappyInterval(t, s, k, "su -l", "echo CHILD-SHELL-OK")
}

// TestZshNestedChildStillbornSu is the su twin of TestZshNestedChildStillborn,
// with the failure point where su's realistic failure is: the kernel GRANTS
// (unlike the sudo stillborn, where the kernel refuses) and the su launch
// itself fails — authentication refused. The parent suspends, the fake su
// reports `su: Authentication failure` and exits 1, the child never
// launches, and the parent still re-activates at its next prompt. And
// unlike the sudo twin, the late frame from the never-established child is
// actually injected and its rejection asserted: the kernel has no such
// domain on the stack, so the child-addressed hello is rejected and
// counted.
func TestZshNestedChildStillbornSu(t *testing.T) {
	k := newNestedKernel(t)
	// The realistic launch failure: real su prints `su: Authentication
	// failure` to stderr and exits 1 when PAM rejects the password. The
	// child never launches.
	fakeSu := "#!/bin/sh\n" +
		"# The realistic su launch failure: PAM refuses the password.\n" +
		"echo 'su: Authentication failure' >&2\n" +
		"exit 1\n"
	s := startNestedZshParent(t, k, "su", fakeSu)

	// The user enters su -l. The parent requests the child, receives the
	// GRANT, sends domain_suspended, and launches the fake su — which
	// refuses authentication and exits.
	_, _ = s.ptmx.Write([]byte("su -l\n"))

	// The parent still re-activates at its next prompt — the §9 stillborn
	// interval is the expected path, not an error, and never a hang.
	waittest.WaitForTimeoutDetail(t, "parent activation after authentication failure", 15*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), s.output()) },
		func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			return k.parentActivated
		})
	k.mu.Lock()
	parentSuspended := k.parentSuspended
	childHeard := k.childHeard
	parentActivated := k.parentActivated
	rejectedBefore := k.rejected
	order := append([]string(nil), k.order...)
	k.mu.Unlock()
	if !parentSuspended {
		t.Fatalf("parent never suspended before the refused launch; order=%v output=%q", order, s.output())
	}
	if childHeard {
		t.Fatalf("a refused child still established (hello accepted); order=%v", order)
	}
	if !parentActivated {
		t.Fatalf("parent never re-activated after the stillborn child; order=%v output=%q", order, s.output())
	}

	// The sentinel is written to the PTY; k.parentActivated was observed on
	// the CHANNEL. One transport cannot speak for the other — wait for the
	// sentinel itself (channelShell.run carries the long note).
	waittest.WaitForTimeoutDetail(t, "the sudo authentication failure sentinel", 15*time.Second,
		func() string { return fmt.Sprintf("output=%q", s.output()) },
		func() bool {
			return strings.Contains(s.output(), "su: Authentication failure")
		})

	// A late frame from the never-established child: inject a hello with
	// the child's full tuple after the parent restored, and assert the
	// kernel rejects it.
	injectLateChildFrame(t, k)
	waittest.WaitForTimeoutDetail(t, "late child frame rejection", 5*time.Second,
		func() string {
			return fmt.Sprintf("rejected=%d order=%v", k.rejectedCount(), k.orderTrace())
		},
		func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			return k.rejected > rejectedBefore
		})
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.rejected <= rejectedBefore {
		t.Fatalf("the late child frame was not rejected; rejected=%d order=%v", k.rejected, k.order)
	}
}

// TestBashNestedChildDomainSuFallback asserts the conventional fallback the
// launcher relies on if a platform's su ever does NOT preserve the staged
// descriptor: the fake su closes every inherited fd above 2 before the
// exec. No real su does this today (util-linux, shadow and BSD/macOS all
// exec with no fd sweep — none of them promises preservation in a man page
// either), so this fake models the platform that does not exist yet and
// asserts the degrade instead of a comment claiming it. The child bash
// cannot read its rcfile from /dev/fd/N (measured: bash silently ignores
// the unreadable --rcfile and starts a conventional shell), never
// establishes, and the parent stillborn-activates at its next prompt —
// with a late child frame rejected, exactly as in the auth-refused
// stillborn.
func TestBashNestedChildDomainSuFallback(t *testing.T) {
	k := newNestedKernel(t)
	fakeSu := "#!/bin/sh\n" +
		"# Models an su that does NOT preserve descriptors (no real su does\n" +
		"# today — util-linux/shadow/BSD exec with no fd sweep — but none\n" +
		"# promises it; this asserts the fallback): close every inherited\n" +
		"# fd above 2 before the exec. The child cannot read its rcfile\n" +
		"# from /dev/fd/N and starts conventional.\n" +
		"for f in 3 4 5 6 7 8 9; do eval \"exec $f>&-\"; done\n" +
		"m=0\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$m\" = 1 ]; then c=\"$a\"; m=0; continue; fi\n" +
		"  [ \"$a\" = -c ] && m=1\n" +
		"done\n" +
		"exec /bin/sh -c \"$c\"\n"
	s := startNestedBashParent(t, k, "su", fakeSu)

	// The user enters su -l; the child (a conventional shell — no rcfile,
	// no lifecycle channel) is a working shell, so the fallback is
	// observable in the product, not only in a log: type a command inside
	// it and see it run, then leave.
	_, _ = s.ptmx.Write([]byte("su -l\n"))
	_, _ = s.ptmx.Write([]byte("echo FALLBACK-CHILD-RAN\nexit\n"))

	// The child never establishes; the parent stillborn-activates at its
	// next prompt.
	waittest.WaitForTimeoutDetail(t, "parent activation after fallback child", 15*time.Second,
		func() string { return fmt.Sprintf("order=%v output=%q", k.orderTrace(), s.output()) },
		func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			return k.parentActivated
		})

	k.mu.Lock()
	parentSuspended := k.parentSuspended
	childHeard := k.childHeard
	parentActivated := k.parentActivated
	rejectedBefore := k.rejected
	order := append([]string(nil), k.order...)
	k.mu.Unlock()
	if !parentSuspended {
		t.Fatalf("parent never suspended before the fallback launch; order=%v output=%q", order, s.output())
	}
	if childHeard {
		t.Fatalf("a descriptor-closed child still established (hello accepted); order=%v", order)
	}
	if !parentActivated {
		t.Fatalf("parent never re-activated after the fallback child; order=%v output=%q", order, s.output())
	}

	// PTY sentinel after a CHANNEL wait: wait for the sentinel itself.
	waittest.WaitForTimeoutDetail(t, "the FALLBACK-CHILD-RAN sentinel", 15*time.Second,
		func() string { return fmt.Sprintf("output=%q", s.output()) },
		func() bool {
			return strings.Contains(s.output(), "FALLBACK-CHILD-RAN")
		})

	// A late frame from the never-established child is rejected and
	// counted.
	injectLateChildFrame(t, k)
	waittest.WaitForTimeoutDetail(t, "late fallback child frame rejection", 5*time.Second,
		func() string {
			return fmt.Sprintf("rejected=%d order=%v", k.rejectedCount(), k.orderTrace())
		},
		func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			return k.rejected > rejectedBefore
		})
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.rejected <= rejectedBefore {
		t.Fatalf("the late child frame was not rejected; rejected=%d order=%v", k.rejected, k.order)
	}
}
