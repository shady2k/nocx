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
	binding  assistant.EffectBinding
	frame    string
}

func newPanelEffects(ledger assistant.AttemptLedger, port assistant.ApprovalPort, tools agenttools.Registry, policy func() content.EffectPolicy, target serverpanel.Request) panelEffects {
	return panelEffects{
		executor: assistant.NewEffectExecutor(ledger, port, tools), policy: policy, frame: uuid.NewString(),
		binding: assistant.EffectBinding{
			Owner: target.Owner, Session: target.SessionID, Connection: target.ConnectionID,
			Host: target.Host, Module: target.Module, Local: target.ConnectionID == discovery.LocalTargetID,
		},
	}
}

func (p panelEffects) Exec(ctx context.Context, _ serverpanel.Request, peer panelHelperClient, request serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	// The helper's generic command provider is installed in the ABI change.
	if p.runExec == nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDenied}
	}
	command := request.Line
	if len(request.Argv) != 0 {
		command = shellintegration.QuoteAgentArgv(request.Argv)
	}
	stdin := sha256.Sum256(request.Stdin)
	args, err := json.Marshal(struct {
		Command     string `json:"command"`
		StdinSHA256 string `json:"stdinSha256"`
	}{command, hex.EncodeToString(stdin[:])})
	if err != nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureFailed}
	}
	result, err := p.executor.Execute(ctx, p.request(request.RequestID, "session.run", args),
		func(runCtx context.Context) (json.RawMessage, error) {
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
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDenied}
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
			return serverpanel.FileWriteResult{}, serverpanel.FailureDenied
		}
		return serverpanel.FileWriteResult{}, err
	}
	var saved serverpanel.FileWriteResult
	err = json.Unmarshal(result, &saved)
	return saved, err
}
