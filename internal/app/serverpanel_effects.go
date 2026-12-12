package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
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
	runExec  func(context.Context, panelHelperClient, serverpanel.ExecRequest) serverpanel.BridgeAnswer
	executor *assistant.EffectExecutor
	policy   func() content.EffectPolicy
	toast    func(context.Context, uint64, notify.Event) error
	binding  assistant.EffectBinding
	frame    string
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
	command := request.Line
	if len(request.Argv) != 0 {
		command = shellintegration.QuoteAgentArgv(request.Argv)
		parsed := assistant.CanonicalInvocation(command)
		if !parsed.Parsed || len(parsed.Commands) != 1 || !slices.Equal(parsed.Commands[0], request.Argv) {
			return p.deniedExec(ctx, request.RequestID, assistant.ErrEffectDenied)
		}
	}
	stdin := sha256.Sum256(request.Stdin)
	args, err := json.Marshal(struct {
		Command     string   `json:"command"`
		StdinSHA256 string   `json:"stdinSha256"`
		Argv        []string `json:"argv,omitempty"`
	}{command, hex.EncodeToString(stdin[:]), request.Argv})
	if err != nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureFailed}
	}
	effectRequest := p.request(request.RequestID, "session.run", args)
	if p.policy != nil && p.binding.Module == serverpanel.ModuleServices && len(request.Stdin) == 0 {
		for _, rule := range servicesListRules {
			if slices.Equal(request.Argv, rule.Selector.Exact[0]) {
				effectRequest.Policy = func() content.EffectPolicy { return p.policy().WithRule(rule) }
				break
			}
		}
	}
	result, err := p.executor.Execute(ctx, effectRequest,
		func(runCtx context.Context) (json.RawMessage, error) {
			select {
			case <-target.SessionDone:
				return nil, serverpanel.FailureDisconnected
			case <-peer.Done():
				return nil, serverpanel.FailureDisconnected
			default:
			}
			answer := p.runExec(runCtx, peer, request)
			if answer.Failure != "" {
				return nil, answer.Failure
			}
			return json.Marshal(answer)
		})
	var failure serverpanel.Failure
	switch {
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

// The signed Services applet tries JSON and falls back to a plain listing on
// older systemd versions. Each rule applies to its exact structured call from
// Services with empty stdin. The live policy still checks scopes and refusals.
var servicesListRules = []content.InvocationRule{
	{
		ID: "server-panel-services-list-units",
		Selector: content.InvocationSelector{Exact: [][]string{
			{"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--output=json"},
		}},
		Decision: content.DecisionPermit, GrantedUnder: content.EffectObserve, Source: content.SourceWritten,
	},
	{
		ID: "server-panel-services-list-units-plain",
		Selector: content.InvocationSelector{Exact: [][]string{
			{"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--plain", "--no-legend"},
		}},
		Decision: content.DecisionPermit, GrantedUnder: content.EffectObserve, Source: content.SourceWritten,
	},
}

func (p panelEffects) deniedExec(ctx context.Context, id uint32, err error) serverpanel.BridgeAnswer {
	p.reportDenial(ctx, "exec", id, err)
	return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDenied}
}

func (p panelEffects) reportDenial(ctx context.Context, operation string, id uint32, err error) {
	denial, ok := errors.AsType[*assistant.EffectDenial](err)
	if !ok {
		denial = &assistant.EffectDenial{Decision: content.DecisionRefuse, Reason: "The panel operation could not be authorized."}
		if errors.Is(err, assistant.ErrEffectConflict) {
			denial.Reason = "The panel already submitted this operation."
		}
	}
	logger := log.From(ctx).With("operation", operation, "operation_id", p.frame+":"+strconv.FormatUint(uint64(id), 10),
		"panel_module", p.binding.Module, "subject", assistant.ServerPanelPrincipal)
	logger.Warn("server panel operation denied", "decision", denial.Decision, "effect", denial.Effect, "scope", denial.Scope, "reason", denial.Reason)
	if len(denial.Trace) > 0 {
		logger.Debug("server panel policy evaluation", "trace", denial.Trace)
	}
	if p.toast != nil {
		if toastErr := p.toast(ctx, p.binding.Owner, notify.Event{
			Title: "Server panel operation denied", Body: denial.Reason, Level: notify.LevelWarning,
		}); toastErr != nil {
			logger.Debug("could not present server panel refusal", "error", toastErr)
		}
	}
}

func runPanelExec(ctx context.Context, peer panelHelperClient, request serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	caller, ok := peer.(interface {
		CallCancellableRead(context.Context, string, string, any, any) error
	})
	if !ok {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureHelperUnavailable}
	}
	if len(request.Stdin) > proto.MaxPanelStdin {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureLimitExceeded}
	}
	params := proto.PanelExecParams{Argv: request.Argv, Line: request.Line, Stdin: request.Stdin}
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
	sum := sha256.Sum256(request.Data)
	args, err := json.Marshal(struct {
		Path   string            `json:"path"`
		SHA256 string            `json:"sha256"`
		Expect filesystem.Expect `json:"expect"`
	}{request.Path, hex.EncodeToString(sum[:]), request.Expect})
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
