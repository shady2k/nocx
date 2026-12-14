package assistant

// What an agent's command becomes before it reaches the person's shell
// (ALX-2867, nocx-lavcs): the two decisions run_command.go makes, and the
// boundaries of each. The user-visible halves are asserted where they happen —
// the refusal as the call's result from the kernel's chain, the pager prefix as
// the command the renderer is asked to submit, and (run_command_pager_test.go)
// the prefix's effect in a real shell on a real terminal.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/content"
)

// ── the refusal: recognized, and only recognized ─────────────────────────

// The command whose whole shape is "stop and wait for a password typed at the
// terminal" is recognized through the ONE canonical parse the classification
// and the policy already read — including a path-prefixed program, a sudo that
// is not the first subcommand of the line, and the `--` that ends sudo's own
// options.
func TestAnInteractiveSudoIsRecognized(t *testing.T) {
	for _, command := range []string{
		"sudo -v",
		"sudo apt install ripgrep",
		"sudo -S ls",
		"sudo -A ls",
		"/usr/bin/sudo -v",
		"SUDO -v", // macOS APFS runs this as /usr/bin/sudo: case folds here
		"Sudo apt install ripgrep",
		"/usr/bin/SUDO -v",
		"cd /tmp && sudo -v",
		"sudo -- ls",
		"sudo -u root -n ls", // an option's argument is not sudo's flag: the
		// strict reading, and the accepted spelling is `sudo -n -u root ls`
		"sudo -nE ls", // a short cluster is not the flag: `-un` would be `-u n`
	} {
		reason, refused := interactiveCommandRefusal(parseCanonicalInvocation(command))
		if !refused {
			t.Errorf("%q was not recognized as interactive — an agent command would wait on it", command)
			continue
		}
		if !strings.Contains(reason, "password") {
			t.Errorf("%q refused with %q, want a reason naming the password prompt", command, reason)
		}
	}
}

// Everything else is left alone, and the last entries are the LIMITS stated in
// run_command.go rather than gaps in a guarantee: a shape the rule does not
// read is not refused, and nothing here claims it could not stop and wait.
func TestEverythingElseIsNotClaimedToBeInteractive(t *testing.T) {
	for _, command := range []string{
		"sudo -n ls",
		"sudo --non-interactive ls",
		"sudo -n -u root ls",
		"ls -la",
		"git diff",
		"sudoedit /etc/hosts",
		"man sudo",
		// the stated limits
		"env sudo -v",
		"bash -c 'sudo -v'",
		`echo 'sudo -v'`,
		"NOPASS=1 sudo -v",
		"sudo -v 'unterminated",
	} {
		if reason, refused := interactiveCommandRefusal(parseCanonicalInvocation(command)); refused {
			t.Errorf("%q was refused with %q, want it left alone", command, reason)
		}
	}
}

// THE REFUSAL HAPPENS WHERE IT COSTS NOTHING: before the person is asked,
// before any attempt is opened, and before anything reaches the renderer — so
// there is no paste, no Enter and no block to explain. The sentence is the
// call's RESULT (a refusal is an answer), not a failed run, and it names the
// one form an agent can use.
func TestAnInteractiveSudoIsRefusedBeforeTheQuestionAndBeforeTheRenderer(t *testing.T) {
	ledger := &fakeLedger{}
	renderer := &recordingRunner{body: runResolvedBody("entry-1", new(0), "success", 1, 0, 1, "hi")}
	k, q := kernelForCommand(t, askEveryTimeMatrix(), ledger, renderer)

	out, err := k.Invoke(context.Background(), "session.run", "call-1", `{"command":"sudo -v"}`)
	if err != nil {
		t.Fatalf("the refusal became a run failure: %v — a command an agent cannot carry is an answer", err)
	}
	if !strings.Contains(out, "REFUSED") {
		t.Fatalf("result = %q, want a refusal the model can read", out)
	}
	if !strings.Contains(out, "sudo -n") {
		t.Fatalf("result = %q, want the one non-interactive spelling named", out)
	}
	// The clause ends its own sentence: refusalResult appends one after it,
	// and a missing full stop reads as "cannot answer one It can never…".
	if !strings.Contains(out, "cannot answer one. It can never be enabled by policy.") {
		t.Fatalf("result = %q, want the reason to end before the appended sentence", out)
	}
	if len(q.asked) != 0 {
		t.Fatalf("the person was asked %d question(s) about a command that can never run", len(q.asked))
	}
	if calls := renderer.runCalls(); len(calls) != 0 {
		t.Fatalf("the renderer was asked to submit %+v, want no request at all", calls)
	}
	if got := ledger.started(); got != 0 {
		t.Fatalf("ledger opened %d attempt(s), want none: nothing ran and nothing was approved", got)
	}
}

func TestLocalSudoNamesAnUnavailablePasswordSurface(t *testing.T) {
	renderer := &recordingRunner{}
	k, q := kernelForCommand(t, askEveryTimeMatrix(), &fakeLedger{}, renderer)
	out, err := k.Invoke(t.Context(), "session.run", "call-1", `{"command":"sudo id -u"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "protected password entry is unavailable for this session.") ||
		len(q.asked) != 0 || len(renderer.runCalls()) != 0 {
		t.Fatal("unavailable password entry must be explained before approval or terminal submission")
	}
}

// THE PAIRED SUCCESS, which the refusal's existence is worthless without: the
// non-interactive form still reaches the terminal, unchanged, once the person
// has answered — so the rule refuses a shape, not a tool.
func TestTheNonInteractiveSudoStillReachesTheTerminal(t *testing.T) {
	ledger := &fakeLedger{}
	renderer := &recordingRunner{body: runResolvedBody("entry-1", new(0), "success", 1, 0, 1, "hi")}
	k, q := kernelForCommand(t, askEveryTimeMatrix(), ledger, renderer)

	if _, err := k.Invoke(context.Background(), "session.run", "call-1", `{"command":"sudo -n true"}`); err != nil {
		t.Fatalf("the non-interactive sudo did not run: %v", err)
	}
	if len(q.asked) != 1 {
		t.Fatalf("the person was asked %d question(s), want the one an ask-every-time policy raises", len(q.asked))
	}
	calls := renderer.runCalls()
	if len(calls) != 1 || calls[0].command != "sudo -n true" {
		t.Fatalf("renderer asked %+v, want the model's command exactly as it wrote it", calls)
	}
}

// ── the pager: one recognized git invocation, one prefix ─────────────────

func TestAGitCommandGetsItsPagerTurnedOff(t *testing.T) {
	for _, command := range []string{
		"git diff",
		"git log -3",
		"git -c core.pager=less diff HEAD",
		"GIT diff", // macOS APFS runs this as /usr/bin/git
		"Git log -3",
		"  git status",
		"git diff > /tmp/out.txt",
	} {
		if got := runCommandForRenderer(parseCanonicalInvocation(command), command); got != gitPagerNeutralPrefix+command {
			t.Errorf("%q became %q, want the pager neutralised ahead of it", command, got)
		}
	}
}

// The boundary is the single recognized invocation: everything else is the
// model's own text, untouched.
func TestACommandThatIsNotOneGitInvocationIsLeftExactlyAsWritten(t *testing.T) {
	for _, command := range []string{
		"ls -la",
		"GIT_PAGER=less git diff",
		"env GIT_PAGER=less git diff",
		"cd /tmp && git diff",
		"git diff | head -5",
		"bash -c 'git diff'",
		"git diff 'unterminated",
	} {
		if got := runCommandForRenderer(parseCanonicalInvocation(command), command); got != command {
			t.Errorf("%q became %q, want the model's own text", command, got)
		}
	}
}

// And the prefix is on the WIRE: what the renderer is asked to submit is the
// neutralised command, so the block shows what actually ran.
func TestExecuteRunAsksTheRendererForThePagerNeutralisedGitCommand(t *testing.T) {
	req := &recordingRunner{body: runResolvedBody("entry-1", new(0), "success", 2, 0, 2, "a\nb")}

	out, err := executeRun(toolTestContext(), sessionRunner(t), req, json.RawMessage(`{"command":"git diff"}`), nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	calls := req.runCalls()
	if len(calls) != 1 || calls[0].command != "env GIT_PAGER=cat git diff" {
		t.Fatalf("renderer asked %+v, want the pager-neutralised command", calls)
	}
	var res struct {
		Status string `json:"status"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("result: %v", err)
	}
	if res.Status != "success" || res.Text != "a\nb" {
		t.Fatalf("result = %+v, want the command's own answer unchanged by the prefix", res)
	}
}

// ── fixtures ─────────────────────────────────────────────────────────────

// kernelForCommand is kernelForQuestioner with the pane's session — the run
// tool resolves its session from the run, not from an argument — and a
// renderer requester: the two things a run needs to be refused, or to be
// submitted, and to be told apart. The grant carries that session so the
// non-interactive half can be narrowed once the person has answered.
func kernelForCommand(t *testing.T, policy content.EffectPolicy, ledger AttemptLedger, requester RendererRequester) (*effectKernel, *recordingQuestioner) {
	t.Helper()
	grant := policy.AsGrant([]content.GrantScope{
		{Kind: content.ResourceSession, ID: "session-a"},
		{Kind: content.ResourcePath, ID: t.TempDir()},
	})
	reg, err := agenttools.Assemble(os.DirFS(realToolsFS))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	approvals := NewApprovalStore()
	q := &recordingQuestioner{store: approvals, answer: Approved{}}
	k, err := newEffectKernel(nil, grant, reg, ledger, nil, &fakeKnownMaterial{}, "run-1", "session-a", 1, "turn-entry", requester, Attachments{}, nil, nil, toolSeams{questioner: q, files: newLocalFileSource(t)})
	if err != nil {
		t.Fatalf("newEffectKernel: %v", err)
	}
	k.approvals = approvals
	return k, q
}

func TestAgentSessionRunUsesTheSharedReadDefault(t *testing.T) {
	for _, tc := range []struct {
		command string
		allow   bool
	}{
		{command: "systemctl status ssh.service", allow: true},
		{command: "journalctl -u ssh.service -n 50 --no-pager", allow: true},
		{command: "docker ps -a", allow: true},
		{command: "systemctl restart ssh.service"},
		{command: "crontab -"},
		{command: "nginx -t"},
		{command: "git -C /work/nocx status --porcelain"},
		{command: "ss -tulpn"},
		{command: "ip addr show"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			// ONE ROW, REFUSED: the delegate row, and nothing else. The list
			// below holds two kinds of call that are not reads — an
			// unclassified program and a MUTATION of a program whose reads are
			// known (nocx-e6kmg.45) — and this policy refuses both, because
			// naming the mutation did not move it off the row that refused it
			// (TestANamedMutationDoesNotEscapeARefusedDelegateRow). The
			// reversible row is exercised on its own there, so neither row can
			// hide the other's failure.
			policy := content.EffectPolicy{Delegate: content.EffectRow{Decision: content.DecisionRefuse}}
			runner := &recordingRunner{body: runResolvedBody("entry-1", new(0), "success", 1, 0, 1, "ran")}
			kernel, questions := kernelForCommand(t, policy, &fakeLedger{}, runner)

			result, err := kernel.invokeClassified(t.Context(), "session.run", "call-1",
				fmt.Sprintf(`{"command":%q}`, tc.command),
			)
			if err != nil {
				t.Fatal(err)
			}
			dispatched := len(runner.runCalls())
			if tc.allow {
				if dispatched != 1 || result.kind == modelNocxMessage {
					t.Fatalf("shared read did not run: %+v, dispatched %d", result, dispatched)
				}
			} else {
				want := modelResult{text: refusalResult("session.run", RefusedByDecision, ""), kind: modelNocxMessage}
				if dispatched != 0 || result != want {
					t.Fatalf("refused command = %+v, dispatched %d", result, dispatched)
				}
			}
			if count := len(questions.asked); count != 0 {
				t.Errorf("agent command raised %d approval questions", count)
			}
		})
	}
}

// TestANamedMutationDoesNotEscapeARefusedDelegateRow (nocx-e6kmg.45 review): a
// reclassification may TIGHTEN an answer and never loosen one.
//
// `systemctl restart` was an unrecognized form before this work: no complete
// report, so the call took the declaration set's worst row, and a person who
// refused `delegate` refused the restart. Naming the form moved it to the
// reversible row, and a reversible row left on `ask` would have turned that
// refusal into a question they could say yes to — a widening nobody granted.
// So the row that governed the line before keeps governing, and the mutation's
// own row decides only when it is stricter still.
func TestANamedMutationDoesNotEscapeARefusedDelegateRow(t *testing.T) {
	refuse := content.EffectRow{Decision: content.DecisionRefuse}
	ask := content.EffectRow{Decision: content.DecisionAsk}
	permit := content.EffectRow{Decision: content.DecisionPermit}
	for _, tc := range []struct {
		name   string
		policy content.EffectPolicy
		// want is the answer the policy must give, and asked is whether that
		// answer put a question to the person.
		want  content.Decision
		asked bool
	}{
		{name: "delegate refused, reversible unset", policy: content.EffectPolicy{Delegate: refuse}, want: content.DecisionRefuse},
		{name: "delegate refused, reversible asks", policy: content.EffectPolicy{Delegate: refuse, MutateReversible: ask}, want: content.DecisionRefuse},
		{name: "delegate refused, reversible permits", policy: content.EffectPolicy{Delegate: refuse, MutateReversible: permit}, want: content.DecisionRefuse},
		{name: "delegate permits, reversible refused", policy: content.EffectPolicy{Delegate: permit, MutateReversible: refuse}, want: content.DecisionRefuse},
		{name: "delegate permits, reversible asks", policy: content.EffectPolicy{Delegate: permit, MutateReversible: ask}, want: content.DecisionAsk, asked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &recordingRunner{body: runResolvedBody("entry-1", new(0), "success", 1, 0, 1, "ran")}
			kernel, questions := kernelForCommand(t, tc.policy, &fakeLedger{}, runner)

			result, err := kernel.invokeClassified(t.Context(), "session.run", "call-1",
				`{"command":"systemctl restart ssh.service"}`,
			)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == content.DecisionRefuse {
				want := modelResult{text: refusalResult("session.run", RefusedByDecision, ""), kind: modelNocxMessage}
				if result != want || len(runner.runCalls()) != 0 {
					t.Fatalf("refused command = %+v, dispatched %d", result, len(runner.runCalls()))
				}
			} else if result.kind == modelNocxMessage || len(runner.runCalls()) != 1 {
				t.Fatalf("permitted command = %+v, dispatched %d", result, len(runner.runCalls()))
			}
			if asked := len(questions.asked) != 0; asked != tc.asked {
				t.Fatalf("asked = %v, want %v", asked, tc.asked)
			}
		})
	}
}
