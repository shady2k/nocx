package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"sync"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/shellintegration"
)

// EffectPrincipal is the subject whose policy and approvals govern a call.
type EffectPrincipal string

const ServerPanelPrincipal EffectPrincipal = "server-panel"

var (
	ErrEffectDenied   = errors.New("effect denied")
	ErrEffectConflict = errors.New("effect operation id already used")
)

// EffectDenial carries the decision that prevented an operation from running.
// Its reason is safe to show without including command arguments or stdin, and
// its Code is the same refusal in machine words.
type EffectDenial struct {
	Effect   content.Effect
	Decision content.Decision
	Reason   string
	Scope    content.OutOfScopeCause
	Trace    []content.TraceStep
	// Code names WHY this was refused, stably (nocx-e6kmg.48). Reason is the
	// sentence the log carries; a surface shown to a person draws its own
	// words from the code, in their language, because no catalogue can reach a
	// sentence this process minted. The mechanism is the one nocx-0mvpy.10
	// established for the approval prompt's standing row.
	Code DenialCode
}

// DenialCode is the stable name of one refusal's sentence. The values are a
// CLOSED set: every refusal this package and the panel can produce owns one of
// them, and the wire contract enumerates the same words. A renderer that meets
// a code it does not know says so in its own language rather than falling back
// to prose — a newer backend is a fact, and the person is owed a sentence.
type DenialCode string

const (
	// DenialConfirm: a standing rule of the policy requires confirmation, and
	// nobody approved the operation.
	DenialConfirm DenialCode = "confirm"
	// DenialUnmatched: the policy asked because NO standing rule covered the
	// operation — nobody has answered this shape before — and nobody approved
	// it. It is a separate code from DenialConfirm because the two tell a
	// person different things: one that an answer they gave demands a
	// question, the other that they have never answered this at all
	// (nocx-e6kmg.48 review).
	DenialUnmatched DenialCode = "unmatched"
	// DenialProhibited: a policy row refuses this effect.
	DenialProhibited DenialCode = "prohibited"
	// DenialScope: the effect is allowed, the resource it reaches is not.
	DenialScope DenialCode = "scope"
	// DenialFloor: an immutable bound no permit and no standing rule widens.
	DenialFloor DenialCode = "floor"
	// DenialDuplicate: the operation id was submitted twice.
	DenialDuplicate DenialCode = "duplicate"
	// DenialUnattributed: no policy decision was reached at all.
	DenialUnattributed DenialCode = "unattributed"
)

// DenialCodes is the closed set above, in one place, for the two tests and the
// contract that have to agree with it: the producer's list is a fact of this
// package, and a test that re-spelled it would keep passing after a code was
// added, which is the drift it exists to catch (nocx-e6kmg.48 review).
func DenialCodes() []DenialCode {
	return []DenialCode{
		DenialConfirm, DenialUnmatched, DenialProhibited,
		DenialScope, DenialFloor, DenialDuplicate, DenialUnattributed,
	}
}

func (d *EffectDenial) Error() string { return d.Reason }
func (*EffectDenial) Unwrap() error   { return ErrEffectDenied }

// EffectBinding is supplied by the host that admitted the effect.
type EffectBinding struct {
	Owner                             uint64
	Session, Connection, Host, Module string
	Local                             bool
}

type EffectRequest struct {
	Principal   EffectPrincipal
	OperationID string
	Binding     EffectBinding
	Tool        string
	Arguments   json.RawMessage
	// ProtectedSudoArgv is the host-built inner argv for an operation with a
	// scoped sudo ticket. It lets the policy inspect the known command under
	// sudo while matching rules against the complete privileged invocation.
	ProtectedSudoArgv []string
	// ProtectedSudoLine is the shell source before wrapping it for sudo.
	ProtectedSudoLine string
	// Policy stays live across approval. The composition root selects the
	// principal's own store before an untrusted caller can supply arguments.
	Policy func() content.EffectPolicy
}

type EffectQuestion struct {
	Principal         EffectPrincipal
	OperationID       string
	Binding           EffectBinding
	Tool              string
	Arguments         json.RawMessage
	ArgHash           string
	Effect            content.Effect
	Invocation        content.Invocation
	protectedSudoArgv []string
	protectedSudoLine string
}

// ApprovalPort presents an effect question through the existing approval surface.
type ApprovalPort interface {
	ApproveEffect(context.Context, EffectQuestion) bool
}

type effectExecution struct {
	principal EffectPrincipal
	binding   EffectBinding
	cancel    context.CancelFunc
}

// EffectExecutor owns pending operations for one admitted host binding.
// The ledger retains settled identities and refuses their replay.
type EffectExecutor struct {
	tools   agenttools.Registry
	ledger  AttemptLedger
	port    ApprovalPort
	mu      sync.Mutex
	pending map[string]*effectExecution
}

func NewEffectExecutor(ledger AttemptLedger, port ApprovalPort, tools agenttools.Registry) *EffectExecutor {
	return &EffectExecutor{tools: tools, ledger: ledger, port: port, pending: make(map[string]*effectExecution)}
}

func (e *EffectExecutor) Execute(ctx context.Context, req EffectRequest, run func(context.Context) (json.RawMessage, error)) (json.RawMessage, error) {
	if req.Principal != ServerPanelPrincipal || req.OperationID == "" || req.Binding.Owner == 0 ||
		req.Binding.Session == "" || req.Binding.Connection == "" || e.ledger == nil || req.Policy == nil || run == nil {
		return nil, ErrEffectDenied
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req.Arguments = append(json.RawMessage(nil), req.Arguments...)
	q := EffectQuestion{
		Principal: req.Principal, OperationID: req.OperationID, Binding: req.Binding,
		Tool: req.Tool, Arguments: req.Arguments, ArgHash: canonicalArgHash(string(req.Arguments)),
		protectedSudoArgv: slices.Clone(req.ProtectedSudoArgv),
		protectedSudoLine: req.ProtectedSudoLine,
	}
	effectCtx, cancel := context.WithCancel(ctx)
	e.mu.Lock()
	if _, pending := e.pending[req.OperationID]; pending {
		e.mu.Unlock()
		cancel()
		return nil, ErrEffectConflict
	}
	e.pending[req.OperationID] = &effectExecution{principal: req.Principal, binding: req.Binding, cancel: cancel}
	e.mu.Unlock()
	defer func() {
		e.Cancel(req.Principal, req.Binding, req.OperationID)
		e.mu.Lock()
		delete(e.pending, req.OperationID)
		e.mu.Unlock()
	}()
	return e.execute(effectCtx, req, q, run)
}

// Cancel revokes a call on its original binding. Completed effects are final.
func (e *EffectExecutor) Cancel(principal EffectPrincipal, binding EffectBinding, id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if op := e.pending[id]; op != nil &&
		op.principal == principal && op.binding == binding {
		op.cancel()
	}
}

func (e *EffectExecutor) execute(ctx context.Context, req EffectRequest, q EffectQuestion, run func(context.Context) (json.RawMessage, error)) (out json.RawMessage, err error) {
	decision, grant := e.effectDecision(req.Policy(), &q)
	q.Effect = decision.Effect
	if q.Effect == "" {
		return nil, &decision
	}
	kernel := effectKernel{ledger: e.ledger, grant: grant}
	execution, err := openBoundEffect(ctx, e.ledger, kernel.grant, q)
	if err != nil {
		return nil, err
	}
	defer func() {
		reason, status := content.TermCompleted, content.EntrySuccess
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			reason, status = content.TermInterrupted, content.EntryInterrupted
		case errors.Is(err, ErrEffectDenied):
			reason, status = content.TermInterrupted, content.EntryInterrupted
		case err != nil:
			reason, status = content.TermFailed, content.EntryFailure
		}
		err = errors.Join(err, kernel.finishAttempt(ctx, execution, reason, status, nil))
	}()
	approved := false
	if decision.Decision == content.DecisionAsk && e.port != nil {
		approved = e.port.ApproveEffect(ctx, q)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if decision.Decision == content.DecisionRefuse {
		return nil, &decision
	}
	current, _ := e.effectDecision(req.Policy(), &q)
	if current.Decision == content.DecisionRefuse {
		return nil, &current
	}
	if !approved {
		if decision.Decision == content.DecisionAsk {
			return nil, &decision
		}
		if current.Decision == content.DecisionAsk {
			return nil, &current
		}
	}
	return run(ctx)
}

func (e *EffectExecutor) effectDecision(policy content.EffectPolicy, q *EffectQuestion) (EffectDenial, content.Grant) {
	switch q.Tool {
	case "files.edit":
		// This function reads the question through a POINTER because it is the one
		// that fills in what a standing answer is matched against; the file half
		// of the decision only reads the arguments. So the merged seam dereferences
		// where the two branches' signatures meet — main's decideFileEffect takes
		// the question by value (#1122), and this one hands it that.
		return decideFileEffect(policy, *q)
	case "session.run":
		var args struct {
			Command, StdinSHA256 string
			Argv                 []string
		}
		if json.Unmarshal(q.Arguments, &args) != nil {
			return invalidEffect()
		}
		grant := policy.AsGrant(policy.RunFence())
		inv := parseCanonicalInvocation(args.Command)
		// For argv, the policy must see the same literal arguments as the
		// helper. A shell line instead keeps its parsed sequence of commands.
		if len(args.Argv) != 0 {
			if !slices.EqualFunc(inv.Commands, [][]string{args.Argv}, slices.Equal) {
				return invalidEffect()
			}
			inv.LiteralArgv = true
		}
		tool, declared := e.tools.Lookup(q.Tool)
		if !declared {
			return invalidEffect()
		}
		innerArgv := q.protectedSudoArgv
		rawCommand := args.Command
		floorInvocation := inv
		protectedSudo := q.protectedSudoLine != "" || len(innerArgv) != 0
		if protectedSudo {
			if q.protectedSudoLine != "" {
				if len(innerArgv) != 0 {
					return invalidEffect()
				}
				innerArgv = proto.PanelShellArgv(q.protectedSudoLine)
				rawCommand = q.protectedSudoLine
			} else {
				rawCommand = shellintegration.QuoteAgentArgv(innerArgv)
			}
			if !slices.Equal(args.Argv, proto.PanelSudoArgv(innerArgv)) {
				return invalidEffect()
			}
			floorInvocation = parseCanonicalInvocation(rawCommand)
			inv.Resources, inv.Disqualified = floorInvocation.Resources, floorInvocation.Disqualified
			inv.AskEveryTime, inv.DefaultRead = true, false
		}
		empty := sha256.Sum256(nil)
		if args.StdinSHA256 != hex.EncodeToString(empty[:]) {
			inv.AskEveryTime = true
			inv.DefaultRead = false
			inv.Resources.Unresolved = append(inv.Resources.Unresolved, content.UnresolvedResource{
				Verb: content.ResourceUnknown, Reason: "the command receives input on stdin",
			})
		}
		q.Invocation = inv
		effect := commandEffect(inv, tool.Declaration.Effect)
		if protectedSudo {
			effect = content.EffectDelegate
		}
		if reason, denied := grant.Policy.FloorRawCommandRefusal(rawCommand); denied {
			return EffectDenial{
				Effect: effect, Decision: content.DecisionRefuse, Reason: reason, Code: DenialFloor,
			}, grant
		}
		if protectedSudo && !floorInvocation.Parsed {
			return invalidEffect()
		}
		if protectedSudo && containsShellCommandString(floorInvocation.Commands) {
			return EffectDenial{
				Effect: effect, Decision: content.DecisionRefuse, Code: DenialFloor,
				Reason: "A nested shell command string is opaque to the floor. Submit the shell body as the panel command.",
			}, grant
		}
		if reason, denied := grant.Policy.FloorInvocationRefusal(floorInvocation); denied {
			return EffectDenial{
				Effect: effect, Decision: content.DecisionRefuse, Reason: reason, Code: DenialFloor,
			}, grant
		}
		// ADR-ag529qer: the shared policy handles classification uncertainty
		// and evaluates the selected row with the grant's existing fence.
		// NAMING A FORM MAY TIGHTEN AN ANSWER AND NEVER LOOSEN ONE: the rows
		// that judged this line before the mutation table named it are asked
		// too, and the strictest answer governs (mutationRows).
		rows := mutationRows(inv, tool.Declaration.Effect, effect)
		verdict := grant.Policy.ExplainInvocation(rows[0], inv)
		for _, row := range rows[1:] {
			verdict = stricterVerdict(verdict, grant.Policy.ExplainInvocation(row, inv))
		}
		return describeEffectDecision(effect, verdict), grant
	}
	return invalidEffect()
}

func containsShellCommandString(commands [][]string) bool {
	for _, words := range commands {
		// A shell can appear after a wrapper or an environment assignment.
		for i, word := range words {
			if shellExecution(denyListProgram(word)) && shellHasCommandString(words[i+1:]) {
				return true
			}
		}
	}
	return false
}

func decideFileEffect(policy content.EffectPolicy, q EffectQuestion) (EffectDenial, content.Grant) {
	var args struct {
		Path, From, To string
		Paths          []string
	}
	if json.Unmarshal(q.Arguments, &args) != nil {
		return invalidEffect()
	}
	paths := append([]string{args.Path}, args.Paths...)
	if args.From != "" || args.To != "" {
		paths = []string{args.From, args.To}
	}
	scopes := make([]content.GrantScope, 0, len(paths))
	for _, name := range paths {
		if !path.IsAbs(name) || path.Clean(name) != name {
			return invalidEffect()
		}
		scopes = append(scopes, content.GrantScope{Kind: content.ResourcePath, ID: name})
	}
	effect := content.EffectMutateDestructive
	grant := policy.AsGrant(scopes)
	if reason, denied := grant.Policy.FloorRefusal(content.Invocation{}, scopes); denied {
		return EffectDenial{
			Effect: effect, Decision: content.DecisionRefuse, Reason: reason, Code: DenialFloor,
		}, grant
	}
	verdict := grant.Policy.EvaluateResources(effect, grant.Policy.DecisionFor(effect), scopes, grant.Policy.RunFence())
	return describeEffectDecision(effect, verdict), grant
}

func invalidEffect() (EffectDenial, content.Grant) {
	return EffectDenial{
		Decision: content.DecisionRefuse,
		Reason:   "The panel operation could not be validated.",
		Code:     DenialUnattributed,
	}, content.Grant{}
}

func describeEffectDecision(effect content.Effect, verdict content.Verdict) EffectDenial {
	result := EffectDenial{Effect: effect, Decision: verdict.Decision, Scope: verdict.Cause, Trace: verdict.Trace}
	switch {
	case verdict.Cause == content.OutOfScopeFence:
		result.Decision = content.DecisionRefuse
		result.Reason = "The operation accesses a resource outside this panel's allowed boundary."
		result.Code = DenialFloor
	case verdict.Cause != "":
		result.Decision = content.DecisionRefuse
		result.Reason = "The panel policy does not allow this operation to access the requested resource."
		result.Code = DenialScope
	case verdict.Decision == content.DecisionRefuse:
		result.Reason = "The panel policy prohibits this operation."
		result.Code = DenialProhibited
	case verdict.Decision == content.DecisionAsk && !verdict.AskedByRule:
		// NOTHING STOOD IN THE WAY AND NOTHING STOOD BEHIND IT (nocx-e6kmg.48
		// review): no rule of the policy covered this operation, so the ask is
		// the row's default rather than an answer the person gave. Saying
		// "the policy requires confirmation" would hide which of the two
		// happened, and only one of them is worth going and answering.
		result.Reason = "No standing rule of the panel policy covers this operation, so the policy requires confirmation and the operation was not approved."
		result.Code = DenialUnmatched
	case verdict.Decision == content.DecisionAsk:
		result.Reason = "The panel policy requires confirmation and the operation was not approved."
		result.Code = DenialConfirm
	default:
		result.Code = DenialUnattributed
	}
	return result
}

func openBoundEffect(ctx context.Context, ledger AttemptLedger, grant content.Grant, q EffectQuestion) (int64, error) {
	kind, endpoint := content.EnvSSH, q.Binding.Host
	var remote *string
	if q.Binding.Local {
		kind, endpoint = content.EnvLocal, ""
	} else {
		remote = &endpoint
	}
	env := content.Environment{ID: content.EnvironmentIDFor(kind, endpoint), Kind: kind, Endpoint: remote}
	if err := ledger.EnsureEnvironment(ctx, env); err != nil {
		return 0, err
	}
	payload, err := json.Marshal(map[string]any{
		"tool": q.Tool, "effect": q.Effect, "args": q.Arguments, "principal": q.Principal,
		"operationId": q.OperationID, "sessionId": q.Binding.Session, "host": q.Binding.Host,
		"connectionId": q.Binding.Connection, "module": q.Binding.Module,
	})
	if err != nil {
		return 0, err
	}
	entry, err := ledger.Submit(ctx, content.SubmitEntry{
		ID: q.OperationID, Client: string(q.Principal), EnvironmentID: env.ID, Cwd: "/",
		Kind: content.EntryAction, Source: content.SourceUser, Intent: q.Tool, Payload: string(payload),
	})
	if entry.Replayed || errors.Is(err, content.ErrIDConflict) {
		return 0, ErrEffectConflict
	}
	if err != nil {
		return 0, err
	}
	return ledger.StartExecution(ctx, content.StartExecution{
		EntryID: entry.ID, Attempt: 1, Executor: new(string(q.Principal)), Grant: &grant, PinRoutineIfNone: true,
	})
}
