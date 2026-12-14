package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/google/uuid"
	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/filesystem"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/notify"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/shellintegration"
)

type panelApproval func(context.Context, assistant.EffectQuestion) bool

func (p panelApproval) ApproveEffect(ctx context.Context, q assistant.EffectQuestion) bool {
	return p != nil && p(ctx, q)
}

type panelEffects struct {
	runExec    func(context.Context, panelHelperClient, serverpanel.ExecRequest) serverpanel.BridgeAnswer
	executor   *assistant.EffectExecutor
	policy     func() content.EffectPolicy
	toast      func(context.Context, uint64, notify.Event) error
	binding    assistant.EffectBinding
	frame      string
	sudoIssuer panelSudoIssuer
	sudoRelay  *remoteSudoRelay
}

func newPanelEffects(ledger assistant.AttemptLedger, port assistant.ApprovalPort, tools agenttools.Registry, policy func() content.EffectPolicy, target serverpanel.Request) panelEffects {
	return panelEffects{
		executor: assistant.NewEffectExecutor(ledger, port, tools), policy: policy, frame: uuid.NewString(),
		runExec: runPanelExec,
		binding: assistant.EffectBinding{
			Owner: target.Owner, Session: target.SessionID, Connection: target.ConnectionID,
			Host: target.Host, Module: target.Module, Local: target.ConnectionID == discovery.LocalTargetID,
		},
	}
}

func (p panelEffects) Exec(ctx context.Context, target serverpanel.Request, peer panelHelperClient, request serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	if p.runExec == nil {
		return p.deniedExec(ctx, request.RequestID, assistant.ErrEffectDenied)
	}
	argv := request.Argv
	privileged := request.Privilege != ""
	if privileged {
		if request.Line != "" || !proto.ValidPanelSudoExec(request.Privilege, argv, request.Stdin) ||
			(request.Privilege == proto.PanelSystemdUnit && p.binding.Module != "services") ||
			(request.Privilege == proto.PanelRootCrontab && p.binding.Module != "cron") {
			return p.deniedExec(ctx, request.RequestID, assistant.ErrEffectDenied)
		}
		if len(request.Stdin) > proto.MaxPanelStdin {
			return serverpanel.BridgeAnswer{Failure: serverpanel.FailureLimitExceeded}
		}
		argv = proto.PanelSudoArgv(argv)
	}
	args, err := panelCommandArguments(request.Line, argv, request.Stdin)
	if err != nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureFailed}
	}
	effectRequest := p.request(request.RequestID, "session.run", args)
	if privileged {
		effectRequest.ProtectedSudoArgv = request.Argv
	}
	var sudoFailure serverpanel.BridgeAnswer
	result, err := p.executor.Execute(ctx, effectRequest,
		func(runCtx context.Context) (json.RawMessage, error) {
			select {
			case <-target.SessionDone:
				return nil, serverpanel.FailureDisconnected
			case <-peer.Done():
				return nil, serverpanel.FailureDisconnected
			default:
			}
			var answer serverpanel.BridgeAnswer
			if privileged {
				command := shellintegration.QuoteAgentArgv(argv)
				digest := proto.DigestPanelSudoExec(request.Privilege, argv, request.Stdin)
				ref, closeGrant, grantErr := p.openPanelSudoGrant(runCtx, peer, command, digest)
				if grantErr != nil {
					return nil, grantErr
				}
				defer closeGrant()
				params := proto.PanelExecParams{Argv: request.Argv, Stdin: request.Stdin, Privilege: request.Privilege, Sudo: ref}
				answer = callPanelExec(runCtx, peer, params)
			} else {
				answer = p.runExec(runCtx, peer, request)
			}
			if privileged && answer.Failure == serverpanel.FailureCancelled {
				return nil, errors.Join(answer.Failure, context.Canceled)
			}
			if answer.Failure != "" {
				return nil, answer.Failure
			}
			if privileged && answer.Exit != 0 {
				sudoFailure = answer
				return nil, serverpanel.FailureFailed
			}
			return json.Marshal(answer)
		})
	var failure serverpanel.Failure
	switch {
	case sudoFailure.Exit != 0:
		return sudoFailure
	case errors.As(err, &failure):
		return serverpanel.BridgeAnswer{Failure: failure}
	case errors.Is(err, assistant.ErrEffectDenied), errors.Is(err, assistant.ErrEffectConflict):
		return p.deniedExec(ctx, request.RequestID, err)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureCancelled}
	case err != nil:
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureFailed}
	}
	var answer serverpanel.BridgeAnswer
	if err = json.Unmarshal(result, &answer); err != nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureFailed}
	}
	return answer
}

func panelCommandArguments(line string, argv []string, input []byte) (json.RawMessage, error) {
	command := line
	if len(argv) != 0 {
		command = shellintegration.QuoteAgentArgv(argv)
	}
	stdin := sha256.Sum256(input)
	return json.Marshal(struct {
		Command     string   `json:"command"`
		StdinSHA256 string   `json:"stdinSha256"`
		Argv        []string `json:"argv,omitempty"`
	}{command, hex.EncodeToString(stdin[:]), argv})
}

func (p panelEffects) deniedExec(ctx context.Context, id uint32, err error) serverpanel.BridgeAnswer {
	p.reportDenial(ctx, "exec", id, err)
	return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDenied}
}

func (p panelEffects) reportDenial(ctx context.Context, operation string, id uint32, err error) {
	denial, ok := errors.AsType[*assistant.EffectDenial](err)
	if !ok {
		denial = &assistant.EffectDenial{
			Decision: content.DecisionRefuse,
			Reason:   "The panel operation could not be authorized.",
			Code:     assistant.DenialUnattributed,
		}
		if errors.Is(err, assistant.ErrEffectConflict) {
			denial.Reason = "The panel already submitted this operation."
			denial.Code = assistant.DenialDuplicate
		}
	}
	logger := log.From(ctx).With("operation", operation, "operation_id", p.frame+":"+strconv.FormatUint(uint64(id), 10),
		"panel_module", p.binding.Module, "subject", assistant.ServerPanelPrincipal)
	denial.Code = denialCodeFor(denial.Code, logger)
	logger.Warn("server panel operation denied", "decision", denial.Decision, "effect", denial.Effect, "scope", denial.Scope, "reason", denial.Reason)
	if len(denial.Trace) > 0 {
		logger.Debug("server panel policy evaluation", "trace", denial.Trace)
	}
	if p.toast != nil {
		// THE SENTENCE IS THE RENDERER'S (nocx-e6kmg.48). Title and Body stay
		// the English prose for the log and for a surface that runs no
		// catalogue, and Denial carries the code a surface that HAS one draws
		// its own words from — a Russian reader was handed this prose while
		// the rest of the window was Russian, which is the defect.
		if toastErr := p.toast(ctx, p.binding.Owner, notify.Event{
			Title: "Server panel operation denied", Body: denial.Reason, Level: notify.LevelWarning,
			Denial: &notify.Denial{Decision: denialWireDecision(denial.Code), Reason: string(denial.Code)},
		}); toastErr != nil {
			logger.Debug("could not present server panel refusal", "error", toastErr)
		}
	}
}

// denialCodeFor is the code this refusal leaves the process with, and it is
// checked HERE because this is the last place a panel refusal can still be
// corrected (nocx-e6kmg.48).
//
// The code is what a renderer translates instead of the English prose beside
// it, so a code outside assistant's closed set is not a smaller refusal: the
// window has no sentence for it, falls back to its generic line, and the reader
// loses the one fact the code carried. A producer that grew a name without the
// set growing with it is the defect this whole bead closes, so an unknown code
// is sent as `unattributed` — the code that says no refusal was decided — and
// the fact is logged where the operator can see which name went astray.
func denialCodeFor(code assistant.DenialCode, logger log.Logger) assistant.DenialCode {
	for _, known := range assistant.DenialCodes() {
		if code == known {
			return code
		}
	}
	logger.Warn("server panel refusal carried a code outside the closed set",
		"unknown_code", string(code), "sent_as", string(assistant.DenialUnattributed))
	return assistant.DenialUnattributed
}

// denialWireDecision is the DECISION half of one refusal's code.
//
// A conflict is not a policy answer — the same operation id was submitted twice
// — and the contract names it as its own decision rather than as a reason a
// policy gave, so it is the one code that does not travel as `refuse`.
func denialWireDecision(code assistant.DenialCode) string {
	if code == assistant.DenialDuplicate {
		return "conflict"
	}
	return string(content.DecisionRefuse)
}

func runPanelExec(ctx context.Context, peer panelHelperClient, request serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	return callPanelExec(ctx, peer, proto.PanelExecParams{Argv: request.Argv, Line: request.Line, Stdin: request.Stdin})
}

func callPanelExec(ctx context.Context, peer panelHelperClient, params proto.PanelExecParams) serverpanel.BridgeAnswer {
	caller, ok := peer.(interface {
		CallCancellableRead(context.Context, string, string, any, any) error
	})
	if !ok {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureHelperUnavailable}
	}
	if len(params.Stdin) > proto.MaxPanelStdin {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureLimitExceeded}
	}
	var result proto.PanelExecResult
	err := caller.CallCancellableRead(ctx, proto.ServicePanel, proto.OpPanelExec, params, &result)
	var refusal *helperclient.RefusalError
	switch {
	case err == nil:
		return serverpanel.BridgeAnswer{Exit: result.Exit, Stdout: result.Stdout, Stderr: result.Stderr}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureCancelled}
	case errors.Is(err, helperclient.ErrLost):
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	case errors.Is(err, helperclient.ErrRequestTooLarge):
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureLimitExceeded}
	case errors.Is(err, helperclient.ErrCancelUnconfirmed):
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureCancellationUnconfirmed}
	case errors.As(err, &refusal):
		switch refusal.Code {
		case proto.ErrCodePanelSudoDenied:
			return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDenied}
		case "unsupported_operation":
			return serverpanel.BridgeAnswer{Failure: serverpanel.FailureUnsupported}
		case proto.ErrCodeUnknownService, proto.ErrCodeUnknownOp:
			return serverpanel.BridgeAnswer{Failure: serverpanel.FailureHelperUnavailable}
		case proto.ErrCodePanelTool:
			return serverpanel.BridgeAnswer{Failure: serverpanel.FailureUtilityUnavailable}
		case proto.ErrCodePanelOutput:
			return serverpanel.BridgeAnswer{Failure: serverpanel.FailureTruncated}
		}
	}
	return serverpanel.BridgeAnswer{Failure: serverpanel.FailureFailed}
}

func (p panelEffects) request(id uint32, tool string, args json.RawMessage) assistant.EffectRequest {
	return assistant.EffectRequest{
		Principal: assistant.ServerPanelPrincipal, OperationID: p.frame + ":" + strconv.FormatUint(uint64(id), 10),
		Binding: p.binding, Tool: tool, Arguments: args, Policy: p.policy,
	}
}

func (p panelEffects) WriteFile(ctx context.Context, _ serverpanel.Request, request serverpanel.FileWriteRequest,
	install func(context.Context) (serverpanel.FileWriteResult, error),
) (serverpanel.FileWriteResult, error) {
	digest := request.ContentSHA256
	if digest == "" {
		sum := sha256.Sum256(request.Data)
		digest = hex.EncodeToString(sum[:])
	}
	args, err := json.Marshal(struct {
		Path   string            `json:"path"`
		SHA256 string            `json:"sha256"`
		Expect filesystem.Expect `json:"expect"`
	}{request.Path, digest, request.Expect})
	if err != nil {
		return serverpanel.FileWriteResult{}, err
	}
	result, err := p.executor.Execute(ctx, p.request(request.RequestID, "files.edit", args), func(runCtx context.Context) (json.RawMessage, error) {
		saved, writeErr := install(runCtx)
		if writeErr != nil {
			return nil, writeErr
		}
		return json.Marshal(saved)
	})
	if err != nil {
		if errors.Is(err, assistant.ErrEffectDenied) || errors.Is(err, assistant.ErrEffectConflict) {
			p.reportDenial(ctx, "file.write", request.RequestID, err)
			return serverpanel.FileWriteResult{}, serverpanel.FailureDenied
		}
		return serverpanel.FileWriteResult{}, err
	}
	var saved serverpanel.FileWriteResult
	err = json.Unmarshal(result, &saved)
	return saved, err
}

func (p panelEffects) MutateFile(ctx context.Context, id uint32, op string, params any, apply func(context.Context) error) error {
	args, err := json.Marshal(params)
	if err != nil {
		return err
	}
	_, err = p.executor.Execute(ctx, p.request(id, "files.edit", args), func(runCtx context.Context) (json.RawMessage, error) {
		return nil, apply(runCtx)
	})
	if errors.Is(err, assistant.ErrEffectDenied) || errors.Is(err, assistant.ErrEffectConflict) {
		p.reportDenial(ctx, op, id, err)
		return serverpanel.FailureDenied
	}
	return err
}
